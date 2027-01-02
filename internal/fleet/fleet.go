// Package fleet reads the cloud accounts guard holds a key for: which machines
// are in them, what those are called, which private networks they are on, the
// address they hold in each, the firewall group in front of them, and the
// volumes attached to them.
//
// It exists because every page that wanted one of those asked the provider for
// itself, once per machine, and then kept the answer for a minute: a machine
// renamed there kept its old name here, and one added a moment ago had no
// address until somebody pressed reload. One reader asks once for everybody,
// at a pace set by whether anybody is looking.
//
// What it reads is held in memory and never stored. Two things reach the
// database out of a reading, through Store.SyncFleet, and both were guard's to
// begin with: what a machine is called, and who is in a deploy group that is a
// network. So a provider that is down leaves names and groups as they were, and
// a deploy does not need it to be up.
//
// Vultr only, like the rest of the machines' half of guard.
package fleet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/hushkey-app/guard/internal/cloud"
	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/internal/vultr"
)

const (
	// watchedEvery is the pace while somebody has a page open that shows any of
	// this. Four requests per account each time, which is nowhere near a rate
	// limit and quick enough that a rename there is a rename here before
	// anybody goes looking for why it is not.
	watchedEvery = 20 * time.Second
	// stirredEvery is the pace just after something was changed from here: a
	// machine being restarted is worth asking about more often than one that
	// has been up for a month.
	stirredEvery = 4 * time.Second
	// idleEvery is the pace with nobody looking. Not zero, because a deploy
	// group that is a network has to be right when a deploy is started from
	// somewhere that never opened the page.
	idleEvery = 5 * time.Minute
	// atLeast is the gap between two reads whatever anybody presses.
	atLeast = 2 * time.Second

	watchedFor = 45 * time.Second
	stirredFor = 90 * time.Second

	// readTimeout bounds one account's whole read.
	readTimeout = 30 * time.Second
	// addressFor is how long a machine's addresses are believed when they had
	// to be asked for one machine at a time. They are asked for again sooner
	// when anything about the machine's networks changes, and an answer with a
	// blank in it is asked for again within a minute.
	addressFor      = time.Hour
	blankAddressFor = time.Minute
	atOnce          = 4
)

// Source is the provider. *vultr.Client is one; the tests bring their own.
type Source interface {
	Instances(ctx context.Context, apiKey string) ([]vultr.Instance, error)
	VPCs(ctx context.Context, apiKey string) ([]vultr.VPC, error)
	FirewallGroups(ctx context.Context, apiKey string) ([]vultr.FirewallGroup, error)
	InstanceVPCs(ctx context.Context, apiKey, instanceID string) (map[string]string, error)
	Volumes(ctx context.Context, apiKey string) ([]vultr.Volume, error)
}

// Store is the half of the telemetry store this needs.
type Store interface {
	ProviderAccounts() ([]model.ProviderAccount, error)
	ProviderKeyFor(id int64) (string, error)
	FleetAccounts() (map[int64]bool, error)
	WatchedInstances() ([]telemetry.WatchedInstance, error)
	SyncFleet(account model.CloudAccount) (bool, error)
}

// Reader is the one reader.
type Reader struct {
	Source Source
	Store  Store
	// Changed is called when a reading says something the last one did not.
	// Optional.
	Changed func()

	mu       sync.Mutex
	readings map[int64]*reading
	// addresses are the answers that had to be asked for a machine at a time,
	// by instance id.
	addresses map[string]address

	// last is when the last read finished; watched and stirred are until when
	// it should be keeping up. pressed is a read asked for by name.
	last, watched, stirred time.Time
	pressed                bool
	wake                   chan struct{}
	// passed closes when a read finishes, and is replaced by the next one.
	passed chan struct{}
}

// reading is what one account last said.
type reading struct {
	account model.CloudAccount
	// machines are the same instances with everything the provider said about
	// them, by id.
	machines map[string]vultr.Instance
	at       time.Time
	err      string
}

type address struct {
	about string
	held  map[string]string
	until time.Time
}

// New makes a reader. It reads nothing until Run.
func New(source Source, store Store, changed func()) *Reader {
	return &Reader{
		Source: source, Store: store, Changed: changed,
		readings: map[int64]*reading{}, addresses: map[string]address{},
		wake: make(chan struct{}, 1), passed: make(chan struct{}),
	}
}

