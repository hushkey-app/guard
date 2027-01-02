package fleet

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/internal/vultr"
)

// provider is an account whose answers a test sets as it goes.
type provider struct {
	mu        sync.Mutex
	instances []vultr.Instance
	networks  []vultr.VPC
	firewalls []vultr.FirewallGroup
	volumes   []vultr.Volume
	held      map[string]map[string]string

	down, networksDown, firewallsDown, volumesDown, heldDown error

	lists, asks int
}

func (p *provider) Instances(context.Context, string) ([]vultr.Instance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lists++
	return slices.Clone(p.instances), p.down
}

func (p *provider) VPCs(context.Context, string) ([]vultr.VPC, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.networksDown != nil {
		return nil, p.networksDown
	}
	return slices.Clone(p.networks), p.down
}

func (p *provider) FirewallGroups(context.Context, string) ([]vultr.FirewallGroup, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.firewallsDown != nil {
		return nil, p.firewallsDown
	}
	return slices.Clone(p.firewalls), p.down
}

func (p *provider) Volumes(context.Context, string) ([]vultr.Volume, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.volumesDown != nil {
		return nil, p.volumesDown
	}
	return slices.Clone(p.volumes), p.down
}

func (p *provider) InstanceVPCs(_ context.Context, _, id string) (map[string]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asks++
	return p.held[id], p.heldDown
}

func (p *provider) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

func (p *provider) counts() (lists, asks int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lists, p.asks
}

// shelf is the store: one account, and whatever was synced into it.
type shelf struct {
	mu      sync.Mutex
	needed  bool
	watched []telemetry.WatchedInstance
	synced  []model.CloudAccount
}

func (s *shelf) ProviderAccounts() ([]model.ProviderAccount, error) {
	return []model.ProviderAccount{
		{ID: 1, Name: "main", Provider: model.ProviderVultr, HasKey: true},
		{ID: 2, Name: "buckets", Provider: model.ProviderCloudflare, HasKey: true},
	}, nil
}
func (s *shelf) ProviderKeyFor(int64) (string, error) { return "key", nil }
func (s *shelf) FleetAccounts() (map[int64]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[int64]bool{1: s.needed}, nil
}
func (s *shelf) WatchedInstances() ([]telemetry.WatchedInstance, error) { return s.watched, nil }
func (s *shelf) SyncFleet(account model.CloudAccount) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.synced = append(s.synced, account)
	return false, nil
}

func linked(instance string) model.Node {
	return model.Node{ID: 9, Name: "api", Provider: model.ProviderVultr, ProviderAccountID: 1, ProviderInstanceID: instance}
}

func account() *provider {
	return &provider{
		instances: []vultr.Instance{
			{ID: "i-one", Label: "api-1", MainIP: "203.0.113.7", InternalIP: "10.1.96.3", VPCs: []string{"vpc-prod"},
				FirewallGroup: "fw-web", PowerStatus: "running", RAMMB: 2048},
			{ID: "i-two", Label: "db-1", MainIP: "203.0.113.8", InternalIP: "10.1.96.4", VPCs: []string{"vpc-prod", "vpc-plain"}},
			{ID: "i-out", Hostname: "loner", MainIP: "203.0.113.9"},
		},
		networks: []vultr.VPC{
			{ID: "vpc-prod", Description: "production", Subnet: "10.1.96.0/20", Region: "syd"},
			{ID: "vpc-plain", Subnet: "10.9.0.0/24", Region: "syd"},
		},
		firewalls: []vultr.FirewallGroup{{ID: "fw-web", Description: "web", Rules: 6}},
		held:      map[string]map[string]string{"i-two": {"vpc-prod": "10.1.96.4", "vpc-plain": "10.9.0.4"}},
	}
}

