package http

import (
	"context"
	stdhttp "net/http"
	"net/http/httptest"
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
