package http_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/session"
	"github.com/weiloon1234/Foundry-Go/auth/token"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

func strictCredentialRequest(handler http.Handler, path, refresh, encoding string) *httptest.ResponseRecorder {
	request := browserRequest(path, refresh, "")
	request.Header.Set("Accept-Encoding", encoding)
	return serveBrowser(handler, request)
}

func TestStrictRefreshCookieTransport(t *testing.T) {
	first, now := tokenWireIssue(t, token.Renewable)
	rotated, _ := tokenWireIssue(t, token.Renewable)
	cookie := refreshCookie(t)
	scope := foundryhttp.Within(foundryhttp.CredentialTestScope(t))
	refresh := foundryhttp.DefineEndpoint(refreshRoute("strict.refresh", "/refresh"), foundryhttp.EmptyQuery(), foundryhttp.RefreshTokenCookie(cookie), foundryhttp.TokenCookieResponse[authAccount, int64](cookie, 200, now), scope)
	var loads atomic.Int32
	registry, guard, _ := authSetup(t, "bearer", &loads)
	transport, err := foundryhttp.NewAuthentication(registry, foundryhttp.BearerCredential("bearer"))
	if err != nil {
		t.Fatal(err)
	}
	guarded := foundryhttp.DefineEndpoint(foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "strict.guarded", Method: foundryhttp.POST, Access: foundryhttp.Guarded}, foundryhttp.StaticPath("/guarded")), foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.ClearRefreshCookie(cookie, foundryhttp.EmptyResponse(204)), scope)
	binding := authBinding(t, transport, guard)
	router, err := foundryhttp.NewRouter(
		refresh.Handle(func(context.Context, refreshCookieInput) (tokenWireIssued, error) { return rotated, nil }),
		foundryhttp.Authenticated(guarded, binding, binding.AnyActorSigningOut()).Handle(func(context.Context, authAccount, authInput) (foundryhttp.NoContent, error) {
			t.Error("unverified request reached the clearing endpoint")
			return foundryhttp.NoContent{}, nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := foundryhttp.ApplyMiddleware(router, foundryhttp.Compression(foundryhttp.DefaultCompressionConfig()))
	if err != nil {
		t.Fatal(err)
	}
	original, _ := first.RefreshSecret().Get()
	next, _ := rotated.RefreshSecret().Get()
	success := strictCredentialRequest(handler, "/refresh", original.Reveal(), "identity")
	delivered := success.Result().Cookies()
	if success.Code != 200 || len(delivered) != 1 || delivered[0].Name != refreshCookieName || delivered[0].Value != next.Reveal() {
		t.Fatal("eligible success lost the rotated cookie")
	}
	for _, test := range []struct {
		path, cookie string
		status       int
		clear        bool
	}{
		{"/refresh", original.Reveal(), 406, false},
		{"/refresh", "", 401, true},
		{"/guarded", original.Reveal(), 401, false},
	} {
		response := strictCredentialRequest(handler, test.path, test.cookie, "gzip, identity;q=0")
		if response.Code != test.status || response.Body.String() != `{"code":"bad_request"}` || response.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s: unexpected strict response (status %d, body bytes %d)", test.path, response.Code, response.Body.Len())
		}
		if test.clear && !cleared(response) || !test.clear && len(response.Result().Cookies()) != 0 {
			t.Fatalf("%s: unexpected Set-Cookie on %d", test.path, test.status)
		}
		if (response.Header().Get("WWW-Authenticate") == "Bearer") != (test.path == "/guarded") {
			t.Fatalf("%s: challenge for wrong source", test.path)
		}
	}
}

type strictSessionStore struct {
	record session.Record
	session.Backend
	now time.Time
}

func (s *strictSessionStore) Create(_ context.Context, address session.Address, creation session.Creation) (session.Record, error) {
	record, err := creation.At(address, s.now)
	if err == nil {
		s.record = record
	}
	return record, err
}

func (s *strictSessionStore) Lookup(_ context.Context, address session.Address, hash session.Digest, _ bool) (value.Optional[session.Record], error) {
	if s.record.Hash != hash || s.record.Address != address {
		return value.Optional[session.Record]{}, nil
	}
	return value.Set(s.record), nil
}

func strictBrowserSessions(t *testing.T) (*strictSessionStore, *foundryhttp.BrowserSessions[authAccount, int64]) {
	t.Helper()
	now := testkitClock()
	backend := &strictSessionStore{now: now.Now()}
	store, err := session.NewStore(backend, session.DefaultConfig(keyspace.Namespace{Application: "session-presentation", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	provider := auth.DefineProvider("web.accounts", (authAccount{}).reference(), func(_ context.Context, id int64) (value.Optional[authAccount], error) {
		return value.Set(authAccount{ID: id, Enabled: true}), nil
	}, func(context.Context, authAccount) (bool, error) { return true, nil })
	sessions, err := session.New(store, "web.guard", provider, "web.cookie")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := auth.NewRegistry(auth.DefaultConfig(), sessions.Guard().Registration())
	if err != nil {
		t.Fatal(err)
	}
	cfg := foundryhttp.DefaultBrowserSessionConfig()
	cfg.Clock = now
	browser, err := foundryhttp.NewBrowserSessions(registry, sessions, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return backend, browser
}

func TestStrictBrowserSessionCredentialFollowsRepresentation(t *testing.T) {
	_, browser := strictBrowserSessions(t)
	proof := browserProof(t)
	// A body-bearing POST lets representation negotiation reject a successful
	// issuance. A bodyless 204 would be ineligible for that negotiation.
	response := foundryhttp.CredentialTestResponse(t)
	login := foundryhttp.DefineEndpoint(refreshRoute("strict.login", "/login"), foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), response, foundryhttp.Within(foundryhttp.CredentialTestScope(t)), foundryhttp.Use(browser.Middleware()))
	router := newAuthRouter(t, login.Handle(func(ctx context.Context, _ authInput) (foundryhttp.ServiceResult, error) {
		_, err := browser.Login(ctx, proof, session.IssueOptions{})
		return foundryhttp.ServiceResult{}, err
	}))
	handler, err := foundryhttp.ApplyMiddleware(router, foundryhttp.Compression(foundryhttp.DefaultCompressionConfig()))
	if err != nil {
		t.Fatal(err)
	}
	for _, coding := range []string{"identity", "gzip, identity;q=0", "identity"} {
		response := strictCredentialRequest(handler, "/login", "", coding)
		if coding == "identity" {
			cookies := response.Result().Cookies()
			if response.Code != 200 || len(cookies) != 1 || cookies[0].Name != string(foundryhttp.DefaultBrowserSessionConfig().Cookie) || cookies[0].Value == "" || strings.Contains(response.Body.String(), cookies[0].Value) {
				t.Fatal("eligible login did not deliver its private session cookie")
			}
		} else if response.Code != 406 || response.Body.String() != `{"code":"bad_request"}` || len(response.Result().Cookies()) != 0 {
			t.Fatal("rejected representation published the login credential", response.Code)
		}
	}
}

func TestStrictActorMiddlewareAndOpaqueRejection(t *testing.T) {
	backend, browser := strictBrowserSessions(t)
	binding := authBinding(t, browser.Authentication(), browser.Guard())
	scope := foundryhttp.Within(foundryhttp.CredentialTestScope(t))
	guarded := func(path string, m foundryhttp.Middleware) foundryhttp.RouteRegistration {
		endpoint := foundryhttp.ConfigureEndpoint(browserEndpoint(path, foundryhttp.POST, foundryhttp.Guarded), scope)
		return foundryhttp.Authenticated(endpoint, binding, binding.AnyActor(), foundryhttp.ActorMiddleware[authAccount](m)).Handle(func(context.Context, authAccount, authInput) (foundryhttp.NoContent, error) {
			return foundryhttp.NoContent{}, nil
		})
	}
	var constructed bool
	opaque := foundryhttp.DefineMiddleware(foundryhttp.PasswordConfirmationMiddlewareID, func(next http.Handler) (http.Handler, error) { constructed = true; return next, nil }).PreservesIdempotentResponses()
	if _, err := foundryhttp.NewRouter(guarded("/impostor", opaque)); err == nil || !strings.Contains(err.Error(), string(opaque.ID())) || !strings.Contains(err.Error(), "impostor") || constructed {
		t.Fatalf("actor middleware validation: error %v, constructed %t", err, constructed)
	}
	proof := browserProof(t)
	login := foundryhttp.ConfigureEndpoint(browserEndpoint("/login", foundryhttp.POST, foundryhttp.Public), scope, foundryhttp.Use(browser.Middleware()))
	router, err := foundryhttp.NewRouter(login.Handle(func(ctx context.Context, _ authInput) (foundryhttp.NoContent, error) {
		_, err := browser.Login(ctx, proof, session.IssueOptions{})
		return foundryhttp.NoContent{}, err
	}), guarded("/confirm", browser.RequirePasswordConfirmation(time.Hour)), guarded("/self", browser.RefuseImpersonation()))
	if err != nil {
		t.Fatal(err)
	}
	signedIn := browserServe(router, "POST", "/login", nil)
	cookie := issuedCookie(t, signedIn)
	check := func(path string, status int) {
		t.Helper()
		w := browserServe(router, "POST", path, cookie)
		body := ""
		if status == 403 {
			body = `{"code":"bad_request"}`
		}
		if w.Code != status || w.Body.String() != body || w.Result().Header.Get("WWW-Authenticate") != "" {
			t.Fatalf("%s: status %d", path, w.Code)
		}
	}
	check("/self", 204)
	check("/confirm", 403)
	identity, err := authAccount{ID: 2}.reference().Identity()
	if err != nil {
		t.Fatal(err)
	}
	id, err := model.NewIDAt[session.Record](backend.now)
	if err != nil {
		t.Fatal(err)
	}
	backend.record.Impersonator = value.Set(session.Impersonator{Subject: identity, Guard: browser.Guard().Name(), Session: id})
	check("/self", 403)
	backend.record.Impersonator = value.Optional[session.Impersonator]{}
	check("/self", 204)
}

func TestStrictBearerFailuresUseFinalSourceChallenge(t *testing.T) {
	var loads atomic.Int32
	registry, guard, _ := authSetup(t, "bearer", &loads)
	adapter, err := foundryhttp.NewAuthentication(registry, foundryhttp.BearerCredential("bearer"))
	if err != nil {
		t.Fatal(err)
	}
	binding := authBinding(t, adapter, guard)
	protected := foundryhttp.ConfigureEndpoint(authEndpoint(foundryhttp.Guarded), foundryhttp.Within(foundryhttp.CredentialTestScope(t)))
	router := newAuthRouter(t, foundryhttp.Authenticated(protected, binding, binding.AnyActor()).Handle(func(context.Context, authAccount, authInput) (foundryhttp.NoContent, error) {
		return foundryhttp.NoContent{}, nil
	}))
	for _, tc := range []struct {
		token     string
		status    int
		challenge string
	}{{"missing", 401, "Bearer"}, {"pending", 403, ""}, {"valid", 204, ""}} {
		w := authServe(router, []string{"Bearer " + tc.token})
		body := ""
		if tc.status >= 400 {
			body = `{"code":"bad_request"}`
		}
		if w.Code != tc.status || w.Body.String() != body || w.Result().Header.Get("WWW-Authenticate") != tc.challenge {
			t.Fatalf("guard %s: status %d with challenge %q", tc.token, w.Code, w.Result().Header.Get("WWW-Authenticate"))
		}
	}
}

func TestStrictTicketHeadRetainsPrivacyAndDoesNotRedeem(t *testing.T) {
	binding, redeemer := ticketEndpointSetup(t)
	normal := redeemer.redeem
	redeemed := 0
	redeemer.redeem = func(ctx context.Context, s secret.String) (value.Optional[auth.BoundCredential], error) {
		redeemed++
		return normal(ctx, s)
	}
	endpoint := foundryhttp.ConfigureEndpoint(authEndpoint(foundryhttp.Guarded), foundryhttp.Within(foundryhttp.CredentialTestScope(t)))
	router := newAuthRouter(t, foundryhttp.TicketAuthenticated(endpoint, binding, redeemer, binding.AnyActor()).Handle(func(context.Context, authAccount, authInput) (foundryhttp.NoContent, error) {
		return foundryhttp.NoContent{}, nil
	}))
	for _, tc := range []struct {
		method        string
		status, count int
	}{{"HEAD", 405, 0}, {"GET", 204, 1}} {
		w := serveBrowser(router, httptest.NewRequest(tc.method, "/profile?ticket=example", nil))
		header := w.Result().Header
		if w.Code != tc.status || w.Body.Len() != 0 || redeemed != tc.count || header.Get("Referrer-Policy") != "no-referrer" || header.Get("Cache-Control") != "no-store" || header.Get("WWW-Authenticate") != "" {
			t.Fatalf("ticket %s: status %d, redemptions %d", tc.method, w.Code, redeemed)
		}
		if tc.method == "HEAD" && (header.Get("Allow") != "GET" || header.Get("Content-Type") != "application/json") {
			t.Fatal("ticket HEAD lost the protected 405 headers")
		}
	}
}
