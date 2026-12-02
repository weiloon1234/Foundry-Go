package http

import (
	"context"
	"errors"
	"log/slog"
	stdhttp "net/http"
	"sync/atomic"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type requestScopeKey struct{}

// requestScope is the kernel's single per-request context value. It carries the
// injected logger, the optional observation and the kernel's deadline/body
// budget, so the kernel copies the request once instead of once per value.
type requestScope struct {
	base        *slog.Logger
	requestID   attribution.RequestID
	logger      atomic.Pointer[slog.Logger]
	observation *requestObservation
	budget      *requestBudget
	kernel      requestBudget
	// route is the matched route's effective context; see transportErr.
	route atomic.Pointer[routeState]
}

func requestScopeFrom(ctx context.Context) *requestScope {
	scope, _ := ctx.Value(requestScopeKey{}).(*requestScope)
	return scope
}

// A fresh router dispatch keeps its caller's logging context and cancellation.
// Route observation, deadline state and mutable upload reservations belong to
// the serving invocation that acquired them.
func freshRouterRequest(req *stdhttp.Request) *stdhttp.Request {
	ctx := req.Context()
	parent := requestScopeFrom(ctx)
	if parent == nil {
		return req
	}
	child := &requestScope{base: parent.base, requestID: parent.requestID}
	child.logger.Store(parent.logger.Load())
	if parent.budget != nil {
		// Kernel admission has passed. A hidden router cannot reserve an
		// upload late or borrow its caller's live upload reservation.
		ctx = context.WithValue(ctx, uploadReservationKey{}, pastUploadAdmission{})
	}
	return req.WithContext(context.WithValue(ctx, requestScopeKey{}, child))
}

// log derives the request-correlated logger only when something is logged.
func (s *requestScope) log() *slog.Logger {
	if logger := s.logger.Load(); logger != nil {
		return logger
	}
	if s.base == nil {
		return nil
	}
	s.logger.CompareAndSwap(nil, s.base.With("request_id", s.requestID))
	return s.logger.Load()
}

func requestLogger(ctx context.Context) *slog.Logger {
	if scope := requestScopeFrom(ctx); scope != nil {
		return scope.log()
	}
	return nil
}

// Callers pass framework faults or already-scrubbed callback failures. Panic
// payloads and unclassified user input are never formatted by this helper.
func logRouteFailure(r *stdhttp.Request, message string, err error) {
	logger := requestLogger(r.Context())
	if logger == nil {
		return
	}
	info, _ := MatchedRoute(r.Context())
	logger.ErrorContext(r.Context(), message, slog.String("route_id", string(info.ID)), slog.Any("error", err))
}

// reportServerFailure records a redacted diagnostic for every 5xx response: in
// the request log and on the request's observation for error reporters. The
// diagnostic holds type names, framework fault notes/attributes (for example a
// SQLSTATE) and panic frames; it never formats the error or request payloads.
// A request whose client already went away is not reported as a server failure.
// Neither is an admission rejection (see admissionRejection): it is counted as a
// rejected request outcome, and describing and logging each one would amplify
// load exactly while the server is saturated or draining.
// admissionRejection reports a deliberate refusal rather than a failure:
// capacity exhaustion (fault.Overloaded), a closing server (fault.Closed), or the
// bare Unavailable decision used for draining and maintenance. A cause such as
// an expired deadline makes an Unavailable response a reported failure.
// Custom error methods run contained; an incomplete or failed inspection
// keeps the response reported.
func admissionRejection(err error) bool {
	decision := safeerror.UnwrapOwned(err)
	if decision == error(Unavailable) {
		return true
	}
	if failure, ok := decision.(*responseError); ok && failure.code == Unavailable && failure.decision {
		return true
	}
	rejected := false
	_ = callback.Isolated("HTTP rejection classification", func() error {
		rejected = errorgraph.Is(err, fault.Overloaded) || errorgraph.Is(err, fault.Closed)
		return nil
	})
	return rejected
}

func reportServerFailure(r *stdhttp.Request, payload ErrorResponse, err error) {
	ctx := r.Context()
	if errors.Is(ctx.Err(), context.Canceled) || payload.Code == Unavailable && admissionRejection(err) {
		return
	}
	reportServerDiagnostic(r, payload, errordiag.Describe(err))
}

// Preparation happens before admission. Only read the concrete owner's fault
// snapshot; the cause's error methods are outside that boundary.
func preparationDiagnostic(err error) fault.Diagnostic {
	d := fault.Diagnostic{Faults: []fault.Note{{Code: fault.Internal, Message: "HTTP request preparation failed"}}}
	if e, ok := safeerror.UnwrapOwned(err).(*responseError); ok {
		err = e.cause
	}
	if note, frames, ok := safeerror.FaultDiagnostic(err); ok {
		d.Faults = append(d.Faults, note)
		d.Frames = frames
	}
	return d
}

func reportServerDiagnostic(r *stdhttp.Request, payload ErrorResponse, diagnostic fault.Diagnostic) {
	recordRequestDiagnostic(r.Context(), diagnostic)
	logServerDiagnostic(r, payload, diagnostic)
}

func logServerDiagnostic(r *stdhttp.Request, payload ErrorResponse, diagnostic fault.Diagnostic) {
	ctx := r.Context()
	logger := requestLogger(ctx)
	if logger == nil {
		return
	}
	info, _ := MatchedRoute(ctx)
	logger.ErrorContext(ctx, "HTTP request failed", slog.String("route_id", string(info.ID)), slog.Int("status", payload.Status), slog.String("error_code", string(payload.Code)), slog.Any("diagnostic", diagnostic))
}
