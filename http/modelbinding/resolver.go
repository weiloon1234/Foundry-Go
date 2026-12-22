// Package modelbinding resolves typed route keys into concrete models before
// domain handlers run. Transport DTOs and response contracts remain explicit.
package modelbinding

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/value"
)

// Resolver owns one lookup from decoded path P to model M. It retains no
// request result between calls. Define supports custom route keys and scopes;
// ByKey reuses a handwritten model query's typed primary-key lookup.
type Resolver[P, M any] struct {
	lookup  func(context.Context, P) (value.Optional[M], error)
	check   func() error
	missing func(context.Context, P) error
	err     error
}

// Define declares a custom, context-aware lookup. Return an omitted Optional
// for an absent model. Returned errors remain ordinary domain/infrastructure
// errors; they are never treated as an absent record. The callback must be safe
// for concurrent requests and return only fully hydrated models.
func Define[P, M any](lookup func(context.Context, P) (value.Optional[M], error)) Resolver[P, M] {
	return Resolver[P, M]{lookup: lookup}
}

// WithMissing replaces the default 404 for an omitted lookup result. The
// callback receives the decoded path and returns the error to report, such as a
// declared application error; returning nil still reports NotFound. It runs in
// an owned callback and is never invoked for lookup failures.
func WithMissing[P, M any](r Resolver[P, M], missing func(context.Context, P) error) Resolver[P, M] {
	if missing == nil {
		r.err = safeerror.NewFault(fault.Invalid, "model binding missing handler is nil")
		return r
	}
	r.missing = missing
	return r
}

// ValidateResolver checks the declaration without resolving a model or opening a
// transaction. Custom declaration callbacks remain owned until they return.
// Endpoints validate once at registration; nested resolvers validate each
// ancestor once through their composed check.
func ValidateResolver[P, M any](r Resolver[P, M]) error {
	if r.err != nil {
		return r.err
	}
	if r.lookup == nil {
		return safeerror.NewFault(fault.Invalid, "model binding requires a resolver")
	}
	if r.check == nil {
		return nil
	}
	return callback.Isolated("validate HTTP model resolver", r.check)
}

// Resolve validates the declaration, then performs exactly one lookup, returning
// 404 (or the WithMissing error) for an omitted result. A failed or canceled
// lookup publishes no partial model. Panic and Goexit remain internal failures;
// cancellation never abandons a running callback. Resolving a route model does
// not authorize access or lock the row.
func Resolve[P, M any](r Resolver[P, M], ctx context.Context, path P) (M, error) {
	if ctx == nil {
		return *new(M), safeerror.NewFault(fault.Invalid, "model binding requires a context")
	}
	if err := ctx.Err(); err != nil {
		return *new(M), err
	}
	if err := ValidateResolver(r); err != nil {
		return *new(M), err
	}
	return resolverResolve(r, ctx, path)
}

// resolverResolve performs the lookup of an already validated declaration. Registered
// endpoints and nested parents use it so request paths never revalidate.
func resolverResolve[P, M any](r Resolver[P, M], ctx context.Context, path P) (M, error) {
	if err := ctx.Err(); err != nil {
		return *new(M), err
	}
	var result value.Optional[M]
	var returned error
	owned := callback.Isolated("HTTP model resolver", func() error {
		result, returned = r.lookup(ctx, path)
		return nil
	})
	if owned != nil {
		return *new(M), foundryhttp.InternalError.WithCause(owned)
	}
	if err := ctx.Err(); err != nil {
		return *new(M), err
	}
	if returned != nil {
		return *new(M), returned
	}
	model, present := result.Get()
	if !present {
		return *new(M), resolverAbsent(r, ctx, path)
	}
	return model, nil
}

func resolverAbsent[P, M any](r Resolver[P, M], ctx context.Context, path P) error {
	if r.missing == nil {
		return foundryhttp.NotFound.WithCause(nil)
	}
	var returned error
	if owned := callback.Isolated("HTTP model missing handler", func() error { returned = r.missing(ctx, path); return nil }); owned != nil {
		return foundryhttp.InternalError.WithCause(owned)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if returned == nil {
		return foundryhttp.NotFound.WithCause(nil)
	}
	return returned
}
