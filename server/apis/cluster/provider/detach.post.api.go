package provider

import (
	"log/slog"

	"github.com/hushkey-app/guard/internal/fleet"
	"github.com/hushkey-app/guard/server/apis/cloud"
	apifleet "github.com/hushkey-app/guard/server/apis/fleet"
	"github.com/mirairoad/howl-go/core/api"
)

// DetachVolume takes a volume off one machine, without restarting it. The volume
// keeps what is on it, and its bill.
//
// The provider's own call names the volume and not the machine, so without the
// look first this would take a disk off whichever machine has it by now — a
// locked one included — because somebody pressed a button on a different row.
//
// Guard does not know whether the disk is mounted. The dashboard says what that
// costs and has the volume's name typed before it calls this.
var DetachVolume = api.Define(api.Spec[api.None, VolumeRequest, api.None]{
	Name:  "Detach Machine Volume",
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
		if volume.InstanceID != link.InstanceID {
			return api.None{}, api.BadRequest(fleet.VolumeName(volume) + " is not attached to this machine")
		}
		err = cloud.Client.DetachVolume(r.Context(), key, volume.ID)
		outcome := "ok"
		if err != nil {
			outcome = err.Error()
		}
		slog.Warn("machine volume detach",
			slog.Int64("node", link.NodeID), slog.String("instance", link.InstanceID),
			slog.String("volume", volume.ID), slog.String("result", outcome))
		if err != nil {
			return api.None{}, cloud.Fail(err)
		}
		apifleet.Get().Stir()
		return api.None{}, nil
	},
})
