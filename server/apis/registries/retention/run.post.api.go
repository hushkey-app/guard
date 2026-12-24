package retention

import (
	"database/sql"
	"errors"

	"github.com/hushkey-app/guard/server/apis/background"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// RunBody names stored rules, never what to remove.
type RunBody struct {
	ID int64 `json:"id"`
}

func (b RunBody) Validate() error {
	if b.ID <= 0 {
		return errors.New("id must name a registry clean-up")
	}
	return nil
}

// Run queues one registry's clean-up now. Pressing it twice is one job. The
// answer says it is queued; what it did is in the registry's history.
var Run = api.Define(api.Spec[api.None, RunBody, api.None]{
	Name:  "Run Registry Clean-up",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, RunBody]) (api.None, error) {
		policy, err := store.Get().Retention(r.Body.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return api.None{}, api.NotFound("no such registry clean-up")
		}
		if err != nil {
			return api.None{}, err
		}
		if !policy.Enabled {
			return api.None{}, api.BadRequest("the clean-up of " + policy.RegistryName + " is off")
		}
		if err := background.SweepRegistry(r.Context(), policy.ID); err != nil {
			return api.None{}, api.BadRequest(err.Error())
		}
		return api.None{}, nil
	},
})
