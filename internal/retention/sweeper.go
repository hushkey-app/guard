// Package retention keeps a container registry under a size.
//
// It runs as a job on howl's queue (server/jobs/registries): once an hour, and
// once when somebody presses the button. This package is what the job does and
// knows nothing about queues — it looks at one registry, decides, removes, and
// writes down what happened.
//
// Three rules carry it:
//
//   - **What is running is never removed**, and neither is what a machine would
//     be rolled back to. Guard is the one place that knows both, which is the
//     reason this is here rather than in the provider's own settings.
//
//   - **A picture with a hole in it removes nothing.** One repository that would
//     not list, one manifest that would not open, and the sums are wrong and so
//     is the choice. The job fails, and the queue tries again.
//
//   - **It stops when the rest fits.** Age decides the order and never the
//     amount: an old image in a registry with room costs nobody anything.
package retention

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hushkey-app/guard/internal/cloud"
	"github.com/hushkey-app/guard/internal/notify"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// Store is what a sweep reads and writes in guard's own database.
type Store interface {
	Retentions() ([]model.RegistryRetention, error)
	Retention(id int64) (model.RegistryRetention, error)
	ImagesInUse() (model.ImagesInUse, error)
	ImageRemoved(image string, tags []string) error
	RecordSweep(registryID string, sweep model.RegistrySweep) error
	MarkRetentionAlerted(id int64, at time.Time) error
	DestinationFor(id int64) (notify.Destination, error)
	RecordDelivery(id int64, at time.Time, failure string) error
}

// Sweeper looks at registries and cleans them up.
type Sweeper struct {
	Store Store
	// Open turns a stored account into the provider it speaks to.
	Open   func(accountID int64) (cloud.Provider, cloud.Credentials, error)
	Sender notify.Sender

	mu sync.Mutex
	// busy is the registries being swept. The queue already folds two asks for
	// one registry into one job, and only until the first has started.
	busy map[string]bool
	// manifests is what each image is made of, by registry and digest. A digest
	// is the hash of its manifest, so the answer never changes and an hourly
	// look costs one request per new image rather than one per image.
	manifests map[string]map[string]cloud.Manifest
}

// repeatAfter is how long a registry that cannot be kept under stays quiet once
// somebody has been told: the six hours every other watcher waits.
const repeatAfter = 6 * time.Hour

// Due is the policies to look at: every one that is on.
func (s *Sweeper) Due() ([]int64, error) {
	policies, err := s.Store.Retentions()
	if err != nil {
		return nil, err
	}
	var due []int64
	for _, policy := range policies {
		if policy.Enabled {
			due = append(due, policy.ID)
		}
	}
	return due, nil
}

// Sweep brings one registry under its limit. A returned error means it is worth
// trying again; last says nobody will, which is when a failure is told.
func (s *Sweeper) Sweep(ctx context.Context, policyID int64, last bool) error {
	policy, err := s.Store.Retention(policyID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !policy.Enabled || !s.claim(policy.RegistryID) {
		return nil
	}
	defer s.release(policy.RegistryID)

	sweep, err := s.sweep(ctx, policy)
	if errors.Is(err, context.Canceled) && len(sweep.Removed) == 0 {
		// Guard is stopping. Nothing was done, so there is nothing to say.
		return err
	}
	sweep.At = time.Now().UTC()
	if err != nil {
		sweep.Status, sweep.Error = model.SweepFailed, inWords(err)
	}
	if recordErr := s.Store.RecordSweep(policy.RegistryID, sweep); recordErr != nil {
		return errors.Join(err, recordErr)
	}
	if len(sweep.Removed) > 0 || err != nil {
		slog.Info("registry clean-up", slog.String("registry", policy.RegistryName), slog.String("status", sweep.Status),
			slog.Int("removed", len(sweep.Removed)), slog.String("freed", size(sweep.FreedBytes())), slog.String("error", sweep.Error))
	}
	s.tell(ctx, policy, sweep, last)
	return err
}

func (s *Sweeper) sweep(ctx context.Context, policy model.RegistryRetention) (model.RegistrySweep, error) {
	look, err := s.look(ctx, policy, false)
	sweep := model.RegistrySweep{
		Status: look.status, UsedBytes: look.used, AllowedBytes: look.allowed, LimitBytes: look.limit,
		HeldBytes: look.plan.held, Removed: []model.RemovedImage{}, Error: look.explain(),
	}
	if err != nil {
		return sweep, err
	}
	var failed []error
	for _, pick := range look.plan.remove {
		if err := ctx.Err(); err != nil {
			return sweep, err
		}
		// Asked again for every image: a rollback may have started since the
		// first was chosen, and it is pulling one of these.
		uses, err := s.Store.ImagesInUse()
		if err != nil {
			return sweep, err
		}
		if by := usedBy(pick.image, uses.Uses); by != "" {
			slog.Info("registry clean-up left an image that came into use", slog.String("image", label(pick.image)), slog.String("use", by))
			continue
		}
		if err := look.cleaner.DeleteArtifact(ctx, look.creds, policy.RegistryID, pick.image.Repository, pick.image.Digest); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", label(pick.image), err))
			continue
		}
		gone := removed(look.registry, pick)
		slog.Info("registry image removed", slog.String("registry", policy.RegistryName), slog.String("repository", gone.Repository),
			slog.Any("tags", gone.Tags), slog.String("digest", gone.Digest), slog.String("freed", size(gone.FreedBytes)))
		sweep.Removed = append(sweep.Removed, gone)
		sweep.HeldBytes -= pick.freed
		if err := s.Store.ImageRemoved(gone.Image, gone.Tags); err != nil {
			failed = append(failed, err)
		}
	}
	if len(failed) > 0 {
		return sweep, fmt.Errorf("%d of %d images could not be removed. %w", len(failed), len(look.plan.remove), failed[0])
	}
	return sweep, nil
}

