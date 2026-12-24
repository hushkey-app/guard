package retention

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/cloud"
	"github.com/hushkey-app/guard/internal/notify"
	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// shelf is a provider with one registry, whose used figure only moves when a
// test moves it — which is how a registry that collects later behaves.
type shelf struct {
	used, allowed int64
	images        []Image
	index         map[string]cloud.Manifest
	broken        string
	refuses       string
	deleted       []string
	reads         int
	onDelete      func()
}

func (s *shelf) Describe() cloud.Descriptor                      { return cloud.Descriptor{ID: "shelf", Label: "Shelf"} }
func (s *shelf) Verify(context.Context, cloud.Credentials) error { return nil }
func (s *shelf) Registries(context.Context, cloud.Credentials) ([]cloud.Registry, error) {
	return []cloud.Registry{{ID: "reg-1", Name: "acme", URN: "https://registry.example.com/acme/",
		StorageUsedBytes: s.used, StorageAllowedBytes: s.allowed}}, nil
}
func (s *shelf) Repositories(context.Context, cloud.Credentials, string) ([]cloud.Repository, error) {
	var out []cloud.Repository
	for _, image := range s.images {
		if !slices.ContainsFunc(out, func(r cloud.Repository) bool { return r.Name == image.Repository }) {
			out = append(out, cloud.Repository{Name: image.Repository, Image: image.Repository})
		}
	}
	return out, nil
}
func (s *shelf) Tags(context.Context, cloud.Credentials, string, string) ([]cloud.Tag, error) {
	return nil, nil
}
func (s *shelf) DeleteRepository(context.Context, cloud.Credentials, string, string) error {
	panic("a clean-up never deletes a repository")
}
func (s *shelf) DeleteTag(context.Context, cloud.Credentials, string, string, string) error {
	panic("a clean-up deletes what it looked at, by digest")
}
func (s *shelf) Artifacts(_ context.Context, _ cloud.Credentials, _ string, repo cloud.Repository) ([]cloud.Artifact, error) {
	var out []cloud.Artifact
	for _, image := range s.images {
		if image.Repository == repo.Name {
			out = append(out, image.Artifact)
		}
	}
	return out, nil
}
func (s *shelf) Manifests(_ context.Context, _ cloud.Credentials, _, _ string, digests []string) (map[string]cloud.Manifest, error) {
	out := map[string]cloud.Manifest{}
	for _, digest := range digests {
		s.reads++
		if digest == s.broken {
			return nil, errors.New("the registry answered 502 Bad Gateway")
		}
		if manifest, ok := s.index[digest]; ok {
			out[digest] = manifest
		}
		for _, image := range s.images {
			if _, index := s.index[digest]; image.Digest == digest && !index {
				out[digest] = cloud.Manifest{Config: "sha256:cfg-" + digest, Blobs: image.Blobs}
			}
		}
	}
	return out, nil
}
func (s *shelf) DeleteArtifact(_ context.Context, _ cloud.Credentials, _, _, digest string) error {
	if digest == s.refuses {
		return errors.New("the registry answered 412 Precondition Failed: tag is immutable")
	}
	s.deleted = append(s.deleted, strings.TrimPrefix(digest, "sha256:"))
	s.images = slices.DeleteFunc(s.images, func(image Image) bool { return image.Digest == digest })
	if s.onDelete != nil {
		s.onDelete()
	}
	return nil
}

type outbox struct {
	events []notify.Event
	err    error
}

func (o *outbox) Send(_ context.Context, _ notify.Destination, event notify.Event) error {
	if o.err == nil {
		o.events = append(o.events, event)
	}
	return o.err
}

type world struct {
	t       *testing.T
	store   *telemetry.Store
	shelf   *shelf
	outbox  *outbox
	sweeper *Sweeper
	policy  model.RegistryRetention
}

// images are pushed relative to now, since a sweep asks the clock itself.
func on(image Image) Image {
	image.PushedAt = image.PushedAt.Add(time.Since(today))
	return image
}

