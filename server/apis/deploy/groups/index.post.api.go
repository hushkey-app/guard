package groups

import (
	"context"
	"database/sql"
	"errors"

	"github.com/hushkey-app/guard/internal/telemetry"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/fleet"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Save creates a group or replaces one, membership and all.
//
// Editing a group changes nothing that already happened: a run stores the
// machines it touched and the group's name as it was, so adding a machine today
// does not make last month's deploy claim to have reached it.
var Save = api.Define(api.Spec[api.None, Group, model.DeployGroup]{
	Name:  "Save Deploy Group",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, Group]) (model.DeployGroup, error) {
		group := model.DeployGroup{
			ID:        r.Body.ID,
			Name:      r.Body.Name,
			NodeIDs:   r.Body.NodeIDs,
			WebhookID: r.Body.WebhookID,
			LeftOut:   r.Body.LeftOut,
		}
		names := []string{group.Name}
		if r.Body.VPC != nil {
			network, err := networkOf(r.Context(), *r.Body.VPC, group.ID)
			if err != nil {
				return model.DeployGroup{}, err
			}
			group.VPC = &network
			if group.Name == "" {
				// Named after the network, and two things may want that name.
				names = []string{network.Name, network.Name + " VPC", network.Name + " " + network.ID}
			}
		}
		var saved model.DeployGroup
		var err error
		for _, group.Name = range names {
			if saved, err = store.Get().SaveDeployGroup(group); !errors.Is(err, telemetry.ErrGroupName) {
				break
			}
		}
		if errors.Is(err, sql.ErrNoRows) {
			return model.DeployGroup{}, api.NotFound("no group with that id")
		}
		if err != nil {
			return model.DeployGroup{}, api.BadRequest(err.Error())
		}
		if saved.VPC != nil {
			// Who is on it, now rather than at the next read: the page goes from
			// here straight to showing the machines.
			if err := fleet.Get().Apply(saved.VPC.AccountID); err != nil {
				return model.DeployGroup{}, err
			}
			if saved, err = store.Get().DeployGroup(saved.ID); err != nil {
				return model.DeployGroup{}, err
			}
		}
		return drawn(saved), nil
	},
})

// networkOf is the network a caller named, called what the account calls it.
//
// Checked against the account, because a group on a network that does not exist
// looks exactly like one that has nobody on it yet. The exception is a group
// that is already on it: its other answers can be edited on the day the network
// is gone or the account will not say.
func networkOf(ctx context.Context, asked model.DeployVPC, groupID int64) (model.DeployVPC, error) {
	if network, ok := fleet.Get().Network(ctx, asked.AccountID, asked.ID); ok {
		return model.DeployVPC{AccountID: asked.AccountID, ID: network.ID, Name: network.Name}, nil
	}
	if groupID != 0 {
		current, err := store.Get().DeployGroup(groupID)
		if errors.Is(err, sql.ErrNoRows) {
			return model.DeployVPC{}, api.NotFound("no group with that id")
		}
		if err != nil {
			return model.DeployVPC{}, err
		}
		if current.VPC != nil && current.VPC.AccountID == asked.AccountID && current.VPC.ID == asked.ID {
			return *current.VPC, nil
		}
	}
	return model.DeployVPC{}, api.Invalid("vpc", "that network is not one the cloud account lists")
}