// Preview answers what a policy would do now, changing nothing. The policy need
// not be stored: this is what the form asks before anybody switches it on.
func (s *Sweeper) Preview(ctx context.Context, policy model.RegistryRetention) (model.RetentionPreview, error) {
	if err := policy.Validate(); err != nil {
		return model.RetentionPreview{}, err
	}
	look, err := s.look(ctx, policy, true)
	if err != nil {
		return model.RetentionPreview{}, err
	}
	preview := model.RetentionPreview{
		UsedBytes: look.used, AllowedBytes: look.allowed, LimitBytes: look.limit,
		HeldBytes: look.plan.held, AfterBytes: look.plan.after, Status: look.status,
		Remove: []model.RemovedImage{}, Kept: look.plan.kept, Later: look.plan.later, Blind: look.blind,
	}
	if preview.Blind == nil {
		preview.Blind = []string{}
	}
	for _, pick := range look.plan.remove {
		preview.Remove = append(preview.Remove, removed(look.registry, pick))
	}
	return preview, nil
}

// look is one registry as it is now, and what the policy makes of it.
type look struct {
	cleaner              cloud.RegistryCleaner
	creds                cloud.Credentials
	registry             cloud.Registry
	used, allowed, limit int64
	status               string
	plan                 plan
	blind                []string
}

// look reads the registry and decides. With room to spare it stops at the
// provider's own figure, one request, unless everything was asked for.
func (s *Sweeper) look(ctx context.Context, policy model.RegistryRetention, everything bool) (look, error) {
	var out look
	provider, creds, err := s.Open(policy.AccountID)
	if err != nil {
		return out, err
	}
	registries, lists := provider.(cloud.Registries)
	cleaner, cleans := provider.(cloud.RegistryCleaner)
	if !lists || !cleans {
		return out, cloud.Unsupported(provider.Describe().Label, "say what a registry's space is spent on")
	}
	out.cleaner, out.creds = cleaner, creds
	list, err := registries.Registries(ctx, creds)
	if err != nil {
		return out, err
	}
	found := false
	for _, registry := range list {
		if registry.ID == policy.RegistryID {
			out.registry, found = registry, true
		}
	}
	if !found {
		return out, errors.New("the provider no longer lists this registry")
	}
	out.used, out.allowed = out.registry.StorageUsedBytes, out.registry.StorageAllowedBytes
	if out.allowed <= 0 {
		return out, errors.New("the provider does not say how much this registry's plan allows")
	}
	out.limit = out.allowed / 100 * int64(policy.MaxPercent)
	out.status = model.SweepUnder
	room := out.used <= out.limit
	if room && !everything {
		return out, nil
	}

	images, err := s.inventory(ctx, registries, cleaner, creds, policy.RegistryID)
	if err != nil {
		return out, err
	}
	uses, err := s.Store.ImagesInUse()
	if err != nil {
		return out, err
	}
	out.blind = uses.Blind
	limit := out.limit
	if room {
		// The provider says there is room, and it is the one that refuses the
		// push. Counting more than it does is no reason to remove anything.
		limit = out.allowed
	}
	out.plan = decide(images, uses.Uses, policy, limit, time.Now())
	switch {
	case room:
		out.plan.later += len(out.plan.remove)
		out.plan.remove, out.plan.after = nil, out.plan.held
	case out.plan.held <= out.limit:
		out.status = model.SweepWaiting
	case out.plan.after > out.limit:
		out.status = model.SweepShort
	default:
		out.status = model.SweepCleaned
	}
	return out, nil
}

