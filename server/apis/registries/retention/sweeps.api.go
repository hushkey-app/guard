package retention

import (
	"errors"

	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// SweepsQuery names one registry by the provider's own id.
type SweepsQuery struct {
	Registry string `query:"registry"`
}

func (q SweepsQuery) Validate() error {
	if q.Registry == "" {
		return errors.New("registry is required")
	}
	return nil
}

// Sweeps is what the job found and removed in one registry, newest first.
var Sweeps = api.Define(api.Spec[SweepsQuery, api.None, []model.RegistrySweep]{
	Name: "Registry Clean-up History",
	Handler: func(r *api.Request[SweepsQuery, api.None]) ([]model.RegistrySweep, error) {
		return store.Get().RegistrySweeps(r.Query.Registry)
	},
})