func TestWhatAMachineIsConnectedTo(t *testing.T) {
	source := account()
	reader := New(source, &shelf{needed: true}, nil)
	if reader.Cloud(linked("i-one")) != nil {
		t.Fatal("an account nobody has read already has something to say")
	}
	reader.Pass(t.Context())

	one := reader.Cloud(linked("i-one"))
	rules := 6
	if !reflect.DeepEqual(one.Networks, []model.NodeNetwork{
		{ID: "vpc-prod", Name: "production", Subnet: "10.1.96.0/20", Region: "syd", IP: "10.1.96.3", Machines: 2},
	}) || !reflect.DeepEqual(one.Firewall, &model.NodeFirewall{ID: "fw-web", Name: "web", Rules: &rules}) {
		t.Fatalf("got %#v and %#v", one.Networks, one.Firewall)
	}
	if one.PublicIP != "203.0.113.7" || one.PowerStatus != "running" || one.RAMMB != 2048 || one.Label != "api-1" || one.Account != "main" {
		t.Fatalf("got %#v", one)
	}
	// Two networks and one internal_ip: which address is on which has to be
	// asked, and a network nobody named is called by its range.
	two := reader.Cloud(linked("i-two"))
	if len(two.Networks) != 2 || two.Networks[1].Name != "VPC 10.9.0.0/24" || two.Networks[1].IP != "10.9.0.4" {
		t.Fatalf("got %#v", two.Networks)
	}
	if out := reader.Cloud(linked("i-out")); out.Networks != nil || out.Firewall != nil || out.Label != "loner" {
		t.Fatalf("got %#v", out)
	}
	if gone := reader.Cloud(linked("i-gone")); !gone.Missing {
		t.Fatalf("an instance the account no longer has is not reported: %#v", gone)
	}
	// Asked once, and not again while nothing about it moves.
	reader.Pass(t.Context())
	if _, asks := source.counts(); asks != 1 {
		t.Fatalf("asked a machine for its addresses %d times", asks)
	}
}

func TestAReadThatFailsKeepsTheLastOne(t *testing.T) {
	source, store := account(), &shelf{needed: true}
	changes := 0
	reader := New(source, store, func() { changes++ })
	reader.Pass(t.Context())
	source.set(func() { source.down = errors.New("vultr refused the api key (401 Unauthorized)") })
	reader.Pass(t.Context())
	reader.Pass(t.Context())

	one := reader.Cloud(linked("i-one"))
	if one.PublicIP != "203.0.113.7" || one.Error == "" || one.ReadAt == nil {
		t.Fatalf("got %#v", one)
	}
	// It may have been made since, so an old answer cannot say it is gone.
	if reader.Cloud(linked("i-new")).Missing {
		t.Fatal("an answer from before the failure says a machine is gone")
	}
	if len(store.synced) != 1 {
		t.Fatalf("a failed read reached the store: %d", len(store.synced))
	}
	if changes != 2 {
		t.Fatalf("told the pages %d times: once to fill in and once to say it is old", changes)
	}

	source.set(func() { source.down = nil })
	reader.Pass(t.Context())
	if one := reader.Cloud(linked("i-one")); one.Error != "" || one.ReadAt != nil || changes != 3 {
		t.Fatalf("still old after it answered: %#v, told %d times", one, changes)
	}
	reader.Pass(t.Context())
	if changes != 3 {
		t.Fatal("the same answer twice was a change")
	}
}

// A key may be allowed to see machines and not networks.
func TestTheListsThatCanBeRefusedByThemselves(t *testing.T) {
	source := account()
	reader := New(source, &shelf{needed: true}, nil)
	source.set(func() {
		source.networksDown, source.firewallsDown = errors.New("no"), errors.New("no")
	})
	reader.Pass(t.Context())
	one := reader.Cloud(linked("i-one"))
	if one.Error != "" || len(one.Networks) != 1 || one.Networks[0].IP != "10.1.96.3" || one.Networks[0].Name == "" {
		t.Fatalf("got %#v", one)
	}
	if one.Firewall == nil || one.Firewall.Rules != nil {
		t.Fatalf("a group whose rules nobody could read claims to know them: %#v", one.Firewall)
	}
	if reader.NetworkMissing(1, "vpc-prod") {
		t.Fatal("a network was called gone because the list was refused")
	}

	source.set(func() { source.networksDown, source.firewallsDown = nil, nil })
	reader.Pass(t.Context())
	source.set(func() { source.networksDown = errors.New("no") })
	reader.Pass(t.Context())
	if name := reader.Cloud(linked("i-one")).Networks[0].Name; name != "production" {
		t.Fatalf("the network lost its name to a failed request: %q", name)
	}
	source.set(func() { source.networksDown, source.networks = nil, nil })
	reader.Pass(t.Context())
	if !reader.NetworkMissing(1, "vpc-prod") || reader.NetworkMissing(7, "vpc-prod") {
		t.Fatal("a deleted network is not reported, or one nobody can see is")
	}
}

