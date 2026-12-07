package http_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/session"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/value"
)

type memoryBrowserSessionStore struct {
	record session.Record
	session.Backend
	now time.Time
}

func (s *memoryBrowserSessionStore) Create(_ context.Context, address session.Address, creation session.Creation) (session.Record, error) {
	record, err := creation.At(address, s.now)
	if err == nil {
		s.record = record
	}
	return record, err
}

func (s *memoryBrowserSessionStore) Lookup(_ context.Context, address session.Address, hash session.Digest, _ bool) (value.Optional[session.Record], error) {
	if s.record.Hash != hash || s.record.Address != address {
		return value.Optional[session.Record]{}, nil
	}
	return value.Set(s.record), nil
}

func memoryBrowserSessions(t *testing.T) (*memoryBrowserSessionStore, *foundryhttp.BrowserSessions[authAccount, int64]) {
	t.Helper()
	now := testkitClock()
	backend := &memoryBrowserSessionStore{now: now.Now()}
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

func TestOrdinaryBrowserSessionNestedDispatch(t *testing.T) {
	checkBrowserSessionNestedDispatch(t, nil)
}

func TestIdempotentMiddlewareBrowserSessionGates(t *testing.T) {
	for _, name := range []string{"password_confirmation", "refuse_impersonation"} {
		t.Run(name, func(t *testing.T) {
			impersonate := name == "refuse_impersonation"
			backend, browser := memoryBrowserSessions(t)
			store := openReplayTestStore(t)
			proof := browserProof(t)
			login := foundryhttp.ConfigureEndpoint(browserEndpoint("/login", foundryhttp.POST, foundryhttp.Public), foundryhttp.Use(browser.Middleware())).Handle(func(ctx context.Context, _ authInput) (foundryhttp.NoContent, error) {
				_, err := browser.Login(ctx, proof, session.IssueOptions{})
				return foundryhttp.NoContent{}, err
			})
			binding := authBinding(t, browser.Authentication(), browser.Guard())
			endpoint := foundryhttp.Authenticated(browserEndpoint("/submit", foundryhttp.POST, foundryhttp.Guarded), binding, binding.AnyActor())
			gate := browser.RequirePasswordConfirmation(time.Minute)
			if impersonate {
				gate = browser.RefuseImpersonation()
			}
			control := foundryhttp.Authenticated(browserEndpoint("/control", foundryhttp.POST, foundryhttp.Guarded), binding, binding.AnyActor()).Handle(func(context.Context, authAccount, authInput) (foundryhttp.NoContent, error) {
				return foundryhttp.NoContent{}, nil
			})
			endpoint = foundryhttp.ConfigureAuthenticated(endpoint, foundryhttp.ActorMiddleware[authAccount](gate))
			op := foundryhttp.IdempotentAuthenticated(endpoint, store, idempotency.Definition{ID: "jobs.submit", Version: 1})
			scopeCalls, businessCalls := 0, 0
			router, err := foundryhttp.NewRouter(login, control, op.Handle(func(context.Context, authAccount, authInput) (idempotency.Scope, error) {
				scopeCalls++
				return idempotency.NewScope("jobs", "work")
			}, func(context.Context, *database.Tx, authAccount, authInput) (foundryhttp.NoContent, error) {
				businessCalls++
				return foundryhttp.NoContent{}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			cookie := issuedCookie(t, browserServe(router, "POST", "/login", nil))
			if impersonate {
				original, err := (authAccount{ID: 8}).reference().Identity()
				if err != nil {
					t.Fatal(err)
				}
				backend.record.Impersonator = value.Set(session.Impersonator{Subject: original, Guard: browser.Guard().Name(), Session: backend.record.ID})
			}
			if w := browserServe(router, "POST", "/control", cookie); w.Code != 204 {
				t.Fatalf("control refused valid session: %d %q", w.Code, w.Body)
			}
			req := httptest.NewRequest("POST", "https://app.test/submit", nil)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Idempotency-Key", "session-request-key")
			req.AddCookie(cookie)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != 403 || !strings.Contains(w.Body.String(), `"error_code":"forbidden"`) || scopeCalls != 0 || businessCalls != 0 {
				t.Fatalf("status %d, body %q, scope calls %d, business calls %d", w.Code, w.Body, scopeCalls, businessCalls)
			}
		})
	}
}

// Each child gets a separate writer and only the parent's context. A raw login
// can stage on the bound browser session; a typed child must bind a response
// of its own, which the inherited session rejects before its handler runs.
func checkBrowserSessionNestedDispatch(t *testing.T, scope foundryhttp.RouteOption, siblings ...foundryhttp.RouteRegistration) {
	t.Helper()
	for _, childKind := range []string{"raw_login", "typed"} {
		t.Run(childKind, func(t *testing.T) {
			_, browser := memoryBrowserSessions(t)
			proof := browserProof(t)
			parentRoute := refreshRoute("parent", "/parent")
			options := []foundryhttp.EndpointOption{foundryhttp.Use(browser.Middleware())}
			if scope != nil {
				options = append(options, scope)
			}
			childCalls := 0
			var parent foundryhttp.RouteRegistration
			var child *foundryhttp.Router
			method := http.MethodPost
			wantAlone, wantNested, wantParent := 409, 204, 204
			var nested *httptest.ResponseRecorder
			dispatch := func(ctx context.Context) {
				nested = httptest.NewRecorder()
				child.ServeHTTP(nested, httptest.NewRequestWithContext(ctx, method, "/child", nil))
			}
			if childKind == "raw_login" {
				child = newAuthRouter(t, foundryhttp.HandleRaw(refreshRoute("child", "/child"), func(w http.ResponseWriter, r *http.Request, _ foundryhttp.NoPath) {
					childCalls++
					if _, err := browser.Login(r.Context(), proof, session.IssueOptions{}); err != nil {
						w.WriteHeader(409)
						return
					}
					w.WriteHeader(204)
				}))
				parent = foundryhttp.DefineEndpoint(parentRoute, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.EmptyResponse(204), options...).Handle(func(ctx context.Context, _ authInput) (foundryhttp.NoContent, error) {
					dispatch(ctx)
					return foundryhttp.NoContent{}, nil
				})
			} else {
				method = http.MethodGet
				wantAlone, wantNested, wantParent = 204, 500, 200
				child = newAuthRouter(t, browserEndpoint("/child", foundryhttp.GET, foundryhttp.Public).Handle(func(context.Context, authInput) (foundryhttp.NoContent, error) {
					childCalls++
					return foundryhttp.NoContent{}, nil
				}))
				parent = foundryhttp.DefineEndpoint(parentRoute, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.JSONResponse(200, contract.StringJSON[string]()), options...).Handle(func(ctx context.Context, _ authInput) (string, error) {
					if _, err := browser.Login(ctx, proof, session.IssueOptions{}); err != nil {
						return "", err
					}
					dispatch(ctx)
					return "done", nil
				})
			}
			alone := browserServe(child, method, "/child", nil)
			if alone.Code != wantAlone || len(alone.Result().Cookies()) != 0 || childCalls != 1 {
				t.Fatal("standalone child", alone.Code, childCalls)
			}
			router, err := foundryhttp.NewRouter(append([]foundryhttp.RouteRegistration{parent}, siblings...)...)
			if err != nil {
				t.Fatal(err)
			}
			response := browserServe(router, http.MethodPost, "/parent", nil)
			if nested == nil {
				t.Fatalf("child did not run; parent status %d", response.Code)
			}
			if nested.Code != wantNested || len(nested.Result().Cookies()) != 0 || response.Code != wantParent {
				t.Fatalf("nested %d, parent %d", nested.Code, response.Code)
			}
			cookies := response.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Name != string(foundryhttp.DefaultBrowserSessionConfig().Cookie) || cookies[0].Value == "" {
				t.Fatal("parent did not publish exactly one session cookie")
			}
			if childKind == "typed" && (childCalls != 1 || !strings.Contains(nested.Body.String(), `"error_code":"internal_error"`)) {
				t.Fatal("nested typed child did not fail before handler binding")
			}
			if childKind == "raw_login" && childCalls != 2 {
				t.Fatal("nested raw handler did not run")
			}
			t.Logf("standalone %d/0, nested %d/0, parent %d/1 (status/cookies)", alone.Code, nested.Code, response.Code)
		})
	}
}
