package fleet

// What a reading looks like from outside: attached to the machines a page is
// about to draw, or as the whole account for the networks sheet.

import (
	"context"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// firstRead is how long the networks sheet waits for an account that has never
// answered, before saying so.
const firstRead = 15 * time.Second

func sortedKeys(values map[string]string) []string {
	return slices.Sorted(maps.Keys(values))
}

// staleness is the pair every answer carries only when it is older than it
// should be.
func (r *reading) staleness() (string, *time.Time) {
	if r.err == "" || r.at.IsZero() {
		return r.err, nil
	}
	at := r.at.UTC()
	return r.err, &at
}

// Cloud is what is known about the instance behind one machine, or nil when it
// is not linked or its account has not been read yet.
func (r *Reader) Cloud(node model.Node) *model.NodeCloud {
	if r == nil || !node.Linked() {
		return nil
	}
	r.mu.Lock()
	now := r.readings[node.ProviderAccountID]
	r.mu.Unlock()
	if now == nil {
		return nil
	}
	out := &model.NodeCloud{Account: now.account.Name}
	out.Error, out.ReadAt = now.staleness()
	if !now.account.Read {
		return out
	}
	at := slices.IndexFunc(now.account.Instances, func(i model.CloudInstance) bool { return i.ID == node.ProviderInstanceID })
	if at < 0 {
		// Not there. Only an account that has just answered can say that: an
		// old answer may predate the machine.
		out.Missing = now.err == ""
		return out
	}
	instance, machine := now.account.Instances[at], now.machines[node.ProviderInstanceID]
	out.Label = instance.Name
	out.Status, out.PowerStatus, out.ServerStatus = instance.Status, instance.PowerStatus, instance.ServerStatus
	out.Region, out.Plan, out.OS = instance.Region, instance.Plan, instance.OS
	out.VCPUs, out.RAMMB, out.DiskGB = machine.VCPUs, machine.RAMMB, machine.DiskGB
	out.AllowedBandwidthGB, out.MonthlyCost = machine.AllowedBandwidthGB, machine.MonthlyCost
	out.PublicIP, out.PublicIPv6, out.PrivateIP = instance.PublicIP, instance.PublicIPv6, instance.PrivateIP
	for _, attachment := range instance.Networks {
		out.Networks = append(out.Networks, now.network(attachment))
	}
	out.Firewall = now.firewall(instance.FirewallID)
	out.VolumesError = now.account.VolumesError
	for _, volume := range now.account.Volumes {
		if volume.InstanceID == instance.ID {
			out.Volumes = append(out.Volumes, volume)
		}
	}
	return out
}

func (r *reading) network(attachment model.CloudAttachment) model.NodeNetwork {
	// Named by its id until the list says otherwise: the account may let guard
	// see machines and not networks.
	out := model.NodeNetwork{ID: attachment.ID, Name: model.CloudName("VPC", "", short(attachment.ID)), IP: attachment.IP}
	for _, network := range r.account.Networks {
		if network.ID == attachment.ID {
			out.Name, out.Subnet, out.Region = network.Name, network.Subnet, network.Region
		}
	}
	for _, instance := range r.account.Instances {
		if instance.On(attachment.ID) {
			out.Machines++
		}
	}
	return out
}

func (r *reading) firewall(id string) *model.NodeFirewall {
	if id == "" {
		return nil
	}
	out := &model.NodeFirewall{ID: id, Name: model.CloudName("Firewall group", "", short(id))}
	for _, group := range r.account.Firewalls {
		if group.ID == id {
			rules := group.Rules
			out.Name, out.Rules = group.Name, &rules
		}
	}
	return out
}

// Settled is Cloud for a caller about to act on the answer rather than draw
// it. An account that has never answered is waited for, the way the networks
// sheet waits, so a deploy pressed a moment after a restart is not refused for
// guard not having looked yet.
func (r *Reader) Settled(ctx context.Context, node model.Node) *model.NodeCloud {
	if r == nil || !node.Linked() {
		return nil
	}
	if accounts, err := r.accounts(); err == nil {
		if account, ok := accounts[node.ProviderAccountID]; ok {
			r.settle(ctx, map[int64]model.ProviderAccount{node.ProviderAccountID: account})
		}
	}
	return r.Cloud(node)
}

// Attach fills in Cloud on each of these machines, and says somebody is
// looking.
func (r *Reader) Attach(nodes []model.Node) {
	if r == nil {
		return
	}
	r.Watch()
	for at := range nodes {
		nodes[at].Cloud = r.Cloud(nodes[at])
	}
}

// NetworkMissing is a network its account no longer has. False whenever that is
// not known.
func (r *Reader) NetworkMissing(accountID int64, networkID string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	now := r.readings[accountID]
	r.mu.Unlock()
	if now == nil || now.err != "" || now.account.NetworksError != "" || !now.account.Read {
		return false
	}
	return !slices.ContainsFunc(now.account.Networks, func(n model.CloudNetwork) bool { return n.ID == networkID })
}

// Network is one network, called what the account calls it. It waits for an
// account that has never been read, for the same reason Accounts does.
func (r *Reader) Network(ctx context.Context, accountID int64, networkID string) (model.CloudNetwork, bool) {
	accounts, err := r.Accounts(ctx)
	if err != nil {
		return model.CloudNetwork{}, false
	}
	for _, account := range accounts {
		if account.AccountID != accountID {
			continue
		}
		for _, network := range account.Networks {
			if network.ID == networkID {
				return network, true
			}
		}
	}
	return model.CloudNetwork{}, false
}

// Accounts is every account whole, with the machine watching each instance. It
// waits for an account that has never been read, because the alternative is a
// sheet that opens empty and fills in later.
func (r *Reader) Accounts(ctx context.Context) ([]model.CloudAccount, error) {
	if r == nil {
		return []model.CloudAccount{}, nil
	}
	r.Watch()
	accounts, err := r.accounts()
	if err != nil {
		return nil, err
	}
	r.settle(ctx, accounts)
	watched, err := r.Store.WatchedInstances()
	if err != nil {
		return nil, err
	}
	out := make([]model.CloudAccount, 0, len(accounts))
	for id, account := range accounts {
		out = append(out, r.whole(id, account, watched))
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Name != out[b].Name {
			return out[a].Name < out[b].Name
		}
		return out[a].AccountID < out[b].AccountID
	})
	return out, nil
}

