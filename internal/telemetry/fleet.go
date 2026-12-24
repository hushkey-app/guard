package telemetry

// Keeping what guard stores in step with the cloud account it came from.
//
// The reading itself is internal/fleet's and is held in memory. Two things
// reach the database out of it, and both were guard's to begin with: what a
// machine is called, and which machines a deploy group made of a private
// network holds. Everything else the provider said stays out of here.

import (
	"database/sql"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// WatchedInstance is one cloud instance and the machine watching it.
type WatchedInstance struct {
	AccountID  int64
	InstanceID string
	NodeID     int64
	Name       string
}

// WatchedInstances is every machine that is linked to something.
func (s *Store) WatchedInstances() ([]WatchedInstance, error) {
	rows, err := s.rdb.Query(`SELECT provider_account_id, provider_instance_id, id, name FROM cluster_nodes
WHERE provider_instance_id <> '' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WatchedInstance{}
	for rows.Next() {
		var row WatchedInstance
		if err := rows.Scan(&row.AccountID, &row.InstanceID, &row.NodeID, &row.Name); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// FleetAccounts is the accounts something here depends on: a machine linked
// into one, or a deploy group made of a network in one. The rest are read only
// while somebody is looking at them.
func (s *Store) FleetAccounts() (map[int64]bool, error) {
	rows, err := s.rdb.Query(`SELECT provider_account_id FROM cluster_nodes WHERE provider_instance_id <> ''
UNION SELECT vpc_account_id FROM deploy_groups WHERE vpc_id <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// SyncFleet brings the names and the networked deploy groups in line with one
// account's reading, and says whether anything changed.
//
// One transaction, because a page read between the two would show a group whose
// machines are in the order of the names they had a moment ago.
func (s *Store) SyncFleet(account model.CloudAccount) (bool, error) {
	if !account.Read {
		return false, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck
	renamed, err := syncNames(tx, account)
	if err != nil {
		return false, fmt.Errorf("follow machine names: %w", err)
	}
	regrouped, err := syncNetworkGroups(tx, account)
	if err != nil {
		return false, fmt.Errorf("follow networks: %w", err)
	}
	if len(renamed) == 0 && !regrouped {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	for _, change := range renamed {
		// Logged with both names: a machine nobody can find under the name they
		// remember is a question this line answers.
		slog.Info("machine renamed at the provider",
			slog.Int64("node", change.id), slog.String("from", change.from), slog.String("to", change.to))
	}
	if len(renamed) > 0 {
		s.topology.invalidate()
	}
	return true, nil
}

type rename struct {
	id       int64
	from, to string
}

func syncNames(tx *sql.Tx, account model.CloudAccount) ([]rename, error) {
	names := make(map[string]string, len(account.Instances))
	for _, instance := range account.Instances {
		names[instance.ID] = model.ProviderName(strings.TrimSpace(instance.Name))
	}
	rows, err := tx.Query(`SELECT id, name, provider_instance_id FROM cluster_nodes
WHERE provider_account_id = ? AND provider_instance_id <> '' AND name_follows = 1`, account.AccountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var changes []rename
	for rows.Next() {
		var change rename
		var instance string
		if err := rows.Scan(&change.id, &change.from, &instance); err != nil {
			return nil, err
		}
		// An instance that is gone, or that nobody named, has no name to give.
		// The machine keeps the last one it had rather than becoming a blank.
		if change.to = names[instance]; change.to != "" && change.to != change.from {
			changes = append(changes, change)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	now := time.Now().UTC().UnixNano()
	for _, change := range changes {
		if _, err := tx.Exec(`UPDATE cluster_nodes SET name = ?, name_was = ?, updated_at_ns = ? WHERE id = ?`,
			change.to, change.from, now, change.id); err != nil {
			return nil, err
		}
	}
	return changes, nil
}

func syncNetworkGroups(tx *sql.Tx, account model.CloudAccount) (bool, error) {
	// A network whose machines could not all be asked about is not evidence that
	// one of them left it.
	if account.Unsure {
		return false, nil
	}
	rows, err := tx.Query(`SELECT `+groupColumns+` FROM deploy_groups WHERE vpc_account_id = ? AND vpc_id <> ''`, account.AccountID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	groups := []model.DeployGroup{}
	for rows.Next() {
		group, err := scanGroup(rows.Scan)
		if err != nil {
			return false, err
		}
		groups = append(groups, group)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	rows.Close()
	if len(groups) == 0 {
		return false, nil
	}
	watched, err := watchedIn(tx, account.AccountID)
	if err != nil {
		return false, err
	}
	changed := false
	for _, group := range groups {
		moved, err := syncNetworkGroup(tx, account, group, watched)
		if err != nil {
			return false, err
		}
		changed = changed || moved
	}
	return changed, nil
}

func watchedIn(tx *sql.Tx, accountID int64) (map[string]WatchedInstance, error) {
	rows, err := tx.Query(`SELECT provider_instance_id, id, name FROM cluster_nodes
WHERE provider_account_id = ? AND provider_instance_id <> ''`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]WatchedInstance{}
	for rows.Next() {
		row := WatchedInstance{AccountID: accountID}
		if err := rows.Scan(&row.InstanceID, &row.NodeID, &row.Name); err != nil {
			return nil, err
		}
		out[row.InstanceID] = row
	}
	return out, rows.Err()
}

func syncNetworkGroup(tx *sql.Tx, account model.CloudAccount, group model.DeployGroup, watched map[string]WatchedInstance) (bool, error) {
	members := []WatchedInstance{}
	for _, instance := range account.Instances {
		machine, ok := watched[instance.ID]
		if !ok || !instance.On(group.VPC.ID) || slices.Contains(group.LeftOut, machine.NodeID) {
			continue
		}
		members = append(members, machine)
	}
	// By name, because nobody arranged them: the order a rolling deploy goes in
	// should be one somebody can predict, and the review shows it.
	sort.Slice(members, func(a, b int) bool {
		x, y := strings.ToLower(members[a].Name), strings.ToLower(members[b].Name)
		if x != y {
			return x < y
		}
		return members[a].NodeID < members[b].NodeID
	})
	want := make([]int64, 0, len(members))
	for _, member := range members {
		want = append(want, member.NodeID)
	}
	have, err := groupNodeIDs(tx, group.ID)
	if err != nil {
		return false, err
	}
	changed := false
	if !slices.Equal(have, want) {
		if _, err := tx.Exec(`DELETE FROM deploy_group_nodes WHERE group_id = ?`, group.ID); err != nil {
			return false, err
		}
		for position, id := range want {
			if _, err := tx.Exec(`INSERT INTO deploy_group_nodes(group_id,node_id,position) VALUES(?,?,?)`,
				group.ID, id, position); err != nil {
				return false, err
			}
		}
		changed = true
	}
	for _, network := range account.Networks {
		if network.ID != group.VPC.ID || network.Name == group.VPC.Name {
			continue
		}
		if _, err := tx.Exec(`UPDATE deploy_groups SET vpc_name = ? WHERE id = ?`, network.Name, group.ID); err != nil {
			return false, err
		}
		// A group called after its network is renamed with it. One somebody
		// named keeps that name, and so does one whose new name is taken: the
		// network's name is a label at the provider and two may share it.
		if group.Name == group.VPC.Name {
			if _, err := tx.Exec(`UPDATE OR IGNORE deploy_groups SET name = ? WHERE id = ?`, network.Name, group.ID); err != nil {
				return false, err
			}
		}
		changed = true
	}
	return changed, nil
}

// groupNodeIDs is who is in a group now, in order. Only machines that still
// exist: a row left by one that was deleted is not a difference worth writing.
func groupNodeIDs(tx *sql.Tx, groupID int64) ([]int64, error) {
	rows, err := tx.Query(`SELECT g.node_id FROM deploy_group_nodes g JOIN cluster_nodes n ON n.id = g.node_id
WHERE g.group_id = ? ORDER BY g.position`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
