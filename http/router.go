package http

import (
	"cmp"
	"context"
	"maps"
	stdhttp "net/http"
	"net/url"
	"slices"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/routecontract"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Router is an immutable, concurrency-safe native net/http handler. All route
// validation completes before it is returned; startup never partially registers
// into a shared/global ServeMux. Registration order does not resolve ambiguity.
type Router struct {
	strict         *routerPresentation
	uploads        map[string]uploadRoute
	places         uploadPlaces
	spas           []*spaFallback
	fallbacks      []*routeFallback
	mux            *stdhttp.ServeMux
	routes         []RouteInfo
	endpoints      map[RouteID]func() EndpointInfo
	idempotent     bool // one of endpoints declares idempotency
	errors         []ErrorDefinition
	errorDetails   map[ErrorCode]*errorDetails
	ticketPatterns map[string]bool
	// bodyCeiling is the largest declared route body limit; see BodyLimit.
	bodyCeiling int64
}

func (r *Router) captureRoutes() []RouteInfo { return r.routes }

// matchedRoute is the immutable per-route state published to a matched
// request. It is built once at registration, so matching allocates no metadata.
type matchedRoute struct {
	info           RouteInfo
	errors         []ErrorDefinition
	errorDetails   map[ErrorCode]*errorDetails
	responseLimits contract.JSONLimits
	typed          bool
	budget         routeBudget
}

// matchedContext publishes a matched route to the request: its observation
// label, MatchedRoute metadata and audit attribution (never the raw URL).
func matchedContext(ctx context.Context, state *matchedRoute) context.Context {
	if scope := requestScopeFrom(ctx); scope != nil && scope.observation != nil {
		scope.observation.route.Store(state)
	}
	ctx = context.WithValue(ctx, matchedRouteKey{}, state)
	if attributed, err := attribution.WithRoute(ctx, attribution.Route{Method: string(state.info.Method), Name: string(state.info.ID)}); err == nil {
		ctx = attributed
	}
	return ctx
}

// NewRouter rejects duplicate IDs, invalid bindings and ambiguous native routing
// patterns. It performs no I/O. The same result can be passed to HTTP Module or
// Prepare, or used directly by net/http testing tools.
func NewRouter(registrations ...RouteRegistration) (*Router, error) {
	if !nativeRoutingAvailable() {
		return nil, safeerror.NewFault(fault.Invalid, "Foundry routing requires modern net/http ServeMux behavior")
	}
	router := &Router{uploads: make(map[string]uploadRoute), errorDetails: make(map[ErrorCode]*errorDetails), mux: stdhttp.NewServeMux(), endpoints: make(map[RouteID]func() EndpointInfo), ticketPatterns: make(map[string]bool)}
	ids := make(map[RouteID]bool, len(registrations))
	errorCatalog := routeErrorCatalogue{definitions: make(map[ErrorCode]ErrorDefinition)}
	for _, definition := range ErrorDefinitions() {
		errorCatalog.definitions[definition.Code] = definition
	}
	var bodyPool errorBodyPool
	for _, reg := range registrations {
		if reg.policy != nil {
			errorCatalog.bounded = true
			break
		}
	}
	for _, registration := range registrations {
		if registration.err != nil {
			return nil, registration.err
		}
		if registration.handler == nil {
			return nil, safeerror.NewFault(fault.Invalid, "empty route registration")
		}
		if ids[registration.info.ID] {
			return nil, safeerror.NewFault(fault.Duplicate, "route ID is already registered: "+string(registration.info.ID))
		}
		ids[registration.info.ID] = true
		refused := func(err error) (*Router, error) {
			return nil, routecontract.Refused(string(registration.info.Method), registration.info.Path, string(registration.info.ID), err)
		}
		presentation, err := bodyPool.prepare(registration, errorCatalog)
		if err != nil {
			return refused(err)
		}
		if presentation != nil {
			if err := validatePresentationMiddleware(registration.info.ID, registration.middlewares); err != nil {
				return refused(err)
			}
		}
		handler, err := applyMiddleware(registration.handler, presentation != nil, registration.middlewares...)
		if err != nil {
			return refused(err)
		}
		info := registration.info.clone()
		declaredErrors := slices.Clone(registration.errors)
		for _, definition := range declaredErrors {
			if presentation == nil {
				if err := errorCatalog.register(definition); err != nil {
					return refused(err)
				}
			}
			if details := registration.errorDetails[definition.Code]; details != nil {
				if prior := router.errorDetails[definition.Code]; prior != nil && prior.fingerprint != details.fingerprint {
					return refused(safeerror.NewFault(fault.Conflict, "HTTP error code has conflicting details schemas"))
				}
				router.errorDetails[definition.Code] = details
			}
		}
		state := &matchedRoute{errorDetails: maps.Clone(registration.errorDetails), responseLimits: registration.responseLimits, info: info, errors: declaredErrors, typed: registration.endpoint != nil || info.plainSocket != nil, budget: routeBudget{timeout: info.Timeout, bodyBytes: info.MaxBodyBytes}}
		router.bodyCeiling = max(router.bodyCeiling, info.MaxBodyBytes)
		handoff := registration.handoff
		matched := stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, request *stdhttp.Request) {
			// The native mux received the router's fallback probe. A matched
			// route continues with the original writer and its capabilities.
			if probe, ok := w.(*routingResponse); ok {
				probe.matched = true
				w = probe.native
			}
			// A more specific owner answers outside this route, as an unmatched
			// request would reach it: no route state, budget or middleware.
			if handoff != nil && handoff(w, request) {
				return
			}
			if info.Authentication != nil && info.Authentication.Credential.Kind == TicketCredentialKind {
				w = ticketPrivacyResponse(w)
				request = request.WithContext(withConsumedQueryParameter(request.Context(), ticketParameter))
				if request.Method == stdhttp.MethodHead {
					w.Header().Set("Allow", stdhttp.MethodGet)
					writeRoutingError(w, request, MethodNotAllowed)
					return
				}
			}
			var kernel *requestBudget
			if scope := requestScopeFrom(request.Context()); scope != nil {
				kernel = scope.budget
			}
			ctx, release := state.budget.context(matchedContext(request.Context(), state), w, kernel)
			defer release()
			// Wrappers outside the router observe this route's effective
			// context, not the kernel deadline it may have replaced.
			defer publishRoute(ctx)()
			request = request.WithContext(ctx)
			if !state.budget.body(w, request, kernel) {
				return
			}
			handler.ServeHTTP(w, request)
		})
		if err := callback.Invoke("HTTP route registration", func() error {
			var h stdhttp.Handler = matched
			if presentation != nil {
				h = strictRouteHandler{matched, presentation}
				if router.strict == nil {
					router.strict = &routerPresentation{operation: info.ID}
				}
			}
			router.mux.Handle(registration.pattern, h)
			return nil
		}); err != nil {
			return nil, safeerror.WrapFault(fault.Conflict, "route conflicts with an existing pattern: "+string(registration.info.ID), err)
		}
		if registration.upload.pool != nil {
			router.uploads[registration.pattern] = registration.upload
			if presentation != nil {
				if router.strict.uploads == nil {
					router.strict.uploads = make(map[string]bool)
				}
				router.strict.uploads[registration.pattern] = true
			}
			if !slices.Contains(router.places.pools, registration.upload.pool) {
				router.places.pools = append(router.places.pools, registration.upload.pool)
			}
		}
		if directory := registration.directory; directory != nil && !slices.Contains(router.places.directories, *directory) {
			router.places.directories = append(router.places.directories, *directory)
		}
		if info.Authentication != nil && info.Authentication.Credential.Kind == TicketCredentialKind {
			router.ticketPatterns[registration.pattern] = true
		}
		router.routes = append(router.routes, registration.info.clone())
		if registration.endpoint != nil {
			router.endpoints[registration.info.ID] = registration.endpoint
			router.idempotent = router.idempotent || registration.idempotent
		}
	}
	slices.SortFunc(router.routes, func(a, b RouteInfo) int { return cmp.Compare(a.ID, b.ID) })
	for _, definition := range errorCatalog.definitions {
		router.errors = append(router.errors, definition)
	}
	slices.SortFunc(router.errors, func(a, b ErrorDefinition) int { return cmp.Compare(a.Code, b.Code) })
	return router, nil
}