// explain says what a status that wants somebody means, and nothing otherwise.
func (l look) explain() string {
	switch l.status {
	case model.SweepShort:
		if l.plan.held == l.plan.after {
			return fmt.Sprintf("These rules keep every image here, and the %s they add up to is over the %s limit. Keep fewer images, or move to a bigger plan.",
				size(l.plan.held), size(l.limit))
		}
		return fmt.Sprintf("Everything the rules allow to go adds up to %s, and the %s left is still over the %s limit. Keep fewer images, or move to a bigger plan.",
			size(l.plan.held-l.plan.after), size(l.plan.after), size(l.limit))
	case model.SweepWaiting:
		return fmt.Sprintf("The images here add up to %s and the provider still counts %s. It gives the space of a removed image back when it next collects.",
			size(l.plan.held), size(l.used))
	}
	return ""
}

// inventory reads every image in the registry, a few repositories at a time.
func (s *Sweeper) inventory(ctx context.Context, registries cloud.Registries, cleaner cloud.RegistryCleaner, creds cloud.Credentials, registry string) ([]Image, error) {
	repositories, err := registries.Repositories(ctx, creds, registry)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	known := s.manifests[registry]
	s.mu.Unlock()

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
		out   []Image
		seen  = map[string]cloud.Manifest{}
	)
	slots := make(chan struct{}, 4)
	for _, repository := range repositories {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			images, manifests, err := read(ctx, cleaner, creds, registry, repository, known)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if first == nil {
					first = fmt.Errorf("%s: %w", repository.Name, err)
				}
				return
			}
			out = append(out, images...)
			for digest, manifest := range manifests {
				seen[digest] = manifest
			}
		})
	}
	wg.Wait()
	if first != nil {
		return nil, first
	}
	// Replaced rather than added to, so an image that is gone is forgotten.
	s.mu.Lock()
	if s.manifests == nil {
		s.manifests = map[string]map[string]cloud.Manifest{}
	}
	s.manifests[registry] = seen
	s.mu.Unlock()
	return out, nil
}

// read is one repository's images and what each is made of.
func read(ctx context.Context, cleaner cloud.RegistryCleaner, creds cloud.Credentials, registry string,
	repository cloud.Repository, known map[string]cloud.Manifest) ([]Image, map[string]cloud.Manifest, error) {
	artifacts, err := cleaner.Artifacts(ctx, creds, registry, repository)
	if err != nil {
		return nil, nil, err
	}
	manifests := map[string]cloud.Manifest{}
	wanted := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		wanted = append(wanted, artifact.Digest)
	}
	// An index names more manifests, and those are read the same way. Two levels
	// is an index of images; the third is there for an index of indexes.
	for level := 0; level < 3 && len(wanted) > 0; level++ {
		var missing []string
		for _, digest := range wanted {
			if manifest, ok := known[digest]; ok {
				manifests[digest] = manifest
			} else if _, ok := manifests[digest]; !ok {
				missing = append(missing, digest)
			}
		}
		found, err := cleaner.Manifests(ctx, creds, registry, repository.Name, missing)
		if err != nil {
			return nil, nil, err
		}
		for digest, manifest := range found {
			manifests[digest] = manifest
		}
		var next []string
		for _, digest := range wanted {
			for _, child := range manifests[digest].Children {
				if _, ok := manifests[child]; !ok {
					next = append(next, child)
				}
			}
		}
		wanted = next
	}

	parts := map[string]bool{}
	images := make([]Image, 0, len(artifacts))
	for _, artifact := range artifacts {
		manifest, ok := manifests[artifact.Digest]
		if !ok {
			// Listed a moment ago and gone now. Somebody else removed it.
			continue
		}
		image := Image{Artifact: artifact, Repository: repository.Name}
		image.take(manifest, manifests, parts, map[string]bool{})
		images = append(images, image)
	}
	for i := range images {
		images[i].Part = parts[images[i].Digest]
	}
	return images, manifests, nil
}

// take gathers an image's pieces and its other names, down through an index.
func (i *Image) take(manifest cloud.Manifest, all map[string]cloud.Manifest, parts, had map[string]bool) {
	if manifest.Config != "" {
		i.IDs = append(i.IDs, manifest.Config)
	}
	for _, blob := range manifest.Blobs {
		if !had[blob.Digest] {
			had[blob.Digest] = true
			i.Blobs = append(i.Blobs, blob)
		}
	}
	for _, child := range manifest.Children {
		if had[child] {
			continue
		}
		had[child], parts[child] = true, true
		i.IDs = append(i.IDs, child)
		i.take(all[child], all, parts, had)
	}
}

func removed(registry cloud.Registry, pick pick) model.RemovedImage {
	tags := pick.image.Tags
	if tags == nil {
		tags = []string{}
	}
	return model.RemovedImage{
		Repository: pick.image.Repository, Image: fullName(registry.URN, pick.image.Repository),
		Digest: pick.image.Digest, Tags: tags, PushedAt: pick.image.PushedAt, FreedBytes: pick.freed,
	}
}

