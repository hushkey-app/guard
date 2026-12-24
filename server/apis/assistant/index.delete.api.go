package assistant

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Disconnect forgets the key. What it has cost stays, and so do the agent keys,
// which never used it.
var Disconnect = api.Define(api.Spec[api.None, api.None, model.Assistant]{
	Name:  "Disconnect Assistant",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, api.None]) (model.Assistant, error) {
		if err := store.Get().ForgetAssistantKey(); err != nil {
			return model.Assistant{}, err
		}
		return current()
	},
})
