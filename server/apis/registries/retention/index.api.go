// Package retention is the endpoints of the registry clean-up: its rules, what
// they would do, and what they did.
//
// Nothing here removes an image. The rules are stored, and the job that follows
// them is asked for — by its own clock, by a save, or by the button — because a
// request is no place to spend ten minutes deleting things at somebody else's
// API, and a closed tab is no reason to stop half way.
package retention

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// List is every registry's rules with the last look at it. It reads guard's own
// database and asks the provider nothing.
var List = api.Define(api.Spec[api.None, api.None, []model.RegistryRetention]{
	Name: "Registry Clean-ups",
	Handler: func(r *api.Request[api.None, api.None]) ([]model.RegistryRetention, error) {
		return store.Get().Retentions()
	},
})
