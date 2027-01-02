package vultr

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/hushkey-app/guard/internal/cloud"
)

func TestVolumes(t *testing.T) {
	asked := map[string]map[string]any{}
	free := map[string]any{"id": "b-free", "label": "", "region": "syd", "size_gb": 40, "block_type": "storage_opt", "status": "pending",
		"attached_to_instance": "", "attached_to_instance_label": ""}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/blocks", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "" {
			json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck
				"blocks": []map[string]any{{"id": "b-data", "label": "data", "region": "syd", "size_gb": 10, "block_type": "high_perf",
					"status": "active", "cost": 1, "bootable": true, "attached_to_instance": "i-1", "attached_to_instance_label": "api-1"}},
				"meta": map[string]any{"links": map[string]any{"next": "more"}},
			})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"blocks": []map[string]any{free}}) //nolint:errcheck
	})
	mux.HandleFunc("GET /v2/blocks/b-free", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"block": free}) //nolint:errcheck
	})
	mux.HandleFunc("POST /v2/blocks/{id}/{verb}", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body) //nolint:errcheck
		asked[r.PathValue("id")+" "+r.PathValue("verb")] = body
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	client := NewFor(srv.URL, srv.Client())

	unnamed := Volume{ID: "b-free", Region: "syd", SizeGB: 40, Kind: "HDD", Status: "pending"}
	got, err := client.Volumes(t.Context(), "key")
	if err != nil {
		t.Fatal(err)
	}
	if want := []Volume{unnamed, {ID: "b-data", Label: "data", Region: "syd", SizeGB: 10, Kind: "NVMe", Status: "active",
		MonthlyCost: 1, Bootable: true, InstanceID: "i-1", InstanceLabel: "api-1"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if one, err := client.Volume(t.Context(), "key", "b-free"); err != nil || one != unnamed {
		t.Fatalf("got %+v, %v", one, err)
	}
	if _, err := client.Volume(t.Context(), "key", "b-gone"); !errors.Is(err, cloud.ErrNotFound) {
		t.Fatalf("a volume that is not there: %v", err)
	}

	// Without live the provider restarts the machine, for either of them.
	if err := client.AttachVolume(t.Context(), "key", "b-free", "i-1"); err != nil {
		t.Fatal(err)
	}
	if err := client.DetachVolume(t.Context(), "key", "b-data"); err != nil {
		t.Fatal(err)
	}
	if want := map[string]map[string]any{
		"b-free attach": {"instance_id": "i-1", "live": true},
		"b-data detach": {"live": true},
	}; !reflect.DeepEqual(asked, want) {
		t.Fatalf("asked %v", asked)
	}
}
