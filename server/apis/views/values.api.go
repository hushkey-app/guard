package views

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/contract"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Values is what a field has held lately, commonest first: what the builder offers
// while a filter is being typed.
var Values = api.Define(api.Spec[contract.FieldValuesQuery, api.None, []model.FieldValue]{
	Name: "Field Values",
	Handler: func(r *api.Request[contract.FieldValuesQuery, api.None]) ([]model.FieldValue, error) {
		values, err := store.Get().FieldValues(r.Query.Field, r.Query.Signal, r.Query.Match, 30)
		if err != nil {
			return nil, api.BadRequest(err.Error())
		}
		return values, nil
	},
})
