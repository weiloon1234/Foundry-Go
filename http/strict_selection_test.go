package http

import (
	"context"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStrictNativeSelectionAndFallbacks(t *testing.T) {
	scope := admissionScope(t)
	text := DefineEndpoint(textRoute("/text/{text}"), EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(scope))
	explicit := DefineEndpoint(DefineRoute(RouteSpec{ID: "text.head", Method: HEAD, Access: Public}, StaticPath("/text/explicit")), EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(scope))
	options := DefineEndpoint(DefineRoute(RouteSpec{ID: "options", Method: OPTIONS, Access: Public}, StaticPath("/options")), EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(scope))
	router, err := NewRouter(
		text.Handle(func(_ context.Context, in Input[textPath, NoQuery, NoBody]) (NoContent, error) {
			if in.Path.Text == "a/b" {
				return NoContent{}, NotFound
			}
			return NoContent{}, Conflict
		}),
		explicit.Handle(func(context.Context, Input[NoPath, NoQuery, NoBody]) (NoContent, error) {
			return NoContent{}, Forbidden
		}),
		options.Handle(func(context.Context, Input[NoPath, NoQuery, NoBody]) (NoContent, error) { return NoContent{}, nil }),
	)
	if err != nil {
		t.Fatal(err)
	}
	spa := DefaultSPAConfig()
	spa.Prefix = "/web"
	router, err = router.WithSPA("web", assetsForTest(t, DefaultAssetsConfig(FilesystemAssets(assetFixture()))), spa)
	if err != nil {
		t.Fatal(err)
	}
	router, err = router.WithFallbacks(DefineFallback("pages.missing", fallbackPrefix(t, "/pages"), stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		if route, ok := MatchedRoute(r.Context()); !ok || route.ID != "pages.missing" {
			t.Error("missing fallback attribution")
		}
		w.WriteHeader(410)
		_, _ = w.Write([]byte("page retired"))
	}), DefaultFallbackConfig()))
	if err != nil {
		t.Fatal(err)
	}
	h, err := ApplyMiddleware(router, CORS(CORSConfig{Origins: []Origin{"https://example.test"}, Methods: []Method{GET}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, target, origin string
		status                 int
		body                   string
		shared                 ErrorCode
	}{
		{"GET", "/strict/text/a%2Fb", "", 404, `{"code":"bad_request"}`, ""},
		{"GET", "/strict/text/%2F", "", 400, "", BadRequest},
		{"HEAD", "/strict/text/a", "", 409, "", ""},
		{"HEAD", "/strict/text/explicit", "", 403, "", ""},
		{"POST", "/strict/text/a", "", 405, "", MethodNotAllowed},
		{"GET", "/strict/missing", "", 404, "", NotFound},
		{"OPTIONS", "/strict/options", "https://denied.test", 403, `{"code":"bad_request"}`, ""},
		{"OPTIONS", "/strict/options", "https://example.test", 204, "", ""},
		{"OPTIONS", "/strict/text/a", "https://denied.test", 403, "", Forbidden},
		{"GET", "/web/dashboard", "", 200, "<main>SPA shell</main>", ""},
		{"GET", "/pages/missing", "", 410, "page retired", ""},
	} {
		r := httptest.NewRequest(tc.method, tc.target, nil)
		r.Header.Set("Accept", "text/html")
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Access-Control-Request-Method", "GET")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s %s: %d %q", tc.method, tc.target, w.Code, w.Body.String())
		}
		if tc.shared != "" {
			if got := decodeFailure(t, w); got.Code != tc.shared || got.Status != tc.status {
				t.Fatalf("%s %s shared error: %+v", tc.method, tc.target, got)
			}
		} else if w.Body.String() != tc.body {
			t.Fatalf("%s %s: %q want %q", tc.method, tc.target, w.Body.String(), tc.body)
		}
		if tc.status == 405 && w.Header().Get("Allow") != "GET, HEAD" {
			t.Fatal("native Allow", w.Header())
		}
	}
}

