package retention

import (
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/background"
	apicloud "github.com/hushkey-app/guard/server/apis/cloud"
	"github.com/mirairoad/howl-go/core/api"
)

// Preview answers what a set of rules would remove now, stored or not. It is the
// job's own plan, so the review step cannot promise something else.
//
// Admin, though it changes nothing: it reads every image in the registry, which
// is a few hundred requests on the provider's account.
var Preview = api.Define(api.Spec[api.None, model.RegistryRetention, model.RetentionPreview]{
	Name:  "Preview Registry Clean-up",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, model.RegistryRetention]) (model.RetentionPreview, error) {
		sweeper := background.Sweeper()
		if sweeper == nil {
			return model.RetentionPreview{}, api.BadRequest("this guard is running without its job queue")
		}
		preview, err := sweeper.Preview(r.Context(), r.Body)
		if err != nil {
			return model.RetentionPreview{}, apicloud.Fail(err)
		}
		return preview, nil
	},
})
