package http

import (
	"bytes"
	"context"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
)

func TestOrdinaryChildInheritsKernelBodyLimit(t *testing.T) {
	var router *Router
	var childCalls int
	child := HandleRaw(DefineRoute(RouteSpec{ID: "child", Method: POST, Access: Public}, StaticPath("/child")), func(w stdhttp.ResponseWriter, _ *stdhttp.Request, _ NoPath) {
		childCalls++
		w.WriteHeader(204)
	})
	parent := HandleRaw(DefineRoute(RouteSpec{ID: "parent", Method: GET, Access: Public}, StaticPath("/parent")), func(w stdhttp.ResponseWriter, r *stdhttp.Request, _ NoPath) {
		child := httptest.NewRecorder()
		router.ServeHTTP(child, httptest.NewRequestWithContext(r.Context(), "POST", "/child", strings.NewReader("123456")))
		if child.Code != 413 || decodeFailure(t, child).Code != PayloadTooLarge {
			t.Errorf("child: %d %q", child.Code, child.Body)
		}
		w.WriteHeader(204)
	})
	var err error
	router, err = NewRouter(parent, child)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultServerConfig()
	cfg.MaxBodyBytes = 4
	var events []RequestEvent
	h := newHandlerLifetime().wrap(router, nil, cfg, RequestObserverFunc(func(_ context.Context, e RequestEvent) { events = append(events, e) }))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/parent", nil))
	// A nested direct dispatch shares the kernel scope. Its last match labels
	// the single completion event; the parent owns the observed writer.
	if childCalls != 0 || w.Code != 204 || len(events) != 1 || events[0].Route != "child" || events[0].Result.Status != 204 {
		t.Fatalf("child calls %d, parent %d, events %+v", childCalls, w.Code, events)
	}
}

func TestOrdinaryNativeForwardingKeepsRouteAndTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const timeout = 2 * time.Minute
		route := DefineRoute(RouteSpec{ID: "one", Method: GET, Access: Public}, StaticPath("/one"), Timeout(timeout))
		router, err := NewRouter(HandleRaw(route, func(w stdhttp.ResponseWriter, r *stdhttp.Request, _ NoPath) {
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) != timeout || r.Context().Value(applicationValue{}) != "kept" {
				t.Errorf("route deadline %v, value %v", time.Until(deadline), r.Context().Value(applicationValue{}))
			}
			w.WriteHeader(204)
		}))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range []stdhttp.Handler{router, stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) { router.ServeHTTP(w, r) })} {
			var event RequestEvent
			cfg := DefaultServerConfig()
			cfg.RequestTimeout = 25 * time.Second
			h := newHandlerLifetime().wrap(entry, nil, cfg, RequestObserverFunc(func(_ context.Context, e RequestEvent) { event = e }))
			w := httptest.NewRecorder()
			ctx := context.WithValue(t.Context(), applicationValue{}, "kept")
			h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/one", nil))
			if w.Code != 204 || event.Route != "one" || event.Result.Status != 204 {
				t.Fatal(w.Code, event)
			}
		}
	})
}

