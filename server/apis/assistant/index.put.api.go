package assistant

import (
	"github.com/hushkey-app/guard/internal/assistant"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Save stores the limit, and the key once it has answered.
//
// Proved first, like an SSH login and a cloud account: one word asked of the model
// that will be used. It is the only question that covers the key, the credit and
// the model all three, and it costs less than a thousandth of a cent.
var Save = api.Define(api.Spec[api.None, model.AssistantSave, model.Assistant]{
	Name:  "Save Assistant",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, model.AssistantSave]) (model.Assistant, error) {
		if r.Body.APIKey != nil {
			used, err := assistant.Prove(r.Context(), *r.Body.APIKey)
			if err != nil {
				return model.Assistant{}, api.BadRequest(err.Error())
			}
			if err := store.Get().AssistantSpent(used, false); err != nil {
				return model.Assistant{}, err
			}
		}
		if err := store.Get().SaveAssistant(r.Body); err != nil {
			return model.Assistant{}, api.BadRequest(err.Error())
		}
		return current()
	},
})
