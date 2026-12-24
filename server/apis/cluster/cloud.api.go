package cluster

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/fleet"
	"github.com/mirairoad/howl-go/core/api"
)

// Cloud is every cloud account with machines in it: its private networks, its
// firewall groups, and each instance with the machine watching it, if one is.
//
// Out of memory, where internal/fleet keeps it, so opening the sheet is not a
// request to the provider and neither is leaving it open. Admin, because it
// names machines nobody has put on the dashboard.
var Cloud = api.Define(api.Spec[api.None, api.None, []model.CloudAccount]{
	Name:  "Cluster Cloud",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, api.None]) ([]model.CloudAccount, error) {
		return fleet.Get().Accounts(r.Context())
	},
})
