package apis_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hushkey-app/guard/internal/changes"
	"github.com/hushkey-app/guard/internal/fleet"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/internal/vultr"
	"github.com/hushkey-app/guard/server/apis"
	apicloud "github.com/hushkey-app/guard/server/apis/cloud"
	apifleet "github.com/hushkey-app/guard/server/apis/fleet"
)

// vultrAccount is the provider with two machines on one network and one that is
// on none, whose labels a test changes the way somebody does in the console.
type vultrAccount struct {
	mu     sync.Mutex
	labels map[string]string
	// volumes is which instance each one is on, and moved every attach and
	// detach that was asked for.
	volumes map[string]string
	moved   []string
}

func (v *vultrAccount) rename(id, label string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.labels[id] = label
}

func (v *vultrAccount) instance(id string) map[string]any {
	out := map[string]any{"id": id, "label": v.labels[id], "region": "syd", "power_status": "running",
		"main_ip": "203.0.113." + strings.TrimPrefix(id, "i-"), "vpcs": []any{}, "firewall_group_id": ""}
	if id != "i-3" {
		out["internal_ip"] = "10.1.96." + strings.TrimPrefix(id, "i-")
		out["vpcs"] = []map[string]any{{"id": "vpc-1"}}
		out["firewall_group_id"] = "fw-1"
	}
	return out
}

func (v *vultrAccount) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v.mu.Lock()
	defer v.mu.Unlock()
	answer := map[string]any{}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/v2/blocks"); ok {
		v.blocks(w, r, strings.TrimPrefix(rest, "/"))
		return
	}
	switch r.URL.Path {
	case "/v2/instances":
		answer["instances"] = []any{v.instance("i-1"), v.instance("i-2"), v.instance("i-3")}
	case "/v2/vpcs":
		answer["vpcs"] = []map[string]any{{"id": "vpc-1", "description": "production", "region": "syd", "v4_subnet": "10.1.96.0", "v4_subnet_mask": 20}}
	case "/v2/firewalls":
		answer["firewall_groups"] = []map[string]any{{"id": "fw-1", "description": "web", "rule_count": 4}}
	default:
		id := strings.TrimPrefix(r.URL.Path, "/v2/instances/")
		if v.labels[id] == "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		answer["instance"] = v.instance(id)
	}
	json.NewEncoder(w).Encode(answer) //nolint:errcheck
}

func (v *vultrAccount) blocks(w http.ResponseWriter, r *http.Request, rest string) {
	block := func(id string) map[string]any {
		return map[string]any{"id": id, "label": id, "region": "syd", "size_gb": 10, "status": "active",
			"attached_to_instance": v.volumes[id], "attached_to_instance_label": v.labels[v.volumes[id]]}
	}
	id, verb, _ := strings.Cut(rest, "/")
	if id == "" {
		list := []any{}
		for _, id := range slices.Sorted(maps.Keys(v.volumes)) {
			list = append(list, block(id))
		}
		json.NewEncoder(w).Encode(map[string]any{"blocks": list}) //nolint:errcheck
		return
	}
	if _, ok := v.volumes[id]; !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if verb == "" {
		json.NewEncoder(w).Encode(map[string]any{"block": block(id)}) //nolint:errcheck
		return
	}
	var body struct {
		Instance string `json:"instance_id"`
	}
	json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck
	v.volumes[id] = body.Instance
	v.moved = append(v.moved, verb+" "+id)
	w.WriteHeader(http.StatusNoContent)
}

