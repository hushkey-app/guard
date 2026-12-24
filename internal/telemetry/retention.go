package telemetry

// The registry clean-up: its policies, what each look at a registry found, and
// the list of images something still needs.
//
// Storage only. What to remove is decided in internal/retention, which asks this
// file the one question nobody else can answer: guard watches the machines and
// does the deploys, so it knows which images are running and which ones a
// rollback would go back to. A provider's own retention rules count and date
// images without knowing either.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

func migrateRetention(db *sql.DB) error {
	const schema = `
CREATE TABLE IF NOT EXISTS registry_retention (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL,
  registry_id TEXT NOT NULL,
  registry_name TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 0,
  max_percent INTEGER NOT NULL DEFAULT 80,
  keep_newest INTEGER NOT NULL DEFAULT 5,
  keep_tags TEXT NOT NULL DEFAULT '[]',
  webhook_id INTEGER NOT NULL DEFAULT 0,
  alerted_ns INTEGER NOT NULL DEFAULT 0,
  updated_ns INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS registry_retention_registry ON registry_retention(account_id, registry_id);
-- Keyed by the provider's own registry id rather than by the policy's: a
-- restored backup brings policies with it and leaves this history where it was.
CREATE TABLE IF NOT EXISTS registry_sweeps (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  registry_id TEXT NOT NULL,
  since_ns INTEGER NOT NULL,
  at_ns INTEGER NOT NULL,
  status TEXT NOT NULL,
  used_bytes INTEGER NOT NULL DEFAULT 0,
  allowed_bytes INTEGER NOT NULL DEFAULT 0,
  limit_bytes INTEGER NOT NULL DEFAULT 0,
  held_bytes INTEGER NOT NULL DEFAULT 0,
  removed TEXT NOT NULL DEFAULT '[]',
  error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS registry_sweeps_registry ON registry_sweeps(registry_id, id DESC);`
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("migrate registry retention: %w", err)
	}
	return nil
}

const retentionColumns = `id,account_id,registry_id,registry_name,enabled,max_percent,keep_newest,keep_tags,webhook_id,alerted_ns,updated_ns`

func scanRetention(scan func(...any) error) (model.RegistryRetention, error) {
	var policy model.RegistryRetention
	var tags string
	var alerted, updated int64
	if err := scan(&policy.ID, &policy.AccountID, &policy.RegistryID, &policy.RegistryName, &policy.Enabled,
		&policy.MaxPercent, &policy.KeepNewest, &tags, &policy.WebhookID, &alerted, &updated); err != nil {
		return policy, err
	}
	// Unlike a sample's containers, a list that cannot be read is not an empty
	// one: it is the list of what must not be deleted.
	if err := json.Unmarshal([]byte(tags), &policy.KeepTags); err != nil {
		return policy, fmt.Errorf("the tags to keep in %s could not be read: %w", policy.RegistryName, err)
	}
	if alerted > 0 {
		policy.AlertedAt = time.Unix(0, alerted).UTC()
	}
	if updated > 0 {
		policy.UpdatedAt = time.Unix(0, updated).UTC()
	}
	return policy, nil
}

