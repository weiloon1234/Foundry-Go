package http

import (
	"context"
	"io"
	stdhttp "net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
)

func TestStrictCallbacksOwnOnlyMetadata(t *testing.T) {
	type parentKey struct{}
	const raw = `{"ready":true}`
	scope := DefineScope("", "").WithErrorPolicy(serviceErrorPolicy(t, DefineError("later", 429, "Try later.")))
	type input = Input[NoPath, NoQuery, ServiceResult]
	var handled int
	route := func(path string, options ...EndpointOption) RouteRegistration {
		return DefineEndpoint(DefineRoute(RouteSpec{ID: RouteID(path), Method: POST, Access: Public}, StaticPath("/"+path)),
			EmptyQuery(), JSONBody(serviceDescriptor[ServiceResult](t)), EmptyResponse(204), options...).Handle(func(ctx context.Context, in input) (NoContent, error) {
			handled++
			locale, _ := i18n.RequestLocale(ctx)
			if !in.Body.Ready || ctx.Value(parentKey{}) == nil || locale != "ms" {
				t.Errorf("real request lost its body, parent context or negotiated locale")
			}
			return NoContent{}, nil
		})
	}
	router, err := NewRouter(route("strict", Within(scope)), route("ordinary"))
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := ratelimit.Define("view", keyspace.StringKeys[string](), ratelimit.PerHour(10)).Bind(rateStore(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	visits := map[string]int{}
	inspect := func(stage string, r *stdhttp.Request) {
		visits[stage+r.URL.Path]++
		if r.URL.Path == "/ordinary" {
			if r.Body == nil || r.GetBody == nil || r.Context().Value(parentKey{}) == nil {
				t.Error("ordinary callback lost its native input")
			}
			return
		}
		if r.URL.Path != "/strict" || r.Method != "POST" || r.Host != "api.example" || r.RequestURI != "/strict" ||
			r.Header.Get("X-Probe") != "original" || r.URL.User.Username() != "sample" || r.RemoteAddr != "127.0.0.1:8080" {
			t.Error("callback received incomplete or previously mutated metadata", stage)
		}
		if r.Body != nil || r.GetBody != nil || r.Form != nil || r.PostForm != nil || r.MultipartForm != nil || r.Trailer != nil ||
			r.Response != nil || r.TLS != nil || r.Context().Value(parentKey{}) != nil || r.Context().Value(stdhttp.ServerContextKey) != nil {
			t.Error("callback exposes live request state", stage)
		}
		if ClientIP(r.Context()) != netip.MustParseAddr("192.0.2.10") || PeerIP(r) != netip.MustParseAddr("127.0.0.1") {
			t.Error("callback lost peer or forwarded client", stage)
		}
		if r.Context().Done() == nil {
			t.Error("callback lost owned cancellation", stage)
		}
		r.Method, r.Host, r.RequestURI, r.URL.Path = "GET", "other.example", "/other", "/other"
		*r.URL.User = *url.User("other")
		r.Header.Values("X-Probe")[0] = "other"
	}
	proxy := TrustedProxy(TrustedProxyConfig{Proxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, Headers: []ProxyHeader{XForwardedForHeader()}})
	inner, err := ApplyMiddleware(router, LocaleWith(errorMessageCatalog(t), LocaleNegotiation{Preferred: func(r *stdhttp.Request) (i18n.LocaleID, bool, error) {
		inspect("locale", r)
		return "ms", true, nil
	}}))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := ApplyMiddleware(inner, proxy, RateLimit(limiter, func(r *stdhttp.Request) (string, error) {
		inspect("key", r)
		return "key", nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/strict", "/ordinary"} {
		ctx := context.WithValue(t.Context(), parentKey{}, &stdhttp.Request{})
		ctx = context.WithValue(ctx, stdhttp.ServerContextKey, &stdhttp.Server{})
		req := httptest.NewRequestWithContext(ctx, "POST", path, strings.NewReader(raw))
		req.Host, req.RemoteAddr, req.URL.User = "api.example", "127.0.0.1:8080", url.User("sample")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Probe", "original")
		req.Header.Set("X-Forwarded-For", "192.0.2.10")
		req.Form = url.Values{"original": {"value"}}
		req.Trailer = stdhttp.Header{"Original": {"value"}}
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(raw)), nil }
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 204 || req.URL.Path != path || req.URL.User.Username() != "sample" || req.Header.Get("X-Probe") != "original" ||
			visits["locale"+path] != 1 || visits["key"+path] != 1 {
			t.Fatalf("%s: status %d, callback visits %v", path, w.Code, visits)
		}
	}
	if handled != 2 {
		t.Fatal("completed dispatches", handled)
	}
}

func TestStrictLocaleChecksTheSelectedDirectAllowlist(t *testing.T) {
	busy := DefineError("busy", 409, "Busy.")
	later := DefineError("later", 429, "Try later.")
	scope := DefineScope("", "").WithErrorPolicy(serviceErrorPolicy(t, later))
	router, err := NewRouter(policyProbe("admitted", scope, Errors(busy)), policyProbe("other", scope))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := ApplyMiddleware(router, LocaleWith(errorMessageCatalog(t), LocaleNegotiation{Preferred: func(r *stdhttp.Request) (i18n.LocaleID, bool, error) {
		switch r.Header.Get("X-Failure") {
		case "mapping":
			return "", false, later
		case "different":
			return "", false, DefineError("busy", 409, "Other definition.")
		}
		return "", false, busy
	}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path, failure string
		status        int
		body          string
	}{
		{"/admitted", "", 409, `{"code":"busy"}`},
		{"/other", "", 500, `{"code":"later"}`},
		{"/admitted", "mapping", 500, `{"code":"later"}`},
		{"/admitted", "different", 500, `{"code":"later"}`},
	} {
		r := httptest.NewRequest("GET", test.path, nil)
		r.Header.Set("X-Failure", test.failure)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != test.status || w.Body.String() != test.body || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("%s %s: got %d %q %v", test.path, test.failure, w.Code, w.Body, w.Header())
		}
	}
}

func TestStrictLocaleResolutionFailureWithoutPreference(t *testing.T) {
	scope := DefineScope("", "").WithErrorPolicy(serviceErrorPolicy(t, DefineError("later", 429, "Try later.")))
	router, err := NewRouter(policyProbe("admitted", scope))
	if err != nil {
		t.Fatal(err)
	}
	handler, err := ApplyMiddleware(router, Locale(errorMessageCatalog(t)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/admitted", nil))
	if w.Code != 500 || w.Body.String() != `{"code":"later"}` || w.Result().Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%d %q %v", w.Code, w.Body.String(), w.Result().Header)
	}
}
