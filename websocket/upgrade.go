package websocket

import (
	"context"
	stdhttp "net/http"
	"time"

	transport "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/auth"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/clientnetwork"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/observability"
	"github.com/weiloon1234/Foundry-Go/tracing"
)

func (h *Hub) originAllowed(r *stdhttp.Request) bool {
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return h.config.AllowOriginless
	}
	if len(values) != 1 {
		return false
	}
	origin, err := foundryhttp.ParseOrigin(values[0])
	if err != nil || origin == foundryhttp.NullOrigin {
		return false
	}
	target, err := foundryhttp.RequestOrigin(r)
	if err != nil {
		return false
	}
	if origin == target {
		return true
	}
	for _, raw := range h.config.AdditionalOrigins {
		allowed, _ := foundryhttp.ParseOrigin(string(raw))
		if origin == allowed {
			return true
		}
	}
	return false
}
func rejectUpgrade(w stdhttp.ResponseWriter, r *stdhttp.Request, code foundryhttp.ErrorCode) {
	_ = foundryhttp.WriteError(w, r, code)
}

// ServeHTTP remains active until all socket loops and callbacks actually exit.
// Native HTTP middleware can wrap this handler. Route only the intended upgrade
// path to it. A manual host must call Stop; Module owns both listener and Hub.
func (h *Hub) ServeHTTP(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	if h == nil || h.done == nil {
		rejectUpgrade(w, r, foundryhttp.Unavailable)
		return
	}
	recorder := observability.FromContext(r.Context())
	gate := maintenance.FromContext(r.Context())
	if gate == nil {
		// Manual compositions may carry only a recorder and its gate.
		gate = recorder.Gate()
	}
	if gate.Admit() != nil {
		h.counters.rejected.Add(1)
		rejectUpgrade(w, r, foundryhttp.Unavailable)
		return
	}
	if r.Method != stdhttp.MethodGet {
		w.Header().Set("Allow", "GET")
		rejectUpgrade(w, r, foundryhttp.MethodNotAllowed)
		return
	}
	ticket, offered := offeredSubprotocols(r)
	if r.URL == nil || r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.User != nil || !offered {
		rejectUpgrade(w, r, foundryhttp.BadRequest)
		return
	}
	if !h.originAllowed(r) {
		rejectUpgrade(w, r, foundryhttp.Forbidden)
		return
	}
	var credentials auth.Credentials
	if h.authentication != nil {
		var err error
		credentials, err = h.authentication.CaptureCredentials(r)
		if err != nil {
			rejectUpgrade(w, r, foundryhttp.Unauthenticated)
			return
		}
	}
	// A ticket is redeemed only after the origin check, so a cross-origin page
	// cannot consume it, and it never travels in the URL.
	if !ticket.IsZero() {
		var code foundryhttp.ErrorCode
		if credentials, code = h.redeemTicket(r, credentials, ticket); code != "" {
			h.counters.rejected.Add(1)
			rejectUpgrade(w, r, code)
			return
		}
	}
	id, err := model.NewIDAt[Connection](time.Now())
	if err != nil {
		rejectUpgrade(w, r, foundryhttp.Unavailable)
		return
	}
	metadata := attribution.FromContext(r.Context()).Request()
	if !metadata.IP.IsValid() {
		metadata.IP = foundryhttp.PeerIP(r)
	}
	origin, err := (attribution.Origin{}).WithRequest(metadata)
	if err != nil {
		rejectUpgrade(w, r, foundryhttp.BadRequest)
		return
	}
	base, err := attribution.WithContext(h.ctx, origin)
	if err != nil {
		rejectUpgrade(w, r, foundryhttp.BadRequest)
		return
	}
	// Preserve only declared correlation/runtime capabilities across the HTTP
	// boundary. Socket lifetime still belongs to the Hub, not the HTTP deadline.
	base = maintenance.WithContext(observability.WithContext(base, recorder), gate)
	if parent := tracing.FromContext(r.Context()); !parent.IsZero() {
		base, _ = tracing.WithContext(base, parent)
	}
	observed, span, _ := recorder.Start(base, observability.Operation{Kind: observability.Socket, Name: "connection"})
	if observed != nil {
		base = observed
	}
	outcome := observability.Rejected
	// Span.End is idempotent. A registered connection ends its observation
	// before it leaves the Hub's connection index, so no completion check can
	// find the Hub drained while that observation is active; other paths end
	// it on return.
	end := func() { span.End(observability.Result{Outcome: outcome}) }
	defer end()
	ctx, operationCancel := context.WithCancel(base)
	transportContext, transportCancel := context.WithCancel(context.Background())
	cancel := func() { operationCancel(); transportCancel() }
	c := &connectionState{hub: h, id: id, ctx: ctx, cancel: cancel, operationCancel: operationCancel, transportContext: transportContext, credentials: credentials, subscriptions: make(map[subscriptionKey]*subscriptionState), inbound: make(chan []byte, h.config.InboundQueue), outbound: make(chan []byte, h.config.OutboundQueue)}
	client := clientnetwork.Of(metadata.IP)
	h.mu.Lock()
	unavailable := h.closing || !h.clusterReadyLocked()
	full := len(h.connections) >= h.config.MaxConnections
	clientFull := h.ipConnections[client] >= h.config.MaxConnectionsPerIP
	if unavailable || full || clientFull {
		h.mu.Unlock()
		h.counters.rejected.Add(1)
		switch {
		case unavailable: // Closing or without its stream, whatever its limits say.
		case full:
			h.limitReached(&h.counters.connectionLimit, "max_connections", h.config.MaxConnections)
		default:
			h.limitReached(&h.counters.ipLimit, "max_connections_per_ip", h.config.MaxConnectionsPerIP)
		}
		cancel()
		rejectUpgrade(w, r, foundryhttp.Unavailable)
		return
	}
	h.connections[id] = c
	h.ipConnections[client]++
	h.mu.Unlock()
	defer func() {
		cancel()
		c.cleanup()
		end()
		h.mu.Lock()
		delete(h.connections, id)
		h.ipConnections[client]--
		if h.ipConnections[client] == 0 {
			delete(h.ipConnections, client)
		}
		h.mu.Unlock()
		// No producer can reach the connection once it left every index.
		c.releaseQueues()
		h.mu.Lock()
		h.completeLocked()
		h.mu.Unlock()
	}()
	if ctx.Err() != nil {
		rejectUpgrade(w, r, foundryhttp.Unavailable)
		return
	}
	if h.cluster != nil {
		w = &clusterHandshake{ResponseWriter: w, headers: w.Header().Clone(), admit: func(w stdhttp.ResponseWriter) bool {
			c.clusterOpened = true // An uncertain open still needs cleanup.
			if err := h.clusterCall(ctx, func(ctx context.Context) error {
				return h.cluster.backend.WebSocketOpen(ctx, h.cluster.key, h.cluster.instance, c.id)
			}); err != nil {
				h.counters.rejected.Add(1)
				if clusterCode(err) == CapacityExceeded {
					h.limitReached(&h.counters.connectionLimit, "cluster.max_connections", h.cluster.config.MaxConnections)
				}
				rejectUpgrade(w, r, foundryhttp.Unavailable)
				return false
			}
			return true
		}}
	}
	// The exact scheme/authority policy above is stricter than the transport's
	// host-pattern policy. Disable that second policy only after ours passes.
	socket, err := transport.Accept(w, r, &transport.AcceptOptions{Subprotocols: []string{Subprotocol}, InsecureSkipVerify: true, CompressionMode: transport.CompressionDisabled})
	if err != nil {
		return
	}
	c.socket = socket
	defer socket.CloseNow()
	socket.SetReadLimit(int64(h.config.MaxFrameBytes))
	h.counters.accepted.Add(1)
	c.run()
	outcome = observability.Succeeded
	if h.ctx.Err() != nil {
		outcome = observability.Cancelled
	}
}