// A volume is moved by naming a machine guard watches, and only ever off the one
// that was named: the provider's own detach takes a volume and asks nothing.
func TestAVolumeOnAMachine(t *testing.T) {
	p := peopled(t)
	console := &vultrAccount{
		labels:  map[string]string{"i-1": "api-1", "i-2": "api-2", "i-3": "loner"},
		volumes: map[string]string{"data": "", "theirs": "i-3"},
	}
	provider := httptest.NewServer(console)
	t.Cleanup(provider.Close)
	real := apicloud.Client
	apicloud.Client = vultr.NewFor(provider.URL, provider.Client())
	reader := fleet.New(apicloud.Client, p.store, nil)
	apifleet.Use(reader)
	t.Cleanup(func() { apicloud.Client = real; apifleet.Use(nil) })

	key := "key"
	account, err := p.store.SaveProviderAccount(model.ProviderAccount{Name: "ours", Provider: model.ProviderVultr, APIKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.store.SaveMember(model.Member{Email: "ben@example.com", Role: model.RoleMember}); err != nil {
		t.Fatal(err)
	}
	ana, ben := p.signedIn("ana@example.com"), p.signedIn("ben@example.com")
	watch := func(instance string) model.Node {
		t.Helper()
		var node model.Node
		body := fmt.Sprintf(`{"account_id":%d,"instance_id":%q}`, account.ID, instance)
		if code, said := p.as(ana, http.MethodPost, "/api/cluster/provider/import", body, &node); code >= 300 {
			t.Fatalf("watch %s: %d %s", instance, code, said)
		}
		return node
	}
	one, two := watch("i-1"), watch("i-2")
	press := func(who, verb string, node model.Node, volume string) (int, string) {
		return p.as(who, http.MethodPost, "/api/cluster/provider/"+verb, fmt.Sprintf(`{"node_id":%d,"volume_id":%q}`, node.ID, volume), nil)
	}
	refused := func(what string, want int, words string, code int, said string) {
		t.Helper()
		if code != want || !strings.Contains(said, words) {
			t.Errorf("%s: %d %s, want %d saying %q", what, code, said, want, words)
		}
	}

	code, said := press(ben, "attach", one, "data")
	refused("a member attaching", http.StatusForbidden, "", code, said)
	code, said = press(ana, "attach", one, "theirs")
	refused("a volume on another machine", http.StatusBadRequest, "theirs is attached to loner", code, said)
	code, said = press(ana, "attach", one, "gone")
	refused("a volume that is not there", http.StatusNotFound, "", code, said)
	if code, said := press(ana, "attach", one, "data"); code >= 300 {
		t.Fatalf("attach: %d %s", code, said)
	}
	code, said = press(ana, "attach", one, "data")
	refused("attached twice", http.StatusBadRequest, "already attached", code, said)
	reader.Watch()
	reader.Pass(t.Context())
	var node model.Node
	if code, _ := p.as(ben, http.MethodGet, fmt.Sprintf("/api/cluster/%d", one.ID), "", &node); code != http.StatusOK ||
		len(node.Cloud.Volumes) != 1 || node.Cloud.Volumes[0].Name != "data" {
		t.Fatalf("%d %+v", code, node.Cloud)
	}

	code, said = press(ana, "detach", two, "data")
	refused("taken off a machine it is not on", http.StatusBadRequest, "not attached to this machine", code, said)
	one.Locked = true
	if _, err := p.store.SaveNode(one); err != nil {
		t.Fatal(err)
	}
	code, said = press(ana, "detach", one, "data")
	refused("taken off a locked machine", http.StatusBadRequest, "locked", code, said)
	code, said = press(ana, "attach", one, "data")
	refused("put on a locked machine", http.StatusBadRequest, "locked", code, said)
	if got := strings.Join(console.moved, ","); got != "attach data" {
		t.Fatalf("the provider was asked for %q", got)
	}
	if code, said := press(ana, "attach", two, "data"); code != http.StatusBadRequest {
		t.Fatalf("taken from a locked machine by attaching elsewhere: %d %s", code, said)
	}
	console.volumes["data"] = "i-2"
	if code, said := press(ana, "detach", two, "data"); code >= 300 || console.volumes["data"] != "" {
		t.Fatalf("detach: %d %s", code, said)
	}
}

func TestAMachineFromTheCloudAccount(t *testing.T) {
	p := peopled(t)
	console := &vultrAccount{labels: map[string]string{"i-1": "api-1", "i-2": "api-2", "i-3": "loner"}}
	provider := httptest.NewServer(console)
	t.Cleanup(provider.Close)
	real := apicloud.Client
	apicloud.Client = vultr.NewFor(provider.URL, provider.Client())
	told := 0
	reader := fleet.New(apicloud.Client, p.store, func() { told++ })
	apifleet.Use(reader)
	t.Cleanup(func() { apicloud.Client = real; apifleet.Use(nil) })

	key := "key"
	account, err := p.store.SaveProviderAccount(model.ProviderAccount{Name: "ours", Provider: model.ProviderVultr, APIKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.store.SaveMember(model.Member{Email: "ben@example.com", Role: model.RoleMember}); err != nil {
		t.Fatal(err)
	}
	ana, ben := p.signedIn("ana@example.com"), p.signedIn("ben@example.com")
	call := func(method, path, body string, into any) {
		t.Helper()
		if code, said := p.as(ana, method, path, body, into); code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, code, said)
		}
	}
	reader.Watch()
	reader.Pass(t.Context())

	if code, _ := p.as(ben, http.MethodGet, "/api/cluster/cloud", "", nil); code != http.StatusForbidden {
		t.Errorf("a member read the whole account: %d", code)
	}
	var accounts []model.CloudAccount
	call(http.MethodGet, "/api/cluster/cloud", "", &accounts)
	if len(accounts) != 1 || len(accounts[0].Instances) != 3 || accounts[0].Networks[0].Name != "production" || accounts[0].Instances[0].NodeID != 0 {
		t.Fatalf("got %+v", accounts)
	}

	// Watched, and complete in the same answer: nothing to wait for.
	watch := func(id string) model.Node {
		t.Helper()
		var node model.Node
		call(http.MethodPost, "/api/cluster/provider/import", fmt.Sprintf(`{"account_id":%d,"instance_id":%q}`, account.ID, id), &node)
		return node
	}
	console.rename("i-1", "api-syd-1") // since the list was read
	one := watch("i-1")
	if one.Name != "api-syd-1" || one.NameWas != "" || one.Cloud == nil || one.Cloud.PublicIP != "203.0.113.1" ||
		one.Cloud.Networks[0].IP != "10.1.96.1" || one.Cloud.Firewall.Name != "web" {
		t.Fatalf("got %+v with %+v", one, one.Cloud)
	}

	// A deploy group that is the network. Named after it, with who is on it.
	var group model.DeployGroup
	vpc := fmt.Sprintf(`"vpc":{"account_id":%d,"id":"vpc-1"}`, account.ID)
	call(http.MethodPost, "/api/deploy/groups", `{`+vpc+`}`, &group)
	if group.Name != "production" || len(group.Nodes) != 1 || group.Nodes[0].NodeID != one.ID {
		t.Fatalf("got %+v", group)
	}
	// A second one cannot have the same name, and is not refused for it.
	var second model.DeployGroup
	call(http.MethodPost, "/api/deploy/groups", fmt.Sprintf(`{%s,"left_out":[%d]}`, vpc, one.ID), &second)
	if second.Name != "production VPC" || len(second.Nodes) != 0 {
		t.Fatalf("got %+v", second)
	}
	if code, _ := p.as(ana, http.MethodPost, "/api/deploy/groups", fmt.Sprintf(`{"vpc":{"account_id":%d,"id":"vpc-9"}}`, account.ID), nil); code != http.StatusBadRequest {
		t.Errorf("a group on a network that does not exist: %d", code)
	}

	// Another machine on it is in the group by being watched; one that is not on
	// the network is not.
	two := watch("i-2")
	watch("i-3")
	var groups []model.DeployGroup
	call(http.MethodGet, "/api/deploy/groups", "", &groups)
	if len(groups[0].Nodes) != 2 || groups[0].Nodes[0].NodeID != two.ID || groups[0].VPC.Missing {
		t.Fatalf("got %+v", groups[0])
	}

	// Renamed in the provider's console: here at the next read, on the list and
	// in the deploy group, and whoever has a page open is told.
	before := told
	console.rename("i-2", "worker-1")
	reader.Pass(context.Background())
	var nodes []model.Node
	call(http.MethodGet, "/api/cluster", "", &nodes)
	names := []string{}
	for _, node := range nodes {
		names = append(names, node.Name)
	}
	if got := strings.Join(names, ","); got != "api-syd-1,loner,worker-1" || nodes[2].NameWas != "api-2" || told != before+1 {
		t.Fatalf("names %q, was %q, told %d times", got, nodes[2].NameWas, told-before)
	}

	// A name typed here stays; asking to follow again takes theirs at once.
	two.Name, two.NameFollows = "mine", new(bool)
	body, _ := json.Marshal(two)
	path := fmt.Sprintf("/api/cluster/%d", two.ID)
	call(http.MethodPut, path, string(body), &two)
	if two.Name != "mine" || two.Cloud == nil || two.Cloud.Label != "worker-1" {
		t.Fatalf("got %+v", two)
	}
	follow := true
	two.NameFollows = &follow
	body, _ = json.Marshal(two)
	call(http.MethodPut, path, string(body), &two)
	if two.Name != "worker-1" || two.NameWas != "mine" {
		t.Fatalf("named %q, was %q", two.Name, two.NameWas)
	}

	// The map the overview draws is shared between callers, and is not written on.
	var topology model.ClusterTopology
	call(http.MethodGet, "/api/cluster/topology", "", &topology)
	if topology.Groups[0].Node.Cloud == nil {
		t.Fatal("the overview does not know where its machines are")
	}
	if shared, err := p.store.ClusterTopology(); err != nil || shared.Groups[0].Node.Cloud != nil {
		t.Fatal("the shared map was written on")
	}

	// The account goes: its groups become lists of the machines they had.
	call(http.MethodDelete, fmt.Sprintf("/api/cloud/accounts/%d", account.ID), "", nil)
	groups = nil
	call(http.MethodGet, "/api/deploy/groups", "", &groups)
	if groups[0].VPC != nil || len(groups[0].Nodes) != 2 {
		t.Fatalf("got %+v", groups[0])
	}
}

// A path in that list that is not an endpoint is one that was renamed, and its
// new name would quietly start making every open page read again.
func TestTheQuestionsAreStillEndpoints(t *testing.T) {
	left := maps.Clone(changes.Questions)
	for _, route := range apis.FsApiRoutes() {
		if route.Method == http.MethodPost {
			delete(left, route.Path)
		}
	}
	if len(left) != 0 {
		t.Fatalf("not endpoints any more: %v", left)
	}
}

func TestAnyoneSignedInMayAskWhatChanged(t *testing.T) {
	p := peopled(t)
	var said struct {
		Boot  string           `json:"boot"`
		Areas map[string]int64 `json:"areas"`
	}
	if code, _ := p.as("", http.MethodGet, "/api/changes", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("a stranger asked: %d", code)
	}
	if code, _ := p.as(p.signedIn("ana@example.com"), http.MethodGet, "/api/changes", "", &said); code != http.StatusOK || said.Boot == "" || said.Areas == nil {
		t.Fatalf("%d %+v", code, said)
	}
}
