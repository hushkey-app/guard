package apis_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/cloud"
	"github.com/hushkey-app/guard/internal/notify"
	"github.com/hushkey-app/guard/internal/retention"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/background"
	"github.com/hushkey-app/guard/server/jobs/registries"
	"github.com/mirairoad/howl-go/core/jobs"
)

// fullRegistry is a provider with one full registry of three images. The rest of
// what a registry can be asked is left to panic: none of it is a clean-up's.
type fullRegistry struct{ rest }

type rest = cloud.Registries

func (fullRegistry) Describe() cloud.Descriptor                      { return cloud.Descriptor{} }
func (fullRegistry) Verify(context.Context, cloud.Credentials) error { return nil }
func (fullRegistry) Registries(context.Context, cloud.Credentials) ([]cloud.Registry, error) {
	return []cloud.Registry{{ID: "reg-1", Name: "acme", URN: "registry.example.com/acme", StorageUsedBytes: 300, StorageAllowedBytes: 300}}, nil
}
func (fullRegistry) Repositories(context.Context, cloud.Credentials, string) ([]cloud.Repository, error) {
	return []cloud.Repository{{Name: "acme/api"}}, nil
}
func (fullRegistry) Artifacts(context.Context, cloud.Credentials, string, cloud.Repository) ([]cloud.Artifact, error) {
	var out []cloud.Artifact
	for i := range 3 {
		out = append(out, cloud.Artifact{Digest: fmt.Sprint("sha256:", i), Tags: []string{fmt.Sprint("v", i)}, PushedAt: time.Now().AddDate(0, 0, i-30)})
	}
	return out, nil
}
func (fullRegistry) Manifests(_ context.Context, _ cloud.Credentials, _, _ string, digests []string) (map[string]cloud.Manifest, error) {
	out := map[string]cloud.Manifest{}
	for _, digest := range digests {
		out[digest] = cloud.Manifest{Blobs: []cloud.Blob{{Digest: digest, Size: 100}}}
	}
	return out, nil
}
func (fullRegistry) DeleteArtifact(context.Context, cloud.Credentials, string, string, string) error {
	panic("an endpoint removed an image; only the job may")
}

// asked is a queue that keeps what it was given and runs none of it.
type asked struct{ events []string }

func (a *asked) EmitAsync(_ context.Context, event string, data any, _ ...jobs.EmitOptions) (string, error) {
	a.events = append(a.events, fmt.Sprintf("%s %d", event, data.(registries.SweepData).PolicyID))
	return "id", nil
}

func TestTheRegistryCleanUpIsAskedForAndNeverDoneInARequest(t *testing.T) {
	p := peopled(t)
	queue := &asked{}
	background.Use(queue, &retention.Sweeper{Store: p.store, Sender: notify.Discard{}, Open: func(int64) (cloud.Provider, cloud.Credentials, error) {
		return fullRegistry{}, cloud.Credentials{}, nil
	}})
	t.Cleanup(func() { background.Use(nil, nil) })
	key := "key"
	account, err := p.store.SaveProviderAccount(model.ProviderAccount{Name: "ours", Provider: model.ProviderVultr, APIKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.store.SaveMember(model.Member{Email: "ben@example.com", Role: model.RoleMember}); err != nil {
		t.Fatal(err)
	}
	ana, ben := p.signedIn("ana@example.com"), p.signedIn("ben@example.com")
	rules := func(on bool, keep int) string {
		return fmt.Sprintf(`{"account_id":%d,"registry_id":"reg-1","registry_name":"acme","enabled":%v,"max_percent":80,"keep_newest":%d,"keep_tags":["latest"]}`, account.ID, on, keep)
	}
	const path = "/api/registries/retention"

	// A member reads the rules and changes nothing.
	for method, at := range map[string]string{http.MethodPut: path, http.MethodPost: path + "/preview"} {
		if code, _ := p.as(ben, method, at, rules(true, 1), nil); code != http.StatusForbidden {
			t.Errorf("a member's %s %s answered %d", method, at, code)
		}
	}

	var preview model.RetentionPreview
	if code, body := p.as(ana, http.MethodPost, path+"/preview", rules(true, 1), &preview); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if preview.Status != model.SweepCleaned || len(preview.Remove) != 1 || preview.Remove[0].Tags[0] != "v0" || preview.AfterBytes != 200 {
		t.Fatalf("previewed %+v", preview)
	}
	if code, _ := p.as(ana, http.MethodPost, path+"/preview", rules(true, 0), nil); code != http.StatusBadRequest {
		t.Errorf("rules that keep nothing were previewed: %d", code)
	}
	if len(queue.events) != 0 {
		t.Fatalf("a preview queued %v", queue.events)
	}

	var saved model.RegistryRetention
	if code, body := p.as(ana, http.MethodPut, path, rules(true, 1), &saved); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	run := fmt.Sprintf(`{"id":%d}`, saved.ID)
	if code, _ := p.as(ben, http.MethodPost, path+"/run", run, nil); code != http.StatusForbidden {
		t.Errorf("a member ran a clean-up: %d", code)
	}
	if code, body := p.as(ana, http.MethodPost, path+"/run", run, nil); code >= 300 {
		t.Fatalf("%d %s", code, body)
	}
	want := fmt.Sprintf("[registry.sweep %d registry.sweep %d]", saved.ID, saved.ID)
	if got := fmt.Sprint(queue.events); got != want {
		t.Fatalf("queued %s, want %s", got, want)
	}

	if code, _ := p.as(ana, http.MethodPut, path, rules(false, 1), nil); code != http.StatusOK {
		t.Fatalf("turning it off answered %d", code)
	}
	if code, _ := p.as(ana, http.MethodPost, path+"/run", run, nil); code != http.StatusBadRequest {
		t.Errorf("a clean-up that is off was run: %d", code)
	}
	if len(queue.events) != 2 {
		t.Fatalf("turning it off queued something: %v", queue.events)
	}
	var list []model.RegistryRetention
	if code, _ := p.as(ben, http.MethodGet, path, "", &list); code != http.StatusOK || len(list) != 1 || list[0].Enabled {
		t.Fatalf("a member reads %+v (%d)", list, code)
	}
}
