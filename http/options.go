package http

import (
	"fmt"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// EndpointOption configures a declaration without erasing its request or response types.
type EndpointOption interface{ endpointOption() endpointOptionValue }

// RouteOption is accepted by both route and endpoint constructors.
type RouteOption interface {
	EndpointOption
	routeOption()
}

type optionKind uint8

const (
	optionWithin optionKind = iota
	optionTimeout
	optionBodyLimit
	optionUse
	optionDocumentation
	optionLimits
	optionErrors
	optionTableOperation
	optionDeclarationError
	optionTranslations
)

type endpointOptionValue struct {
	declarationError error
	tableOperation   contract.TableOperationBinding
	kind             optionKind
	scope            Scope
	timeout          time.Duration
	bytes            int64
	middleware       []Middleware
	documentation    RouteDocumentation
	limits           EndpointLimits
	errors           []errorDeclaration
	translations     []ErrorTranslation
}
type routeOptionValue struct{ endpointOptionValue }

func (o endpointOptionValue) endpointOption() endpointOptionValue { return o }
func (routeOptionValue) routeOption()                             {}

// Within snapshots the scope's middleware for application to a route or endpoint.
func Within(scope Scope) RouteOption {
	scope.middlewares = slices.Clone(scope.middlewares)
	return routeOptionValue{endpointOptionValue{kind: optionWithin, scope: scope}}
}

// Timeout declares the route's request timeout.
func Timeout(timeout time.Duration) RouteOption {
	return routeOptionValue{endpointOptionValue{kind: optionTimeout, timeout: timeout}}
}

// BodyLimit replaces the server's MaxBodyBytes for this route. A typed endpoint also
// applies its own payload limit (EndpointLimits.Body, Form, Multipart or Raw, 2 MiB
// by default) and answers 413 above it, so raise that one with Limits as well.
func BodyLimit(bytes int64) RouteOption {
	return routeOptionValue{endpointOptionValue{kind: optionBodyLimit, bytes: bytes}}
}

// Use snapshots middleware to append to a route or endpoint.
func Use(middleware ...Middleware) RouteOption {
	return routeOptionValue{endpointOptionValue{kind: optionUse, middleware: slices.Clone(middleware)}}
}

// Documentation snapshots route documentation for declaration metadata.
func Documentation(documentation RouteDocumentation) RouteOption {
	return routeOptionValue{endpointOptionValue{kind: optionDocumentation, documentation: *documentation.clone()}}
}

// Limits declares the endpoint's decoding, response and validation budgets. The
// server's MaxBodyBytes, or the route's BodyLimit, applies to the request body as
// well and the smaller limit wins, so a larger body needs both options.
func Limits(limits EndpointLimits) EndpointOption {
	return endpointOptionValue{kind: optionLimits, limits: limits}
}

// Errors snapshots application error declarations for addition to an endpoint.
// Example: Errors(SeatUnavailable, RegistryExists).
func Errors(declarations ...ErrorDeclarationOption) EndpointOption {
	values := make([]errorDeclaration, len(declarations))
	for i, declaration := range declarations {
		if nilvalue.Is(declaration) {
			continue
		}
		values[i] = declaration.errorDeclarationOption()
	}
	return endpointOptionValue{kind: optionErrors, errors: values}
}

func configureRouteOption[P any](route Route[P], option endpointOptionValue) Route[P] {
	switch option.kind {
	case optionWithin:
		return routeWithin(route, option.scope)
	case optionTimeout:
		return routeWithTimeout(route, option.timeout)
	case optionBodyLimit:
		return routeWithBodyLimit(route, option.bytes)
	case optionUse:
		return routeWithMiddleware(route, option.middleware...)
	case optionDocumentation:
		return routeWithDocumentation(route, option.documentation)
	}
	return route
}

// ConfigureRoute applies declaration options to a copy of route and retains
// missing-option errors for validation.
func ConfigureRoute[P any](route Route[P], options ...RouteOption) Route[P] {
	for _, option := range options {
		if option == nil {
			if route.err == nil {
				route.err = safeerror.NewFault(fault.Invalid, "route option is missing")
			}
			continue
		}
		route = configureRouteOption(route, option.endpointOption())
	}
	return route
}

// ConfigureEndpoint applies declaration options to a copy of endpoint and retains
// option errors (the first one wins) instead of returning them. They are
// reported by ValidateEndpoint, by the route registration built from the endpoint
// (NewRouter returns it) and by registering the endpoint as a route contribution;
// the call that applies the bad option does not fail.
func ConfigureEndpoint[P, Q, B, R any](endpoint Endpoint[P, Q, B, R], options ...EndpointOption) Endpoint[P, Q, B, R] {
	for _, option := range options {
		if option == nil {
			if endpoint.route.err == nil {
				endpoint.route.err = safeerror.NewFault(fault.Invalid, "endpoint option is missing")
			}
			continue
		}
		setting := option.endpointOption()
		switch setting.kind {
		case optionDeclarationError:
			if endpoint.route.err == nil {
				endpoint.route.err = refusedRoute(endpoint.route.spec, endpoint.route.path.pattern, setting.declarationError)
			}
		case optionTableOperation:
			if endpoint.hasTableOperation {
				if endpoint.route.err == nil {
					endpoint.route.err = safeerror.NewFault(fault.Invalid, "table operation is declared more than once")
				}
			} else {
				endpoint.tableOperation, endpoint.hasTableOperation = setting.tableOperation, true
				binding := setting.tableOperation
				validKind := binding.Kind == contract.TableQuery || binding.Kind == contract.TableTicketExport || binding.Kind == contract.TableFileExport || binding.Kind == contract.TableDownload
				if (!identifier.Semantic(string(binding.Table)) || !validKind || (binding.Kind != contract.TableTicketExport && binding.RequestField != "") || (binding.Kind == contract.TableTicketExport && binding.RequestField == "")) && endpoint.route.err == nil {
					endpoint.route.err = safeerror.NewFault(fault.Invalid, "invalid table operation declaration")
				}
			}
		case optionLimits:
			endpoint.limits = setting.limits
		case optionErrors:
			endpoint.errors = append(slices.Clone(endpoint.errors), setting.errors...)
		case optionTranslations:
			endpoint.translations = appendTranslations(endpoint.translations, setting.translations)
		default:
			endpoint.route = configureRouteOption(endpoint.route, setting)
		}
	}
	return endpoint
}

// bindingOption is the sealed set of declarations that update an authentication
// binding: requirements inside AllOf and actor middleware.
type bindingOption[M any] interface {
	applyGuard(authenticationBinding[M]) authenticationBinding[M]
}

// RequirementOption is the sealed scope/permission subset accepted by AllOf.
type RequirementOption[M any] interface {
	bindingOption[M]
	requirementOption()
}

// ActorOption is the middleware-only subset accepted by ConfigureAuthenticated and
// optional authentication.
type ActorOption[M any] interface {
	bindingOption[M]
	actorOption()
}
type guardOption[M any] struct {
	apply func(authenticationBinding[M]) authenticationBinding[M]
}

func (o guardOption[M]) applyGuard(binding authenticationBinding[M]) authenticationBinding[M] {
	return o.apply(binding)
}

type actorOption[M any] struct{ guardOption[M] }

func (actorOption[M]) actorOption() {}

type requirementOption[M any] struct{ guardOption[M] }

func (requirementOption[M]) requirementOption() {}

// Scopes requires the credential to grant the supplied model-owned access scopes.
// It is a RequirementOption: pass it to AllOf, not directly as an access rule.
// Use it at most once per AllOf (a second use is a duplicate declaration error),
// and with a nonempty set (an empty set is refused when the rule is validated).
// The error is retained by AllOf and reported where the endpoint or route is
// validated or registered, not at this call.
func Scopes[M any](required auth.AccessScopes[M]) RequirementOption[M] {
	return requirementOption[M]{guardOption[M]{apply: func(binding authenticationBinding[M]) authenticationBinding[M] {
		return authenticationWithScopes(binding, required)
	}}}
}

// Permissions snapshots model permissions required by the authentication binding.
// It is a RequirementOption: pass it to AllOf, not directly as an access rule.
// Use it at most once per AllOf (a second use is a duplicate declaration error)
// with between one and auth.MaxRegistrations permissions (none, or more, is refused).
// The error is retained by AllOf and reported where the endpoint or route is
// validated or registered, not at this call.
func Permissions[M any](required ...auth.Permission[M]) RequirementOption[M] {
	required = slices.Clone(required)
	return requirementOption[M]{guardOption[M]{apply: func(binding authenticationBinding[M]) authenticationBinding[M] {
		return authenticationWithPermissions(binding, required...)
	}}}
}

// Holds requires the access scope and the permission of every capability: it is
// exactly Scopes of those scopes together with Permissions of those permissions,
// with the same names, metadata, check order and refusals. It uses the Scopes and
// the Permissions slot of its AllOf, so a second Holds, Scopes or Permissions there
// is the duplicate declaration error; name every capability in one Holds. Use it
// when a rule needs permissions and the scopes of the same names, and Scopes or
// Permissions when it needs only one of them.
//
// Example: http.AllOf(http.Holds(policies.PagesRead, policies.PagesExport))
func Holds[M any](capabilities ...auth.Capability[M]) RequirementOption[M] {
	scopes := make([]auth.AccessScope[M], len(capabilities))
	permissions := make([]auth.Permission[M], len(capabilities))
	var invalid error
	for i, capability := range capabilities {
		scopes[i], permissions[i] = capability.Scope(), capability.Permission()
		if err := scopes[i].Validate(); err != nil && invalid == nil {
			invalid = safeerror.Prefix(fmt.Sprintf("capability %q", string(scopes[i].Name())), err)
		}
	}
	required, err := auth.NewAccessScopes(scopes...)
	if invalid == nil {
		invalid = err
	}
	return requirementOption[M]{guardOption[M]{apply: func(binding authenticationBinding[M]) authenticationBinding[M] {
		if invalid != nil {
			if binding.requirementError == nil {
				binding.requirementError = invalid
			}
			return binding
		}
		return authenticationWithPermissions(authenticationWithScopes(binding, required), permissions...)
	}}}
}

// ActorMiddleware snapshots middleware to run with the resolved authentication actor.
func ActorMiddleware[M any](middleware ...Middleware) ActorOption[M] {
	middleware = slices.Clone(middleware)
	return actorOption[M]{guardOption[M]{apply: func(binding authenticationBinding[M]) authenticationBinding[M] {
		return authenticationWithActorMiddleware(binding, middleware...)
	}}}
}

// ConfigureAuthenticated applies actor options to a copy of endpoint, retaining
// missing-option errors for validation. The access rule is chosen where the
// endpoint is bound; it cannot change here.
//
// Example: http.ConfigureAuthenticated(profile, http.ActorMiddleware[models.User](audit))
func ConfigureAuthenticated[P, Q, B, M, R any](endpoint AuthenticatedEndpoint[P, Q, B, M, R], options ...ActorOption[M]) AuthenticatedEndpoint[P, Q, B, M, R] {
	endpoint.binding = authenticationWithOptions(endpoint.binding, options)
	return endpoint
}

// ConfigureOptional applies actor options to a copy of endpoint, retaining
// missing-option errors for validation.
func ConfigureOptional[P, Q, B, M, R any](endpoint OptionalAuthenticationEndpoint[P, Q, B, M, R], options ...ActorOption[M]) OptionalAuthenticationEndpoint[P, Q, B, M, R] {
	endpoint.required.binding = authenticationWithOptions(endpoint.required.binding, options)
	return endpoint
}

// ConfigureAuthenticatedRoute applies actor options to a copy of route, retaining
// missing-option errors for validation.
func ConfigureAuthenticatedRoute[P, M any](route AuthenticatedRoute[P, M], options ...ActorOption[M]) AuthenticatedRoute[P, M] {
	route.binding = authenticationWithOptions(route.binding, options)
	return route
}

// ConfigureOptionalRoute applies actor options to a copy of route, retaining
// missing-option errors for validation.
func ConfigureOptionalRoute[P, M any](route OptionalAuthenticationRoute[P, M], options ...ActorOption[M]) OptionalAuthenticationRoute[P, M] {
	route.required.binding = authenticationWithOptions(route.required.binding, options)
	return route
}

// SignedOption configures permanent-link acceptance or unsigned query parameters for
// signed declarations.
type SignedOption struct {
	permanent bool
	ignored   []string
	ignore    bool
}

// PermanentLinks permits signed links without expiry in addition to expiring links.
func PermanentLinks() SignedOption { return SignedOption{permanent: true} }

// IgnoredParameters snapshots unauthenticated query parameter names to exclude from
// signature verification and typed query decoding.
func IgnoredParameters(names ...string) SignedOption {
	return SignedOption{ignored: slices.Clone(names), ignore: true}
}

// ConfigureSigned applies permanent-link and ignored-parameter options to a copy of
// endpoint.
func ConfigureSigned[P, Q, B, R any](endpoint SignedEndpoint[P, Q, B, R], options ...SignedOption) SignedEndpoint[P, Q, B, R] {
	for _, option := range options {
		if option.permanent {
			endpoint = signedEndpointWithPermanentLinks(endpoint)
		}
		if option.ignore {
			endpoint = signedEndpointWithIgnoredParameters(endpoint, option.ignored...)
		}
	}
	return endpoint
}

// ConfigureSignedAuthenticated applies signed-link options to a copy of the
// authenticated endpoint.
func ConfigureSignedAuthenticated[P, Q, B, S, R any](endpoint SignedAuthenticatedEndpoint[P, Q, B, S, R], options ...SignedOption) SignedAuthenticatedEndpoint[P, Q, B, S, R] {
	for _, option := range options {
		if option.permanent {
			endpoint = signedAuthenticatedEndpointWithPermanentLinks(endpoint)
		}
		if option.ignore {
			endpoint = signedAuthenticatedEndpointWithIgnoredParameters(endpoint, option.ignored...)
		}
	}
	return endpoint
}

// ConfigureSignedRoute applies permanent-link and ignored-parameter options to a copy
// of route.
func ConfigureSignedRoute[P any](route SignedRoute[P], options ...SignedOption) SignedRoute[P] {
	for _, option := range options {
		if option.permanent {
			route = signedRouteWithPermanentLinks(route)
		}
		if option.ignore {
			route = signedRouteWithIgnoredParameters(route, option.ignored...)
		}
	}
	return route
}

// ConfigureSignedAuthenticatedRoute applies signed-link options to a copy of the
// authenticated raw route.
func ConfigureSignedAuthenticatedRoute[P, S any](route SignedAuthenticatedRoute[P, S], options ...SignedOption) SignedAuthenticatedRoute[P, S] {
	for _, option := range options {
		if option.permanent {
			route = signedAuthenticatedRouteWithPermanentLinks(route)
		}
		if option.ignore {
			route = signedAuthenticatedRouteWithIgnoredParameters(route, option.ignored...)
		}
	}
	return route
}

// AuthenticatedEndpointID returns the endpoint's route identifier.
func AuthenticatedEndpointID[P, Q, B, M, R any](endpoint AuthenticatedEndpoint[P, Q, B, M, R]) RouteID {
	return EndpointID(endpoint.endpoint)
}

// AuthenticatedEndpointMethod returns the endpoint's HTTP method.
func AuthenticatedEndpointMethod[P, Q, B, M, R any](endpoint AuthenticatedEndpoint[P, Q, B, M, R]) Method {
	return EndpointMethod(endpoint.endpoint)
}

// AuthenticatedEndpointPattern returns the endpoint's path template.
func AuthenticatedEndpointPattern[P, Q, B, M, R any](endpoint AuthenticatedEndpoint[P, Q, B, M, R]) string {
	return EndpointPattern(endpoint.endpoint)
}

// OptionalEndpointID returns the endpoint's route identifier.
func OptionalEndpointID[P, Q, B, M, R any](endpoint OptionalAuthenticationEndpoint[P, Q, B, M, R]) RouteID {
	return EndpointID(endpoint.required.endpoint)
}

// OptionalEndpointMethod returns the endpoint's HTTP method.
func OptionalEndpointMethod[P, Q, B, M, R any](endpoint OptionalAuthenticationEndpoint[P, Q, B, M, R]) Method {
	return EndpointMethod(endpoint.required.endpoint)
}

// OptionalEndpointPattern returns the endpoint's path template.
func OptionalEndpointPattern[P, Q, B, M, R any](endpoint OptionalAuthenticationEndpoint[P, Q, B, M, R]) string {
	return EndpointPattern(endpoint.required.endpoint)
}