// Retentions lists every policy, each with the last look at its registry.
func (s *Store) Retentions() ([]model.RegistryRetention, error) {
	rows, err := s.rdb.Query(`SELECT ` + retentionColumns + ` FROM registry_retention ORDER BY registry_name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	policies := []model.RegistryRetention{}
	for rows.Next() {
		policy, err := scanRetention(rows.Scan)
		if err != nil {
			return nil, err
		}
		policies = append(policies, policy)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range policies {
		if policies[i].Last, err = s.lastSweep(policies[i].RegistryID); err != nil {
			return nil, err
		}
	}
	return policies, nil
}

// Retention reads one policy.
func (s *Store) Retention(id int64) (model.RegistryRetention, error) {
	return s.retentionBy(`id = ?`, id)
}

func (s *Store) retentionBy(where string, args ...any) (model.RegistryRetention, error) {
	policy, err := scanRetention(s.rdb.QueryRow(`SELECT `+retentionColumns+` FROM registry_retention WHERE `+where, args...).Scan)
	if err != nil {
		return model.RegistryRetention{}, err
	}
	policy.Last, err = s.lastSweep(policy.RegistryID)
	return policy, err
}

// SaveRetention writes a registry's policy, one per registry.
//
// An edit forgets that the destination was already told, for the reason an
// edited rule does: the next look either says it again about the new limit or
// says it is over.
func (s *Store) SaveRetention(policy model.RegistryRetention) (model.RegistryRetention, error) {
	if err := policy.Validate(); err != nil {
		return model.RegistryRetention{}, err
	}
	if _, err := s.ProviderAccount(policy.AccountID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.RegistryRetention{}, errors.New("that cloud account no longer exists")
		}
		return model.RegistryRetention{}, err
	}
	if policy.WebhookID > 0 {
		if _, err := s.Webhook(policy.WebhookID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return model.RegistryRetention{}, errors.New("that destination no longer exists")
			}
			return model.RegistryRetention{}, err
		}
	}
	tags, err := json.Marshal(policy.KeepTags)
	if err != nil {
		return model.RegistryRetention{}, err
	}
	if _, err := s.db.Exec(`INSERT INTO registry_retention
(account_id,registry_id,registry_name,enabled,max_percent,keep_newest,keep_tags,webhook_id,updated_ns)
VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(account_id,registry_id) DO UPDATE SET registry_name=excluded.registry_name,enabled=excluded.enabled,
max_percent=excluded.max_percent,keep_newest=excluded.keep_newest,keep_tags=excluded.keep_tags,
webhook_id=excluded.webhook_id,alerted_ns=0,updated_ns=excluded.updated_ns`,
		policy.AccountID, policy.RegistryID, policy.RegistryName, policy.Enabled, policy.MaxPercent,
		policy.KeepNewest, string(tags), policy.WebhookID, time.Now().UnixNano()); err != nil {
		return model.RegistryRetention{}, err
	}
	return s.retentionBy(`account_id = ? AND registry_id = ?`, policy.AccountID, policy.RegistryID)
}

// DeleteRetention forgets one registry's policy and history, once the registry
// itself is gone. No policy is not an error: most registries never had one.
func (s *Store) DeleteRetention(accountID int64, registryID string) error {
	if _, err := s.db.Exec(`DELETE FROM registry_retention WHERE account_id = ? AND registry_id = ?`, accountID, registryID); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM registry_sweeps WHERE registry_id = ?`, registryID)
	return err
}

// MarkRetentionAlerted remembers when somebody was told, and the zero time that
// it is over.
func (s *Store) MarkRetentionAlerted(id int64, at time.Time) error {
	_, err := s.db.Exec(`UPDATE registry_retention SET alerted_ns = ? WHERE id = ?`, unixOrZero(at), id)
	return err
}

// sweepHistory is how many looks each registry keeps, the fifty every other
// history in guard keeps.
const sweepHistory = 50

const sweepColumns = `id,since_ns,at_ns,status,used_bytes,allowed_bytes,limit_bytes,held_bytes,removed,error`

func scanSweep(scan func(...any) error) (model.RegistrySweep, error) {
	var sweep model.RegistrySweep
	var since, at int64
	var removed string
	if err := scan(&sweep.ID, &since, &at, &sweep.Status, &sweep.UsedBytes, &sweep.AllowedBytes,
		&sweep.LimitBytes, &sweep.HeldBytes, &removed, &sweep.Error); err != nil {
		return sweep, err
	}
	sweep.Since, sweep.At = time.Unix(0, since).UTC(), time.Unix(0, at).UTC()
	sweep.Removed = []model.RemovedImage{}
	if err := json.Unmarshal([]byte(removed), &sweep.Removed); err != nil {
		sweep.Removed = []model.RemovedImage{}
	}
	return sweep, nil
}

