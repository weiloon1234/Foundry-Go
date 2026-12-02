package http

import (
	"context"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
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

type countingPresentationContext struct {
	context.Context
	lookups int
}

func (c *countingPresentationContext) Value(key any) any {
	if k := reflect.TypeOf(key); k != nil && strings.Contains(strings.ToLower(k.Name()), "presentation") {
		c.lookups++
	}
	return c.Context.Value(key)
}

type countingPresentationWriter struct {
	*httptest.ResponseRecorder
	lookups int
}

func (w *countingPresentationWriter) responsePresentation() *strictResponse {
	w.lookups++
	return nil
}

func TestOrdinaryPresentationLookupPerEntry(t *testing.T) {
	router, err := NewRouter(policyProbe("probe", DefineScope("", "")))
	if err != nil {
		t.Fatal(err)
	}
	var wrapped stdhttp.Handler = router
	for depth := range 5 {
		for _, entry := range []stdhttp.Handler{wrapped, newHandlerLifetime().wrap(wrapped, nil, DefaultServerConfig())} {
			for _, tc := range []struct {
				path   string
				status int
			}{{"/probe", 204}, {"/missing", 404}} {
				ctx := &countingPresentationContext{Context: t.Context()}
				w := &countingPresentationWriter{ResponseRecorder: httptest.NewRecorder()}
				entry.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", tc.path, nil))
				if ctx.lookups != 0 || w.lookups != 0 || w.Code != tc.status {
					t.Fatalf("depth %d %s: context %d writer %d status %d", depth, tc.path, ctx.lookups, w.lookups, w.Code)
				}
			}
		}
		t.Logf("depth %d: zero presentation lookups for direct and kernel success and miss", depth)
		wrapped, err = ApplyMiddleware(wrapped, SecurityHeaders(DefaultSecurityHeadersConfig()))
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestStrictParentEmptyOrdinaryMiddleware(t *testing.T) {
	child := emptyOrdinaryRejector(t)
	route := DefineRoute(RouteSpec{ID: "parent", Method: GET, Access: Public}, StaticPath("/parent"))
	ep := DefineEndpoint(route, EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(admissionScope(t)))
	parent, err := NewRouter(ep.Handle(func(ctx context.Context, _ downloadRequest) (NoContent, error) {
		rec := httptest.NewRecorder()
		child.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, "GET", "/", nil))
		if rec.Code != 403 || rec.Body.String() != "{\"status\":403,\"error_code\":\"forbidden\",\"message\":\"Access denied\"}\n" {
			t.Errorf("child %d %q", rec.Code, rec.Body)
		}
		return NoContent{}, Forbidden
	}))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	parent.ServeHTTP(rec, httptest.NewRequest("GET", "/strict/parent", nil))
	if rec.Code != 403 || rec.Body.String() != `{"code":"bad_request"}` {
		t.Fatalf("parent %d %q", rec.Code, rec.Body)
	}
}

func TestStrictEmbeddedRouterAssembly(t *testing.T) {
	route := DefineRoute(RouteSpec{ID: "conflict", Method: GET, Access: Public}, StaticPath("/conflict"))
	ep := DefineEndpoint(route, EmptyQuery(), EmptyBody(), EmptyResponse(204), Within(sourceScope(t)))
	router, err := NewRouter(ep.Handle(func(context.Context, downloadRequest) (NoContent, error) { return NoContent{}, Conflict }))
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := ApplyMiddleware(router, Compression(DefaultCompressionConfig()))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/strict/conflict", nil)
	req.Header.Set("Accept-Encoding", "identity;q=0, *;q=0")
	w := httptest.NewRecorder()
	compressed.ServeHTTP(w, req)
	if w.Code != 409 || w.Body.String() != `{"code":"conflict"}` {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	// The ordinary localization walk has a bounded unwrap depth. Strict
	// buffering writers know their owner even beyond that depth.
	for range 40 {
		compressed, err = ApplyMiddleware(compressed, Compression(DefaultCompressionConfig()))
		if err != nil {
			t.Fatal(err)
		}
	}
	w = httptest.NewRecorder()
	compressed.ServeHTTP(w, req)
	if w.Code != 409 || w.Body.String() != `{"code":"conflict"}` {
		t.Fatalf("nested compression: %d %q", w.Code, w.Body)
	}
	embedded := struct{ *Router }{router}
	_, chainErr := ApplyMiddleware(embedded, Compression(DefaultCompressionConfig()))
	_, serverErr := Prepare(embedded, DefaultServerConfig(), slog.Default())
	for _, err := range []error{chainErr, serverErr} {
		if err == nil || !strings.Contains(err.Error(), "conflict") || !strings.Contains(err.Error(), "register the *Router itself") {
			t.Fatalf("embedded registration: %v", err)
		}
	}
}
