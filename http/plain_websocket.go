package http

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"maps"
	"net"
	stdhttp "net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ws "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/httpdeadline"
	"github.com/weiloon1234/Foundry-Go/internal/plainsocket"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/tracing"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

type plainDeclaration struct {
	path   string
	limits plain.Limits
}

type plainBindingsKey struct{}
type plainWriterKey struct{}

type plainBindings struct {
	listener  *plainsocket.Listener
	endpoints map[*plainDeclaration]*plainsocket.Endpoint
	paths     map[string]struct{}
}

func bindPlainSockets(handler stdhttp.Handler, grace time.Duration) (*plainBindings, error) {
	var b *plainBindings
	for _, route := range captureRouteInventory(handler) {
		d := route.plainSocket
		if d == nil {
			continue
		}
		if d.limits.CloseTimeout > grace {
			return nil, safeerror.NewFault(fault.Invalid, "plain WebSocket close timeout exceeds listener grace")
		}
		if b == nil {
			b = &plainBindings{plainsocket.NewListener(), make(map[*plainDeclaration]*plainsocket.Endpoint), make(map[string]struct{})}
		}
		b.endpoints[d] = b.listener.Endpoint(d.limits)
		b.paths[route.Path] = struct{}{}
	}
	return b, nil
}

// warnCrowded names the endpoints whose idle connections use up the byte budgets before MaxConnections is reached.
// Near that point Send returns fault.Overloaded on every connection that shares the budget.
func (b *plainBindings) warnCrowded(ctx context.Context, logger *slog.Logger) {
	declarations := slices.SortedFunc(maps.Keys(b.endpoints), func(a, b *plainDeclaration) int { return strings.Compare(a.path, b.path) })
	limits := make([]plain.Limits, len(declarations))
	for i, d := range declarations {
		limits[i] = d.limits
		if fit := plainsocket.Fit(d.limits, d.limits.MaxTotalQueuedBytes); fit < d.limits.MaxConnections {
			logger.LogAttrs(ctx, slog.LevelWarn, "a plain WebSocket endpoint runs out of bytes before it has MaxConnections; "+
				"set MaxTerminalBytes to the size of its last messages or raise MaxTotalQueuedBytes",
				slog.String("path", d.path), slog.Int("max_connections", d.limits.MaxConnections), slog.Int("connections_that_fit", fit),
				slog.Int("reserved_bytes_per_connection", plainsocket.TerminalBytes(d.limits)))
		}
	}
	if len(limits) > 1 && plainsocket.Crowded(limits) {
		logger.LogAttrs(ctx, slog.LevelWarn, "the plain WebSocket endpoints of this server together run out of bytes before each has MaxConnections; "+
			"set MaxTerminalBytes to the size of their last messages", slog.Int("endpoints", len(limits)))
	}
}