// The list names no network and the machine has a private address, so it has to
// be asked, and it does not answer.
func TestNotKnowingIsNotTheSameAsLeaving(t *testing.T) {
	source, store := account(), &shelf{needed: true}
	source.instances = []vultr.Instance{{ID: "i-one", Label: "api-1", InternalIP: "10.1.96.3"}}
	source.held = map[string]map[string]string{"i-one": {"vpc-prod": "10.1.96.3"}}
	reader := New(source, store, nil)
	reader.Pass(t.Context())
	if networks := reader.Cloud(linked("i-one")).Networks; len(networks) != 1 || networks[0].Name != "production" {
		t.Fatalf("got %#v", networks)
	}
	source.set(func() { source.heldDown, source.instances[0].InternalIP = errors.New("slow"), "10.1.96.9" })
	reader.Pass(t.Context())
	if last := store.synced[len(store.synced)-1]; !last.Unsure || len(last.Instances[0].Networks) != 1 {
		t.Fatalf("a machine nobody could ask about was taken off its network: %#v", last)
	}
	// An address on no network anybody can name is still its address.
	source.set(func() { source.heldDown, source.held = nil, nil })
	reader.Pass(t.Context())
	if one := reader.Cloud(linked("i-one")); one.PrivateIP != "10.1.96.9" || one.Networks != nil {
		t.Fatalf("got %#v", one)
	}
}

func TestTheVolumesOfAMachine(t *testing.T) {
	source, told := account(), 0
	source.volumes = []vultr.Volume{
		{ID: "b0a1-spare", Region: "syd", SizeGB: 40},
		{ID: "b-data", Label: "data", Region: "syd", SizeGB: 10, InstanceID: "i-one", InstanceLabel: "api-1"},
	}
	reader := New(source, &shelf{needed: true}, func() { told++ })
	reader.Pass(t.Context())
	data := model.CloudVolume{ID: "b-data", Name: "data", Region: "syd", SizeGB: 10, InstanceID: "i-one", InstanceName: "api-1"}
	if one := reader.Cloud(linked("i-one")); !reflect.DeepEqual(one.Volumes, []model.CloudVolume{data}) {
		t.Fatalf("got %#v", one.Volumes)
	}
	if two := reader.Cloud(linked("i-two")); two.Volumes != nil {
		t.Fatalf("a machine with none has %#v", two.Volumes)
	}
	accounts, err := reader.Accounts(t.Context())
	if err != nil || len(accounts[0].Volumes) != 2 || accounts[0].Volumes[0].Name != "Volume b0a1" {
		t.Fatalf("got %#v, %v", accounts, err)
	}

	// Moved in the provider's console: on the other machine, and the page is told.
	before := told
	source.set(func() { source.volumes[1].InstanceID = "i-two" })
	reader.Pass(t.Context())
	if one, two := reader.Cloud(linked("i-one")), reader.Cloud(linked("i-two")); one.Volumes != nil || len(two.Volumes) != 1 || told != before+1 {
		t.Fatalf("got %#v and %#v, told %d times", one.Volumes, two.Volumes, told-before)
	}

	// A list that was refused is not a machine with no volumes.
	source.set(func() { source.volumesDown = errors.New("not allowed") })
	reader.Pass(t.Context())
	if two := reader.Cloud(linked("i-two")); len(two.Volumes) != 1 || two.VolumesError != "not allowed" || two.PublicIP == "" {
		t.Fatalf("got %#v", two)
	}
}

