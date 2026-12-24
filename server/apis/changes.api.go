package apis

import (
	"strconv"

	"github.com/hushkey-app/guard/internal/changes"
	"github.com/hushkey-app/guard/server/apis/contract"
	"github.com/mirairoad/howl-go/core/api"
)

// Changes is what every open page asks every few seconds: has anything been
// written since I last read it?
//
// Polled rather than pushed. A stream per tab holds a connection per tab, and a
// browser opens six to one address over plain HTTP — the seventh tab would be a
// dashboard that loads nothing at all.
var Changes = api.Define(api.Spec[api.None, api.None, contract.Changes]{
	Name: "Changes",
	Handler: func(r *api.Request[api.None, api.None]) (contract.Changes, error) {
		now := changes.Now()
		return contract.Changes{Boot: strconv.FormatInt(now.Boot, 10), Areas: now.Areas}, nil
	},
})
