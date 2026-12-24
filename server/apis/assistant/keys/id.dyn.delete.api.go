package keys

import (
	"database/sql"
	"errors"
	"strconv"

	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Revoke stops one from the next call on. The row stays, as the record that it
// existed.
var Revoke = api.Define(api.Spec[api.None, api.None, api.None]{
	Name:  "Revoke Agent Key",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, api.None]) (api.None, error) {
		id, err := strconv.ParseInt(r.Param("id"), 10, 64)
		if err != nil {
			return api.None{}, api.BadRequest("that is not a key id")
		}
		if err := store.Get().RevokeAgentKey(id); errors.Is(err, sql.ErrNoRows) {
			return api.None{}, api.BadRequest("that key has already been revoked")
		} else if err != nil {
			return api.None{}, err
		}
		return api.None{}, nil
	},
})
