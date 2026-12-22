package http

import (
	stdhttp "net/http"
	"reflect"
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/routecontract"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// MiddlewareID is the semantic identity of one middleware declaration. It is
// distinct from route IDs and retained in route inspection metadata.
type MiddlewareID string

type presentationMiddleware = routecontract.PresentationMiddleware

// Middleware is an immutable native HTTP wrapper declaration. Its factory runs
// during assembly, once for each chain that holds it (so once per route for scope
// middleware), and must not start I/O or goroutines. Request handling remains
// synchronous; wrappers must not retain a writer after ServeHTTP ends.
type Middleware struct {
	_          [0]func() // A declaration contains a constructor and cannot be compared.
	id         MiddlewareID
	idempotent bool
	presentationMiddleware
	factory middlewareFactory
}

// Both constructor signatures are stored directly. Only framework middleware
// that selects a strict request path needs the presentation argument.
type middlewareFactory interface {
	build(stdhttp.Handler, bool) (stdhttp.Handler, error)
}

type nativeFactory func(stdhttp.Handler) (stdhttp.Handler, error)

func (f nativeFactory) build(next stdhttp.Handler, _ bool) (stdhttp.Handler, error) {
	return f(next)
}

type presentationFactory func(stdhttp.Handler, bool) (stdhttp.Handler, error)

func (f presentationFactory) build(next stdhttp.Handler, strict bool) (stdhttp.Handler, error) {
	return f(next, strict)
}

// DefineMiddleware accepts a native net/http wrapper and its typed identity.
// The constructor may return a configuration error. It is not invoked until
// ApplyMiddleware or NewRouter assembles the handler chain.
func DefineMiddleware(id MiddlewareID, construct func(stdhttp.Handler) (stdhttp.Handler, error)) Middleware {
	m := Middleware{id: id}
	if construct != nil {
		m.factory = nativeFactory(construct)
	}
	return m
}

func auditedMiddleware(id MiddlewareID, construct func(stdhttp.Handler) (stdhttp.Handler, error)) Middleware {
	m := DefineMiddleware(id, construct)
	m.presentationMiddleware = routecontract.AuditedPresentation()
	return m
}

func validatePresentationMiddleware(operation RouteID, chain []Middleware) error {
	for _, item := range chain {
		if !routecontract.PreservesPresentation(item) {
			return safeerror.NewFault(fault.Invalid, "operation "+string(operation)+": incompatible middleware "+string(item.ID()))
		}
	}
	return nil
}

// ID returns the middleware's declared identifier.
func (m Middleware) ID() MiddlewareID { return m.id }

// Validate requires a semantic identifier and middleware constructor.
func (m Middleware) Validate() error {
	if !identifier.Semantic(string(m.id)) || m.factory == nil {
		return safeerror.NewFault(fault.Invalid, "HTTP middleware requires a semantic ID and constructor")
	}
	return nil
}

const maxMiddlewares = 128

func validateMiddlewares(middlewares []Middleware) error {
	if len(middlewares) > maxMiddlewares {
		return safeerror.NewFault(fault.Invalid, "HTTP middleware chain exceeds its declaration bound")
	}
	seen := make(map[MiddlewareID]bool, len(middlewares))
	for _, item := range middlewares {
		if err := item.Validate(); err != nil {
			return err
		}
		if seen[item.id] {
			return safeerror.NewFault(fault.Duplicate, "HTTP middleware ID is repeated in one chain: "+string(item.id))
		}
		seen[item.id] = true
	}
	return nil
}

func appendMiddlewares(outer, inner []Middleware) ([]Middleware, error) {
	if len(outer) > maxMiddlewares-len(inner) {
		return nil, safeerror.NewFault(fault.Invalid, "HTTP middleware chain exceeds its declaration bound")
	}
	owned := append(slices.Clone(outer), inner...)
	if err := validateMiddlewares(owned); err != nil {
		return nil, err
	}
	return owned, nil
}

func middlewareIDs(middlewares []Middleware) []MiddlewareID {
	if len(middlewares) == 0 {
		return nil
	}
	ids := make([]MiddlewareID, len(middlewares))
	for i, item := range middlewares {
		ids[i] = item.id
	}
	return ids
}

// ApplyMiddleware constructs a chain in declaration order: the first item is
// outermost on the request and last on the response. Constructors run inside-out
// once; no request is started here. Apply this around a Router for global policy,
// including redirects, missing routes and method errors. Route inspection lists
// only route/scope middleware; it does not infer wrappers outside the router.
// The original native ResponseWriter is preserved unless a supplied wrapper
// explicitly replaces it. Optional writer capabilities remain its responsibility.
func ApplyMiddleware(handler stdhttp.Handler, middlewares ...Middleware) (stdhttp.Handler, error) {
	return applyMiddleware(handler, false, middlewares...)
}

func applyMiddleware(handler stdhttp.Handler, strictEndpoint bool, middlewares ...Middleware) (stdhttp.Handler, error) {
	if nilHTTPHandler(handler) {
		return nil, safeerror.NewFault(fault.Invalid, "HTTP middleware requires a handler")
	}
	owned, err := appendMiddlewares(nil, middlewares)
	if err != nil {
		return nil, err
	}
	router, current, err := presentationDispatch(handler)
	if err != nil {
		return nil, err
	}
	if router != nil {
		if err := validatePresentationMiddleware(router.strict.operation, owned); err != nil {
			return nil, err
		}
	}
	if err := validateRequestEdgePolicies(handler, owned); err != nil {
		return nil, err
	}
	protected := requiresIdempotentMiddleware(handler)
	if protected {
		if err := validateIdempotentMiddlewares(owned); err != nil {
			return nil, err
		}
	}
	strict := strictEndpoint || router != nil
	for i := len(owned) - 1; i >= 0; i-- {
		item := owned[i]
		factory := item.factory
		var wrapped stdhttp.Handler
		err := callback.Isolated("HTTP middleware constructor", func() error {
			var err error
			wrapped, err = factory.build(current, strict)
			return err
		})
		if err != nil {
			return nil, safeerror.WrapFailure(fault.Invalid, "HTTP middleware construction failed: "+string(item.id), err)
		}
		if nilHTTPHandler(wrapped) {
			return nil, safeerror.NewFault(fault.Invalid, "HTTP middleware returned an empty handler: "+string(item.id))
		}
		current = wrapped
	}
	if ceiling, inventory := routeBodyCeiling(handler), captureRouteInventory(handler); ceiling > 0 || len(inventory) > 0 || router != nil {
		inner := wrapUploadAdmission(current, selectUpload(handler), router != nil)
		routed := routedHandler{Handler: inner, pools: uploadPools(handler), uploads: selectUpload(handler), ceiling: ceiling, captureInventory: inventory}
		if router != nil {
			routed.Handler = stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
				w = router.presentationWriter(w, r)
				inner.ServeHTTP(w, r)
			})
		}
		if protected {
			routed.Handler = idempotentHTTPHandler{routed.Handler}
		}
		if router != nil {
			return strictRoutedHandler{routedHandler: routed, router: router, continuation: inner}, nil
		}
		return routed, nil
	}
	if protected {
		current = idempotentHTTPHandler{current}
	}
	return current, nil
}

func nilHTTPHandler(handler stdhttp.Handler) bool {
	if handler == nil {
		return true
	}
	value := reflect.ValueOf(handler)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	}
	return false
}