// Run reads until the context ends.
func (r *Reader) Run(ctx context.Context) {
	for {
		wait := time.Until(r.due())
		if wait <= 0 {
			r.Pass(ctx)
			if ctx.Err() != nil {
				return
			}
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-r.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// due is when the next read is.
func (r *Reader) due() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last.IsZero() {
		return time.Time{}
	}
	now := time.Now()
	switch {
	case r.pressed:
		return r.last.Add(atLeast)
	case now.Before(r.stirred):
		return r.last.Add(stirredEvery)
	case now.Before(r.watched):
		return r.last.Add(watchedEvery)
	default:
		return r.last.Add(idleEvery)
	}
}

// Watch says somebody is looking at something this feeds. Called by every read
// of it, so it costs nothing.
func (r *Reader) Watch() {
	if r == nil {
		return
	}
	now := time.Now()
	r.mu.Lock()
	idle := now.After(r.watched)
	r.watched = now.Add(watchedFor)
	r.mu.Unlock()
	if idle {
		r.rouse()
	}
}

// Stir says something was just changed at the provider, or is about to be: read
// again now, and keep reading closely until it has settled.
func (r *Reader) Stir() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.stirred, r.pressed = time.Now().Add(stirredFor), true
	r.mu.Unlock()
	r.rouse()
}

func (r *Reader) rouse() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Forget drops every reading. A restored backup can put a different account
// behind an id this already knows.
func (r *Reader) Forget() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.readings, r.addresses = map[int64]*reading{}, map[string]address{}
	r.mu.Unlock()
	r.Stir()
}

// Pass reads every account that is due a read, once.
func (r *Reader) Pass(ctx context.Context) {
	// Taken before anything is asked: a press during the read is about something
	// this read may have missed, and gets one of its own.
	r.mu.Lock()
	r.pressed = false
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.last = time.Now()
		close(r.passed)
		r.passed = make(chan struct{})
		r.mu.Unlock()
	}()
	accounts, err := r.accounts()
	if err != nil {
		slog.Error("fleet: read the cloud accounts", slog.Any("error", err))
		return
	}
	needed, err := r.Store.FleetAccounts()
	if err != nil {
		slog.Error("fleet: read what is linked", slog.Any("error", err))
		return
	}
	now := time.Now()
	r.mu.Lock()
	looking := now.Before(r.watched) || now.Before(r.stirred)
	for id := range r.readings {
		if _, ok := accounts[id]; !ok {
			delete(r.readings, id)
		}
	}
	r.mu.Unlock()

	var wg sync.WaitGroup
	var moved sync.Once
	changed := false
	for id, account := range accounts {
		if !looking && !needed[id] {
			continue
		}
		wg.Go(func() {
			if r.read(ctx, account) {
				moved.Do(func() { changed = true })
			}
		})
	}
	wg.Wait()
	if changed && r.Changed != nil {
		r.Changed()
	}
}

// accounts is every account with machines in it, by id.
func (r *Reader) accounts() (map[int64]model.ProviderAccount, error) {
	accounts, err := r.Store.ProviderAccounts()
	if err != nil {
		return nil, err
	}
	out := make(map[int64]model.ProviderAccount, len(accounts))
	for _, account := range accounts {
		if account.Provider == model.ProviderVultr && account.HasKey {
			out[account.ID] = account
		}
	}
	return out, nil
}

// read asks one account and says whether the answer was a different one.
func (r *Reader) read(ctx context.Context, account model.ProviderAccount) bool {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	r.mu.Lock()
	before := r.readings[account.ID]
	r.mu.Unlock()

	next, err := r.ask(ctx, account, before)
	if err != nil {
		// Cut off by guard stopping is not the account failing to answer.
		if errors.Is(ctx.Err(), context.Canceled) {
			return false
		}
		return r.failed(account, before, err)
	}
	if before != nil && before.err != "" {
		slog.Info("fleet: cloud account answers again", slog.String("account", account.Name))
	}
	r.keep(account.ID, next)
	synced, err := r.Store.SyncFleet(next.account)
	if err != nil {
		slog.Error("fleet: keep names and groups in step", slog.String("account", account.Name), slog.Any("error", err))
	}
	return synced || before == nil || before.err != "" ||
		!reflect.DeepEqual(before.account, next.account) || !reflect.DeepEqual(before.machines, next.machines)
}

func (r *Reader) keep(accountID int64, next *reading) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.readings[accountID] = next
}

// failed keeps what the account said last time, and says that it is old.
func (r *Reader) failed(account model.ProviderAccount, before *reading, err error) bool {
	next := &reading{err: err.Error()}
	if before != nil {
		copied := *before
		copied.err = next.err
		next = &copied
	}
	next.account.AccountID, next.account.Name, next.account.Provider = account.ID, account.Name, account.Provider
	r.keep(account.ID, next)
	if before != nil && before.err == next.err {
		return false
	}
	// Once per failure rather than once per attempt.
	slog.Warn("fleet: read a cloud account", slog.String("account", account.Name), slog.Any("error", err))
	return true
}

