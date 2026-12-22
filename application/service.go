package application

import (
	"fmt"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Service declares one application service built by a single constructor. The
// returned module is a provider named by the key, requires Provider and the
// additional providers, and builds the service once during Build. Resolve it
// with Resolve. Declare a foundation.Module instead for a service with boot or
// shutdown hooks. Build refuses an invalid key and a nil constructor, naming
// the declaration.
// Example: builder.Register(application.Service(PagesKey, newPages))
func Service[T any](key foundation.Key[T], construct func(Services) (T, error), requires ...foundation.ProviderID) foundation.Module {
	name := foundation.ProviderID(key.Name())
	return foundation.Module{
		Name:     name,
		Requires: append([]foundation.ProviderID{Provider}, requires...),
		OnRegister: func(r *foundation.Registrar) error {
			if construct == nil {
				return safeerror.NewFault(fault.Invalid, fmt.Sprintf("application service %q requires a constructor", key.Name()))
			}
			return foundation.Factory(r, key, func(resolver foundation.Resolver) (T, error) {
				services, err := FromResolver(resolver)
				if err != nil {
					var zero T
					return zero, err
				}
				return construct(services)
			})
		},
	}
}