// fullName is what a compose file calls a repository: the registry's host in
// front of the full name the registry knows it by.
func fullName(urn, repository string) string {
	if _, rest, scheme := strings.Cut(urn, "://"); scheme {
		urn = rest
	}
	urn = strings.TrimRight(urn, "/")
	if urn == "" {
		return repository
	}
	host, project, _ := strings.Cut(urn, "/")
	if strings.HasPrefix(repository, project+"/") {
		return host + "/" + repository
	}
	return urn + "/" + repository
}

// tell raises, repeats and closes the one alert a registry has: that it is going
// to fill up and the job cannot stop it.
func (s *Sweeper) tell(ctx context.Context, policy model.RegistryRetention, sweep model.RegistrySweep, last bool) {
	var title string
	switch {
	case sweep.Status == model.SweepShort:
		title = "Registry cannot be kept under its limit"
	case sweep.Status == model.SweepFailed && last:
		title = "Registry clean-up failed"
	case sweep.Status == model.SweepFailed:
		// It is going to be tried again, and the next try may well work.
		return
	case sweep.Status == model.SweepWaiting && sweep.UsedBytes >= sweep.AllowedBytes/100*model.RetentionMaxPercent:
		title = "Registry is nearly full and the space is not coming back yet"
	case policy.AlertedAt.IsZero():
		return
	}
	event := notify.Event{
		At: sweep.At, Kind: notify.KindRegistryFull, Subject: policy.RegistryName, State: notify.StateFiring, Title: title,
		Message: fmt.Sprintf("%s: %s", policy.RegistryName, sweep.Error),
		Fields: map[string]any{
			"registry": policy.RegistryName, "registry_id": policy.RegistryID, "status": sweep.Status,
			"used_bytes": sweep.UsedBytes, "allowed_bytes": sweep.AllowedBytes, "limit_bytes": sweep.LimitBytes,
			"removed": len(sweep.Removed),
		},
	}
	told := sweep.At
	if title == "" {
		event.State, event.Title, told = notify.StateResolved, "Registry is under its limit", time.Time{}
		event.Message = fmt.Sprintf("%s is back under %s", policy.RegistryName, size(sweep.LimitBytes))
	} else {
		if !policy.AlertedAt.IsZero() && sweep.At.Sub(policy.AlertedAt) < repeatAfter {
			return
		}
		// The log first and always: it is the record when the destination is
		// what is down.
		slog.Error("a registry needs somebody", slog.String("registry", policy.RegistryName), slog.String("why", sweep.Error))
	}
	if !s.deliver(ctx, policy.WebhookID, event) {
		// Not told, so the next look tries again.
		return
	}
	if err := s.Store.MarkRetentionAlerted(policy.ID, told); err != nil {
		slog.Error("registry alert not recorded", slog.String("registry", policy.RegistryName), slog.Any("err", err))
	}
}

// deliver sends one event, and reports whether it can be considered told. A
// policy that names nobody has said it in the log, which is all it was asked.
func (s *Sweeper) deliver(ctx context.Context, webhookID int64, event notify.Event) bool {
	if webhookID <= 0 {
		return true
	}
	destination, err := s.Store.DestinationFor(webhookID)
	if err != nil {
		slog.Error("registry alert has no reachable destination", slog.Int64("webhook", webhookID), slog.Any("err", err))
		return false
	}
	// A sweep that ran out of time still has something to say about it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	err = s.Sender.Send(ctx, destination, event)
	failure := ""
	if err != nil {
		failure = err.Error()
		slog.Error("registry alert not delivered", slog.String("destination", destination.Name), slog.Any("err", err))
	}
	if recordErr := s.Store.RecordDelivery(webhookID, time.Now(), failure); recordErr != nil {
		slog.Error("delivery not recorded", slog.Any("err", recordErr))
	}
	return err == nil
}

func (s *Sweeper) claim(registry string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busy[registry] {
		return false
	}
	if s.busy == nil {
		s.busy = map[string]bool{}
	}
	s.busy[registry] = true
	return true
}

func (s *Sweeper) release(registry string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.busy, registry)
}

func inWords(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "the registry took too long to answer"
	}
	return err.Error()
}

// size writes bytes the way the page does, 1024 to the step.
func size(bytes int64) string {
	value, unit := float64(bytes), "B"
	for _, next := range []string{"KB", "MB", "GB", "TB"} {
		if value < 1024 {
			break
		}
		value, unit = value/1024, next
	}
	if unit == "B" {
		return fmt.Sprintf("%d B", bytes)
	}
	return fmt.Sprintf("%.1f %s", value, unit)
}
