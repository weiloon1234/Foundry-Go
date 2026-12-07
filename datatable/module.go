package datatable

import (
	"context"
	"slices"

	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Module retains borrowed providers until query and export-generation callbacks
// actually exit. Completed artifacts use no borrowed provider: shutdown closes
// any still open instead of waiting for their owners, so the remaining wait is
// bounded by callbacks honoring cancellation. Export workers must declare this
// module as their dependency so their deliveries finish first.
//
// Example: datatable.Module(name, key, requires, construct)
func Module(name foundation.ProviderID, key foundation.Key[*Manager], requires []foundation.ProviderID, construct func(foundation.Resolver) (*Manager, error)) foundation.Module {
	return foundation.Module{Name: name, Requires: slices.Clone(requires), OnRegister: func(r *foundation.Registrar) error {
		if construct == nil {
			return invalid("datatable module requires a manager factory")
		}
		return foundation.Factory(r, key, func(resolver foundation.Resolver) (*Manager, error) {
			manager, err := construct(resolver)
			if err != nil {
				return nil, err
			}
			if err := manager.Validate(); err != nil {
				return nil, err
			}
			return manager, nil
		})
	}, OnBoot: func(ctx context.Context, r *foundation.Runtime) error {
		manager, err := foundation.Resolve(r.Services(), key)
		if err != nil {
			return err
		}
		if err := r.OnShutdown("datatables", func(ctx context.Context) error {
			err := manager.Close(ctx)
			<-manager.DoneQueries()
			// A pending removal still needs the retry below. The export group
			// tracks the callbacks that may still use borrowed providers.
			<-manager.exports.Done()
			return safeerror.Join("operation failed", err, manager.Close(context.Background()))
		}); err != nil {
			return safeerror.Join("operation failed", err, manager.Close(ctx))
		}
		return manager.CheckCollation(ctx)
	}}
}
