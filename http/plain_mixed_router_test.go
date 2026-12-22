package http

import (
	"context"
	"io"
	"log/slog"
	stdhttp "net/http"
	"net/netip"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func TestPlainPreparedInventoryAndNeighbors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := plain.DefaultLimits()
		l.MaxConnections, l.MaxConnectionsPerIP = 1, 1
		opened := make(chan struct{}, 2)
		socket := socketRoute(l, func(ctx context.Context, _ plainTestSocket) error { opened <- struct{}{}; <-ctx.Done(); return nil }, BodyLimit(4))
		head := HandleRaw(DefineRoute(RouteSpec{ID: "workers.head", Method: HEAD, Access: Public}, StaticPath("/workers/connect")), func(w stdhttp.ResponseWriter, _ *stdhttp.Request, _ NoPath) { w.WriteHeader(204) })
		router, err := NewRouter(socket, head)
		if err != nil {
			t.Fatal(err)
		}
		assets := assetsForTest(t, DefaultAssetsConfig(FilesystemAssets(assetFixture())))
		router, err = router.WithSPA("web", assets, DefaultSPAConfig())
		if err != nil {
			t.Fatal(err)
		}
		prefix, _ := ParsePathPrefix("/status")
		router, err = router.WithFallbacks(DefineFallback("status", prefix, stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, _ *stdhttp.Request) { w.WriteHeader(202) }), DefaultFallbackConfig()))
		if err != nil {
			t.Fatal(err)
		}
		handler, err := ApplyMiddleware(router, Compression(DefaultCompressionConfig()), ETags(DefaultETagConfig()))
		if err != nil {
			t.Fatal(err)
		}
		recorder := captureTestRecorder(t)
		opt := WithWebhookCapture(recorder, captureDeclaration(t, "/workers"))
		for _, handler := range []stdhttp.Handler{router, handler} {
			if _, err := Prepare(handler, DefaultServerConfig(), slog.New(slog.DiscardHandler), opt); err == nil {
				t.Fatal("overlapping capture accepted")
			}
		}
		opaque, _ := runPipeServer(t, t.Context(), stdhttp.HandlerFunc(handler.ServeHTTP), opt)
		p := openWire(t, opaque)
		res := p.request(t, "GET", "/workers/connect", upgradeHeaders)
		if res.StatusCode != 503 {
			t.Fatal("opaque wrapper upgraded", res.Status)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		_ = p.Close()
		if snapshot := captureTestTake(t, recorder); snapshot.Metadata.Method != "GET" {
			t.Fatal("missing capture at opaque boundary")
		}

		a, stop := runPipeServer(t, t.Context(), handler)
		b, _ := runPipeServer(t, t.Context(), handler)
		for _, tt := range []struct {
			method, path, headers string
			status                int
		}{
			{"HEAD", "/workers/connect", "", 204}, {"POST", "/workers/connect", "", 405},
			{"GET", "/workers//connect", "", stdhttp.StatusTemporaryRedirect}, {"GET", "/workers/%63onnect", upgradeHeaders, 400},
			{"GET", "/workers/connect?", upgradeHeaders, 400}, {"GET", "/workers/connect", upgradeHeaders + "Origin:\r\n", 403},
			{"GET", "/workers/connect", upgradeHeaders + "Sec-WebSocket-Protocol:\r\n", 400},
			{"GET", "/page", "Accept: text/html\r\n", 200}, {"GET", "/status/detail", "", 202},
		} {
			p := openWire(t, a)
			res := p.request(t, tt.method, tt.path, tt.headers)
			if res.StatusCode != tt.status {
				t.Fatalf("%s %s: %s", tt.method, tt.path, res.Status)
			}
			res.Body.Close()
			_ = p.Conn.Close()
		}
		p = openWire(t, a)
		if _, err := io.WriteString(p.Conn, "GET /workers/connect HTTP/1.1\r\nHost: worker.test\r\nContent-Length: 5\r\nExpect: 100-continue\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		if res, err := stdhttp.ReadResponse(p.Reader, nil); err != nil || res.StatusCode != 413 {
			t.Fatal("route body ceiling", res, err)
		}
		_ = p.Conn.Close()
		first := openWire(t, a)
		if first.request(t, "GET", "/workers/connect", upgradeHeaders).StatusCode != 101 {
			t.Fatal("first upgrade failed")
		}
		<-opened
		extra := openWire(t, a)
		if extra.request(t, "GET", "/workers/connect", upgradeHeaders).StatusCode != 503 {
			t.Fatal("limit ignored")
		}
		_ = extra.Conn.Close()
		second := openWire(t, b)
		if second.request(t, "GET", "/workers/connect", upgradeHeaders).StatusCode != 101 {
			t.Fatal("listener capacity shared")
		}
		<-opened
		stop()
		first.closed(t, 1001)
		second.frame(t, 9, true, []byte("live"))
		if op, b := second.next(t); op != 10 || string(b) != "live" {
			t.Fatal("independent listener drained")
		}
	})
}

