package http

import (
	"io"
	stdhttp "net/http"
	"reflect"
	"slices"
	"strconv"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Only routers with a policy retain the operation used in assembly diagnostics
// and the strict upload patterns that require an exact mux match.
type routerPresentation struct {
	operation RouteID
	uploads   map[string]bool
}

type preparedErrorPresentation struct {
	bodies     map[ErrorCode][]byte
	direct     []ErrorDefinition
	noStore    bool
	cache      string
	pinHeaders func(stdhttp.ResponseWriter)
}

type preparedErrorKey struct {
	shape contract.TypeID
	code  ErrorCode
}

type preparedErrorBody struct {
	data   []byte
	limits contract.JSONLimits
}

// The bytes are immutable. An encoding that passed tighter structural limits
// proves the same body fits here, provided its byte length fits this operation.
func (b preparedErrorBody) fits(l contract.JSONLimits) bool {
	return b.data != nil && len(b.data) <= l.Bytes && b.limits.Depth <= l.Depth &&
		b.limits.Nodes <= l.Nodes && b.limits.Steps <= l.Steps && b.limits.Issues <= l.Issues
}

type errorBodyPool struct {
	shapes map[contract.TypeID]contract.Schema
	bodies map[preparedErrorKey]preparedErrorBody
	bytes  int
}

type routeErrorCatalogue struct {
	definitions map[ErrorCode]ErrorDefinition
	bounded     bool
}

func (c routeErrorCatalogue) register(d ErrorDefinition) error {
	if prior, ok := c.definitions[d.Code]; ok {
		if prior != d {
			return safeerror.NewFault(fault.Conflict, "HTTP error code has conflicting declarations")
		}
	} else if c.bounded && len(c.definitions) >= contractmeta.MaxDeclarations {
		return safeerror.NewFault(fault.Invalid, "HTTP error catalogue is too large")
	}
	c.definitions[d.Code] = d
	return nil
}

func (pool *errorBodyPool) prepare(r RouteRegistration, catalogue routeErrorCatalogue) (*preparedErrorPresentation, error) {
	p := r.policy
	if p == nil {
		if r.noStore {
			return nil, safeerror.NewFault(fault.Invalid, "operation "+string(r.info.ID)+": WithNoStore requires an error policy")
		}
		return nil, nil
	}
	if r.endpoint == nil || r.info.Raw {
		return nil, safeerror.NewFault(fault.Invalid, "route "+string(r.info.ID)+": raw routes cannot use an error policy; register this route in a scope without WithErrorPolicy")
	}
	if len(r.errorDetails) != 0 {
		return nil, safeerror.NewFault(fault.Invalid, "HTTP error policies require typed endpoints without error details")
	}
	if len(r.errors) > contractmeta.MaxDeclarations {
		return nil, safeerror.NewFault(fault.Invalid, "HTTP error catalogue is too large")
	}
	idempotent := r.contract.idempotency.Version != 0
	info := p.inspection(idempotent, r.noStore)
	for _, defs := range [][]ErrorDefinition{applicableFailureDefinitions(idempotent), info.Targets, r.errors} {
		for _, d := range defs {
			if err := catalogue.register(d); err != nil {
				return nil, err
			}
		}
	}
	variants, err := normalizeErrorVariants(info.Shape, info.Map, r.errors, catalogue.definitions, idempotent, r.responseLimits, r.noStore)
	if err != nil {
		return nil, safeerror.WrapFault(fault.Invalid, "operation "+string(r.info.ID)+": "+err.Error(), err)
	}
	// Type IDs use the public contract name. Distinct Go declarations can
	// share that name, so establish shape identity before reusing any bytes.
	if prior, ok := pool.shapes[p.shape]; ok {
		if !reflect.DeepEqual(prior, info.Shape) {
			return nil, safeerror.NewFault(fault.Conflict, "HTTP error shape has conflicting representations")
		}
	} else {
		if pool.shapes == nil {
			pool.shapes = make(map[contract.TypeID]contract.Schema)
		}
		pool.shapes[p.shape] = info.Shape
	}
	selected := &preparedErrorPresentation{noStore: r.noStore, direct: r.errors, bodies: make(map[ErrorCode][]byte)}
	if auth := r.info.Authentication; auth != nil && auth.Credential.Kind == TicketCredentialKind {
		selected.pinHeaders = pinTicketHeaders
	}
	if r.noStore {
		compiled, err := (CachePolicy{NoStore: true}).compile()
		if err != nil {
			return nil, err
		}
		selected.cache = compiled.value
	}
	for _, variant := range variants.Variants {
		key := preparedErrorKey{p.shape, variant.Code}
		body := pool.bodies[key]
		if limits := r.responseLimits; !body.fits(limits) {
			if body.data == nil {
				limits.Bytes = min(limits.Bytes, contractmeta.MaxDocumentBytes-pool.bytes)
			}
			encoded, err := p.encode(variant.Code, limits)
			if err != nil {
				return nil, safeerror.WrapFault(fault.Invalid, "operation "+string(r.info.ID)+": error body exceeds its response or router budget", err)
			}
			if body.data == nil {
				body.data = encoded
				if pool.bodies == nil {
					pool.bodies = make(map[preparedErrorKey]preparedErrorBody)
				}
				pool.bytes += len(encoded)
			} else if !slices.Equal(body.data, encoded) {
				return nil, safeerror.NewFault(fault.Conflict, "HTTP error shape has conflicting representations")
			}
			body.limits = limits
			pool.bodies[key] = body
		}
		for _, producer := range variant.Producers {
			selected.bodies[producer.Source] = body.data
		}
	}
	return selected, nil
}

type strictRouteHandler struct {
	stdhttp.Handler
	presentation *preparedErrorPresentation
}

// Presentation is a capability of the selected response writer. A request
// context can be passed to another handler without lending it this response.
func writerPresentation(w stdhttp.ResponseWriter) *strictResponse {
	if owner, ok := w.(interface{ responsePresentation() *strictResponse }); ok {
		return owner.responsePresentation()
	}
	return nil
}

func (r *Router) presentationRouter() *Router {
	if r == nil || r.strict == nil {
		return nil
	}
	return r
}

type strictRoutedHandler struct {
	routedHandler
	router       *Router
	continuation stdhttp.Handler
	idempotent   bool
}

func (h strictRoutedHandler) presentationRouter() *Router { return h.router }
func (h strictRoutedHandler) requiresIdempotentMiddleware() bool {
	return h.idempotent
}

// A continuation retains the router metadata that middleware constructors inspect.
type routerContinuation struct{ *Router }

// ServeHTTP continues a request that the outer framework entry already selected.
func (c routerContinuation) ServeHTTP(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	c.serveSelected(w, r)
}

// Only framework assembly uses the continuation. A public ServeHTTP call always
// starts a new dispatch, even if its request inherits a handler's context.
func presentationDispatch(handler stdhttp.Handler) (*Router, stdhttp.Handler, error) {
	source, ok := handler.(interface{ presentationRouter() *Router })
	if !ok {
		return nil, handler, nil
	}
	router := source.presentationRouter()
	if router == nil {
		return nil, handler, nil
	}
	switch h := handler.(type) {
	case *Router:
		return router, routerContinuation{h}, nil
	case strictRoutedHandler:
		return router, h.continuation, nil
	default:
		return nil, nil, safeerror.NewFault(fault.Invalid, "operation "+string(router.strict.operation)+": register the *Router itself so its error presentation wraps the middleware")
	}
}

func (r *Router) selectPresentation(req *stdhttp.Request) *preparedErrorPresentation {
	if r == nil || r.strict == nil || req.URL == nil || ambiguousEncodedPath(req.URL.EscapedPath()) {
		return nil
	}
	handler, _ := r.mux.Handler(req)
	if selected, ok := handler.(strictRouteHandler); ok {
		return selected.presentation
	}
	return nil
}

func (r *Router) presentationWriter(w stdhttp.ResponseWriter, req *stdhttp.Request) stdhttp.ResponseWriter {
	p := r.selectPresentation(req)
	if p == nil {
		return w
	}
	x := &strictResponse{preparedErrorPresentation: p, observedResponse: &observedResponse{native: w, pinHeaders: p.pinHeaders}}
	if p.pinHeaders != nil {
		defer abortWriterPanic()
		x.protectHeaders()
	}
	if p.noStore {
		x.Header().Set("Cache-Control", p.cache)
	}
	return responseCapabilities(x)
}

// writeBody sends the prepared representation once, including only headers on HEAD.
func (p *preparedErrorPresentation) writeBody(w stdhttp.ResponseWriter, req *stdhttp.Request, status int, code ErrorCode) error {
	body := p.bodies[code]
	if body == nil {
		status, body = stdhttp.StatusInternalServerError, p.bodies[InternalError]
	}
	w.WriteHeader(status)
	if req.Method == stdhttp.MethodHead {
		return nil
	}
	n, err := w.Write(body)
	if err == nil && n != len(body) {
		err = io.ErrShortWrite
	}
	if err != nil {
		failure := safeerror.WrapFault(fault.Internal, "HTTP error response could not be written", err)
		note, frames, _ := safeerror.FaultDiagnostic(failure)
		recordRequestDiagnostic(req.Context(), fault.Diagnostic{Faults: []fault.Note{note}, Frames: frames})
		return failure
	}
	return nil
}

func (p *preparedErrorPresentation) reject(w stdhttp.ResponseWriter, r *stdhttp.Request, code ErrorCode) {
	defer abortWriterPanic()
	header := w.Header()
	if p.pinHeaders != nil {
		p.pinHeaders(w)
	}
	clearResponseRepresentation(header)
	header.Set("Content-Type", "application/json")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	if code == InternalError {
		// A preparation failure flushes before reporting. Its complete body
		// can be consumed while the synchronous logger is still running.
		header.Set("Content-Length", strconv.Itoa(len(p.bodies[code])))
	}
	source, _ := code.definition()
	if err := p.writeBody(w, r, source.Status, code); err != nil {
		panic(stdhttp.ErrAbortHandler)
	}
}
