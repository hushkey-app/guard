package telemetry

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

func cloudAccount(t *testing.T, store *Store) model.ProviderAccount {
	t.Helper()
	key := "key"
	account, err := store.SaveProviderAccount(model.ProviderAccount{Name: "ours", Provider: model.ProviderVultr, APIKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func retention(account int64) model.RegistryRetention {
	policy := model.RetentionDefaults()
	policy.AccountID, policy.RegistryID, policy.RegistryName, policy.Enabled = account, "reg-1", "acme", true
	return policy
}

func TestARegistryHasOneRetentionPolicy(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	account := cloudAccount(t, store)

	first := retention(account.ID)
	first.KeepTags = []string{" latest ", "v1.*", "latest", ""}
	saved, err := store.SaveRetention(first)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(saved.KeepTags, []string{"latest", "v1.*"}) {
		t.Fatalf("tags came back as %q", saved.KeepTags)
	}
	if err := store.MarkRetentionAlerted(saved.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	saved.KeepNewest = 9
	again, err := store.SaveRetention(saved)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != saved.ID || again.KeepNewest != 9 || !again.AlertedAt.IsZero() {
		t.Fatalf("an edit should change the one row and say things afresh: %+v", again)
	}

	for name, change := range map[string]func(*model.RegistryRetention){
		"no registry":     func(p *model.RegistryRetention) { p.RegistryID = "" },
		"no account":      func(p *model.RegistryRetention) { p.AccountID = 404 },
		"completely full": func(p *model.RegistryRetention) { p.MaxPercent = 100 },
		"keeps nothing":   func(p *model.RegistryRetention) { p.KeepNewest = 0 },
		"not a tag":       func(p *model.RegistryRetention) { p.KeepTags = []string{"v1 v2"} },
		"no destination":  func(p *model.RegistryRetention) { p.WebhookID = 404 },
	} {
		bad := retention(account.ID)
		change(&bad)
		if _, err := store.SaveRetention(bad); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// Nothing can act on a policy whose key is gone, and a policy whose destination
// is gone still has work to do.
func TestWhatARetentionPolicyOutlives(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	account := cloudAccount(t, store)
	hook, err := store.SaveWebhook(model.Webhook{Name: "ops", URL: "https://hooks.example.com/x"})
	if err != nil {
		t.Fatal(err)
	}
	policy := retention(account.ID)
	policy.WebhookID = hook.ID
	saved, err := store.SaveRetention(policy)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteWebhook(hook.ID); err != nil {
		t.Fatal(err)
	}
	if left, err := store.Retention(saved.ID); err != nil || !left.Enabled || left.WebhookID != 0 {
		t.Fatalf("%v: %+v", err, left)
	}
	if err := store.DeleteProviderAccount(account.ID); err != nil {
		t.Fatal(err)
	}
	if left, err := store.Retentions(); err != nil || len(left) != 0 {
		t.Fatalf("%v: %+v", err, left)
	}
}

func TestRetentionHistoryKeepsWhatWasRemoved(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	removed := []model.RemovedImage{{Repository: "acme/api", Digest: "sha256:a", Tags: []string{"v1"}, FreedBytes: 7}}
	for i := range 60 {
		sweep := model.RegistrySweep{Status: model.SweepCleaned, Removed: removed, UsedBytes: int64(i)}
		if err := store.RecordSweep("reg-1", sweep); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		if err := store.RecordSweep("reg-1", model.RegistrySweep{Status: model.SweepUnder}); err != nil {
			t.Fatal(err)
		}
	}
	history, err := store.RegistrySweeps("reg-1")
	if err != nil || len(history) != sweepHistory {
		t.Fatalf("%v: %d rows", err, len(history))
	}
	if history[0].Status != model.SweepUnder || history[1].UsedBytes != 59 || history[1].FreedBytes() != 7 {
		t.Fatalf("newest first: %+v, %+v", history[0], history[1])
	}
}

func TestImagesInUseAreFoundFromEverySide(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	node := machine(t, store)
	dark, err := store.SaveNode(Node{Name: "dark", URL: "http://localhost:9000", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordStats(node.ID, model.HostStats{Containers: []model.Container{{Name: "web", Image: "proxy:2"}, {Name: "old", Image: "4f1c2a9b7e3d"}}}); err != nil {
		t.Fatal(err)
	}
	// The machine stopped answering since. What it was running is still true.
	if err := store.RecordStats(node.ID, model.HostStats{Error: "no route to host"}); err != nil {
		t.Fatal(err)
	}

	saved := template(t, store)
	saved.ComposeYAML = "services:\n  app:\n    image: pack:${TAG}\n    env_file: .env\n  db:\n    image: acme/db:16\n"
	if saved, err = store.SaveDeployTemplate(saved); err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"1.0", "1.1"} {
		if err := store.RecordDeployHealthy(node.ID, "app", tag, saved.ID, saved.Version); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.CreateDeployRun(model.DeployRun{GroupName: "prod", ServiceName: "app", Image: "acme/app", Tag: "1.2"}); err != nil {
		t.Fatal(err)
	}

	found, err := store.ImagesInUse()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, use := range found.Uses {
		got[use.Reference] = use.By
	}
	for reference, by := range map[string]string{
		"proxy:2": "on VPS-1", "4f1c2a9b7e3d": "on VPS-1",
		saved.Image + ":1.1": "on VPS-1", saved.Image + ":1.0": "the way back on VPS-1",
		"acme/app:1.2": "being deployed to prod", "acme/db:16": "named in the pack template",
	} {
		if got[reference] != by {
			t.Errorf("%s is %q, want %q", reference, got[reference], by)
		}
	}
	if !slices.Equal(found.Blind, []string{dark.Name}) {
		t.Errorf("guard cannot see %q", found.Blind)
	}

	// With the template deleted, the run that put it there still says which
	// image the machine is on.
	run, err := store.CreateDeployRun(model.DeployRun{GroupName: "prod", ServiceName: "app", Image: "acme/app", Tag: "1.1",
		Instances: []model.DeployInstance{{NodeID: node.ID, NodeName: node.Name}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetDeployRunStatus(run.ID, model.RunHealthy); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteDeployTemplate(saved.ID); err != nil {
		t.Fatal(err)
	}
	found, err = store.ImagesInUse()
	if err != nil || !slices.ContainsFunc(found.Uses, func(use model.ImageUse) bool { return use.Reference == "acme/app:1.1" }) {
		t.Fatalf("%v: %+v", err, found.Uses)
	}
}

func TestAMachineWithNoDockerIsNotAMystery(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	node := machine(t, store)
	for answer, blind := range map[string]int{
		"sh: 1: docker: not found":                                    0,
		"permission denied while trying to connect to the docker API": 1,
	} {
		if err := store.RecordStats(node.ID, model.HostStats{At: time.Now().UTC(), DockerError: answer}); err != nil {
			t.Fatal(err)
		}
		if found, err := store.ImagesInUse(); err != nil || len(found.Blind) != blind {
			t.Errorf("%s: %v, blind to %v", answer, err, found.Blind)
		}
	}
}

func TestTheDeployHistoryKnowsAnImageIsGone(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	start := func(tag string) model.DeployRun {
		run, err := store.CreateDeployRun(model.DeployRun{ServiceName: "app", Image: "registry.example.com/acme/app", Tag: tag})
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	done, other, running := start("1.0"), start("1.1"), start("1.0")
	for _, run := range []model.DeployRun{done, other} {
		if err := store.SetDeployRunStatus(run.ID, model.RunHealthy); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ImageRemoved("Registry.example.com/acme/app", []string{"1.0", "old"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		run  model.DeployRun
		gone bool
	}{{done, true}, {other, false}, {running, false}} {
		if got, err := store.DeployRun(c.run.ID); err != nil || got.ImageGone != c.gone {
			t.Errorf("run %d of %s: %v, gone is %v", c.run.ID, c.run.Tag, err, got.ImageGone)
		}
	}
}

// The rules travel with a backup, and what the job did here does not.
func TestRetentionInABackup(t *testing.T) {
	store := NewStore(100)
	t.Cleanup(func() { store.Close() })
	policy, err := store.SaveRetention(retention(cloudAccount(t, store).ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRetentionAlerted(policy.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	doc, err := store.ExportBackup("")
	if err != nil {
		t.Fatal(err)
	}
	if names := strings.Join(backupExcluded, " "); !strings.Contains(names, "registry_sweeps") {
		t.Fatal("the clean-up history should be named among what stays behind")
	}
	other := NewStore(100)
	t.Cleanup(func() { other.Close() })
	if _, err := other.RestoreBackup(doc, ""); err != nil {
		t.Fatal(err)
	}
	restored, err := other.Retentions()
	if err != nil || len(restored) != 1 || !restored[0].Enabled || !restored[0].AlertedAt.IsZero() {
		t.Fatalf("%v: %+v", err, restored)
	}
}
