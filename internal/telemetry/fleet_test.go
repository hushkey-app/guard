package telemetry

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// reading is one account's answer with these machines in it, each on the
// networks named after it.
func reading(accountID int64, instances ...model.CloudInstance) model.CloudAccount {
	return model.CloudAccount{
		AccountID: accountID, Read: true, Instances: instances,
		Networks: []model.CloudNetwork{{ID: "vpc-prod", Name: "production"}, {ID: "vpc-stage", Name: "staging"}},
	}
}

func instance(id, name string, networks ...string) model.CloudInstance {
	out := model.CloudInstance{ID: id, Name: name}
	for _, network := range networks {
		out.Networks = append(out.Networks, model.CloudAttachment{ID: network})
	}
	return out
}

func imported(t *testing.T, store *Store, accountID int64, name, instanceID string) Node {
	t.Helper()
	node, err := store.SaveNode(Node{
		Name: name, Domain: "http://203.0.113.7",
		Provider: model.ProviderVultr, ProviderAccountID: accountID, ProviderInstanceID: instanceID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return node
}

func syncFleet(t *testing.T, store *Store, account model.CloudAccount) bool {
	t.Helper()
	changed, err := store.SyncFleet(account)
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

func node(t *testing.T, store *Store, id int64) Node {
	t.Helper()
	out, err := store.Node(id)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAMachineIsRenamedWithItsInstance(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	id := account(t, store, "vultr")
	machine := imported(t, store, id, "api-1", "i-1")
	if machine.NameFollows == nil || !*machine.NameFollows {
		t.Fatal("an imported machine does not follow the name it was imported with")
	}

	if syncFleet(t, store, reading(id, instance("i-1", "api-1"))) {
		t.Fatal("the same name again was reported as a change")
	}
	if !syncFleet(t, store, reading(id, instance("i-1", "api-syd-1"))) {
		t.Fatal("a rename at the provider changed nothing")
	}
	after := node(t, store, machine.ID)
	if after.Name != "api-syd-1" || after.NameWas != "api-1" {
		t.Fatalf("named %q, was %q", after.Name, after.NameWas)
	}

	// Gone from the account, or unnamed there, is not a machine with no name.
	syncFleet(t, store, reading(id))
	syncFleet(t, store, reading(id, instance("i-1", "")))
	if after := node(t, store, machine.ID); after.Name != "api-syd-1" {
		t.Fatalf("the name was lost: %q", after.Name)
	}
	// An account nobody managed to read says nothing about anything.
	unread := reading(id, instance("i-1", "wrong"))
	unread.Read = false
	syncFleet(t, store, unread)
	if after := node(t, store, machine.ID); after.Name != "api-syd-1" {
		t.Fatalf("a reading that failed renamed a machine: %q", after.Name)
	}
}

// The dashboard writes a whole machine back to change one tag on it, and the
// tab doing it may have been open since before the rename.
func TestAStaleTabDoesNotPutAnOldNameBack(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	id := account(t, store, "vultr")
	stale := imported(t, store, id, "api-1", "i-1")
	syncFleet(t, store, reading(id, instance("i-1", "api-syd-1")))

	stale.Tags = []model.NodeTag{{Label: "api"}}
	saved, err := store.SaveNode(stale)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Name != "api-syd-1" || saved.NameWas != "api-1" || len(saved.Tags) != 1 {
		t.Fatalf("named %q, was %q, tags %v", saved.Name, saved.NameWas, saved.Tags)
	}
}

func TestATypedNameStopsFollowing(t *testing.T) {
	for _, test := range []struct {
		name string
		// follows is what the caller sent about following: nil is a caller that
		// predates the question.
		follows *bool
	}{
		{"said so", ptr(false)},
		{"an older caller", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := NewStore(100)
			t.Cleanup(func() { store.Close() })
			id := account(t, store, "vultr")
			machine := imported(t, store, id, "api-1", "i-1")

			machine.Name, machine.NameFollows = "the good one", test.follows
			if _, err := store.SaveNode(machine); err != nil {
				t.Fatal(err)
			}
			syncFleet(t, store, reading(id, instance("i-1", "api-syd-1")))
			typed := node(t, store, machine.ID)
			if typed.Name != "the good one" || *typed.NameFollows {
				t.Fatalf("a typed name was replaced: %q, follows %v", typed.Name, *typed.NameFollows)
			}

			// And back again: following takes the provider's name at the next sync.
			typed.NameFollows = ptr(true)
			if _, err := store.SaveNode(typed); err != nil {
				t.Fatal(err)
			}
			syncFleet(t, store, reading(id, instance("i-1", "api-syd-1")))
			if after := node(t, store, machine.ID); after.Name != "api-syd-1" || after.NameWas != "the good one" {
				t.Fatalf("named %q, was %q", after.Name, after.NameWas)
			}
		})
	}
}

func ptr(value bool) *bool { return &value }

func TestLinkingByHandIsNotRenaming(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	id := account(t, store, "vultr")
	for _, test := range []struct {
		name, label string
		follows     bool
	}{
		{"mine", "theirs", false},
		{"same", "same", true},
		// The caller did not say what it is called there.
		{"unsaid", "", false},
	} {
		machine, err := store.SaveNode(Node{Name: test.name, SSHAddress: "root@203.0.113.9"})
		if err != nil {
			t.Fatal(err)
		}
		if machine.NameFollows != nil {
			t.Fatal("a machine linked to nothing says it follows something")
		}
		linked, err := store.LinkNode(machine.ID, model.ProviderLink{AccountID: id, InstanceID: "i-" + test.name, Name: test.label})
		if err != nil {
			t.Fatal(err)
		}
		if *linked.NameFollows != test.follows || linked.Name != test.name {
			t.Fatalf("%s: follows %v, named %q", test.name, *linked.NameFollows, linked.Name)
		}
	}
}

// A machine with nothing to follow can be renamed like any other.
func TestAnUnlinkedMachineKeepsWhatWasTyped(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	machine, err := store.SaveNode(Node{Name: "box"})
	if err != nil {
		t.Fatal(err)
	}
	machine.Name, machine.NameFollows = "desk", ptr(true)
	if machine, err = store.SaveNode(machine); err != nil || machine.Name != "desk" {
		t.Fatalf("named %q (%v)", machine.Name, err)
	}
}

func TestMachinesLinkedBeforeNamesFollowedAnything(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guard.db")
	store, err := Open(path, Settings{MaxEvents: 100, RetentionHours: 24})
	if err != nil {
		t.Fatal(err)
	}
	id := account(t, store, "vultr")
	fromImport := imported(t, store, id, "old-label", "i-1")
	byHand, err := store.SaveNode(Node{Name: "PACK-DB", SSHAddress: "root@203.0.113.9"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.LinkNode(byHand.ID, model.ProviderLink{AccountID: id, InstanceID: "i-2"}); err != nil {
		t.Fatal(err)
	}
	waiting := imported(t, store, id, "copy", "i-3")
	if _, err := store.SaveActions(waiting.ID, []model.NodeAction{{Name: "dump", Command: "true", Schedule: "@every 6h"}}); err != nil {
		t.Fatal(err)
	}
	// The table as the last release left it, where an import arrived paused.
	if _, err := store.db.Exec(`UPDATE cluster_nodes SET enabled = 0`); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"name_follows", "name_was"} {
		if _, err := store.db.Exec(`ALTER TABLE cluster_nodes DROP COLUMN ` + column); err != nil {
			t.Fatal(err)
		}
	}
	store.Close()

	if store, err = Open(path, Settings{MaxEvents: 100, RetentionHours: 24}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	syncFleet(t, store, reading(id, instance("i-1", "new-label"), instance("i-2", "vultr-guest")))
	if after := node(t, store, fromImport.ID); after.Name != "new-label" || after.NameWas != "old-label" {
		t.Fatalf("an imported machine stayed at its old name: %q (was %q)", after.Name, after.NameWas)
	}
	if after := node(t, store, byHand.ID); after.Name != "PACK-DB" {
		t.Fatalf("a name somebody typed was replaced by %q", after.Name)
	}
	if !node(t, store, fromImport.ID).Enabled {
		t.Fatal("a machine added from the account is still paused, with nothing to start it")
	}
	if node(t, store, waiting.ID).Enabled {
		t.Fatal("a copy started running its schedule because guard was upgraded")
	}
}

func TestAGroupThatIsANetwork(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	id := account(t, store, "vultr")
	beta := imported(t, store, id, "beta", "i-b")
	alpha := imported(t, store, id, "Alpha", "i-a")
	database := imported(t, store, id, "database", "i-d")
	outside := imported(t, store, id, "outside", "i-o")

	group, err := store.SaveDeployGroup(model.DeployGroup{
		Name: "production", VPC: &model.DeployVPC{AccountID: id, ID: "vpc-prod", Name: "production"},
		LeftOut: []int64{database.ID},
		// Ignored: the network decides.
		NodeIDs: []int64{outside.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	members := func() []int64 {
		t.Helper()
		group, err := store.DeployGroup(group.ID)
		if err != nil {
			t.Fatal(err)
		}
		return group.NodeIDs
	}
	if got := members(); len(got) != 0 {
		t.Fatalf("a machine was deployed to because a caller named it: %v", got)
	}

	all := []model.CloudInstance{
		instance("i-b", "beta", "vpc-prod"), instance("i-a", "Alpha", "vpc-stage", "vpc-prod"),
		instance("i-d", "database", "vpc-prod"), instance("i-o", "outside"),
		instance("i-x", "nobody watches this", "vpc-prod"),
	}
	if !syncFleet(t, store, reading(id, all...)) {
		t.Fatal("filling the group was not a change")
	}
	if got, want := members(), []int64{alpha.ID, beta.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v: on the network, by name, minus the one left out", got, want)
	}
	if syncFleet(t, store, reading(id, all...)) {
		t.Fatal("the same reading again was a change")
	}

	// Somebody starts watching the machine nobody watched: it joins by itself.
	fresh := imported(t, store, id, "nobody watches this", "i-x")
	syncFleet(t, store, reading(id, all...))
	if got, want := members(), []int64{alpha.ID, beta.ID, fresh.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// A reading with a hole in it empties nothing.
	unsure := reading(id, instance("i-a", "Alpha", "vpc-prod"))
	unsure.Unsure = true
	syncFleet(t, store, unsure)
	if got := members(); len(got) != 3 {
		t.Fatalf("a machine left the group because it could not be asked about: %v", got)
	}

	// And one that really left the network leaves the group.
	syncFleet(t, store, reading(id, instance("i-a", "Alpha", "vpc-prod"), instance("i-b", "beta", "vpc-stage")))
	if got, want := members(), []int64{alpha.ID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAGroupIsRenamedWithItsNetworkUntilSomebodyNamesIt(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	id := account(t, store, "vultr")
	save := func(name string) model.DeployGroup {
		t.Helper()
		group, err := store.SaveDeployGroup(model.DeployGroup{
			Name: name, VPC: &model.DeployVPC{AccountID: id, ID: "vpc-prod", Name: "production"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return group
	}
	called, named := save("production"), save("checkout")
	renamed := reading(id)
	renamed.Networks[0].Name = "prod-syd"
	syncFleet(t, store, renamed)
	for id, want := range map[int64]string{called.ID: "prod-syd", named.ID: "checkout"} {
		group, err := store.DeployGroup(id)
		if err != nil {
			t.Fatal(err)
		}
		if group.Name != want || group.VPC.Name != "prod-syd" {
			t.Fatalf("group %q on %q, want %q", group.Name, group.VPC.Name, want)
		}
	}
	// Two groups cannot share a name, and a network is free to take one that is
	// in use here. The group keeps the name it had.
	taken := reading(id)
	taken.Networks[0].Name = "checkout"
	syncFleet(t, store, taken)
	if group, _ := store.DeployGroup(called.ID); group.Name != "prod-syd" {
		t.Fatalf("renamed to %q", group.Name)
	}
}

// Saving a group on the network it is already on keeps its machines: they are
// worked out again right after, and a deploy started in between must not find
// an empty group.
func TestSavingANetworkGroupKeepsItsMachines(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	id := account(t, store, "vultr")
	machine := imported(t, store, id, "api", "i-1")
	vpc := &model.DeployVPC{AccountID: id, ID: "vpc-prod", Name: "production"}
	group, err := store.SaveDeployGroup(model.DeployGroup{Name: "production", VPC: vpc})
	if err != nil {
		t.Fatal(err)
	}
	syncFleet(t, store, reading(id, instance("i-1", "api", "vpc-prod")))

	group.Name, group.VPC = "api", vpc
	if group, err = store.SaveDeployGroup(group); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(group.NodeIDs, []int64{machine.ID}) {
		t.Fatalf("a rename emptied the group: %v", group.NodeIDs)
	}
	group.VPC = &model.DeployVPC{AccountID: id, ID: "vpc-stage", Name: "staging"}
	if group, err = store.SaveDeployGroup(group); err != nil {
		t.Fatal(err)
	}
	if len(group.NodeIDs) != 0 {
		t.Fatalf("the old network's machines are still in it: %v", group.NodeIDs)
	}
	// And back to a list somebody keeps.
	group.VPC, group.NodeIDs = nil, []int64{machine.ID}
	if group, err = store.SaveDeployGroup(group); err != nil {
		t.Fatal(err)
	}
	if group.VPC != nil || len(group.NodeIDs) != 1 {
		t.Fatalf("still a network: %#v", group)
	}
	if _, err := store.SaveDeployGroup(model.DeployGroup{Name: "none", VPC: &model.DeployVPC{}}); err == nil {
		t.Fatal("a group of no network in particular was saved")
	}
}
