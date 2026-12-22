package http

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
)

// Preparation receives structurally decoded values and returns query/body values
// for validation. Path identity cannot be replaced. Treat input and all referenced
// data as borrowed and immutable; copy a slice/map before changing its contents.
// Do not perform business writes here. Defaults require Optional wire fields.
type Preparation[P, Q, B any] func(context.Context, Input[P, Q, B]) (Q, B, error)

// RequestAuthorization runs after preparation and before validation, handler
// or model-binding work, as a Laravel FormRequest authorizes before its rules.
// A denied caller never reaches database-backed rules such as Unique or Exists,
// apart from the conditions that the prohibited-input check of a prepared
// endpoint runs (see PrepareEndpoint). It receives structurally decoded, prepared
// input that validation has not yet checked. Return a declared HTTP error to deny
// the request safely.
type RequestAuthorization[P, Q, B any] func(context.Context, Input[P, Q, B]) error

// PrepareEndpoint replaces the optional preparation callback on an independent
// endpoint. An explicitly nil callback is invalid at registration. Prohibited and
// Absent rules also check original input before this callback can transform it.
// That check precedes authorization and runs the When/Unless conditions and
// Provide callbacks that enclose those rules.
func PrepareEndpoint[P, Q, B, R any](e Endpoint[P, Q, B, R], prepare Preparation[P, Q, B]) Endpoint[P, Q, B, R] {
	e.preparation = &prepare
	return e
}

// AuthorizeEndpoint replaces the optional request authorization callback. Use an
// authenticated endpoint's version when authorization needs a concrete actor.
func AuthorizeEndpoint[P, Q, B, R any](e Endpoint[P, Q, B, R], authorize RequestAuthorization[P, Q, B]) Endpoint[P, Q, B, R] {
	e.authorization = &authorize
	return e
}

// endpointAppendAuthorization adds a request authorization stage after any endpoint
// authorization already configured. Both run before validation, in order.
func endpointAppendAuthorization[P, Q, B, R any](e Endpoint[P, Q, B, R], next RequestAuthorization[P, Q, B]) Endpoint[P, Q, B, R] {
	if e.authorization == nil {
		e.authorization = &next
		return e
	}
	first := *e.authorization
	combined := RequestAuthorization[P, Q, B](func(ctx context.Context, in Input[P, Q, B]) error {
		if err := first(ctx, in); err != nil {
			return err
		}
		return next(ctx, in)
	})
	e.authorization = &combined
	return e
}

// Capture returned errors separately: callback containment must never format an
// application error. Cancellation retains callback/resource ownership until exit.
// Hooks run after decoding, so an expired deadline is the server's own budget
// (503), not a slow client. A returned error is authoritative.
func requestHook(ctx context.Context, operation string, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return Unavailable.WithCause(err)
	}
	var returned error
	failure := callback.Isolated(operation, func() error { returned = fn(); return nil })
	if failure != nil {
		return InternalError.WithCause(failure)
	}
	if returned != nil {
		return returned
	}
	if err := ctx.Err(); err != nil {
		return Unavailable.WithCause(err)
	}
	return nil
}
