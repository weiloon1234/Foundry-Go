package modelbinding

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/routecontract"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Input preserves the original typed transport request alongside its loaded
// model. The model is available to domain code, never added to the wire schema.
type Input[P, Q, B, M any] struct {
	Request foundryhttp.Input[P, Q, B]
	Model   M
}

// Transport is the endpoint capability used by the binding adapter. Ordinary
// ForBinding and ForSignedBinding construct it, preserving signature checks and
// all existing middleware, decoding, validation, errors and response contracts.
type Transport[P, Q, B, R any] interface {
	// Validate checks the binding transport declaration.
	Validate() error
	// Description returns the endpoint's contract metadata.
	Description() (foundryhttp.EndpointInfo, error)
	// HandleBound registers the typed request's model-binding stage.
	HandleBound(foundryhttp.Binding[P, Q, B, R]) foundryhttp.RouteRegistration
}

// Endpoint binds one concrete model to a transport declaration. Configure the
// original endpoint before Bind; use it for typed URL generation as usual.
type Endpoint[P, Q, B, M, R any] struct {
	transport     Transport[P, Q, B, R]
	resolver      Resolver[P, M]
	authorization *func(context.Context, Input[P, Q, B, M]) error
}

// Bind composes model resolution with a transport. Framework endpoints resolve
// the model (and apply AuthorizeResource) at their binding stage: after request
// authorization, before validation. A missing model is therefore 404 and a
// resource denial 403 before body validation reports 422, and the resolved model
// reaches the handler without a second lookup. Custom transports implement this
// stage explicitly, or opt into http.AfterValidation to resolve before their
// handler. No database I/O occurs during construction/registration.
func Bind[P, Q, B, M, R any](transport Transport[P, Q, B, R], resolver Resolver[P, M]) Endpoint[P, Q, B, M, R] {
	return Endpoint[P, Q, B, M, R]{transport: transport, resolver: resolver}
}

// ValidateEndpoint checks the transport, resolver and any resource-authorization
// callback.
func ValidateEndpoint[P, Q, B, M, R any](e Endpoint[P, Q, B, M, R]) error {
	if err := validateTransport(e.transport); err != nil {
		return err
	}
	return refused(e.transport.Description, validateBinding(e.resolver, e.authorization != nil && *e.authorization == nil))
}

func validateBinding[P, M any](resolver Resolver[P, M], authorizationMissing bool) error {
	if authorizationMissing {
		return safeerror.NewFault(fault.Invalid, "resource authorization callback is missing")
	}
	return ValidateResolver(resolver)
}

// refused names the route of a valid transport. It asks for the description, because a
// transport of an application need not refuse a missing binding.
func refused(describe func() (foundryhttp.EndpointInfo, error), err error) error {
	if err == nil {
		return nil
	}
	info, _ := describe()
	return routecontract.Refused(string(info.Route.Method), info.Route.Path, string(info.Route.ID), err)
}

// DescribeEndpoint retains transport metadata without treating the stored model as
// a public request or response DTO. Model lookup does not change wire types.
func DescribeEndpoint[P, Q, B, M, R any](e Endpoint[P, Q, B, M, R]) (foundryhttp.EndpointInfo, error) {
	if err := ValidateEndpoint(e); err != nil {
		return foundryhttp.EndpointInfo{}, err
	}
	return e.transport.Description()
}

// Handle requires the declared model, path/query/body and response types.
// The resolver runs once per accepted request. It does not start a transaction
// or cache a model across requests; the handler owns business transactions.
func (e Endpoint[P, Q, B, M, R]) Handle(handler func(context.Context, Input[P, Q, B, M]) (R, error)) foundryhttp.RouteRegistration {
	if err := ValidateEndpoint(e); err != nil {
		return foundryhttp.InvalidRouteRegistration(err)
	}
	if handler == nil {
		return foundryhttp.InvalidRouteRegistration(refused(e.transport.Description, safeerror.NewFault(fault.Invalid, "model binding requires a handler")))
	}
	resolve := func(ctx context.Context, in foundryhttp.Input[P, Q, B]) (Input[P, Q, B, M], error) {
		bound, err := resolveInput(ctx, e.resolver, in)
		if err != nil {
			return Input[P, Q, B, M]{}, err
		}
		if e.authorization != nil {
			if err := authorizeResource(ctx, func() error { return (*e.authorization)(ctx, bound) }); err != nil {
				return Input[P, Q, B, M]{}, err
			}
		}
		return bound, nil
	}
	return e.transport.HandleBound(func(ctx context.Context, in foundryhttp.Input[P, Q, B]) (foundryhttp.Handler[P, Q, B, R], error) {
		bound, err := resolve(ctx, in)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, in foundryhttp.Input[P, Q, B]) (R, error) {
			return handler(ctx, Input[P, Q, B, M]{Request: in, Model: bound.Model})
		}, nil
	})
}

func validateTransport(transport interface{ Validate() error }) error {
	if nilvalue.Is(transport) {
		return safeerror.NewFault(fault.Invalid, "model binding requires an endpoint")
	}
	return validateEndpointDeclaration(transport.Validate)
}

func validateEndpointDeclaration(validate func() error) error {
	return callback.Isolated("validate model-bound endpoint", validate)
}

// resolveInput runs after registration validated the resolver declaration.
func resolveInput[P, Q, B, M any](ctx context.Context, resolver Resolver[P, M], in foundryhttp.Input[P, Q, B]) (Input[P, Q, B, M], error) {
	model, err := resolverResolve(resolver, ctx, in.Path)
	if err != nil {
		return Input[P, Q, B, M]{}, err
	}
	if err := ctx.Err(); err != nil {
		return Input[P, Q, B, M]{}, err
	}
	return Input[P, Q, B, M]{Request: in, Model: model}, nil
}
