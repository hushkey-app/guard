package provider

import (
	"log/slog"
	"strings"

	"github.com/hushkey-app/guard/internal/fleet"
	"github.com/hushkey-app/guard/server/apis/cloud"
	apifleet "github.com/hushkey-app/guard/server/apis/fleet"
	"github.com/mirairoad/howl-go/core/api"
)

// VolumeRequest is one volume and the machine it is to be put on or taken off.
type VolumeRequest struct {
	NodeID   int64  `json:"node_id"`
	VolumeID string `json:"volume_id"`
}

func (v VolumeRequest) Validate() error {
	if v.NodeID <= 0 {
		return api.Invalid("node_id", "must name a machine")
	}
	if strings.TrimSpace(v.VolumeID) == "" {
		return api.Invalid("volume_id", "is required")
	}
	return nil
}

// AttachVolume puts one of the account's volumes on one machine, without
// restarting it.
//
// The volume is asked about first, and one that is on another machine is
// refused by name. Moving a disk is taking it from something that may be writing
// to it, so it is a detach over there, which says so, and then this.
//
// It stops at the provider. Formatting a disk and mounting it happen on the
// machine, by whoever knows whether there is something on it already.
var AttachVolume = api.Define(api.Spec[api.None, VolumeRequest, api.None]{
	Name:  "Attach Machine Volume",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, VolumeRequest]) (api.None, error) {
		link, key, err := target(r.Body.NodeID, true)
		if err != nil {
			return api.None{}, err
		}
		volume, err := cloud.Client.Volume(r.Context(), key, r.Body.VolumeID)
		if err != nil {
			return api.None{}, cloud.Fail(err)
		}
		switch volume.InstanceID {
		case "":
		case link.InstanceID:
			return api.None{}, api.BadRequest(fleet.VolumeName(volume) + " is already attached to this machine")
		default:
			on := volume.InstanceLabel
			if on == "" {
				on = "another machine"
			}
			return api.None{}, api.BadRequest(fleet.VolumeName(volume) + " is attached to " + on + ": detach it there first")
		}
		err = cloud.Client.AttachVolume(r.Context(), key, volume.ID, link.InstanceID)
		outcome := "ok"
		if err != nil {
			outcome = err.Error()
		}
		slog.Info("machine volume attach",
			slog.Int64("node", link.NodeID), slog.String("instance", link.InstanceID),
			slog.String("volume", volume.ID), slog.String("result", outcome))
		if err != nil {
			return api.None{}, cloud.Fail(err)
		}
		apifleet.Get().Stir()
		return api.None{}, nil
	},
})
