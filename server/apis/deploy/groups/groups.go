// Package groups is the sets of machines a deploy goes to.
//
// A group is a saved selection over the cluster and nothing more: it holds node
// ids, and the machines themselves are read through a join. So a machine
// deleted from the cluster leaves every group by itself, and there is no second
// inventory to keep in step with the first.
//
// A group can also be a private network, and then nobody selects anything: the
// machines guard watches on it are the group, and one added to the network
// joins by itself. What is saved is which network and who is left out.
package groups

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/fleet"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Group is what a save sends: the name, the membership, and where this group's
// deploys speak up when one stops.
type Group struct {
	ID   int64  `json:"id,omitempty"`
	Name string `json:"name"`
	// NodeIDs is the whole membership, replaced on every save — the way the
	// machine's environment and the command list are edited, because it is one
	// thing somebody changes.
	NodeIDs []int64 `json:"node_ids"`
	// WebhookID is the destination a stopped run tells. Zero is allowed and
	// means a sequential deploy that stops will wait in silence, which the page
	// says beside the field rather than leaving to be discovered.
	WebhookID int64 `json:"webhook_id,omitempty"`
	// VPC makes the group whatever is on one private network instead of a list.
	// NodeIDs is then ignored, and a name left empty is the network's.
	VPC *model.DeployVPC `json:"vpc,omitempty"`
	// LeftOut are the machines on that network to leave alone.
	LeftOut []int64 `json:"left_out,omitempty"`
}

func (g Group) Validate() error {
	if g.Name == "" && g.VPC == nil {
		return api.Invalid("name", "give the group a name")
	}
	return nil
}

// drawn is a group with the one thing about it only the account can answer:
// whether the network it is made of still exists.
func drawn(group model.DeployGroup) model.DeployGroup {
	network := ""
	if group.VPC != nil {
		vpc := *group.VPC
		vpc.Missing = fleet.Get().NetworkMissing(vpc.AccountID, vpc.ID)
		group.VPC = &vpc
		network = vpc.ID
	}
	// What a template's {vpc} would be on each machine here, by the same call
	// the deploy makes — so the review shows the URL each one will actually be
	// asked at, and a machine with none is seen before the press.
	for at, member := range group.Nodes {
		node, err := store.Get().Node(member.NodeID)
		if err != nil {
			continue
		}
		node.Cloud = fleet.Get().Cloud(node)
		group.Nodes[at].VPCAddress = node.VPCAddress(network)
	}
	return group
}
