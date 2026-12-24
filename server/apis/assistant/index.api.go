// Package assistant is how the assistant is set up: the OpenAI key, the monthly
// limit, and the keys other people's agents hold. Asking it something is
// POST /api/assistant/ask, registered in main.go because it answers with a stream.
package assistant

import (
	"github.com/hushkey-app/guard/internal/assistant"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Setup says whether it is connected and what it has cost. Any member may read it:
// the Ask button on every page has to know whether there is anybody to ask.
var Setup = api.Define(api.Spec[api.None, api.None, model.Assistant]{
	Name: "Assistant",
	Handler: func(r *api.Request[api.None, api.None]) (model.Assistant, error) {
		return current()
	},
})

func current() (model.Assistant, error) {
	setup, err := store.Get().Assistant()
	setup.Model = assistant.Model
	return setup, err
}