func (s *Store) lastSweep(registryID string) (*model.RegistrySweep, error) {
	sweep, err := scanSweep(s.rdb.QueryRow(`SELECT `+sweepColumns+`
FROM registry_sweeps WHERE registry_id = ? ORDER BY id DESC LIMIT 1`, registryID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sweep, nil
}

// RegistrySweeps is one registry's history, newest first.
func (s *Store) RegistrySweeps(registryID string) ([]model.RegistrySweep, error) {
	rows, err := s.rdb.Query(`SELECT `+sweepColumns+` FROM registry_sweeps WHERE registry_id = ? ORDER BY id DESC`, registryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sweeps := []model.RegistrySweep{}
	for rows.Next() {
		sweep, err := scanSweep(rows.Scan)
		if err != nil {
			return nil, err
		}
		sweeps = append(sweeps, sweep)
	}
	return sweeps, rows.Err()
}

// RecordSweep keeps one look at a registry. A look that found what the last one
// found, and removed nothing, moves that row's date instead of adding another.
func (s *Store) RecordSweep(registryID string, sweep model.RegistrySweep) error {
	if sweep.At.IsZero() {
		sweep.At = time.Now().UTC()
	}
	if sweep.Removed == nil {
		sweep.Removed = []model.RemovedImage{}
	}
	last, err := s.lastSweep(registryID)
	if err != nil {
		return err
	}
	if last != nil && last.Status == sweep.Status && last.Error == sweep.Error && len(last.Removed)+len(sweep.Removed) == 0 {
		_, err := s.db.Exec(`UPDATE registry_sweeps SET at_ns=?,used_bytes=?,allowed_bytes=?,limit_bytes=?,held_bytes=? WHERE id=?`,
			sweep.At.UnixNano(), sweep.UsedBytes, sweep.AllowedBytes, sweep.LimitBytes, sweep.HeldBytes, last.ID)
		return err
	}
	removed, err := json.Marshal(sweep.Removed)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT INTO registry_sweeps
(registry_id,since_ns,at_ns,status,used_bytes,allowed_bytes,limit_bytes,held_bytes,removed,error)
VALUES(?,?,?,?,?,?,?,?,?,?)`, registryID, sweep.At.UnixNano(), sweep.At.UnixNano(), sweep.Status, sweep.UsedBytes,
		sweep.AllowedBytes, sweep.LimitBytes, sweep.HeldBytes, string(removed), sweep.Error); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM registry_sweeps WHERE registry_id = ? AND id NOT IN
(SELECT id FROM registry_sweeps WHERE registry_id = ? ORDER BY id DESC LIMIT ?)`, registryID, registryID, sweepHistory)
	return err
}

// ImageRemoved tells the deploy history that an image it names is no longer in
// its registry, so no row offers to go back to it. Called as each one goes
// rather than at the end, because a restart half way is still half gone.
func (s *Store) ImageRemoved(image string, tags []string) error {
	for _, tag := range tags {
		if _, err := s.db.Exec(`UPDATE deploy_runs SET image_gone = 1 WHERE lower(image) = lower(?) AND tag = ? AND status NOT IN (?,?)`,
			image, tag, model.RunRunning, model.RunAwaiting); err != nil {
			return err
		}
	}
	return nil
}

// ImagesInUse gathers every image guard knows something needs: what docker says
// is on each machine, what each machine last proved and what it would roll back
// to, what a deploy is putting there now, and what a template pins.
//
// They overlap, and that is wanted. A machine that is off answers for nothing
// about its containers, and its deploy row still names what it comes back up on.
func (s *Store) ImagesInUse() (model.ImagesInUse, error) {
	var found model.ImagesInUse
	if err := s.imagesOnMachines(&found); err != nil {
		return found, err
	}
	if err := s.imagesDeployed(&found); err != nil {
		return found, err
	}
	return found, s.imagesInTemplates(&found)
}

// listedContainers is where the sampling command stops listing. A machine at
// the cap may be running more than it said.
const listedContainers = 40

func (s *Store) imagesOnMachines(found *model.ImagesInUse) error {
	// The last sample that listed any containers, however old, and beside it the
	// newest one: the first is what to protect, the second whether to trust it.
	rows, err := s.rdb.Query(`SELECT n.name,
COALESCE((SELECT containers FROM cluster_stats s WHERE s.node_id = n.id AND s.error = '' AND s.docker_error = '' ORDER BY at_ns DESC LIMIT 1), ''),
COALESCE((SELECT at_ns FROM cluster_stats s WHERE s.node_id = n.id AND s.error = '' AND s.docker_error = '' ORDER BY at_ns DESC LIMIT 1), 0),
COALESCE((SELECT docker_error FROM cluster_stats s WHERE s.node_id = n.id AND s.error = '' ORDER BY at_ns DESC LIMIT 1), '')
FROM cluster_nodes n ORDER BY n.name COLLATE NOCASE`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, listed, refused string
		var at int64
		if err := rows.Scan(&name, &listed, &at, &refused); err != nil {
			return err
		}
		var containers []model.Container
		if listed != "" && json.Unmarshal([]byte(listed), &containers) != nil {
			at = 0
		}
		for _, container := range containers {
			if container.Image != "" {
				found.Uses = append(found.Uses, model.ImageUse{Reference: container.Image, By: "on " + name})
			}
		}
		seen := at > 0 && time.Since(time.Unix(0, at)) < statsRetention && len(containers) < listedContainers
		// A machine with no docker has nothing running to miss.
		if !seen && !strings.Contains(refused, "not found") {
			found.Blind = append(found.Blind, name)
		}
	}
	return rows.Err()
}

func (s *Store) imagesDeployed(found *model.ImagesInUse) error {
	// The template says which image a service is, and so does the run that put it
	// there. Both are asked, because a deleted template leaves the machine
	// running what it deployed.
	rows, err := s.rdb.Query(`WITH wanted AS (
  SELECT node_id, service_name, template_id, current_tag AS tag, 'on ' AS how FROM deploy_state WHERE current_tag <> ''
  UNION ALL
  SELECT node_id, service_name, template_id, last_good_tag, 'the way back on ' FROM deploy_state WHERE last_good_tag <> ''
)
SELECT t.image, w.tag, w.how || n.name FROM wanted w
  JOIN cluster_nodes n ON n.id = w.node_id JOIN deploy_templates t ON t.id = w.template_id
UNION
SELECT r.image, w.tag, w.how || n.name FROM wanted w
  JOIN cluster_nodes n ON n.id = w.node_id
  JOIN deploy_run_instances i ON i.node_id = w.node_id
  JOIN deploy_runs r ON r.id = i.run_id AND r.service_name = w.service_name AND r.tag = w.tag
UNION
SELECT image, tag, 'being deployed to ' || group_name FROM deploy_runs WHERE status IN (?,?)`,
		model.RunRunning, model.RunAwaiting)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var image, tag, by string
		if err := rows.Scan(&image, &tag, &by); err != nil {
			return err
		}
		if image != "" && tag != "" {
			found.Uses = append(found.Uses, model.ImageUse{Reference: image + ":" + tag, By: by})
		}
	}
	return rows.Err()
}

func (s *Store) imagesInTemplates(found *model.ImagesInUse) error {
	templates, err := s.DeployTemplates()
	if err != nil {
		return err
	}
	for _, template := range templates {
		for _, image := range model.ImagesNamedIn(template.ComposeYAML) {
			found.Uses = append(found.Uses, model.ImageUse{Reference: image, By: "named in the " + template.Name + " template"})
		}
	}
	return nil
}