// Routes returns deterministic snapshots ordered by semantic route ID.
func (r *Router) Routes() []RouteInfo {
	if r == nil {
		return nil
	}
	result := make([]RouteInfo, len(r.routes))
	for i, info := range r.routes {
		result[i] = info.clone()
	}
	return result
}

// ServeHTTP dispatches registered routes, rejects ambiguous encoded paths and applies
// framework errors and configured fallbacks to unmatched requests.
func (r *Router) ServeHTTP(w stdhttp.ResponseWriter, request *stdhttp.Request) {
	if r != nil && r.strict != nil {
		w = r.presentationWriter(w, request)
	}
	r.serveSelected(w, request)
}

func (r *Router) serveSelected(w stdhttp.ResponseWriter, request *stdhttp.Request) {
	admitted, release, err := beginUpload(request, r.uploadRoute)
	if err != nil {
		rejectUpload(w, request, err, r != nil && r.strict != nil)
		return
	}
	defer release()
	request = admitted

	protectTicket := false
	if r != nil && r.mux != nil && len(r.ticketPatterns) != 0 && request.URL != nil {
		for range ticketQueryValues(request.URL.RawQuery) {
			// Handler returns the destination pattern for native redirects.
			// Use GET to identify route ownership independently of the method
			// that may cause the mux to produce a routing error.
			probe := request.Clone(request.Context())
			probe.Method = stdhttp.MethodGet
			_, pattern := r.mux.Handler(probe)
			protectTicket = r.ticketPatterns[pattern]
			break
		}
	}
	writeError := func(err error) {
		if protectTicket {
			w = ticketPrivacyResponse(w)
		}
		writeRoutingError(w, request, err)
	}
	if r == nil || r.mux == nil {
		writeError(Unavailable)
		return
	}
	if ambiguousEncodedPath(request.URL.EscapedPath()) {
		writeError(BadRequest)
		return
	}
	// Dispatch through the mux. A registered route unwraps this probe and uses the
	// original writer. Otherwise the native fallback retains its method
	// matching/Allow source of truth: 404 and 405 become Foundry's shared error,
	// and redirects to ticket routes are suppressed when carrying a ticket.
	if len(r.spas) != 0 {
		request = request.WithContext(context.WithValue(request.Context(), spaRoutesKey{}, r.spas))
	}
	probe := &routingResponse{native: w, protectTicket: protectTicket}
	r.mux.ServeHTTP(probe, request)
	if probe.matched || probe.passthrough {
		return
	}
	switch probe.status {
	case stdhttp.StatusNotFound:
		if r.serveFallback(w, request) {
			return
		}
		writeError(NotFound)
	case stdhttp.StatusMethodNotAllowed:
		w.Header().Set("Allow", probe.header.Get("Allow"))
		writeError(MethodNotAllowed)
	default:
		writeError(NotFound)
	}
}