func TestPlainUploadInventorySurvivesAssembly(t *testing.T) {
	pool := uploadTestPool(t, 1, DefaultEndpointLimits().Multipart.Bytes)
	e := admittedEndpoint(t, pool)
	router, err := NewRouter(e.Handle(func(context.Context, multipartRequestInput) (NoContent, error) { return NoContent{}, nil }), socketRoute(plain.DefaultLimits(), func(context.Context, plainTestSocket) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := ApplyMiddleware(router)
	if err != nil {
		t.Fatal(err)
	}
	pipe, _ := runPipeServer(t, t.Context(), handler)
	wire, media := multipartWire(t, primaryUpload("hello"))
	p := openWire(t, pipe)
	req, err := stdhttp.NewRequest("POST", "http://worker.test/uploads", strings.NewReader(string(wire)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", media)
	if err := req.Write(p.Conn); err != nil {
		t.Fatal(err)
	}
	res, err := stdhttp.ReadResponse(p.Reader, req)
	if err != nil || res.StatusCode != 204 {
		t.Fatal("neighboring upload failed", res, err)
	}
}

func TestPlainPublicHostAndIPCapacity(t *testing.T) {
	limits := plain.DefaultLimits()
	limits.MaxConnectionsPerIP = 1
	addresses := make(chan netip.Addr, 2)
	router, err := NewRouter(socketRoute(limits, func(ctx context.Context, _ plainTestSocket) error {
		addresses <- ClientIP(ctx)
		<-ctx.Done()
		return nil
	}, Use(PublicURLs(PublicURLConfig{AllowedOrigins: []Origin{"https://edge.example.test"}}))))
	if err != nil {
		t.Fatal(err)
	}
	proxy := TrustedProxyConfig{
		Proxies: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32")},
		Headers: []ProxyHeader{XForwardedForHeader()}, OriginHeaders: []ProxyOriginHeader{XForwardedOriginHeaders()},
	}
	handler, err := ApplyMiddleware(router, TrustedProxy(proxy))
	if err != nil {
		t.Fatal(err)
	}
	pipe, _ := runPipeServer(t, t.Context(), handler)
	for _, tc := range []struct {
		host, ip string
		status   int
	}{
		{"wrong.example.test", "198.51.100.1", 400},
		{"edge.example.test", "198.51.100.1", 101},
		{"edge.example.test", "198.51.100.1", 503},
		{"edge.example.test", "198.51.100.2", 101},
	} {
		p := openWire(t, pipe)
		headers := upgradeHeaders + "X-Forwarded-Proto: https\r\nX-Forwarded-Host: " + tc.host + "\r\nX-Forwarded-For: " + tc.ip + "\r\n"
		res := p.request(t, "GET", "/workers/connect", headers)
		if res.StatusCode != tc.status {
			t.Fatal(res.Status)
		}
		if res.StatusCode == 101 && <-addresses != netip.MustParseAddr(tc.ip) {
			t.Fatal("socket lost trusted client attribution")
		}
	}
}

func TestPlainRateLimitBeforeUpgrade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		limiter, err := ratelimit.Define("workers", keyspace.TextKeys[netip.Addr](), ratelimit.PerSecond(1)).Bind(rateStore(t, nil))
		if err != nil {
			t.Fatal(err)
		}
		router, err := NewRouter(socketRoute(plain.DefaultLimits(), func(ctx context.Context, _ plainTestSocket) error { calls.Add(1); <-ctx.Done(); return nil }, Use(RateLimitByIP(limiter))))
		if err != nil {
			t.Fatal(err)
		}
		pipe, _ := runPipeServer(t, t.Context(), router)
		if openWire(t, pipe).request(t, "GET", "/workers/connect", upgradeHeaders).StatusCode != 101 {
			t.Fatal("first upgrade refused")
		}
		res := openWire(t, pipe).request(t, "GET", "/workers/connect", upgradeHeaders)
		synctest.Wait()
		if res.StatusCode != 429 || res.Header.Get("Retry-After") != "1" || calls.Load() != 1 {
			t.Fatal("second request bypassed the rate limit", res.Status)
		}
	})
}

func TestPlainPreservesNonAdopterObjectSizes(t *testing.T) {
	if reflect.TypeFor[uintptr]().Size() != 8 {
		t.Skip("the pre-socket size baseline is for 64-bit targets")
	}
	for typ, limit := range map[reflect.Type]uintptr{
		reflect.TypeFor[requestScope]():     160,
		reflect.TypeFor[observedResponse](): 72,
		reflect.TypeFor[RouteInfo]():        192,
	} {
		if size := typ.Size(); size > limit {
			t.Errorf("%s occupies %d bytes; non-adopter baseline is %d", typ, size, limit)
		}
	}
}
