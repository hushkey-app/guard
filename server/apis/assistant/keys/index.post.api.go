package keys

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Create answers with the token, once. Guard keeps its hash and cannot show it
// again.
var Create = api.Define(api.Spec[api.None, model.AgentKey, model.AgentKey]{
	Name:  "Create Agent Key",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, model.AgentKey]) (model.AgentKey, error) {
		made, err := store.Get().CreateAgentKey(r.Body)
		if err != nil {
			return model.AgentKey{}, api.BadRequest(err.Error())
		}
		return made, nil
	},
})