// Importing reads the instance by itself, a moment after somebody renamed it.
// The list from before the rename must not then put the old name back.
func TestAMachineJustReadIsNewerThanTheList(t *testing.T) {
	source, store := account(), &shelf{needed: true}
	reader := New(source, store, nil)
	reader.Put(t.Context(), 1, vultr.Instance{ID: "i-one"}) // nothing read yet: nothing to correct
	reader.Pass(t.Context())
	reader.Put(t.Context(), 1, vultr.Instance{ID: "i-one", Label: "api-renamed", InternalIP: "10.1.96.3", VPCs: []string{"vpc-prod"}})
	reader.Put(t.Context(), 1, vultr.Instance{ID: "i-new", Label: "brand-new"})
	if err := reader.Apply(1); err != nil {
		t.Fatal(err)
	}
	last := store.synced[len(store.synced)-1]
	if len(last.Instances) != 4 || last.Instances[0].Name != "api-renamed" || last.Instances[3].Name != "brand-new" {
		t.Fatalf("got %#v", last.Instances)
	}
	if store.synced[0].Instances[0].Name != "api-1" {
		t.Fatal("a reading already handed out was written on")
	}
}

func TestTheWholeAccountSaysWhoWatchesWhat(t *testing.T) {
	store := &shelf{watched: []telemetry.WatchedInstance{
		{AccountID: 1, InstanceID: "i-two", NodeID: 4, Name: "database"},
		{AccountID: 3, InstanceID: "i-one", NodeID: 5, Name: "another account's"},
	}}
	reader := New(account(), store, nil)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go reader.Run(ctx)
	accounts, err := reader.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 || !accounts[0].Read || len(accounts[0].Instances) != 3 {
		t.Fatalf("it did not wait for the account it had never read: %#v", accounts)
	}
	if one, two := accounts[0].Instances[0], accounts[0].Instances[1]; one.NodeID != 0 || two.NodeID != 4 || two.NodeName != "database" {
		t.Fatalf("got %#v and %#v", one, two)
	}
}

func TestHowOftenItAsks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		source, store := account(), &shelf{}
		reader := New(source, store, nil)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		go reader.Run(ctx)
		during := func(what string, long time.Duration, least, most int) {
			t.Helper()
			before, _ := source.counts()
			time.Sleep(long)
			synctest.Wait()
			after, _ := source.counts()
			if got := after - before; got < least || got > most {
				t.Fatalf("%s: read the account %d times in %s, want %d to %d", what, got, long, least, most)
			}
		}
		during("nobody looking, nothing linked", time.Hour, 0, 0)
		store.mu.Lock()
		store.needed = true
		store.mu.Unlock()
		during("nobody looking", 62*time.Minute, 11, 12)

		reader.Watch()
		during("somebody just opened a page", time.Second, 1, 1)
		for range 20 {
			reader.Watch()
			time.Sleep(3 * time.Second)
		}
		reader.Watch()
		during("a page that is open", 40*time.Second, 2, 2)
		time.Sleep(time.Minute)

		reader.Stir()
		during("a machine just restarted", 3*time.Second, 1, 1)
		during("while it settles", 60*time.Second, 14, 16)
		time.Sleep(2 * time.Minute)
		before, _ := source.counts()
		for range 10 {
			reader.Stir()
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(1100 * time.Millisecond)
		synctest.Wait()
		if after, _ := source.counts(); after-before > 2 {
			t.Fatalf("ten presses in a second were %d reads", after-before)
		}
		stop()
		synctest.Wait()
	})
}

func TestARunningGuardWithoutAReaderSaysNothing(t *testing.T) {
	var reader *Reader
	nodes := []model.Node{linked("i-one")}
	reader.Attach(nodes)
	reader.Stir()
	reader.Watch()
	reader.Forget()
	reader.Put(t.Context(), 1, vultr.Instance{})
	if accounts, err := reader.Accounts(t.Context()); err != nil || len(accounts) != 0 || nodes[0].Cloud != nil ||
		reader.NetworkMissing(1, "x") || reader.Apply(1) != nil {
		t.Fatal("a reader that is not there said something")
	}
}
