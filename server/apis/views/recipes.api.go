package views

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Recipes is the panels guard can offer from what has arrived, filled in and ready
// to draw. What New panel opens with.
var Recipes = api.Define(api.Spec[api.None, api.None, []model.Recipe]{
	Name: "View Recipes",
	Handler: func(r *api.Request[api.None, api.None]) ([]model.Recipe, error) {
		return store.Get().Recipes()
	},
})