// setup is a registry that allows 1000 and may get 80% full, with five images.
func setup(t *testing.T) *world {
	t.Helper()
	store := telemetry.NewStore(100)
	t.Cleanup(func() { store.Close() })
	key := "key"
	account, err := store.SaveProviderAccount(model.ProviderAccount{Name: "ours", Provider: model.ProviderVultr, APIKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	hook, err := store.SaveWebhook(model.Webhook{Name: "ops", URL: "https://hooks.example.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := store.SaveRetention(model.RegistryRetention{AccountID: account.ID, RegistryID: "reg-1", RegistryName: "acme",
		Enabled: true, MaxPercent: 80, KeepNewest: 2, KeepTags: []string{"latest"}, WebhookID: hook.ID})
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, store: store, policy: policy, outbox: &outbox{}, shelf: &shelf{used: 1000, allowed: 1000, images: []Image{
		on(img("v1", 50, "v1", "base:100", "one:200")), on(img("v2", 40, "v2", "base:100", "two:200")),
		on(img("v3", 30, "v3", "base:100", "three:200")), on(img("v4", 20, "v4", "base:100", "four:200")),
		on(img("v5", 10, "v5", "base:100", "five:100")),
	}}}
	w.sweeper = &Sweeper{Store: store, Sender: w.outbox, Open: func(int64) (cloud.Provider, cloud.Credentials, error) {
		return w.shelf, cloud.Credentials{}, nil
	}}
	return w
}

func (w *world) sweep(last bool) (model.RegistrySweep, error) {
	w.t.Helper()
	err := w.sweeper.Sweep(context.Background(), w.policy.ID, last)
	stored, readErr := w.store.Retention(w.policy.ID)
	if readErr != nil {
		w.t.Fatal(readErr)
	}
	w.policy = stored
	if stored.Last == nil {
		return model.RegistrySweep{}, err
	}
	return *stored.Last, err
}

func TestASweepBringsTheRegistryUnderItsLimit(t *testing.T) {
	w := setup(t)
	sweep, err := w.sweep(false)
	if err != nil {
		t.Fatal(err)
	}
	// 1000 held, 800 allowed: one image gives back the 200 it does not share.
	if strings.Join(w.shelf.deleted, " ") != "v1" || sweep.Status != model.SweepCleaned || sweep.HeldBytes != 800 {
		t.Fatalf("deleted %v, recorded %+v", w.shelf.deleted, sweep)
	}
	if one := sweep.Removed[0]; one.FreedBytes != 200 || one.Image != "registry.example.com/acme/api" || one.Tags[0] != "v1" {
		t.Fatalf("recorded %+v", one)
	}

	// The provider has not given the space back yet, and still says 1000. A job
	// that went by that figure would go on deleting until nothing was left.
	w.shelf.used = 900
	sweep, err = w.sweep(false)
	if err != nil || len(w.shelf.deleted) != 1 || sweep.Status != model.SweepWaiting {
		t.Fatalf("%v: deleted %v, recorded %+v", err, w.shelf.deleted, sweep)
	}
	if len(w.outbox.events) != 0 {
		t.Fatalf("told somebody about a registry that is fine: %+v", w.outbox.events)
	}
}

func TestARegistryWithRoomIsAskedOneQuestion(t *testing.T) {
	w := setup(t)
	w.shelf.used = 700
	for range 3 {
		if sweep, err := w.sweep(false); err != nil || sweep.Status != model.SweepUnder {
			t.Fatalf("%v: %+v", err, sweep)
		}
	}
	if w.shelf.reads != 0 || len(w.shelf.deleted) != 0 {
		t.Fatalf("read %d manifests and deleted %v", w.shelf.reads, w.shelf.deleted)
	}
	history, err := w.store.RegistrySweeps("reg-1")
	if err != nil || len(history) != 1 || !history[0].At.After(history[0].Since) {
		t.Fatalf("three looks that found the same thing should be one row: %v %+v", err, history)
	}
}

func TestOneUnreadableImageRemovesNothing(t *testing.T) {
	w := setup(t)
	w.shelf.broken = "sha256:v4"
	sweep, err := w.sweep(false)
	if err == nil || len(w.shelf.deleted) != 0 {
		t.Fatalf("%v: deleted %v", err, w.shelf.deleted)
	}
	if sweep.Status != model.SweepFailed || !strings.Contains(sweep.Error, "502") {
		t.Fatalf("recorded %+v", sweep)
	}
	// Tried again before anybody is told, and told when that was the last try.
	if len(w.outbox.events) != 0 {
		t.Fatalf("told on the first failure: %+v", w.outbox.events)
	}
	w.sweep(true)
	if len(w.outbox.events) != 1 || w.outbox.events[0].State != notify.StateFiring {
		t.Fatalf("after the last try: %+v", w.outbox.events)
	}
	w.shelf.broken = ""
	if sweep, err := w.sweep(false); err != nil || sweep.Status != model.SweepCleaned {
		t.Fatalf("%v: %+v", err, sweep)
	}
	if len(w.outbox.events) != 2 || w.outbox.events[1].State != notify.StateResolved {
		t.Fatalf("nobody was told it is over: %+v", w.outbox.events)
	}
}

func TestARegistryThatCannotGetUnderSaysSo(t *testing.T) {
	w := setup(t)
	w.shelf.images = w.shelf.images[2:]
	w.shelf.images[1].Blobs = append(w.shelf.images[1].Blobs, cloud.Blob{Digest: "huge", Size: 900})
	sweep, err := w.sweep(false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(w.shelf.deleted, " ") != "v3" || sweep.Status != model.SweepShort || sweep.Error == "" {
		t.Fatalf("deleted %v, recorded %+v", w.shelf.deleted, sweep)
	}
	w.sweep(false)
	if len(w.outbox.events) != 1 || w.outbox.events[0].Kind != notify.KindRegistryFull {
		t.Fatalf("one problem, told every hour: %d", len(w.outbox.events))
	}
}

// A 401 from the receiver must not swallow the warning.
func TestARefusedDeliveryIsTriedAgain(t *testing.T) {
	w := setup(t)
	w.shelf.images = w.shelf.images[3:]
	w.shelf.images[0].Blobs[1].Size = 5000
	w.outbox.err = errors.New("401")
	w.sweep(false)
	w.outbox.err = nil
	w.sweep(false)
	if len(w.outbox.events) != 1 {
		t.Fatalf("delivered %d", len(w.outbox.events))
	}
}

func TestARefusedDeleteIsNamedAndTheRestStillGoes(t *testing.T) {
	w := setup(t)
	w.shelf.refuses = "sha256:v1"
	w.shelf.allowed, w.shelf.used = 700, 1000 // a limit of 560 wants three gone
	sweep, err := w.sweep(true)
	if err == nil || strings.Join(w.shelf.deleted, " ") != "v2 v3" {
		t.Fatalf("%v: deleted %v", err, w.shelf.deleted)
	}
	if sweep.Status != model.SweepFailed || !strings.Contains(sweep.Error, "acme/api:v1") || len(sweep.Removed) != 2 {
		t.Fatalf("recorded %+v", sweep)
	}
}

// A rollback started while the clean-up was running is pulling the next image.
func TestAnImageThatComesIntoUseIsLeft(t *testing.T) {
	w := setup(t)
	w.shelf.allowed = 700
	w.shelf.onDelete = func() {
		if len(w.shelf.deleted) == 1 {
			if _, err := w.store.CreateDeployRun(model.DeployRun{GroupName: "prod", ServiceName: "api",
				Image: "registry.example.com/acme/api", Tag: "v2"}); err != nil {
				t.Error(err)
			}
		}
	}
	if _, err := w.sweep(false); err != nil {
		t.Fatal(err)
	}
	if strings.Join(w.shelf.deleted, " ") != "v1 v3" {
		t.Fatalf("deleted %v", w.shelf.deleted)
	}
}

func TestAnIndexKnowsItsPlatforms(t *testing.T) {
	w := setup(t)
	index := on(img("idx", 60, "v0"))
	w.shelf.images = append(w.shelf.images, index, on(img("amd", 60, "", "amd:300")))
	w.shelf.index = map[string]cloud.Manifest{
		"sha256:idx": {Children: []string{"sha256:amd", "sha256:arm"}},
		"sha256:arm": {Config: "sha256:armcfg", Blobs: []cloud.Blob{{Digest: "arm", Size: 400}}},
	}
	preview, err := w.sweeper.Preview(context.Background(), w.policy)
	if err != nil {
		t.Fatal(err)
	}
	if preview.HeldBytes != 1700 || len(preview.Remove) != 2 || preview.Remove[0].FreedBytes != 700 {
		t.Fatalf("held %d, would remove %+v", preview.HeldBytes, preview.Remove)
	}
	if len(w.shelf.deleted) != 0 {
		t.Fatal("a preview deleted something")
	}
}

func TestAPreviewSaysWhatTheJobThenDoes(t *testing.T) {
	w := setup(t)
	w.shelf.allowed = 700
	preview, err := w.sweeper.Preview(context.Background(), w.policy)
	if err != nil {
		t.Fatal(err)
	}
	sweep, err := w.sweep(false)
	if err != nil {
		t.Fatal(err)
	}
	digests := func(images []model.RemovedImage) (out []string) {
		for _, image := range images {
			out = append(out, image.Digest)
		}
		return out
	}
	if !slices.Equal(digests(preview.Remove), digests(sweep.Removed)) || preview.AfterBytes != sweep.HeldBytes || preview.Status != sweep.Status {
		t.Fatalf("promised %+v and did %+v", preview, sweep)
	}
	// Each image's pieces never change, so the second look read none of them.
	if w.shelf.reads != 5 {
		t.Fatalf("read %d manifests for five images", w.shelf.reads)
	}
}

func TestAPolicyThatIsOffDoesNothing(t *testing.T) {
	w := setup(t)
	w.policy.Enabled = false
	if _, err := w.store.SaveRetention(w.policy); err != nil {
		t.Fatal(err)
	}
	if due, err := w.sweeper.Due(); err != nil || len(due) != 0 {
		t.Fatalf("%v: %v is due", err, due)
	}
	if _, err := w.sweep(true); err != nil || len(w.shelf.deleted) != 0 {
		t.Fatalf("%v: deleted %v", err, w.shelf.deleted)
	}
	if err := w.sweeper.Sweep(context.Background(), 404, true); err != nil {
		t.Fatalf("a policy removed while its job was queued is not a failure: %v", err)
	}
}