// HandlePlainWebSocket binds a static public GET to a typed, admitted
// connection on the serving HTTP listener. invalidMessage is encoded once.
func HandlePlainWebSocket[H, Identity, In, Out any](route Route[NoPath], admission PlainAdmission[H, Identity], limits plain.Limits, in contract.JSON[In], out contract.JSON[Out], invalidMessage Out, handle func(context.Context, Identity, plain.Conn[In, Out]) error, options ...EndpointOption) RouteRegistration {
	refused := func(err error) RouteRegistration {
		return RouteRegistration{err: refusedRoute(route.spec, route.path.pattern, err)}
	}
	segments, err := routeValidate(route)
	if err != nil {
		return refused(err)
	}
	if handle == nil || route.spec.Method != GET || route.spec.Access != Public || route.authentication != nil {
		return refused(safeerror.NewFault(fault.Invalid, "plain WebSocket requires a public static GET route and handler"))
	}
	for _, segment := range segments {
		if segment.Name != "" {
			return refused(safeerror.NewFault(fault.Invalid, "plain WebSocket path must be static"))
		}
	}
	path, err := RouteURL(route, NoPath{})
	if err != nil {
		return refused(err)
	}
	if err := limits.Validate(); err != nil {
		return refused(err)
	}
	if err := plainsocket.ValidateDescriptor(in); err != nil {
		return refused(err)
	}
	if err := plainsocket.ValidateDescriptor(out); err != nil {
		return refused(err)
	}
	budgets := DefaultEndpointLimits()
	verify, err := admission.compile(budgets)
	if err != nil {
		return refused(err)
	}
	var declarations []errorDeclaration
	for _, option := range options {
		v, ok := option.(endpointOptionValue)
		if !ok || v.kind != optionErrors {
			return refused(safeerror.NewFault(fault.Invalid, "HandlePlainWebSocket accepts only Errors options"))
		}
		declarations = append(declarations, v.errors...)
	}
	invalid, err := plainsocket.Encode(context.Background(), out, invalidMessage, plainsocket.JSONLimits(plainsocket.TerminalBytes(limits)))
	if err != nil {
		return refused(safeerror.WrapFault(fault.Invalid, "invalid plain WebSocket rejection frame", err))
	}
	d := &plainDeclaration{path, limits}
	admit := func(request *stdhttp.Request) (func(*plainsocket.Peer), plainsocket.Refusal, error) {
		id, reason, err := verify(request)
		if err != nil {
			return nil, reason, err
		}
		return func(p *plainsocket.Peer) {
			plainsocket.Serve(p, in, out, invalid, func(ctx context.Context, c plain.Conn[In, Out]) error { return handle(ctx, id, c) })
		}, reason, nil
	}
	reg := HandleRaw(route, func(w stdhttp.ResponseWriter, r *stdhttp.Request, _ NoPath) {
		d.upgrade(w, r, admission.Headers.headerFields, admit)
	})
	raw := reg.handler
	reg.handler = stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		// Even static path decoding may refuse an expired request.
		final, _ := r.Context().Value(plainWriterKey{}).(*plainResponse)
		if final != nil && final.finished.Load() {
			return
		}
		raw.ServeHTTP(w, r)
	})
	reg.attachErrors(declarations, GET, budgets.Response)
	reg.info.plainSocket = d
	return reg
}

