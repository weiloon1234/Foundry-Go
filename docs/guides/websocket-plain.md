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

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `http` as `h`, `testkit/websocket/plain` as `hostkit`, `websocket/plain`.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/router.go#plain-route -->
```go
route := h.DefineRoute(h.RouteSpec{ID: "workers.connect", Method: h.GET, Access: h.Public}, h.StaticPath("/workers/connect"), options...)
invalid, err := wire.CoordinatorFrameFromError(wire.ErrorFrame{Code: wire.InvalidMessage})
if err != nil {
	return h.RouteRegistration{}, err
}
limits := plain.DefaultLimits()
limits.MaxMessageBytes = 1 << 20
limits.MaxConnections, limits.MaxConnectionsPerIP = 96, 64
limits.MaxQueuedBytes, limits.MaxTotalQueuedBytes = 4<<20, 192<<20
return h.HandlePlainWebSocket(route, w.admission(), limits, wire.WorkerFrameJSON(), wire.CoordinatorFrameJSON(), invalid, handle, h.Errors(w.failures.badProof, w.failures.revoked, w.failures.conflict, w.failures.quota)), nil
```

Bind application-owned header names with `HeaderParam` or `OptionalHeaderParam`. Each required name must occur exactly once. The HTTP decoder trims outer spaces and tabs, preserves commas and validates the declared scalar without URL unescaping. Header rules run before the verifier.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/admission.go#plain-headers -->
```go
func credentialHeader() h.QueryParameter[WorkerHeaders] {
	return h.HeaderParam("X-Worker-Credential", h.StringQuery[CredentialID](), func(v *WorkerHeaders) *CredentialID { return &v.Credential })
}

func WorkerHeaderFields() h.Query[WorkerHeaders] {
	return h.DefineQuery(
		credentialHeader(),
		h.HeaderParam("X-Worker-Challenge", h.StringQuery[ChallengeID](), func(v *WorkerHeaders) *ChallengeID { return &v.Challenge }),
		h.HeaderParam("X-Worker-Signature", h.TextQuery[ProofSignature, *ProofSignature](), func(v *WorkerHeaders) *ProofSignature { return &v.Signature }),
	)
}
```

Declare distinct frame types for each direction. Go checks the type passed to `Send` and `CloseWith` and the handler’s agreement with both descriptors. Registration validates the actual method, access, path, descriptor roots, limits and rejection frame.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/wire/frames.go#plain-directions -->
```go
//foundry:union name=WorkerFrame discriminator=type
type WorkerVariants struct {
	Proof   Proof      `union:"auth.prove"`
	Report  SignedBody `union:"worker.report"`
	Result  SignedBody `union:"worker.result"`
	Receipt Receipt    `union:"work.receipt"`
}

//foundry:union name=CoordinatorFrame discriminator=type
type CoordinatorVariants struct {
	Challenge Challenge     `union:"auth.renew"`
	Accepted  Accepted      `union:"auth.ok"`
	Ack       Ack           `union:"worker.ack"`
	Request   SampleRequest `union:"sample.request"`
	Offer     WorkOrder     `union:"work.offer"`
	Confirm   Receipt       `union:"work.confirm"`
	Update    Revocation    `union:"authorization.update"`
	Result    Ack           `union:"result.ack"`
	Error     ErrorFrame    `union:"error"`
}
```

Registration rejects a plain WebSocket route that inherits an error policy, so place the route in a scope without `WithErrorPolicy`.

The binder encodes the rejection frame at registration. The handler receives a complete typed value from each successful read. A message the descriptor refuses ends the connection: the socket flushes committed output, sends the rejection frame and closes with 1007, and `Read` returns the decode error. An internal codec failure closes with 1011 instead. Any request with an Origin or subprotocol header is refused, including an empty header. Declare request headers and semantic rules with `PlainAdmission`. A malformed header yields 400 with issues under `/headers`. Semantic rejection yields 422. The verifier can return a declared HTTP error, including typed details, through the ordinary correlated error envelope. Its successful identity belongs to this request and is passed directly to the socket handler. Even an anonymous endpoint declares an admission function, using `EmptyQuery()` for an empty header set.

<a id="recipe-authenticate-and-replace-device"></a>
## Verify the application proof

