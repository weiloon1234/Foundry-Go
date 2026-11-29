package http_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	outboundcapture "github.com/weiloon1234/Foundry-Go/httpclient/capture"
	webhookcapture "github.com/weiloon1234/Foundry-Go/webhook/capture"
)

func TestAnyActorAdmitsEveryAuthenticatedActorAndRequiresNothingElse(t *testing.T) {
	required := alternativeScopes(t, "editorial.write")
	binding, _ := alternativeBinding(t, required)
	handler := func(context.Context, authAccount, authInput) (h.NoContent, error) { return h.NoContent{}, nil }
	endpoint := h.Authenticated(authEndpoint(h.Guarded), binding, binding.AnyActor())
	info, err := h.InspectAuthenticated(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	authentication := info.Route.Authentication
	if authentication == nil || len(authentication.RequiredScopes) != 0 || len(authentication.RequiredPermissions) != 0 || len(authentication.AnyOf) != 0 {
		t.Fatal("the open rule declared a requirement", authentication)
	}
	router := newAuthRouter(t, endpoint.Handle(handler))
	for token, status := range map[string]int{"": 401, "invalid": 401, "pending": 403, "unscoped": 204, "empty": 204, "valid": 204} {
		if response := authServe(router, []string{"Bearer " + token}); response.Code != status {
			t.Fatal("open rule admission", token, response.Code)
		}
	}
}

func TestGuardedRouteRefusesAMissingOrZeroRuleAtRegistration(t *testing.T) {
	binding, _ := alternativeBinding(t, alternativeScopes(t, "editorial.write"))
	handler := func(context.Context, authAccount, authInput) (h.NoContent, error) { return h.NoContent{}, nil }
	for name, rule := range map[string]h.AccessRule[authAccount]{
		"nil":                nil,
		"zero alternative":   h.GuardAlternative[authAccount]{},
		"empty all-of":       h.AllOf[authAccount](),
		"anyof without rule": h.AnyOf[authAccount](),
	} {
		endpoint := h.Authenticated(authEndpoint(h.Guarded), binding, rule)
		err := h.ValidateAuthenticated(endpoint)
		if !errors.Is(err, fault.Invalid) {
			t.Fatal(name, "was not refused", err)
		}
		if !strings.Contains(err.Error(), "GET /profile (profile): ") {
			t.Fatal(name, "refusal does not name the route:", err)
		}
		if _, err := h.NewRouter(endpoint.Handle(handler)); err == nil {
			t.Fatal(name, "registered")
		}
	}
	err := h.ValidateAuthenticated(h.Authenticated(authEndpoint(h.Guarded), binding, nil))
	want := "GET /profile (profile): invalid: a guarded route requires an access rule: http.AllOf, http.AnyOf, binding.AnyActor() or binding.AnyActorSigningOut()"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("the refusal does not name the route and the fix: %v", err)
	}
}

// The raw-route and ticket constructors take the same rule argument as Authenticated,
// so a missing or zero rule is refused with the same located message.
func TestRawAndTicketRoutesRefuseAMissingOrZeroRuleWithTheRoute(t *testing.T) {
	binding, _ := alternativeBinding(t, alternativeScopes(t, "editorial.write"))
	route := h.DefineRoute(h.RouteSpec{ID: "profile", Method: h.GET, Access: h.Guarded}, h.StaticPath("/profile"))
	ticketBinding, redeemer := ticketEndpointSetup(t)
	const want = "GET /profile (profile): invalid: a guarded route requires an access rule: http.AllOf, http.AnyOf, binding.AnyActor() or binding.AnyActorSigningOut()"
	for name, rule := range map[string]h.AccessRule[authAccount]{
		"nil":                nil,
		"zero alternative":   h.GuardAlternative[authAccount]{},
		"empty all-of":       h.AllOf[authAccount](),
		"anyof without rule": h.AnyOf[authAccount](),
	} {
		refusals := map[string]error{
			"raw route": h.ValidateAuthenticatedRoute(h.RouteAuthenticated(route, binding, rule)),
			"ticket":    h.ValidateTicketAuthenticated(h.TicketAuthenticated(authEndpoint(h.Guarded), ticketBinding, redeemer, rule)),
		}
		for form, err := range refusals {
			if !errors.Is(err, fault.Invalid) {
				t.Fatal(form, name, "was not refused", err)
			}
			if !strings.Contains(err.Error(), "GET /profile (profile): ") {
				t.Fatal(form, name, "refusal does not name the route:", err)
			}
			if name == "nil" && !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: the refusal does not name the route and the fix: %v", form, err)
			}
		}
	}
	if _, err := h.InspectAuthenticatedRoute(h.RouteAuthenticated(route, binding, nil)); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("inspection does not name the route and the fix: %v", err)
	}
}

func TestOptionalAuthenticationNeedsNoRule(t *testing.T) {
	binding, _ := alternativeBinding(t, auth.AccessScopes[authAccount]{})
	endpoint := h.OptionallyAuthenticated(authEndpoint(h.Public), binding)
	if err := h.ValidateOptional(endpoint); err != nil {
		t.Fatal(err)
	}
}

