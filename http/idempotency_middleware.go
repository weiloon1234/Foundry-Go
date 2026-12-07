package http

import (
	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/routecontract"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// PreservesIdempotentResponses explicitly attests a custom wrapper's contract:
// it may reject before execution or change transport/security headers, but must
// preserve downstream application status/body/declared replay headers, must not
// issue cookies/credentials, and must not execute a request more than once.
// Compression of the stored application representation is permitted. Arbitrary
// wrappers outside Foundry's assembly remain their caller's responsibility.
func (m Middleware) PreservesIdempotentResponses() Middleware { m.idempotent = true; return m }
func defineReplayMiddleware(id MiddlewareID, construct func(stdhttp.Handler) (stdhttp.Handler, error)) Middleware {
	return auditedMiddleware(id, construct).PreservesIdempotentResponses()
}

// A route or global chain can choose its ordinary request path once at assembly.
func presentationAwareMiddleware(id MiddlewareID, construct func(stdhttp.Handler, bool) (stdhttp.Handler, error)) Middleware {
	return presentationMiddlewareFactory(id, construct).PreservesIdempotentResponses()
}

func presentationMiddlewareFactory(id MiddlewareID, construct func(stdhttp.Handler, bool) (stdhttp.Handler, error)) Middleware {
	return Middleware{id: id, factory: presentationFactory(construct), presentationMiddleware: routecontract.AuditedPresentation()}
}

func validateIdempotentMiddlewares(items []Middleware) error {
	for _, item := range items {
		if !item.idempotent {
			return safeerror.NewFault(fault.Invalid, "middleware has no idempotent-response contract: "+string(item.id)+". If this wrapper preserves idempotent responses, mark it with PreservesIdempotentResponses()")
		}
	}
	return nil
}

type idempotentHTTPHandler struct{ stdhttp.Handler }

func (idempotentHTTPHandler) requiresIdempotentMiddleware() bool { return true }
func (r *Router) requiresIdempotentMiddleware() bool {
	if r == nil {
		return false
	}
	for _, snapshot := range r.endpoints {
		if snapshot().Idempotency != nil {
			return true
		}
	}
	for _, fallback := range r.fallbacks {
		if requiresIdempotentMiddleware(fallback.handler) {
			return true
		}
	}
	return false
}
func requiresIdempotentMiddleware(handler stdhttp.Handler) bool {
	aware, ok := handler.(interface{ requiresIdempotentMiddleware() bool })
	return ok && aware.requiresIdempotentMiddleware()
}