func (r *Reader) ask(ctx context.Context, account model.ProviderAccount, before *reading) (*reading, error) {
	key, err := r.Store.ProviderKeyFor(account.ID)
	if err != nil {
		return nil, err
	}
	var instances []vultr.Instance
	var networks []vultr.VPC
	var firewalls []vultr.FirewallGroup
	var volumes []vultr.Volume
	var instancesErr, networksErr, firewallsErr, volumesErr error
	var wg sync.WaitGroup
	wg.Go(func() { instances, instancesErr = r.Source.Instances(ctx, key) })
	wg.Go(func() { networks, networksErr = r.Source.VPCs(ctx, key) })
	wg.Go(func() { firewalls, firewallsErr = r.Source.FirewallGroups(ctx, key) })
	wg.Go(func() { volumes, volumesErr = r.Source.Volumes(ctx, key) })
	wg.Wait()
	// The machines are the reading. Without them there is nothing to say about
	// the rest.
	if instancesErr != nil {
		return nil, instancesErr
	}

	next := &reading{
		at:       time.Now(),
		machines: make(map[string]vultr.Instance, len(instances)),
		account: model.CloudAccount{
			AccountID: account.ID, Name: account.Name, Provider: account.Provider, Read: true,
			Networks: []model.CloudNetwork{}, Firewalls: []model.CloudFirewall{},
			Instances: make([]model.CloudInstance, len(instances)), Volumes: []model.CloudVolume{},
		},
	}
	// Any of these can be refused by itself, and the last one it gave is better
	// than none: a network does not lose its name because a request failed.
	if networksErr != nil {
		next.account.NetworksError = networksErr.Error()
		if before != nil {
			next.account.Networks = append(next.account.Networks, before.account.Networks...)
		}
	}
	for _, network := range networks {
		next.account.Networks = append(next.account.Networks, model.CloudNetwork{
			ID: network.ID, Subnet: network.Subnet, Region: network.Region,
			Name: model.CloudName("VPC", network.Description, network.Subnet),
		})
	}
	if firewallsErr != nil {
		next.account.FirewallsError = firewallsErr.Error()
		if before != nil {
			next.account.Firewalls = append(next.account.Firewalls, before.account.Firewalls...)
		}
	}
	for _, group := range firewalls {
		next.account.Firewalls = append(next.account.Firewalls, model.CloudFirewall{
			ID: group.ID, Name: model.CloudName("Firewall group", group.Description, short(group.ID)), Rules: group.Rules,
		})
	}

	if volumesErr != nil {
		next.account.VolumesError = volumesErr.Error()
		if before != nil {
			next.account.Volumes = append(next.account.Volumes, before.account.Volumes...)
		}
	}
	for _, volume := range volumes {
		next.account.Volumes = append(next.account.Volumes, model.CloudVolume{
			ID: volume.ID, Name: VolumeName(volume), Region: volume.Region,
			SizeGB: volume.SizeGB, Kind: volume.Kind, Status: volume.Status,
			MonthlyCost: volume.MonthlyCost, Bootable: volume.Bootable,
			InstanceID: volume.InstanceID, InstanceName: volume.InstanceLabel,
		})
	}

	slots := make(chan struct{}, atOnce)
	unsure := make([]bool, len(instances))
	for at, instance := range instances {
		next.machines[instance.ID] = instance
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			next.account.Instances[at], unsure[at] = r.describe(ctx, key, instance, before)
		})
	}
	wg.Wait()
	for _, one := range unsure {
		next.account.Unsure = next.account.Unsure || one
	}
	return next, nil
}

// short is enough of an id to tell two unnamed things apart.
func short(id string) string {
	id, _, _ = strings.Cut(id, "-")
	return id
}

