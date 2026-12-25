package http

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	stdhttp "net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/sqlvalue"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/tracing"
)

type requestObservation struct {
	started  time.Time
	security *SecurityRequestEvent
	// route is published by the matched route's handler goroutine and read
	// after the handler returns; the pointer is immutable per-route state.
	route atomic.Pointer[matchedRoute]
	// mu guards what handling the request records for its completion.
	mu         sync.Mutex
	diagnostic fault.Diagnostic
	errorCode  ErrorCode
	refusal    refusalReason
	// logActor is ServerConfig.AccessLogActor; actor stays nil without it.
	logActor   bool
	actor      *attribution.Origin
	span       *observability.Span
	outcome    observability.Outcome
	contextErr error
	returned   bool
}

func beginRequestObservation(request *stdhttp.Request, trust bool) (context.Context, *requestObservation) {
	ctx := tracing.WithoutContext(request.Context())
	if trust {
		parents := request.Header.Values(tracing.ParentHeader)
		if len(parents) == 1 {
			// Bound the concatenation before allocating vendor metadata. Invalid
			// state is discarded independently of an otherwise valid parent.
			states := request.Header.Values(tracing.StateHeader)
			size := max(0, len(states)-1)
			for _, state := range states {
				size += len(state)
			}
			state := ""
			if size <= tracing.MaxStateBytes {
				state = strings.Join(states, ",")
			}
			if parent, err := tracing.Parse(parents[0], state); err == nil {
				ctx, _ = tracing.WithContext(ctx, parent)
			}
		}
	}
	recorder := observability.FromContext(ctx)
	if recorder == nil {
		return ctx, nil
	}
	work, span, err := recorder.Start(ctx, observability.Operation{Kind: observability.HTTP, Name: "request"})
	if err != nil {
		return ctx, nil
	}
	return work, &requestObservation{span: span, returned: true}
}

// refusalReason says in the request log why a request got an error whose public
// code does not tell it. The response never carries it.
type refusalReason string

const (
	// httpsRequired: the request must arrive over HTTPS, on this listener or
	// through a trusted proxy that reports it.
	httpsRequired refusalReason = "https_required"
	// proxyHeadersInvalid: a trusted proxy sent a public scheme or host that
	// cannot be used.
	proxyHeadersInvalid refusalReason = "proxy_headers_invalid"
)

// recordRequest changes the observation of ctx's request, if it has one.
// The lock is for a raw handler that writes its error from a goroutine of its own.
func recordRequest(ctx context.Context, record func(*requestObservation)) {
	if scope := requestScopeFrom(ctx); scope != nil && scope.observation != nil {
		scope.observation.mu.Lock()
		defer scope.observation.mu.Unlock()
		record(scope.observation)
	}
}

// recordErrorCode keeps the code of the last shared error response.
func recordErrorCode(ctx context.Context, code ErrorCode) {
	recordRequest(ctx, func(o *requestObservation) { o.errorCode = code })
}

func recordRefusal(ctx context.Context, reason refusalReason) {
	recordRequest(ctx, func(o *requestObservation) { o.refusal = reason })
}

// recordActor keeps the actor that a route's guard attributed for a server whose
// request log names it.
func recordActor(ctx context.Context) {
	recordRequest(ctx, func(o *requestObservation) {
		if o.logActor {
			origin := attribution.FromContext(ctx)
			o.actor = &origin
		}
	})
}

// actorAttributes names a request's guard and actor by model name and key.
func actorAttributes(origin attribution.Origin) []slog.Attr {
	identity, present := origin.Model()
	if !present {
		return nil
	}
	encoded, err := identity.KeyJSON()
	var key sqlvalue.Value
	if err != nil || json.Unmarshal([]byte(encoded), &key) != nil {
		return nil
	}
	return []slog.Attr{slog.String("guard", string(origin.Guard())), slog.String("actor_type", identity.ModelName()), slog.String("actor_id", key.Text)}
}

func (o *requestObservation) result(response *observedResponse) observability.Result {
	status := response.status
	if status == 0 && !response.hijacked && o.returned {
		status = stdhttp.StatusOK
	}
	// Native net/http permits nonstandard 600–999 codes. Preserve the wire
	// behavior while recording a failed response without an invalid label.
	if status > 599 {
		status = 0
		o.outcome = observability.Failed
	}
	if o.outcome == "" {
		switch {
		case !o.returned:
			o.outcome = observability.Panicked
		// A successful hijack transfers cancellation to its explicit owner.
		// The old HTTP request deadline must not label a healthy long-lived
		// WebSocket connection as a failed ordinary response.
		case o.contextErr != nil && !response.hijacked:
			o.outcome = observability.OutcomeFor(o.contextErr)
		// net/http cancels the request context for a failed write, but not for a
		// failed native copy such as sendfile.
		case clientLeft(response.err):
			o.outcome = observability.Cancelled
		case response.err != nil:
			o.outcome = observability.OutcomeFor(response.err)
		}
	}
	result, _ := (observability.Result{Outcome: o.outcome, Status: status}).Normalized(observability.HTTP)
	return result
}

// clientLeft reports whether a response failed because the client closed its
// connection. A copy also reports a failed read of its source, which can be
// another broken connection and is not the client's.
func clientLeft(err error) bool {
	if err == nil {
		return false
	}
	left, source, complete := false, false, false
	inspected := callback.Isolated("classify response write", func() error {
		transport := false
		complete = errorgraph.Walk(err, func(current error) bool {
			if operation, ok := current.(*net.OpError); ok {
				transport = true
				source = source || operation.Op == "read"
			}
			if transport && (errorgraph.Matches(current, syscall.EPIPE) || errorgraph.Matches(current, syscall.ECONNRESET)) {
				left = true
			}
			return !source
		})
		return nil
	})
	return inspected == nil && complete && left && !source
}