func TestOpenAccessRulesRespectRouteMethodsAtRegistration(t *testing.T) {
	binding, _ := alternativeBinding(t, alternativeScopes(t, "unrelated.read"))
	ticketBinding, redeemer := ticketEndpointSetup(t)
	const openWrite = "binding.AnyActor() opens a state-changing route to a token of any scope: name the scope with http.AllOf(http.Scopes(...)), or use binding.AnyActorSigningOut() for a route that only ends the caller's own session"
	const signingOutRead = "binding.AnyActorSigningOut() is for a route that only ends the caller's own session: use binding.AnyActor() for a read or non-state-changing route"
	for _, method := range []h.Method{h.GET, h.HEAD, h.OPTIONS, h.TRACE, h.POST, h.PUT, h.PATCH, h.DELETE} {
		for _, signingOut := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/signing-out-%t", method, signingOut), func(t *testing.T) {
				route := h.DefineRoute(h.RouteSpec{ID: "account.action", Method: method, Access: h.Guarded}, h.StaticPath("/account/action"))
				rule := binding.AnyActor()
				if signingOut {
					rule = binding.AnyActorSigningOut()
				}
				want := ""
				mutating := method == h.POST || method == h.PUT || method == h.PATCH || method == h.DELETE
				if signingOut && !mutating {
					want = signingOutRead
				}
				if !signingOut && mutating {
					want = openWrite
				}
				registrations := map[string]h.RouteRegistration{
					"raw": h.HandleAuthenticatedRaw(h.RouteAuthenticated(route, binding, rule), func(http.ResponseWriter, *http.Request, authAccount, h.NoPath) {}),
				}
				if method != h.TRACE {
					endpoint := h.DefineEndpoint(route, h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
					registrations["typed"] = h.Authenticated(endpoint, binding, rule).Handle(func(context.Context, authAccount, authInput) (h.NoContent, error) { return h.NoContent{}, nil })
					// Tickets admit only GET: test GET with both rules, and open writes to
					// verify the access refusal fires before the GET-only ticket refusal.
					if method == h.GET || (!signingOut && mutating) {
						ticketRule := ticketBinding.AnyActor()
						if signingOut {
							ticketRule = ticketBinding.AnyActorSigningOut()
						}
						registrations["ticket"] = h.TicketAuthenticated(endpoint, ticketBinding, redeemer, ticketRule).Handle(func(context.Context, authAccount, authInput) (h.NoContent, error) { return h.NoContent{}, nil })
					}
				}
				for constructor, registration := range registrations {
					_, err := h.NewRouter(registration)
					if want == "" {
						if err != nil {
							t.Fatalf("%s rejected valid rule: %v", constructor, err)
						}
						continue
					}
					located := fmt.Sprintf("%s /account/action (account.action): invalid: %s", method, want)
					if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), located) {
						t.Fatalf("%s: want %q, got %v", constructor, located, err)
					}
				}
			})
		}
	}
}

func TestZeroGuardBindingKeepsInvalidBindingRefusalOnPost(t *testing.T) {
	var zero h.GuardBinding[authAccount]
	post := h.DefineEndpoint(h.DefineRoute(h.RouteSpec{ID: "account.update", Method: h.POST, Access: h.Guarded}, h.StaticPath("/account/update")), h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
	for name, rule := range map[string]h.AccessRule[authAccount]{
		"AnyActor":           zero.AnyActor(),
		"AnyActorSigningOut": zero.AnyActorSigningOut(),
	} {
		t.Run(name, func(t *testing.T) {
			err := h.ValidateAuthenticated(h.Authenticated(post, zero, rule))
			if !errors.Is(err, fault.Invalid) || err == nil || !strings.Contains(err.Error(), "HTTP authentication requires an adapter") || strings.Contains(err.Error(), "binding.AnyActor") {
				t.Fatalf("zero binding on POST with %s returned %v", name, err)
			}
		})
	}
}

func TestAnyActorSigningOutAdmitsUnrelatedScopedTokens(t *testing.T) {
	binding, _ := alternativeBinding(t, alternativeScopes(t, "unrelated.read"))
	for _, method := range []h.Method{h.POST, h.DELETE} {
		called := false
		endpoint := h.DefineEndpoint(h.DefineRoute(h.RouteSpec{ID: "logout", Method: method, Access: h.Guarded}, h.StaticPath("/logout")), h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
		router := newAuthRouter(t, h.Authenticated(endpoint, binding, binding.AnyActorSigningOut()).Handle(func(_ context.Context, actor authAccount, _ authInput) (h.NoContent, error) {
			called = actor.ID == 1
			return h.NoContent{}, nil
		}))
		for _, token := range []string{"valid", "empty", "unscoped", "invalid", "pending"} {
			called = false
			request := httptest.NewRequest(string(method), "/logout", nil)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			want := 204
			if token == "invalid" {
				want = 401
			}
			if token == "pending" {
				want = 403
			}
			if response.Code != want || called != (want == 204) {
				t.Fatalf("%s %s: status %d, called %t", method, token, response.Code, called)
			}
		}
	}
}

func TestCaptureViewersAcceptOpenReadsAndRefuseSigningOut(t *testing.T) {
	binding, _ := alternativeBinding(t, alternativeScopes(t, "unrelated.read"))
	group := h.DefineScope("/developer", "developer")
	viewers := map[string]func(h.AccessRule[authAccount]) ([]h.RouteRegistration, error){
		"webhook-captures": func(rule h.AccessRule[authAccount]) ([]h.RouteRegistration, error) {
			return webhookcapture.Routes(group, &webhookcapture.Store{}, binding, rule)
		},
		"outbound-captures": func(rule h.AccessRule[authAccount]) ([]h.RouteRegistration, error) {
			return outboundcapture.Routes(group, &outboundcapture.Store{}, binding, rule)
		},
	}
	for name, routes := range viewers {
		registrations, err := routes(binding.AnyActor())
		if err != nil {
			t.Fatal(name, err)
		}
		router, err := h.NewRouter(registrations...)
		if err != nil || len(router.Routes()) != 2 {
			t.Fatal(name, "open viewer did not register", err)
		}
		_, err = routes(binding.AnyActorSigningOut())
		want := "GET /developer/" + name + " (developer." + name + ".list): invalid: binding.AnyActorSigningOut()"
		if !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: want %q, got %v", name, want, err)
		}
	}
}