func TestOrdinaryMiddlewarePreservesRouterAndEmbeddedUpload(t *testing.T) {
	limit := DefaultEndpointLimits().Multipart.Bytes
	pool := claimedUploadTestPool(t, 1, limit)
	calls := 0
	router, err := NewRouter(admittedEndpoint(t, pool).Handle(func(context.Context, multipartRequestInput) (NoContent, error) {
		calls++
		return NoContent{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	assertRouter := DefineMiddleware("assert.router", func(next stdhttp.Handler) (stdhttp.Handler, error) {
		if next.(*Router) != router {
			t.Error("constructor received a different router")
		}
		return next, nil
	})
	if _, err := ApplyMiddleware(router, assertRouter); err != nil {
		t.Fatal(err)
	}
	type embedded struct{ *Router }
	for _, input := range []stdhttp.Handler{router, embedded{router}} {
		wrapped, err := ApplyMiddleware(input, SecurityHeaders(DefaultSecurityHeadersConfig()))
		if err != nil {
			t.Fatal(err)
		}
		routes, pools := captureRouteInventory(wrapped), uploadPools(wrapped)
		if len(routes) != 1 || len(pools) != 1 || pools[0] != pool || routeBodyCeiling(wrapped) != limit {
			t.Fatalf("routes %d pools %d ceiling %d; want 1, 1, %d", len(routes), len(pools), routeBodyCeiling(wrapped), limit)
		}
		encoded, media := multipartWire(t, primaryUpload("sample"))
		req := httptest.NewRequest("POST", "/uploads", bytes.NewReader(encoded))
		req.Header.Set("Content-Type", media)
		w := httptest.NewRecorder()
		newHandlerLifetime().wrap(wrapped, nil, DefaultServerConfig()).ServeHTTP(w, req)
		if w.Code != 204 {
			t.Fatal(w.Code, w.Body)
		}
	}
	if calls != 2 {
		t.Fatalf("upload calls %d", calls)
	}
}

type ordinaryRejectingHandler struct{}

func (*ordinaryRejectingHandler) ServeHTTP(w stdhttp.ResponseWriter, r *stdhttp.Request) {
	_ = WriteError(w, r, Forbidden)
}

func emptyOrdinaryRejector(t *testing.T) stdhttp.Handler {
	t.Helper()
	empty, err := NewRouter()
	if err != nil {
		t.Fatal(err)
	}
	app := &ordinaryRejectingHandler{}
	child, err := ApplyMiddleware(empty, DefineMiddleware("reject", func(next stdhttp.Handler) (stdhttp.Handler, error) {
		if next != empty {
			t.Fatalf("constructor received %T", next)
		}
		return app, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	child, err = ApplyMiddleware(child, DefineMiddleware("identity", func(next stdhttp.Handler) (stdhttp.Handler, error) {
		if next.(*ordinaryRejectingHandler) != app {
			t.Fatal("handler identity changed")
		}
		return next, nil
	}))
	if err != nil || child != app {
		t.Fatalf("child %T, %v", child, err)
	}
	return child
}

func TestOrdinaryEmptyMiddlewareHandlerIdentity(t *testing.T) {
	child := emptyOrdinaryRejector(t)
	w := httptest.NewRecorder()
	child.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 403 || w.Body.String() != "{\"status\":403,\"error_code\":\"forbidden\",\"message\":\"Access denied\"}\n" {
		t.Fatalf("ordinary child %d %q", w.Code, w.Body)
	}
}

func TestOrdinaryMiddlewareWireParity(t *testing.T) {
	detector, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 1, MaxShapes: 1})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{ReplaceAttr: func(_ []string, attribute slog.Attr) slog.Attr {
		if attribute.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return attribute
	}}))
	var writer stdhttp.ResponseWriter
	route := DefineRoute(RouteSpec{ID: "ordinary", Method: GET, Access: Public}, StaticPath("/ordinary"))
	router, err := NewRouter(HandleRaw(route, func(w stdhttp.ResponseWriter, r *stdhttp.Request, _ NoPath) {
		if w != writer {
			t.Error("middleware replaced the response writer")
		}
		for range 2 {
			detector.Observe(r.Context(), database.QueryEvent{Statement: "select id from records"})
		}
		detector.Observe(r.Context(), database.QueryEvent{Statement: "select id from members"})
		if r.URL.RawQuery == "reject" {
			_ = WriteError(w, r, BadRequest)
			return
		}
		w.WriteHeader(204)
	}))
	if err != nil {
		t.Fatal(err)
	}
	checkRouter := DefineMiddleware("test.check_router", func(next stdhttp.Handler) (stdhttp.Handler, error) {
		if next != router {
			t.Errorf("constructor received %T instead of the original router", next)
		}
		return next, nil
	})
	chain, err := ApplyMiddleware(router, StatementDetector(detector, logger), checkRouter)
	if err != nil {
		t.Fatal(err)
	}
	for _, kernel := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "kernel"}[kernel], func(t *testing.T) {
			checkOrdinaryMiddlewareWireDepths(t, chain, kernel, &writer, &logs)
		})
	}
}

func checkOrdinaryMiddlewareWireDepths(t *testing.T, chain stdhttp.Handler, kernel bool, writer *stdhttp.ResponseWriter, logs *bytes.Buffer) {
	t.Helper()
	probes := []struct {
		method, path string
		status       int
	}{{"GET", "/ordinary", 204}, {"GET", "/ordinary?reject", 400}, {"GET", "/missing", 404}, {"POST", "/ordinary", 405}}
	type wire struct {
		header     stdhttp.Header
		body, logs string
	}
	baseline := make([]wire, len(probes))
	for depth := range 5 {
		entry := chain
		if kernel {
			entry = newHandlerLifetime().wrap(chain, nil, DefaultServerConfig())
		}
		for i, probe := range probes {
			logs.Reset()
			w := httptest.NewRecorder()
			*writer = w
			entry.ServeHTTP(w, httptest.NewRequest(probe.method, probe.path, nil))
			if w.Code != probe.status {
				t.Fatalf("depth %d %s %s: status %d, want %d", depth, probe.method, probe.path, w.Code, probe.status)
			}
			header := w.Result().Header.Clone()
			body := w.Body.String()
			if requestID := header.Get(RequestIDHeader); requestID != "" {
				body = strings.ReplaceAll(body, requestID, "request-id")
				header.Set(RequestIDHeader, "request-id")
			}
			got := wire{header, body, logs.String()}
			if depth == 0 {
				baseline[i] = got
				if i < 2 {
					first := strings.Index(got.logs, "repeated database statement shape")
					if first < 0 || strings.Index(got.logs, "database statement shape observation incomplete") <= first || !strings.Contains(got.logs, `"count":2,"threshold":1`) {
						t.Fatal(got.logs)
					}
				} else if got.logs != "" {
					t.Fatal(got.logs)
				}
			} else if !reflect.DeepEqual(got, baseline[i]) {
				t.Fatalf("depth %d %s %s: got %+v, want %+v", depth, probe.method, probe.path, got, baseline[i])
			}
		}
		if depth == 4 {
			break
		}
		previous := chain
		pass := DefineMiddleware("test.pass", func(next stdhttp.Handler) (stdhttp.Handler, error) {
			if reflect.TypeOf(next) != reflect.TypeOf(previous) {
				t.Errorf("constructor received %T, want %T", next, previous)
			}
			return next, nil
		})
		var err error
		chain, err = ApplyMiddleware(chain, pass)
		if err != nil {
			t.Fatal(err)
		}
	}
}