func writeRoutingError(w stdhttp.ResponseWriter, r *stdhttp.Request, err error) {
	if writeErr := WriteError(w, r, err); writeErr != nil {
		logRouteFailure(r, "HTTP routing error response failed", writeErr)
		panic(stdhttp.ErrAbortHandler)
	}
}

// routingResponse receives only the native mux's own fallback responses. A
// matched route replaces it with the original writer before any application
// code runs. Missing-route and method errors are held for Foundry's shared error;
// canonical redirects are also held when they would expose a ticket query.
type routingResponse struct {
	native        stdhttp.ResponseWriter
	header        stdhttp.Header
	status        int
	matched       bool
	passthrough   bool
	protectTicket bool
}

// Header returns staged fallback headers, or the native headers after passthrough
// begins.
func (r *routingResponse) Header() stdhttp.Header {
	if r.passthrough {
		return r.native.Header()
	}
	if r.header == nil {
		r.header = make(stdhttp.Header)
	}
	return r.header
}

// WriteHeader captures native errors and protected redirects. Other statuses
// and staged headers pass through.
func (r *routingResponse) WriteHeader(status int) {
	if r.status != 0 {
		return
	}
	r.status = status
	if status == stdhttp.StatusNotFound || status == stdhttp.StatusMethodNotAllowed || (r.protectTicket && status >= 300 && status < 400) {
		return
	}
	r.passthrough = true
	if r.protectTicket {
		r.native = ticketPrivacyResponse(r.native)
	}
	header := r.native.Header()
	for name, values := range r.header {
		header[name] = values
	}
	r.native.WriteHeader(status)
}

// Write suppresses unmatched native fallback bodies and forwards passthrough bodies.
func (r *routingResponse) Write(body []byte) (int, error) {
	if r.status == 0 {
		r.WriteHeader(stdhttp.StatusOK)
	}
	if !r.passthrough {
		return len(body), nil
	}
	return r.native.Write(body)
}

func (r *Router) routeBodyCeiling() int64 {
	if r == nil {
		return 0
	}
	return r.bodyCeiling
}

func nativeRoutingAvailable() bool {
	// GODEBUG=httpmuxgo121=1 disables method and wildcard support even on a new
	// Go SDK. Detect it before accepting registrations that would never match.
	mux := stdhttp.NewServeMux()
	mux.HandleFunc("GET /{foundry_probe}", func(stdhttp.ResponseWriter, *stdhttp.Request) {})
	_, pattern := mux.Handler(&stdhttp.Request{Method: stdhttp.MethodGet, URL: &url.URL{Path: "/probe"}})
	return pattern != ""
}