func TestStrictFreshDispatch(t *testing.T) {
	for _, parallel := range []bool{false, true} {
		name := "separate-recorder"
		if parallel {
			name = "concurrent"
		}
		t.Run(name, func(t *testing.T) {
			var entry stdhttp.Handler
			var entered, release chan struct{}
			makeRoute := func(id string, scope Scope) Endpoint[NoPath, NoQuery, NoBody, NoContent] {
				route := DefineRoute(RouteSpec{ID: RouteID(id), Method: GET, Access: Public}, StaticPath("/"+id))
				return DefineEndpoint(route, EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(scope))
			}
			child := makeRoute("child", sourceScope(t)).Handle(func(context.Context, downloadRequest) (NoContent, error) {
				if parallel {
					entered <- struct{}{}
					<-release
					return NoContent{}, nil
				}
				return NoContent{}, Forbidden
			})
			ordinary := makeRoute("ordinary", DefineScope("", "")).Handle(func(context.Context, downloadRequest) (NoContent, error) { return NoContent{}, Forbidden })
			parent := makeRoute("parent", admissionScope(t)).Handle(func(ctx context.Context, _ downloadRequest) (NoContent, error) {
				check := func(path string) {
					rec := httptest.NewRecorder()
					entry.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, "GET", path, nil))
					if parallel {
						if rec.Code != 204 || rec.Body.Len() != 0 || rec.Header().Get("Cache-Control") != "no-store" {
							t.Error("child success", rec.Code, rec.Body)
						}
						return
					}
					if rec.Code != 403 {
						t.Errorf("%s status %d", path, rec.Code)
						return
					}
					if path == "/ordinary" {
						if !strings.Contains(rec.Body.String(), `"error_code":"forbidden"`) {
							t.Error("ordinary dispatch", rec.Body)
						}
					} else if rec.Body.String() != `{"code":"forbidden"}` {
						t.Error("child dispatch", rec.Body)
					}
				}
				if parallel {
					entered, release = make(chan struct{}, 2), make(chan struct{})
					var children sync.WaitGroup
					for range 2 {
						children.Go(func() { check("/strict/child") })
					}
					// Both handlers have acquired their own response before either publishes.
					<-entered
					<-entered
					close(release)
					children.Wait()
				} else {
					check("/strict/child")
					check("/ordinary")
				}
				return NoContent{}, Forbidden
			})
			router, err := NewRouter(parent, child, ordinary)
			if err != nil {
				t.Fatal(err)
			}
			wrapped, err := ApplyMiddleware(router, SecurityHeaders(DefaultSecurityHeadersConfig()))
			if err != nil {
				t.Fatal(err)
			}
			nested, err := ApplyMiddleware(wrapped, ETags(DefaultETagConfig()))
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range []stdhttp.Handler{router, nested, newHandlerLifetime().wrap(nested, nil, DefaultServerConfig())} {
				entry = h
				rec := httptest.NewRecorder()
				entry.ServeHTTP(rec, httptest.NewRequest("GET", "/strict/parent", nil))
				if rec.Code != 403 || rec.Body.String() != `{"code":"bad_request"}` {
					t.Fatal("parent dispatch", rec.Code, rec.Body)
				}
			}
		})
	}
}

func TestKernelParentDirectRouterChildren(t *testing.T) {
	for _, strict := range []bool{false, true} {
		group := DefineScope("", "")
		if strict {
			group = group.WithErrorPolicy(identityPolicy[ServiceFailure](t))
		}
		endpoint := func(id RouteID, timeout time.Duration) Endpoint[NoPath, NoQuery, NoBody, NoContent] {
			route := DefineRoute(RouteSpec{ID: id, Method: GET, Access: Public}, StaticPath("/"+string(id)), Timeout(timeout))
			return DefineEndpoint(route, EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(group))
		}
		var router *Router
		type callerDeadline struct{}
		entered, release := make(chan struct{}, 2), make(chan struct{})
		child := endpoint("child", time.Minute).Handle(func(ctx context.Context, _ downloadRequest) (NoContent, error) {
			if ctx.Value(applicationValue{}) != "kept" {
				t.Error("child lost application context")
			}
			if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(ctx.Value(callerDeadline{}).(time.Time)) {
				t.Error("child lost caller deadline")
			}
			entered <- struct{}{}
			<-release
			return NoContent{}, nil
		})
		parent := endpoint("parent", 2*time.Minute).Handle(func(ctx context.Context, _ downloadRequest) (NoContent, error) {
			ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			ctx = context.WithValue(ctx, callerDeadline{}, deadline)
			var children sync.WaitGroup
			for range 2 {
				children.Go(func() {
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, "GET", "/child", nil))
					if rec.Code != 204 || rec.Body.Len() != 0 {
						t.Errorf("child: %d %q", rec.Code, rec.Body)
					}
				})
			}
			<-entered
			<-entered
			close(release)
			children.Wait()
			return NoContent{}, Conflict
		})
		var err error
		router, err = NewRouter(parent, child)
		if err != nil {
			t.Fatal(err)
		}
		cfg := DefaultServerConfig()
		cfg.RequestTimeout = 3 * time.Minute
		var events []RequestEvent
		handler := newHandlerLifetime().wrap(router, nil, cfg, RequestObserverFunc(func(_ context.Context, event RequestEvent) { events = append(events, event) }))
		ctx := context.WithValue(t.Context(), applicationValue{}, "kept")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/parent", nil))
		if w.Code != 409 || len(events) != 1 || events[0].Route != "parent" || events[0].Result.Status != 409 || events[0].Bytes != int64(w.Body.Len()) {
			t.Fatalf("strict=%v parent: %d %q observer %+v", strict, w.Code, w.Body, events)
		}
	}
}

type countingPresentationContext struct {
	context.Context
	lookups int
}

func (c *countingPresentationContext) Value(key any) any {
	if _, ok := key.(presentationKey); ok {
		c.lookups++
	}
	return c.Context.Value(key)
}

func TestOrdinaryMiddlewareSelectsPresentationOnce(t *testing.T) {
	router, err := NewRouter(policyProbe("probe", DefineScope("", "")))
	if err != nil {
		t.Fatal(err)
	}
	var wrapped stdhttp.Handler = router
	for depth := range 5 {
		ctx := &countingPresentationContext{Context: t.Context()}
		w := httptest.NewRecorder()
		wrapped.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/probe", nil))
		if ctx.lookups != 1 || w.Code != 204 {
			t.Fatalf("depth %d: lookups %d, status %d", depth, ctx.lookups, w.Code)
		}
		wrapped, err = ApplyMiddleware(wrapped, SecurityHeaders(DefaultSecurityHeadersConfig()))
		if err != nil {
			t.Fatal(err)
		}
	}
}
