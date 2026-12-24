package registries_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hushkey-app/guard/internal/cloud"
	"github.com/hushkey-app/guard/internal/notify"
	"github.com/hushkey-app/guard/internal/retention"
	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	guardjobs "github.com/hushkey-app/guard/server/jobs"
	"github.com/hushkey-app/guard/server/jobs/registries"
	"github.com/mirairoad/howl-go/core/jobs"
	"github.com/mirairoad/howl-go/core/state"
)

// The wiring, as main.go does it: the generated table, an in-memory queue and
// the sweeper on its context.
func TestTheHourlyLookQueuesOneSweepPerRegistry(t *testing.T) {
	store := telemetry.NewStore(100)
	t.Cleanup(func() { store.Close() })
	key := "key"
	account, err := store.SaveProviderAccount(model.ProviderAccount{Name: "ours", Provider: model.ProviderVultr, APIKey: &key})
	if err != nil {
		t.Fatal(err)
	}
	policies := map[string]model.RegistryRetention{}
	for name, on := range map[string]bool{"one": true, "two": true, "off": false} {
		policy := model.RetentionDefaults()
		policy.AccountID, policy.RegistryID, policy.RegistryName, policy.Enabled = account.ID, name, name, on
		if policies[name], err = store.SaveRetention(policy); err != nil {
			t.Fatal(err)
		}
	}
	var opened atomic.Int32
	sweeper := &retention.Sweeper{Store: store, Sender: notify.Discard{}, Open: func(int64) (cloud.Provider, cloud.Credentials, error) {
		opened.Add(1)
		return nil, cloud.Credentials{}, errors.New("the provider is not answering")
	}}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	queue := jobs.New(jobs.Options{DB: jobs.NewMemory(), Context: state.With(ctx, sweeper),
		Concurrency: 2, PollInterval: 5 * time.Millisecond, NoShutdownHook: true})
	queue.Register(guardjobs.FsJobs()...)
	// Asked for by hand twice while the queue has not got to it, and then by the
	// clock as well: one job.
	for range 2 {
		if _, err := registries.SweepSoon(ctx, queue, policies["one"].ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer queue.Stop()
	if _, err := registries.Sweep.EmitAndWait(ctx, queue, registries.SweepData{PolicyID: 404}); err != nil {
		t.Fatalf("rules removed while their job waited are not a failure: %v", err)
	}
	for deadline := time.Now().Add(5 * time.Second); opened.Load() < 1 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if got := opened.Load(); got != 1 {
		t.Fatalf("two asks for one registry looked at it %d times", got)
	}

	if _, err := queue.EmitAndWait(ctx, registries.Retention.Event(), nil); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); opened.Load() < 3 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	for name, want := range map[string]bool{"one": true, "two": true, "off": false} {
		history, err := store.RegistrySweeps(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(history) == 1 && history[0].Status == model.SweepFailed; got != want {
			t.Errorf("%s has the history %+v", name, history)
		}
	}
}
