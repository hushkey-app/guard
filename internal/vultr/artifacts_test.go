package vultr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/cloud"
)

// shelf is a registry with images in it: two pages of them from the account
// API, and their manifests from the registry itself.
func shelf(t *testing.T) (*Client, *[]string) {
	t.Helper()
	var asked []string
	var server *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/registries", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"registries": []map[string]any{{
			"id": "reg-1", "name": "hushkey",
			"root_user": map[string]any{"username": "robot", "password": "hunter2"},
			"metadata":  map[string]any{"region": map[string]any{"base_url": server.URL}},
		}}})
	})
	mux.HandleFunc("GET /service/token", func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Query().Get("scope"))
		json.NewEncoder(w).Encode(map[string]string{"token": "harbor-token"})
	})
	mux.HandleFunc("GET /v2/registry/reg-1/repository/cGFjaw/artifacts", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "" {
			w.Write([]byte(`{"artifacts":[
				{"digest":"sha256:new","size":300,"push_time":"2026-12-20T10:00:00.123Z","tags":[{"name":"v2","push_time":"2026-12-21T10:00:00.000Z"},{"name":"latest"}]},
				{"digest":"sha256:loose","size":200,"push_time":"2026-12-01 09:30:00","tags":null}],
				"meta":{"links":{"next":"more"}}}`))
			return
		}
		w.Write([]byte(`{"artifacts":[{"digest":"sha256:odd","size":10,"push_time":"a while ago","tags":[{"name":"v0"}]}],"meta":{"links":{"next":""}}}`))
	})
	mux.HandleFunc("GET /v2/hushkey/pack/manifests/{digest}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("digest") {
		case "sha256:new":
			w.Write([]byte(`{"config":{"digest":"sha256:cfg","size":5},"layers":[{"digest":"sha256:base","size":100},{"digest":"sha256:app","size":50}]}`))
		case "sha256:index":
			w.Write([]byte(`{"manifests":[{"digest":"sha256:amd","size":1},{"digest":"sha256:arm","size":1}]}`))
		case "sha256:broken":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	mux.HandleFunc("DELETE /v2/hushkey/pack/manifests/{digest}", func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, "DELETE "+r.PathValue("digest"))
		w.WriteHeader(http.StatusAccepted)
	})
	server = httptest.NewServer(capsRegistryPages(mux))
	t.Cleanup(server.Close)
	return NewFor(server.URL, server.Client()), &asked
}

var (
	shelfCreds = cloud.Credentials{Key: "good-key"}
	shelfRepo  = cloud.Repository{Name: "hushkey/pack", Image: "cGFjaw"}
)

func TestArtifactsCarryTheirTagsAndTheLastPush(t *testing.T) {
	client, _ := shelf(t)
	found, err := Provider(client).(cloud.RegistryCleaner).Artifacts(context.Background(), shelfCreds, "reg-1", shelfRepo)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 3 {
		t.Fatalf("both pages should be read: %+v", found)
	}
	// The image is from the 20th; somebody tagged it v2 on the 21st.
	if want := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC); !found[0].PushedAt.Equal(want) {
		t.Fatalf("pushed at %v, want the newest tag's %v", found[0].PushedAt, want)
	}
	if strings.Join(found[0].Tags, ",") != "v2,latest" || found[0].SizeBytes != 300 {
		t.Fatalf("artifact: %+v", found[0])
	}
	if len(found[1].Tags) != 0 || found[1].PushedAt.IsZero() {
		t.Fatalf("an untagged image should be listed with its date: %+v", found[1])
	}
	if !found[2].PushedAt.IsZero() {
		t.Fatalf("a date nobody can read should be no date, not %v", found[2].PushedAt)
	}
}

func TestManifestsNameTheirPieces(t *testing.T) {
	client, asked := shelf(t)
	cleaner := Provider(client).(cloud.RegistryCleaner)
	found, err := cleaner.Manifests(context.Background(), shelfCreds, "reg-1", "hushkey/pack",
		[]string{"sha256:new", "sha256:index", "sha256:gone"})
	if err != nil {
		t.Fatal(err)
	}
	if one := found["sha256:new"]; one.Config != "sha256:cfg" || len(one.Blobs) != 3 || one.Blobs[1] != (cloud.Blob{Digest: "sha256:base", Size: 100}) {
		t.Fatalf("manifest: %+v", one)
	}
	if index := found["sha256:index"]; len(index.Children) != 2 || len(index.Blobs) != 0 {
		t.Fatalf("index: %+v", index)
	}
	if _, there := found["sha256:gone"]; there || len(found) != 2 {
		t.Fatalf("an image that is gone should be left out: %+v", found)
	}
	if len(*asked) != 1 {
		t.Fatalf("one token should do for one repository, asked for %v", *asked)
	}
}

// The caller decides what to delete from this answer, so "could not read it"
// must not come back looking like "there is nothing in it".
func TestOneUnreadableManifestFailsTheLot(t *testing.T) {
	client, _ := shelf(t)
	found, err := Provider(client).(cloud.RegistryCleaner).Manifests(context.Background(), shelfCreds, "reg-1", "hushkey/pack",
		[]string{"sha256:new", "sha256:broken"})
	if err == nil {
		t.Fatalf("answered %+v", found)
	}
}

func TestAnImageIsDeletedByItsDigest(t *testing.T) {
	client, asked := shelf(t)
	cleaner := Provider(client).(cloud.RegistryCleaner)
	if err := cleaner.DeleteArtifact(context.Background(), shelfCreds, "reg-1", "hushkey/pack", "latest"); err == nil {
		t.Fatal("a tag was taken for a digest")
	}
	if err := cleaner.DeleteArtifact(context.Background(), shelfCreds, "reg-1", "hushkey/pack", "sha256:loose"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*asked, "; "); got != "repository:hushkey/pack:pull,delete; DELETE sha256:loose" {
		t.Fatalf("asked for %s", got)
	}
}