func (d *plainDeclaration) upgrade(w stdhttp.ResponseWriter, r *stdhttp.Request, fields []requestHeaderField, admit plainAdmit) {
	ctx := r.Context()
	bindings, _ := ctx.Value(plainBindingsKey{}).(*plainBindings)
	var endpoint *plainsocket.Endpoint
	if bindings != nil {
		endpoint = bindings.endpoints[d]
	}
	refuse := func(reason plainsocket.Refusal, status error) {
		if endpoint != nil {
			bindings.listener.Refused(reason)
		}
		writeRoutingError(w, r, status)
	}
	final, _ := ctx.Value(plainWriterKey{}).(*plainResponse)
	if r.Method == stdhttp.MethodHead {
		w.Header().Set("Allow", "GET")
		refuse(plainsocket.InvalidRequest, MethodNotAllowed)
		return
	}
	if r.URL.EscapedPath() != d.path || r.URL.ForceQuery || r.URL.RawQuery != "" || r.URL.User != nil || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		refuse(plainsocket.InvalidRequest, BadRequest)
		return
	}
	if hasPlainHeader(r.Header, "Origin") {
		refuse(plainsocket.OriginOffered, Forbidden)
		return
	}
	if hasPlainHeader(r.Header, "Sec-WebSocket-Protocol") {
		refuse(plainsocket.InvalidRequest, BadRequest)
		return
	}
	if endpoint == nil || final == nil {
		refuse(plainsocket.Unavailable, Unavailable)
		return
	}
	physical, _ := ctx.Value(requestDeadlineConnKey{}).(*httpdeadline.Conn)
	recorder := observability.FromContext(ctx)
	gate := requestMaintenanceGate(ctx)
	if physical == nil || gate.Admit() != nil {
		refuse(plainsocket.Unavailable, Unavailable)
		return
	}
	metadata := attribution.FromContext(ctx).Request()
	if !metadata.IP.IsValid() {
		metadata.IP = PeerIP(r)
	}
	origin, err := (attribution.Origin{}).WithRequest(metadata)
	if err != nil {
		refuse(plainsocket.InvalidRequest, BadRequest)
		return
	}
	base, err := attribution.WithContext(context.Background(), origin)
	if err != nil {
		refuse(plainsocket.InvalidRequest, BadRequest)
		return
	}
	base = maintenance.WithContext(observability.WithContext(base, recorder), gate)
	if parent := tracing.FromContext(ctx); !parent.IsZero() {
		base, _ = tracing.WithContext(base, parent)
	}
	if !plainHijackAvailable(w) {
		_, _ = ws.Accept(struct{ stdhttp.ResponseWriter }{w}, r, nil)
		bindings.listener.Refused(plainsocket.Transport)
		return
	}
	if final.finished.Load() {
		return
	}
	for _, field := range fields {
		appendVary(w.Header(), field.name)
	}
	serve, reason, err := admit(r)
	if err != nil {
		refuse(reason, err)
		return
	}
	if gate.Admit() != nil {
		refuse(plainsocket.Unavailable, Unavailable)
		return
	}
	p := endpoint.Reserve(ctx, metadata.IP, physical)
	if p == nil {
		writeRoutingError(w, r, Unavailable)
		return
	}
	defer p.Release()
	abort := true
	defer func() {
		if abort {
			_ = physical.Close()
		}
	}()
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(done); _ = physical.Close() })
	joinWatchdog := sync.OnceFunc(func() {
		if !stop() {
			<-done
		}
	})
	defer joinWatchdog()
	h := &plainHandshake{ResponseWriter: w, request: r, final: final, decide: func() bool { return p.Commit(ctx, func() bool { return gate.Admit() == nil }) }}
	wire, err := ws.Accept(plainHijacker{h}, r, nil)
	joinWatchdog()
	if err != nil {
		// HTTP keeps ordinary refusals. Once we write 101 toward middleware,
		// even a buffered switch makes the handoff uncertain and requires an abort.
		abort = h.accepted || final.committed101 || h.hijackAttempted
		reason := plainsocket.Transport
		if h.decided {
			reason = plainsocket.Handoff
		}
		bindings.listener.Refused(reason)
		return
	}
	wire.SetReadLimit(int64(d.limits.MaxMessageBytes))
	base, span, _ := recorder.Start(base, observability.Operation{Kind: observability.Socket, Name: "connection"})
	if !p.Start(ctx, base, wire) {
		bindings.listener.Refused(plainsocket.Handoff)
		_ = wire.CloseNow()
		span.End(observability.Result{Outcome: observability.Rejected})
		return
	}
	abort = false
	// The span outlives every admitted codec, including reads from goroutines
	// which have escaped the application handler.
	serve(p)
	span.End(observability.Result{Outcome: p.Outcome()})
}

// plainResponse observes a switch at the native boundary, after middleware has
// had its opportunity to buffer or replace the handshake response.
type plainResponse struct {
	observedResponse
	committed101 bool
	finished     atomic.Bool
}

// Unwrap exposes the wrapper's supported response-control operations.
func (w *plainResponse) Unwrap() stdhttp.ResponseWriter { return responseController{w} }

// WriteHeader forwards the status and marks the response finished once a final
// status or the handshake's 101 is written.
func (w *plainResponse) WriteHeader(code int) {
	if code == stdhttp.StatusSwitchingProtocols && w.status == 0 && !w.hijacked {
		w.committed101 = true
	}
	w.observedResponse.WriteHeader(code)
	if code >= 200 || code == stdhttp.StatusSwitchingProtocols {
		w.finished.Store(true)
	}
}

