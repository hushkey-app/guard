package apis

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Findings is what is worth a look, worked out by guard from its own numbers.
var Findings = api.Define(api.Spec[model.FindingsQuery, api.None, model.Findings]{
	Name: "Findings",
	Handler: func(r *api.Request[model.FindingsQuery, api.None]) (model.Findings, error) {
		return store.Get().Findings(r.Query.Range)
	},
})
