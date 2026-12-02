# Plain WebSocket endpoints

<a id="agent-entry"></a>
## Agent entry

- [Declare a typed endpoint](#recipe-declare-device-endpoint)
- [Verify a proof](#recipe-authenticate-and-replace-device)
- [Test a signed exchange](#recipe-test-device-protocol)
- [Serve browser channels, subscriptions, tickets and replay](websocket.md#agent-entry)

<a id="recipe-declare-device-endpoint"></a>
## Declare a typed endpoint

Use a static public GET on the main HTTP listener. Declare the two message directions with generated DTO or union descriptors. Prepare the router with the HTTP kernel. Each serving instance owns its connections.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/router.go#plain-route -->
```go
route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/workers/connect"), options...)
invalid, err := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.InvalidMessage})
if err != nil {
	return h.RouteRegistration{}, err
}
limits := plain.DefaultLimits()
limits.MaxMessageBytes = 1 << 20
limits.MaxConnections, limits.MaxUnauthenticated, limits.MaxConnectionsPerIP = 96, 16, 64
limits.MaxQueuedBytes, limits.MaxTotalQueuedBytes = 4<<20, 192<<20
return h.HandlePlainWebSocket(route, limits, wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), invalid, handle), nil
```

Declare distinct frame types for each direction. Go checks the type passed to `Send` and `CloseWith` and the handler’s agreement with both descriptors. Registration validates the actual method, access, path, descriptor roots, limits and rejection frame.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/wire/frames.go#plain-directions -->
```go
//foundry:union name=WorkerFrame discriminator=type
type WorkerVariants struct {
	Proof   Proof      `union:"worker.proof"`
	Report  SignedBody `union:"worker.report"`
	Result  SignedBody `union:"worker.result"`
	Receipt Receipt    `union:"work.receipt"`
}

//foundry:union name=CoordinatorFrame discriminator=type
type CoordinatorVariants struct {
	Challenge Challenge     `union:"worker.challenge"`
	Accepted  Accepted      `union:"worker.accepted"`
	Ack       Ack           `union:"worker.ack"`
	Request   SampleRequest `union:"sample.request"`
	Offer     WorkOrder     `union:"work.offer"`
	Confirm   Receipt       `union:"work.confirm"`
	Update    Revocation    `union:"worker.revoked"`
	Result    Ack           `union:"result.ack"`
	Error     ErrorFrame    `union:"error"`
}
```

The binder encodes the rejection frame at registration. The handler receives a complete typed value from each successful read. Any request with an Origin or subprotocol header is refused, including an empty header. A successful upgrade starts the proof timeout.

<a id="recipe-authenticate-and-replace-device"></a>
## Verify the application proof

Issue a fresh challenge. Reconstruct the signed fields using the challenge retained for this connection and the known credential. Interpret JSON escapes before verification. For opaque signed bytes, decode the unpadded base64url value and sign the exact decoded bytes together with an operation-specific prefix and the connection identity. A report and its acknowledgement also bind the outstanding request challenge.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/workers.go#plain-proof -->
```go
id := WorkerID(proof.Credential)
w.mu.Lock()
row := w.rows[id]
if row == nil {
	w.mu.Unlock()
	return grant{}, wire.AuthFailed
}
public, allowed, revision, expires := row.Public, row.allowed, row.revision, row.Expires
w.mu.Unlock()
domain := strings.Join([]string{"worker/proof", challenge.Connection, challenge.Challenge, string(id), challenge.Nonce}, "\n")
if !verify(public, []byte(domain), proof.Signature) {
	return grant{}, wire.AuthFailed
}
```

Reserve the session against the verified approval revision. Mark it authenticated and set its deadline to the earlier of grant expiry and the session limit. After the acceptance frame enters the queue, check the same revision again before publishing the session for externally issued work.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/workers.go#plain-publish -->
```go
func (w *Workers) publish(ctx context.Context, g grant, p *session) (*session, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.rows[p.key.Worker]
	if !r.allowed || r.revision != g.revision || r.pending != p || ctx.Err() != nil || !time.Now().Before(p.until) {
		return nil, false
	}
	old := r.current
	r.pending, r.current = nil, p
	if old != nil {
		old.retiring = make(chan struct{})
	}
	return old, true
}
```

Give business handlers the published generation and the originating connection’s reply function. Check the generation under the lock that commits each effect. Revocation advances the revision and detaches both pending and published sessions before signing their individual notifications.

A successful mark releases provisional capacity. Send commits to the local queue. When the handler returns nil, the socket flushes committed output and attempts a normal close after authentication or a policy close while provisional. If the handler returns an error, panics, or calls `runtime.Goexit` while the socket is open, the socket discards queued output and attempts a 1011 close. Use a reply from the peer to confirm delivery.

## Operate the listener

A prepared server with a recorder registers one aggregate collector for all its plain routes. Its `foundry_plain_socket_` metrics count total and provisional owners, outstanding frames, retained wire bytes, unused reserved credit, refusals and close outcomes. Collector exhaustion or a name collision fails startup. Route IDs and peer identities never become labels.

The manifest lists the endpoint as a raw GET with its access and middleware. TypeScript embeds that inventory in its manifest. Callers use their protocol’s WebSocket client for message exchange. OpenAPI operations and generated HTTP methods describe the neighboring typed HTTP endpoints.

Apply trusted-proxy middleware before the host allowlist and IP rate limit. Configure the forwarded address and public scheme/authority sources for the actual proxy. The per-IP connection ceiling applies to the resolved client address. Size it for workers behind one shared address. Reserve headroom for reconnect proofs while older sessions drain, and include ordinary HTTP requests and co-mounted hub connections in the listener’s TCP and request limits.

For a successful upgrade, response middleware must forward the 101 status line immediately and support hijacking. If middleware buffers the 101, the binder closes the connection before the middleware can publish that response or substitute another status. Ordinary refusals before the binder writes 101 remain with HTTP. A writer panic during a reserved handshake also closes the connection, even before 101. In that case the peer receives EOF even if outer recovery middleware writes a 500.

Build the worker registry once per application and supply it at assembly. Run the HTTP kernel. Each process owns its own registry, including approval revisions and pending work. A deployment relying on a single registry must avoid overlapping process owners.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/assembly.go#plain-assembly -->
```go
builder := application.New(settings).Use(h.TrustedProxy(proxy))
builder.HTTP(func(application.Services) ([]h.RouteRegistration, error) {
	host := h.PublicURLs(h.PublicURLConfig{AllowedOrigins: []h.Origin{"https://workers.example.test"}})
	reg, err := Registration(workers.Serve, h.Use(host, h.RateLimitByIP(limiter)))
	if err != nil {
		return nil, err
	}
	return []h.RouteRegistration{reg}, nil
})
return builder.Build(ctx)
```

Every admitted peer reserves one maximum-size message for a terminal reply. Ordinary messages, encodes in progress and deadline preparations also consume credit. The socket, endpoint and 256 MiB listener limits all apply. An exhausted ordinary send returns overload immediately. Rate exhaustion and assembly timeout attempt close 1008. An oversized message gets 1009 and exhausted inbound capacity gets 1013. Assembly starts when the complete initial frame header arrives. Continuations share the same cutoff. Proof and heartbeat bound a peer that stalls before the header is complete.

Use `CloseWith` to flush committed output and one terminal reply. Use `Close` to discard queued output. `SetDeadline` can shorten authenticated authority. The earlier cutoff takes effect even if encoding its final fails. A transport failure or physical cutoff can interrupt delivery. During maintenance, established connections continue. During drain, the earliest socket, listener or application cutoff bounds physical I/O. Handler and codec ownership lasts through actual exit, including work admitted from another goroutine.

<a id="recipe-test-device-protocol"></a>
## Test a signed exchange

The test host runs the prepared HTTP server over an in-process pipe with TCP addresses. Dial returns the first handshake response so tests can inspect refusals. Read the terminal reply and then observe the transport close status.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/router_test.go#plain-test-dial -->
```go
host := hostkit.Start(t, router, h.DefaultServerConfig())
peer, res, err := host.Dial(t.Context(), "/workers/connect", nil)
if err != nil || res.StatusCode != 101 {
	t.Fatal("upgrade failed", err)
}
```

Keep the router inventory visible through preparation. The kernel rejects capture prefixes that overlap a plain route. An opaque native wrapper can hide the inventory and permit upstream capture of a refused request. Such a wrapper cannot host a plain route.
