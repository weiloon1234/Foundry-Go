package http

import (
	"context"
	"errors"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/idempotency"
)

// A fallback answers unmatched GET/HEAD requests only; routes, method errors
// and other methods keep their ordinary responses.
func TestRouterFallbackServesUnmatchedNavigationOnly(t *testing.T) {
	t.Parallel()
	router, err := NewRouter(HandleRaw(DefineRoute(RouteSpec{ID: "home", Method: GET, Access: Public}, StaticPath("/home")), func(w stdhttp.ResponseWriter, _ *stdhttp.Request, _ NoPath) {
		w.WriteHeader(204)
	}))
	if err != nil {
		t.Fatal(err)
	}
	root := fallbackPrefix(t, "/")
	var matched RouteID
	withFallback, err := router.WithFallbacks(DefineFallback("pages.missing", root, stdhttp.HandlerFunc(func(w stdhttp.ResponseWriter, r *stdhttp.Request) {
		info, _ := MatchedRoute(r.Context())
		matched = info.ID
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(stdhttp.StatusNotFound)
		if r.Method != "HEAD" {
			_, _ = w.Write([]byte("<h1>Missing</h1>"))
		}
	}), DefaultFallbackConfig()))
	if err != nil {
		t.Fatal(err)
	}
	serve := func(handler stdhttp.Handler, method, target string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, target, nil))
		return response
	}
	if response := serve(withFallback, "GET", "/nowhere"); response.Code != 404 || response.Body.String() != "<h1>Missing</h1>" || matched != "pages.missing" {
		t.Fatal("fallback did not serve", response.Code, response.Body.String(), matched)
	}
	if response := serve(withFallback, "HEAD", "/nowhere"); response.Code != 404 || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/html") {
		t.Fatal("HEAD fallback", response.Code)
	}
	if response := serve(withFallback, "GET", "/home"); response.Code != 204 {
		t.Fatal("declared route intercepted", response.Code)
	}
	if response := serve(withFallback, "POST", "/home"); response.Code != 405 || decodeFailure(t, response).Code != MethodNotAllowed {
		t.Fatal("method error intercepted", response.Code)
	}
	if response := serve(withFallback, "POST", "/nowhere"); response.Code != 404 || decodeFailure(t, response).Code != NotFound {
		t.Fatal("non-navigation method reached fallback", response.Code)
	}
	if response := serve(router, "GET", "/nowhere"); response.Code != 404 || decodeFailure(t, response).Code != NotFound {
		t.Fatal("original router changed", response.Code)
	}
	var fallback RouteInfo
	for _, info := range withFallback.Routes() {
		if info.ID == "pages.missing" {
			fallback = info
		}
	}
	if !fallback.Fallback || !fallback.Raw || fallback.Method != GET || fallback.Path != "/{path...}" || len(router.Routes()) != 1 {
		t.Fatal("fallback inspection", fallback)
	}
	if _, err := withFallback.WithFallbacks(DefineFallback("pages.other", root, stdhttp.NotFoundHandler(), DefaultFallbackConfig())); !errors.Is(err, fault.Duplicate) {
		t.Fatal("second fallback accepted", err)
	}
	if _, err := router.WithFallbacks(DefineFallback("home", root, stdhttp.NotFoundHandler(), DefaultFallbackConfig())); !errors.Is(err, fault.Duplicate) {
		t.Fatal("duplicate fallback ID accepted", err)
	}
	if _, err := router.WithFallbacks(DefineFallback("pages.missing", root, nil, DefaultFallbackConfig())); !errors.Is(err, fault.Invalid) {
		t.Fatal("nil fallback accepted", err)
	}
}

func TestFallbackPreservesChildIdempotentMiddlewareRequirement(t *testing.T) {
	const path = "/jobs/submit"
	endpoint := DefineEndpoint(DefineRoute(RouteSpec{ID: "submit", Method: POST, Access: Public}, StaticPath(path)), EmptyQuery(), EmptyBody(), EmptyResponse(204))
	ordinary, err := NewRouter(endpoint.Handle(func(context.Context, downloadRequest) (NoContent, error) { return NoContent{}, nil }))
	if err != nil {
		t.Fatal(err)
	}
	child, err := NewRouter(Idempotent(endpoint, declarationStore(t), idempotency.Definition{ID: "jobs.submit", Version: 1}).Handle(
		func(context.Context, downloadRequest) (idempotency.Scope, error) {
			t.Error("missing key reached idempotency scope")
			return idempotency.Scope{}, nil
		}, func(context.Context, *database.Tx, downloadRequest) (NoContent, error) {
			t.Error("missing key reached business handler")
			return NoContent{}, nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := ApplyMiddleware(child, SecurityHeaders(DefaultSecurityHeadersConfig()))
	if err != nil {
		t.Fatal(err)
	}
	base, err := NewRouter()
	if err != nil {
		t.Fatal(err)
	}
	var builds int
	pass := DefineMiddleware("test.pass", func(next stdhttp.Handler) (stdhttp.Handler, error) {
		builds++
		return next, nil
	})
	_, directRefusal := ApplyMiddleware(child, pass)
	if !errors.Is(directRefusal, fault.Invalid) || builds != 0 {
		t.Fatalf("direct child: got %v and %d builds", directRefusal, builds)
	}
	for _, tc := range []struct {
		name      string
		child     stdhttp.Handler
		protected bool
	}{
		{"bare idempotent", child, true},
		{"wrapped idempotent", wrapped, true},
		{"embedded idempotent", struct{ *Router }{child}, true},
		{"ordinary", ordinary, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, err := base.WithFallbacks(DefineFallback("jobs", fallbackPrefix(t, "/jobs"), tc.child, FallbackConfig{Methods: []Method{POST}}))
			if err != nil {
				t.Fatal(err)
			}
			builds = 0
			chain, err := ApplyMiddleware(parent, pass)
			if tc.protected {
				if !errors.Is(err, fault.Invalid) || err.Error() != directRefusal.Error() || builds != 0 {
					t.Fatalf("parent: got %v and %d builds, want %v before construction", err, builds, directRefusal)
				}
				chain, err = ApplyMiddleware(parent, pass.PreservesIdempotentResponses())
			}
			if err != nil || builds != 1 {
				t.Fatalf("accepted chain: got %v and %d builds", err, builds)
			}
			w := httptest.NewRecorder()
			chain.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
			if tc.protected {
				if w.Code != 400 || decodeFailure(t, w).Code != ErrorCode(idempotency.BadKey) {
					t.Fatalf("idempotent child: %d %q", w.Code, w.Body)
				}
			} else if w.Code != 204 {
				t.Fatalf("ordinary child: %d %q", w.Code, w.Body)
			}
		})
	}
}