// describe is one instance as guard draws it. unsure says its networks could
// not be read, so nothing should be concluded from them.
func (r *Reader) describe(ctx context.Context, key string, instance vultr.Instance, before *reading) (out model.CloudInstance, unsure bool) {
	out = model.CloudInstance{
		ID: instance.ID, Name: Name(instance),
		Status: instance.Status, PowerStatus: instance.PowerStatus, ServerStatus: instance.ServerStatus,
		Region: instance.Region, Plan: instance.Plan, OS: instance.OS,
		PublicIP: instance.MainIP, PublicIPv6: instance.MainIPv6,
		FirewallID: instance.FirewallGroup,
	}
	if len(instance.VPCs) == 0 && instance.InternalIP == "" {
		return out, false
	}
	// On one network with one private address: that is the address on it, and
	// there is nothing to ask.
	if len(instance.VPCs) == 1 && instance.InternalIP != "" {
		out.Networks = []model.CloudAttachment{{ID: instance.VPCs[0], IP: instance.InternalIP}}
		return out, false
	}
	held, err := r.addressesOf(ctx, key, instance)
	if err != nil {
		slog.Debug("fleet: read a machine's networks", slog.String("instance", instance.ID), slog.Any("error", err))
		// Which networks is known when the list named them. Which address is
		// whatever it was last time.
		held = map[string]string{}
		if before != nil {
			for _, known := range before.account.Instances {
				if known.ID != instance.ID {
					continue
				}
				for _, network := range known.Networks {
					held[network.ID] = network.IP
				}
			}
		}
		unsure = len(instance.VPCs) == 0
	}
	seen := map[string]bool{}
	for _, id := range instance.VPCs {
		seen[id] = true
		out.Networks = append(out.Networks, model.CloudAttachment{ID: id, IP: held[id]})
	}
	if err == nil || unsure {
		for _, id := range sortedKeys(held) {
			if !seen[id] {
				out.Networks = append(out.Networks, model.CloudAttachment{ID: id, IP: held[id]})
			}
		}
	}
	if len(out.Networks) == 0 {
		out.PrivateIP = instance.InternalIP
	}
	return out, unsure
}

// addressesOf asks one machine which address it holds on each network, unless
// it was asked recently and nothing about it has moved since.
func (r *Reader) addressesOf(ctx context.Context, key string, instance vultr.Instance) (map[string]string, error) {
	about := fmt.Sprint(instance.InternalIP, instance.VPCs)
	r.mu.Lock()
	known, ok := r.addresses[instance.ID]
	r.mu.Unlock()
	if ok && known.about == about && time.Now().Before(known.until) {
		return known.held, nil
	}
	held, err := r.Source.InstanceVPCs(ctx, key, instance.ID)
	if errors.Is(err, cloud.ErrNotFound) {
		held, err = map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	until := addressFor
	for _, id := range instance.VPCs {
		if held[id] == "" {
			until = blankAddressFor
		}
	}
	r.mu.Lock()
	r.addresses[instance.ID] = address{about: about, held: held, until: time.Now().Add(until)}
	r.mu.Unlock()
	return held, nil
}

// Name is what guard calls an instance: what somebody named it, or what it
// calls itself. Empty when it has neither.
func Name(instance vultr.Instance) string {
	if name := strings.TrimSpace(instance.Label); name != "" {
		return name
	}
	return strings.TrimSpace(instance.Hostname)
}

// VolumeName is what guard calls a volume: what somebody named it, or enough of
// its id to tell it from the next one.
func VolumeName(volume vultr.Volume) string {
	return model.CloudName("Volume", volume.Label, short(volume.ID))
}

// Put takes one instance somebody just read by itself, so that a machine added
// from it is not then renamed back to what the last list called it.
func (r *Reader) Put(ctx context.Context, accountID int64, instance vultr.Instance) {
	if r == nil {
		return
	}
	r.mu.Lock()
	before := r.readings[accountID]
	r.mu.Unlock()
	if before == nil || !before.account.Read {
		return
	}
	key, err := r.Store.ProviderKeyFor(accountID)
	if err != nil {
		return
	}
	described, unsure := r.describe(ctx, key, instance, before)

	r.mu.Lock()
	defer r.mu.Unlock()
	// The reading may have been replaced while that was being asked.
	now := r.readings[accountID]
	if now == nil {
		return
	}
	next := *now
	next.account.Unsure = next.account.Unsure || unsure
	next.account.Instances = []model.CloudInstance{}
	found := false
	for _, known := range now.account.Instances {
		if known.ID == instance.ID {
			known, found = described, true
		}
		next.account.Instances = append(next.account.Instances, known)
	}
	if !found {
		next.account.Instances = append(next.account.Instances, described)
	}
	next.machines = make(map[string]vultr.Instance, len(now.machines)+1)
	for id, machine := range now.machines {
		next.machines[id] = machine
	}
	next.machines[instance.ID] = instance
	r.readings[accountID] = &next
}

// Apply brings names and network groups in line with what was last read, without
// asking anybody: for the moment after somebody links a machine, asks for its
// name to follow, or saves a group.
func (r *Reader) Apply(accountID int64) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	now := r.readings[accountID]
	r.mu.Unlock()
	if now == nil || !now.account.Read {
		return nil
	}
	_, err := r.Store.SyncFleet(now.account)
	return err
}