The worker obtains a ten-second challenge from the typed HTTP endpoint. It signs the connection ID, challenge ID, ASCII credential ID and nonce with the connect-specific prefix, then sends the ASN.1 ECDSA signature as unpadded base64url in a declared header. Admission checks the credential quota, verifies the signature and consumes the challenge atomically. A retry after a consumed challenge requires a fresh challenge even if capacity or transport checks later refused the upgrade.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/admission.go#plain-proof -->
```go
record, err := w.lookup(in)
if err != nil {
	return WorkerIdentity{}, err
}
digest := sha256.Sum256([]byte(strings.Join([]string{"worker/connect", record.Connection, record.Challenge.Challenge, string(in.Credential), record.Nonce}, "\n")))
if !ecdsa.VerifyASN1(record.public, digest[:], in.Signature) {
	return WorkerIdentity{}, w.failures.badProof
}
if err := ctx.Err(); err != nil {
	return WorkerIdentity{}, h.Unavailable.WithCause(err)
}
return w.consume(in, record)
```

Reserve the session against the admitted identity and approval revision. Install a deadline bounded by the licence expiry. A successfully installed session starts with `auth.ok`. Revocation before that frame commits can make the signed terminal update the first frame. A close or transport loss can prevent delivery. Recheck approval and generation after committing acceptance and before publishing the session for external sends.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/workers.go#plain-publish -->
```go
func (w *Workers) publish(ctx context.Context, id WorkerIdentity, p *session) (*session, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.rows[p.key.Worker]
	if !r.allowed || r.revision != id.Approval || r.Credential != id.Credential || r.pending != p || ctx.Err() != nil || !time.Now().Before(p.until) {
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

A session owns one timer and one outstanding renewal challenge. It issues `auth.renew` thirty seconds before expiry when the licence allows an extension. A valid `auth.prove` binds the same credential, connection and challenge. Publish the longer authority only after `ExpireAfter` accepts it. Replacement, revocation and handler exit cancel and join the timer callback. A quiet peer may remain connected while it responds to pings and its application deadline permits.

A registry can retain a typed connection. Any goroutine can use `Send`, `CloseWith`, `Close` and `ExpireAfter`. Only one `Read` can be active. One `Send` encodes at a time: a `Send` made while another is encoding returns `fault.Overloaded`, unless [`SendBackpressure`](#operate-the-listener) lets it wait. Send commits to the local queue. When the handler returns nil, the socket flushes committed output and attempts 1000. An error, panic or `runtime.Goexit` while open discards queued output and attempts 1011. Use a peer acknowledgement to confirm delivery.

When the peer closes with a close frame, `Read` still returns the messages that arrived whole before it, until the installed expiry or the server's shutdown, and then `fault.Closed`. The handler context is already cancelled, so give work for those messages its own context. Unread input is discarded when the handler returns, when the application calls `Close` or `CloseWith`, when the descriptor refuses a message, when the server ends the connection, and when the transport is lost before the server has read a close frame.

After the end of a connection, `Read`, `Send`, `CloseWith` and `ExpireAfter` return `fault.Closed` with a `*plain.ClosedError`. Its `Cause` says what ended the connection first, for a connection history or a presence record:

<!-- compiled-source: tests/fixtures/consumer/devicesocket/workers.go#plain-close-cause -->
```go
func (w *Workers) noteEnd(worker WorkerID, err error) {
	var closed *plain.ClosedError
	if !errors.As(err, &closed) {
		return // A message that the descriptor refused.
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rows[worker].lastEnd = closed.Cause
}
```

## Operate the listener

A prepared server with a recorder registers one aggregate collector for all its plain routes. Its `foundry_plain_socket_` metrics count admitted handoffs and socket owners, outstanding frames, retained wire bytes, unused reserved credit, refusals and close outcomes. Collector exhaustion or a name collision fails startup. Header and semantic refusals count as `invalid`. Verifier refusals count as `admission`. Metric labels exclude credentials, identities, private headers and peer reasons.

The manifest lists the endpoint as a raw GET with its access and middleware. Its declared admission errors and details schemas enter the full manifest catalogue. The raw route has no per-operation response table. TypeScript embeds the raw route inventory in its manifest. Callers use their protocol’s WebSocket client for message exchange. OpenAPI operations and generated HTTP methods describe the neighboring typed HTTP endpoints.

Apply trusted-proxy middleware before the host allowlist and IP rate limit. Configure the forwarded address and public scheme/authority sources for the actual proxy. The per-IP connection ceiling applies to the resolved client address, or to its /64 network for IPv6. Size it for workers behind one shared address. Reserve headroom for reconnections while older sessions drain, and include ordinary HTTP requests and co-mounted hub connections in the listener’s TCP and request limits.

Middleware must join the handler through actual return. A blocked admission keeps its HTTP permit and dependencies until the verifier exits, including after timeout or disconnect. It holds zero socket capacity. An ordinary late denial keeps its status, a late success selects 503, and a panic or Goexit selects 500. A disconnected peer or expired write deadline may prevent delivery. Previously committed responses remain with their writer. A valid upgrade through a writer without hijacking support receives 501 before any application admission code runs. For a successful upgrade, response middleware must forward the 101 status line immediately and support hijacking. If middleware buffers the 101, the binder closes the connection before the middleware can publish that response or substitute another status. Ordinary refusals before the binder writes 101 remain with HTTP. A writer panic during a reserved handshake also closes the connection, even before 101. In that case the peer receives EOF even if outer recovery middleware writes a 500.

Build the worker registry once per application and supply it at assembly. Run the HTTP kernel. Each process owns its own registry, including approval revisions and pending work. A deployment relying on a single registry must avoid overlapping process owners.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/assembly.go#plain-assembly -->
```go
builder := application.New(settings).Use(h.TrustedProxy(proxy))
builder.HTTP(func(application.Services) ([]h.RouteRegistration, error) {
	host := h.PublicURLs(h.PublicURLConfig{AllowedOrigins: []h.Origin{"https://workers.example.test"}})
	edge := h.Use(host, h.RateLimitByIP(limiter))
	reg, err := Registration(workers, edge)
	if err != nil {
		return nil, err
	}
	return []h.RouteRegistration{reg, workers.challengeRoute(edge), statusRoute(edge)}, nil
})
return builder.Build(ctx)
```

Every admitted peer reserves `MaxTerminalBytes` for its last message: the final message of `CloseWith` or `ExpireAfter`, or the answer to a rejected message. Without that setting it reserves `MaxMessageBytes`. Ordinary messages, encodes in progress and deadline preparations also consume credit. The socket, endpoint and 256 MiB listener limits all apply. An ordinary send that finds one of them exhausted returns overload immediately. With `SendBackpressure` it waits for the socket limit, but not for the two shared ones. Rate exhaustion and assembly timeout attempt close 1008. An oversized message gets 1009 and exhausted inbound capacity gets 1013. Assembly starts when the complete initial frame header arrives. Continuations share the same cutoff. Heartbeat bounds a stall before the header completes. Set `PingInterval` and `PongTimeout` for the deployment. The default `PongTimeoutCode` of 1006 closes the transport without a close frame. A private-use code requests a close frame when the transport remains writable.

Set `Backpressure` in the limits for a trusted peer that streams in bulk, such as a device that sends command output. Input beyond `MessagesPerSecond`, `InboundQueue` or `MaxQueuedBytes` then waits: the server stops reading, the transport slows the peer down, and nothing is lost or closed. `MaxQueuedBytes` must be at least `InboundQueue` + 2 messages of `MaxMessageBytes`, so one outgoing message fits however much input waits; without `SendBackpressure`, `Send` still returns `fault.Overloaded` when earlier answers have not been written yet. `MessagesPerSecond` (at most 10,000) becomes a speed limit, so set it to the throughput you want divided by the message size. An arriving message keeps room for `MaxMessageBytes` in its own connection and takes from the limits that all connections share what has arrived, plus at most 4 KiB for the part that comes next. When a shared limit is used up in the middle of a message, the connection closes with 1013. `AssemblyTimeout` starts when the message is admitted. The heartbeat treats paused or arriving input as a live peer and pings only when input is idle, so a handler that never reads keeps a dead connection until it reads again. `MaxTotalQueuedBytes` is shared by every connection of the endpoint: size it for `MaxConnections` times the reservation for the last message (`MaxTerminalBytes`, or `MaxMessageBytes` without it) plus the input in progress, because exhausting it still closes 1013.

Set `SendBackpressure` when several goroutines send, or when a sender produces faster than the peer reads. `Send` then waits for its turn, for a slot of `OutboundQueue` and for credit of `MaxQueuedBytes`, and returns the error of its context or `fault.Closed` when one of them ends first. Waiting calls are served in the order they came. A peer that stops reading ends the connection after `WriteTimeout`, which also ends every waiting `Send`. `MaxQueuedBytes` must be at least `InboundQueue` + 2 messages of `MaxMessageBytes`. `Send` leaves room for `InboundQueue` of them, because input that finds no credit closes the connection with 1013, or waits with `Backpressure`. At the smallest size one message is sent at a time, so give a sender in bulk more. Without `Backpressure`, input still gets 1013 when the handler does not read and `InboundQueue` is full. An exhausted `MaxTotalQueuedBytes` or listener limit still returns `fault.Overloaded`. Do not hold a lock during such a `Send` that the reader of the same connection needs.

Use `CloseWith` to flush committed output and one terminal reply. Use `Close` to discard queued output. Applications may use 1000, 1008 and private-use codes 4000 through 4999. The socket validates the close code first and returns `fault.Invalid` for an invalid code, even on a closed socket.

`ExpireAfter(after, final, code)` measures the duration from the call. Use `time.Until(at)` for a system-clock deadline or `at.Sub(appClock.Now())` for a deadline from an injected clock. Compute the duration immediately before the call, and enforce licence or session expiry in your application checks because the socket cutoff only closes the transport.

With a valid close code and an open socket, an installed expiry that is already due wins with its own final frame and close code. `ExpireAfter` returns `fault.Closed` if the socket was already closed or expires during this check. Otherwise, zero and negative durations expire the socket immediately with the supplied code, skip encoding the supplied frame, and return `fault.Closed`.

A first or shorter cutoff takes effect immediately. An extension preserves the old cutoff, code and frame until the new final is ready. Expiry or a winning close prevents late publication. A first or shorter cutoff that cannot reserve capacity, or that arrives while another `ExpireAfter` is still preparing its frame, closes the socket with 1008 and returns `fault.Overloaded`. An extension in the same state returns that error and keeps the installed cutoff. A final frame that fails to encode closes a first or shorter cutoff with 1011, while an extension keeps the installed cutoff unless the codec fails internally. If the new cutoff equals the installed cutoff, the socket keeps its final frame and close code. A transport failure or physical cutoff can interrupt delivery. During maintenance, established connections continue. During drain, the earliest socket, listener or application cutoff bounds physical I/O. Handler and codec ownership lasts through actual exit, including work admitted from another goroutine.

<a id="size-many-connections"></a>
### Size the endpoint for many connections

An idle connection holds its reservation as long as it is open. With messages of 1 MiB and no `MaxTerminalBytes`, 255 idle connections and one ordinary message fill the 256 MiB of the listener, and from there `Send` returns `fault.Overloaded` on every plain endpoint of the server. Set `MaxTerminalBytes` to the size of your largest final message, for example `4 << 10`. A larger one fails to encode: `CloseWith` then drops the queued output and closes with 1011, and `ExpireAfter` does what the paragraph above says about such a frame. Registration refuses a rejection frame that is larger. Ordinary messages keep `MaxMessageBytes`.

A client can hold `MaxMessageBytes` of the shared limits by sending that much of a message, until `AssemblyTimeout` ends it. Check who a client is in the admission step, before the upgrade: a protocol that signs in inside the socket gives this memory to strangers.

The server logs a warning at its start when the idle connections of an endpoint do not fit its bytes before `MaxConnections` is reached, with the number that fits, or when all endpoints together do not fit the listener. It starts anyway.

Three more limits count each open socket:

| Limit | Default | Where to raise it |
| --- | --- | --- |
| Requests that the server handles at once; an open plain socket is one | 1,024 | `http.server.max_concurrent_requests` |
| Open connections of the server | 4,096 | `http.server.max_connections` |
| Connections of each nginx worker; a proxied client uses two | 768 on Ubuntu | [`ACTION=nginx-connections`](deployment-host-services.md#connections-that-nginx-accepts) of the deploy tools |

<a id="recipe-test-device-protocol"></a>
## Test a signed exchange

The test host runs the prepared HTTP server over an in-process pipe with TCP addresses. Dial returns the first handshake response so tests can inspect refusals. Read the terminal reply and then observe the transport close status.

To test an application running on an address, such as one started with `testkit/application.RunHTTP`, call `plain.DialURL(ctx, url, headers)` from `testkit/websocket/plain`. It accepts `http`, `https`, `ws` and `wss` URLs, sends no Origin or subprotocol unless `headers` names one, and returns the same peer and first response; a redirect is returned as that response and is not followed. Behind a TLS front proxy with a private CA, pass `plain.WithHTTPClient` with a client that trusts it. The caller closes the peer.

<!-- compiled-source: tests/fixtures/consumer/devicesocket/router_test.go#plain-test-dial -->
```go
host := hostkit.Start(t, router, h.DefaultServerConfig())
headers := signedHeaders(t, connect, "lab-42", challenge)
peer, res, err := host.Dial(t.Context(), "/workers/connect", headers)
if err != nil || res.StatusCode != 101 {
	t.Fatal("upgrade failed", err)
}
```

Keep the router inventory visible through preparation. The kernel rejects capture prefixes that overlap a plain route. An opaque native wrapper can hide the inventory and permit upstream capture of a refused request. Such a wrapper cannot host a plain route.
