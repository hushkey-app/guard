package retention

import (
	"log/slog"

	"github.com/hushkey-app/guard/internal/cloud"
	"github.com/hushkey-app/guard/internal/telemetry/model"
	"github.com/hushkey-app/guard/server/apis/background"
	apicloud "github.com/hushkey-app/guard/server/apis/cloud"
	"github.com/hushkey-app/guard/server/apis/store"
	"github.com/mirairoad/howl-go/core/api"
)

// Save writes one registry's rules, and asks for a clean-up when they are on.
//
// Asked for rather than waited for: somebody who has just turned this on because
// the registry is full should not find it still full forty minutes later.
var Save = api.Define(api.Spec[api.None, model.RegistryRetention, model.RegistryRetention]{
	Name:  "Save Registry Clean-up",
	Roles: []string{"admin"},
	Handler: func(r *api.Request[api.None, model.RegistryRetention]) (model.RegistryRetention, error) {
		if r.Body.Enabled {
			provider, _, err := apicloud.Open(r.Body.AccountID)
			if err != nil {
				return model.RegistryRetention{}, err
			}
			if _, ok := provider.(cloud.RegistryCleaner); !ok {
				return model.RegistryRetention{}, api.BadRequest(
					cloud.Unsupported(provider.Describe().Label, "say what a registry's space is spent on").Error())
			}
		}
		saved, err := store.Get().SaveRetention(r.Body)
		if err != nil {
			return model.RegistryRetention{}, api.BadRequest(err.Error())
		}
		slog.Info("registry clean-up saved", slog.String("registry", saved.RegistryName), slog.Bool("on", saved.Enabled),
			slog.Int("max_percent", saved.MaxPercent), slog.Int("keep_newest", saved.KeepNewest), slog.Any("keep_tags", saved.KeepTags))
		if saved.Enabled {
			if err := background.SweepRegistry(r.Context(), saved.ID); err != nil {
				// The rules are stored and the hourly look will follow them.
				slog.Error("registry clean-up not queued", slog.String("registry", saved.RegistryName), slog.Any("err", err))
			}
		}
		return saved, nil
	},
})
