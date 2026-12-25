package attachments

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/upload"
)

// Module owns the manager and requires providers owning its borrowed store,
// disks, image engine and locale catalog. Workers invoking it must stop first.
// Startup removes the temporary copies that ended processes left in
// Config.TempDirectory; a failure is logged and does not stop the start.
func Module(name foundation.ProviderID, key foundation.Key[*Manager], requires []foundation.ProviderID, construct func(foundation.Resolver) (*Manager, error)) foundation.Module {
	return foundation.Module{Name: name, Requires: slices.Clone(requires), OnRegister: func(r *foundation.Registrar) error {
		if construct == nil {
			return invalid()
		}
		return foundation.Factory(r, key, func(r foundation.Resolver) (*Manager, error) {
			m, err := construct(r)
			if err != nil {
				return nil, err
			}
			if err := m.Validate(); err != nil {
				return nil, err
			}
			return m, nil
		})
	}, OnBoot: func(ctx context.Context, r *foundation.Runtime) error {
		m, err := foundation.Resolve(r.Services(), key)
		if err != nil {
			return err
		}
		if err := r.OnShutdown("attachments", func(ctx context.Context) error {
			err := m.Close(ctx)
			<-m.Done()
			return joinFailures(err, m.Close(context.Background()))
		}); err != nil {
			return joinFailures(err, m.Close(ctx))
		}
		if err := upload.RemoveAbandoned(m.config.TempDirectory, time.Now()); err != nil {
			r.Logger().LogAttrs(ctx, slog.LevelWarn, "temporary attachment files of an ended process were not removed", slog.Any("diagnostic", errordiag.Describe(err)))
		}
		return nil
	}}
}
