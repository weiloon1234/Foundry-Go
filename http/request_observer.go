package http

import (
	"context"
	"log/slog"
	stdhttp "net/http"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/observability"
)

// RequestEvent is a metadata-only completion snapshot. It deliberately excludes
// raw paths/queries, headers, bodies, credentials and error payloads. An empty
// Route means no declared route matched. Hijacked records the HTTP handoff only.
type RequestEvent struct {
	// RequestID is the generated ID also sent in the RequestIDHeader response header.
	RequestID attribution.RequestID
	// Method is the request method; one outside the Method constants reads OTHER.
	Method Method
	// Route is the ID of the matched route, SPA or fallback; empty when none
	// matched or the request was rejected before routing.
	Route RouteID
	// Result holds the outcome and response status. Status is 0 when no status from
	// 100 to 599 applies, for example after a panic before the response began.
	Result observability.Result
	// Duration covers capacity waiting, middleware and the handler, up to its return.
	Duration time.Duration
	// Bytes counts response body bytes written to the server, after compression.
	// Headers and data sent over a hijacked connection are not counted.
	Bytes int64
	// Hijacked is true when a handler took over the connection, for example to
	// upgrade it to a WebSocket.
	Hijacked bool
}

// RequestObserver runs once after handling (including rejection/abort), before
// request ownership is released. It must return; its context may be cancelled.
// Panics and Goexit are isolated. Use middleware for request/response behavior.
type RequestObserver interface {
	// ObserveRequest receives a completed request's bounded metadata and outcome.
	ObserveRequest(context.Context, RequestEvent)
}

// RequestObserverFunc adapts a function to RequestObserver.
type RequestObserverFunc func(context.Context, RequestEvent)

// ObserveRequest calls f with the request event.
func (f RequestObserverFunc) ObserveRequest(ctx context.Context, event RequestEvent) { f(ctx, event) }

type serverOptions struct {
	observers []RequestObserver
	capture   *capturePolicy
	// proxy resolves client address and scheme for kernel-level admission.
	proxy *proxyPolicy
	// failureText is set only by WithFailureText.
	failureText bool
}

// ServerOption configures an HTTP server during construction.
type ServerOption func(*serverOptions) error

// WithRequestObserver adds a non-nil observer, rejecting more than 16 observers.
func WithRequestObserver(observer RequestObserver) ServerOption {
	return func(o *serverOptions) error {
		if nilvalue.Is(observer) {
			return safeerror.NewFault(fault.Invalid, "request observer is nil")
		}
		if len(o.observers) >= 16 {
			return safeerror.NewFault(fault.Invalid, "too many request observers")
		}
		o.observers = append(o.observers, observer)
		return nil
	}
}
func configureServer(options []ServerOption) (serverOptions, error) {
	var o serverOptions
	for _, option := range slices.Clone(options) {
		if option == nil {
			return o, safeerror.NewFault(fault.Invalid, "nil HTTP server option")
		}
		if err := option(&o); err != nil {
			return o, err
		}
	}
	return o, nil
}

// recordRequestDiagnostic keeps the first server-failure diagnostic of a request.
func recordRequestDiagnostic(ctx context.Context, diagnostic fault.Diagnostic) {
	recordRequest(ctx, func(o *requestObservation) {
		if o.diagnostic.IsZero() {
			o.diagnostic = diagnostic.Clone()
		}
	})
}

func (o *requestObservation) complete(ctx context.Context, method Method, response *observedResponse, scope *requestScope, access bool, observers []RequestObserver) {
	result := o.result(response)
	var route RouteID
	if matched := o.route.Load(); matched != nil {
		route = matched.info.ID
	}
	o.mu.Lock()
	diagnostic, errorCode, refusal, actor := o.diagnostic, o.errorCode, o.refusal, o.actor
	o.mu.Unlock()
	if o.span != nil {
		var declared attribution.Route
		if matched := o.route.Load(); matched != nil {
			declared = attribution.Route{Method: string(matched.info.Method), Name: string(matched.info.ID)}
		}
		o.span.EndWithRoute(result, diagnostic, declared)
	}
	// Native requests can carry extension methods; a fixed label avoids retaining
	// attacker-controlled method text in automatic diagnostic records.
	if !method.valid() {
		method = "OTHER"
	}
	event := RequestEvent{RequestID: RequestID(ctx), Method: method, Route: route, Result: result, Duration: time.Since(o.started), Bytes: response.bytes, Hijacked: response.hijacked}
	if access {
		attributes := make([]slog.Attr, 0, 12)
		attributes = append(attributes, slog.String("method", string(event.Method)), slog.String("route", string(event.Route)), slog.Int("status", result.Status), slog.String("outcome", string(result.Outcome)), slog.Duration("duration", event.Duration), slog.Int64("bytes", event.Bytes), slog.Bool("hijacked", event.Hijacked))
		// An error that followed a committed success is not this response's code.
		if result.Status >= stdhttp.StatusBadRequest && errorCode != "" {
			attributes = append(attributes, slog.String("error_code", string(errorCode)))
			if refusal != "" {
				attributes = append(attributes, slog.String("reason", string(refusal)))
			}
		}
		if actor != nil {
			attributes = append(attributes, actorAttributes(*actor)...)
		}
		scope.log().LogAttrs(ctx, slog.LevelInfo, "HTTP request completed", attributes...)
	}
	for _, observer := range observers {
		if security, ok := observer.(SecurityRequestObserver); ok && o.security != nil {
			owned := *o.security
			owned.Request = event
			if err := callback.Isolated("HTTP security observer", func() error { security.ObserveSecurityRequest(ctx, owned); return nil }); err != nil {
				scope.log().ErrorContext(ctx, "HTTP security observer failed", slog.Any("error", err))
			}
		}
		if err := callback.Isolated("HTTP request observer", func() error { observer.ObserveRequest(ctx, event); return nil }); err != nil {
			scope.log().ErrorContext(ctx, "HTTP request observer failed", slog.Any("error", err))
		}
	}
}