func (r *Reader) whole(id int64, account model.ProviderAccount, watched []telemetry.WatchedInstance) model.CloudAccount {
	r.mu.Lock()
	now := r.readings[id]
	r.mu.Unlock()
	if now == nil {
		now = &reading{}
	}
	out := now.account
	out.AccountID, out.Name, out.Provider = id, account.Name, account.Provider
	out.Error, out.ReadAt = now.staleness()
	if out.Networks == nil {
		out.Networks = []model.CloudNetwork{}
	}
	if out.Firewalls == nil {
		out.Firewalls = []model.CloudFirewall{}
	}
	if out.Volumes == nil {
		out.Volumes = []model.CloudVolume{}
	}
	// Copied, because the reading is shared and this one is being written on.
	out.Instances = append([]model.CloudInstance{}, now.account.Instances...)
	for at := range out.Instances {
		for _, machine := range watched {
			if machine.AccountID == id && machine.InstanceID == out.Instances[at].ID {
				out.Instances[at].NodeID, out.Instances[at].NodeName = machine.NodeID, machine.Name
				break
			}
		}
	}
	return out
}

// settle waits until every one of these accounts has answered or failed to.
func (r *Reader) settle(ctx context.Context, accounts map[int64]model.ProviderAccount) {
	ctx, cancel := context.WithTimeout(ctx, firstRead)
	defer cancel()
	asked := false
	for {
		r.mu.Lock()
		passed, waiting := r.passed, false
		for id := range accounts {
			if r.readings[id] == nil {
				waiting = true
			}
		}
		r.mu.Unlock()
		if !waiting {
			return
		}
		if !asked {
			asked = true
			r.Stir()
		}
		select {
		case <-ctx.Done():
			return
		case <-passed:
		}
	}
}