// Write marks the response finished and forwards the body bytes.
func (w *plainResponse) Write(data []byte) (int, error) {
	w.finished.Store(true)
	return w.observedResponse.Write(data)
}

// ReadFrom copies through Write, so a copy that writes nothing leaves the
// response uncommitted.
func (w *plainResponse) ReadFrom(r io.Reader) (int64, error) {
	// Keep the response available to admission until the copy calls Write.
	return io.Copy(struct{ io.Writer }{w}, r)
}

// FlushError flushes the response and marks it finished when the flush succeeds.
func (w *plainResponse) FlushError() error {
	err := w.observedResponse.FlushError()
	if err == nil {
		w.finished.Store(true)
	}
	return err
}

func (w *plainResponse) hijackResponse() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := w.observedResponse.hijackResponse()
	if err == nil {
		w.finished.Store(true)
	}
	return c, rw, err
}

type plainHandshake struct {
	stdhttp.ResponseWriter
	request           *stdhttp.Request
	final             *plainResponse
	decide            func() bool
	decided, accepted bool
	hijackAttempted   bool
}

// WriteHeader forwards any status other than 101. The first 101 reserves the
// connection: on success it pins the handshake headers and writes 101, otherwise
// it writes the unavailable response.
func (h *plainHandshake) WriteHeader(code int) {
	if h.decided {
		return
	}
	if code != stdhttp.StatusSwitchingProtocols {
		h.ResponseWriter.WriteHeader(code)
		return
	}
	h.decided = true
	if h.final.status != 0 {
		return
	}
	headers := h.Header()
	h.accepted = h.decide()
	pins := stdhttp.Header{}
	for _, key := range []string{"Upgrade", "Connection", "Sec-WebSocket-Accept", "Sec-WebSocket-Protocol", "Sec-WebSocket-Extensions"} {
		if h.accepted && key != "Sec-WebSocket-Protocol" && key != "Sec-WebSocket-Extensions" {
			pins[key] = append([]string(nil), headers.Values(key)...)
		} else {
			pins[key] = nil
		}
	}
	h.final.pinHeaders = func(w stdhttp.ResponseWriter) {
		headers := w.Header()
		for name := range headers {
			if strings.HasPrefix(strings.ToLower(name), "sec-websocket-") || strings.EqualFold(name, "Connection") || strings.EqualFold(name, "Upgrade") {
				delete(headers, name)
			}
		}
		pinResponseHeaders(w, pins)
	}
	if !h.accepted {
		writeRoutingError(h.ResponseWriter, h.request, Unavailable)
		return
	}
	h.ResponseWriter.WriteHeader(code)
	// Coder also reads the outer writer's header map after hijack. A
	// middleware may own that map independently of the final native map.
	headers.Del("Sec-WebSocket-Protocol")
	headers.Del("Sec-WebSocket-Extensions")
}

// Write discards body bytes once the handshake is decided and forwards them before.
func (h *plainHandshake) Write(data []byte) (int, error) {
	if h.decided {
		return len(data), nil
	}
	return h.ResponseWriter.Write(data)
}

type plainHijacker struct{ *plainHandshake }

// Hijack hands over the connection only after an accepted handshake committed its 101.
func (h plainHijacker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if !h.accepted || !h.final.committed101 {
		return nil, nil, stdhttp.ErrNotSupported
	}
	h.hijackAttempted = true
	return stdhttp.NewResponseController(h.ResponseWriter).Hijack()
}

func plainHijackAvailable(w stdhttp.ResponseWriter) bool {
	for range 64 {
		if owner, ok := w.(controlledResponseWriter); ok {
			w = owner.underlyingWriter()
			continue
		}
		if _, ok := w.(stdhttp.Hijacker); ok {
			return true
		}
		wrapper, ok := w.(interface{ Unwrap() stdhttp.ResponseWriter })
		if !ok {
			return false
		}
		w = wrapper.Unwrap()
	}
	return false
}

func hasPlainHeader(headers stdhttp.Header, name string) bool {
	for key := range headers {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}
