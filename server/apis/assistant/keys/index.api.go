// Package keys is the tokens people's own agents present at /v1/mcp.
package keys

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

var List = api.Define(api.Spec[api.None, api.None, []model.AgentKey]{
	Name:  "Agent Keys",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, api.None]) ([]model.AgentKey, error) {
		return store.Get().AgentKeys()
	},
})
