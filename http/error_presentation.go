package http

import (
	"context"
	"io"
	stdhttp "net/http"
	"slices"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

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

type errorBodyPool struct {
	bodies map[preparedErrorKey][]byte
	bytes  int
}

func (pool *errorBodyPool) prepare(r RouteRegistration, catalogue map[ErrorCode]ErrorDefinition) (*preparedErrorPresentation, error) {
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
	if len(r.errors) > contractmeta.MaxDeclarations || len(catalogue) > contractmeta.MaxDeclarations {
		return nil, safeerror.NewFault(fault.Invalid, "HTTP error catalogue is too large")
	}
	idempotent := r.contract.idempotency.Version != 0
	info := p.inspection(idempotent, r.noStore)
	register := func(d ErrorDefinition) error {
		if prior, ok := catalogue[d.Code]; ok {
			if prior != d {
				return safeerror.NewFault(fault.Conflict, "HTTP error code has conflicting declarations")
			}
		} else if len(catalogue) >= contractmeta.MaxDeclarations {
			return safeerror.NewFault(fault.Invalid, "HTTP error catalogue is too large")
		}
		catalogue[d.Code] = d
		return nil
	}
	for _, defs := range [][]ErrorDefinition{applicableFailureDefinitions(idempotent), info.Targets, r.errors} {
		for _, d := range defs {
			if err := register(d); err != nil {
				return nil, err
			}
		}
	}
	variants, err := NormalizeErrorPresentation(info.Shape, info.Map, r.errors, catalogue, idempotent, r.responseLimits, r.noStore)
	if err != nil {
		return nil, safeerror.WrapFault(fault.Invalid, "operation "+string(r.info.ID)+": "+err.Error(), err)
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
		limits := r.responseLimits
		if body == nil {
			limits.Bytes = min(limits.Bytes, contractmeta.MaxDocumentBytes-pool.bytes)
		}
		encoded, err := p.encode(variant.Code, limits)
		if err != nil {
			return nil, safeerror.WrapFault(fault.Invalid, "operation "+string(r.info.ID)+": error body exceeds its response or router budget", err)
		}
		if body == nil {
			body = encoded
			if pool.bodies == nil {
				pool.bodies = make(map[preparedErrorKey][]byte)
			}
			pool.bodies[key] = body
			pool.bytes += len(body)
		} else if !slices.Equal(body, encoded) {
			return nil, safeerror.NewFault(fault.Conflict, "HTTP error shape has conflicting representations")
		}
		for _, producer := range variant.Producers {
			selected.bodies[producer.Source] = body
		}
	}
	return selected, nil
}

type strictRouteHandler struct {
	stdhttp.Handler
	presentation *preparedErrorPresentation
}

type presentationKey struct{}

func selectedPresentation(ctx context.Context) *strictResponse {
	p, _ := ctx.Value(presentationKey{}).(*strictResponse)
	return p
}

func (r *Router) presentationRouter() *Router {
	if r == nil || r.strictOperation == "" {
		return nil
	}
	return r
}
func (h routedHandler) presentationRouter() *Router { return h.strictRouter }

func routerForPresentation(handler stdhttp.Handler) *Router {
	if source, ok := handler.(interface{ presentationRouter() *Router }); ok {
		return source.presentationRouter()
	}
	return nil
}

func (r *Router) selectPresentation(req *stdhttp.Request) *preparedErrorPresentation {
	if r == nil || r.strictOperation == "" || req.URL == nil || ambiguousEncodedPath(req.URL.EscapedPath()) {
		return nil
	}
	handler, _ := r.mux.Handler(req)
	if selected, ok := handler.(strictRouteHandler); ok {
		return selected.presentation
	}
	return nil
}

func (r *Router) withPresentation(w stdhttp.ResponseWriter, req *stdhttp.Request) (stdhttp.ResponseWriter, *stdhttp.Request) {
	if r == nil || r.strictOperation == "" || selectedPresentation(req.Context()) != nil {
		return w, req
	}
	p := r.selectPresentation(req)
	if p == nil {
		return w, req
	}
	x := &strictResponse{preparedErrorPresentation: p, observedResponse: &observedResponse{native: w, pinHeaders: p.pinHeaders}}
	if p.pinHeaders != nil {
		defer abortWriterPanic()
		x.protectHeaders()
	}
	if p.noStore {
		x.Header().Set("Cache-Control", p.cache)
	}
	return responseCapabilities(x), req.WithContext(context.WithValue(req.Context(), presentationKey{}, x))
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
		return safeerror.WrapFault(fault.Internal, "HTTP error response could not be written", err)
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
	source, _ := code.definition()
	if err := p.writeBody(w, r, source.Status, code); err != nil {
		panic(stdhttp.ErrAbortHandler)
	}
}
