package vultr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// The shapes here are the provider's own, down to a network with no name and a
// machine that is still being given its address.
func fakeNetwork(t *testing.T) *Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/vpcs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "" {
			json.NewEncoder(w).Encode(map[string]any{
				"vpcs": []map[string]any{
					{"id": "vpc-prod", "region": "syd", "description": "production", "v4_subnet": "10.1.96.0", "v4_subnet_mask": 20},
				},
				"meta": map[string]any{"links": map[string]any{"next": "more"}},
			})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"vpcs": []map[string]any{
				{"id": "vpc-plain", "region": "ewr", "description": "", "v4_subnet": "10.9.0.0", "v4_subnet_mask": 24},
			},
			"meta": map[string]any{"links": map[string]any{"next": ""}},
		})
	})
	mux.HandleFunc("GET /v2/firewalls", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"firewall_groups": []map[string]any{
				{"id": "fw-web", "description": "web", "rule_count": 6, "instance_count": 2},
				{"id": "fw-db", "description": "Databases", "rule_count": 0},
			},
			"meta": map[string]any{"links": map[string]any{"next": ""}},
		})
	})
	mux.HandleFunc("GET /v2/instances/i-1/vpcs", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"vpcs": []map[string]any{
				{"id": "vpc-prod", "mac_address": "5a:02:00:00:24:e9", "ip_address": "10.1.96.3"},
				{"id": "vpc-plain", "mac_address": "5a:02:00:00:24:ea", "ip_address": "0.0.0.0"},
			},
			"meta": map[string]any{"links": map[string]any{"next": ""}},
		})
	})
	mux.HandleFunc("GET /v2/instances/i-1", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"instance": map[string]any{
			"id": "i-1", "label": "api-1", "internal_ip": "10.1.96.3", "firewall_group_id": "fw-web",
			"vpcs": []map[string]any{
				{"id": "vpc-prod", "version": 1, "subnet": "10.1.96.3"},
				{"id": "vpc-plain", "version": 1, "subnet": "10.9.0.4"},
			},
		}})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return NewFor(server.URL, server.Client())
}

func TestTheNetworksAnAccountHas(t *testing.T) {
	client := fakeNetwork(t)
	vpcs, err := client.VPCs(context.Background(), "key")
	if err != nil {
		t.Fatal(err)
	}
	want := []VPC{
		{ID: "vpc-plain", Region: "ewr", Subnet: "10.9.0.0/24"},
		{ID: "vpc-prod", Region: "syd", Description: "production", Subnet: "10.1.96.0/20"},
	}
	if !reflect.DeepEqual(vpcs, want) {
		t.Fatalf("got %#v", vpcs)
	}

	groups, err := client.FirewallGroups(context.Background(), "key")
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || groups[0].Description != "Databases" || groups[1].Rules != 6 {
		t.Fatalf("got %#v", groups)
	}
}

func TestWhichAddressAMachineHoldsInEachNetwork(t *testing.T) {
	client := fakeNetwork(t)
	instance, err := client.Instance(context.Background(), "key", "i-1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(instance.VPCs, []string{"vpc-prod", "vpc-plain"}) || instance.FirewallGroup != "fw-web" {
		t.Fatalf("the instance lost its networks or its firewall: %#v", instance)
	}
	held, err := client.InstanceVPCs(context.Background(), "key", "i-1")
	if err != nil {
		t.Fatal(err)
	}
	// Attached and not addressed yet is still attached: the network is there and
	// the address is empty, never the 0.0.0.0 the provider sends meanwhile.
	if want := map[string]string{"vpc-prod": "10.1.96.3", "vpc-plain": ""}; !reflect.DeepEqual(held, want) {
		t.Fatalf("got %#v", held)
	}
}
