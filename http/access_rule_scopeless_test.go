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
)

// The refusal of a named rule that lets a token of any scope write: a permission
// belongs to the actor, a scope is the token's ceiling, so a write names a scope
// in every conjunction of its rule.
const scopelessRefusal = "http.Permissions(...) without http.Scopes(...) opens a state-changing route to a token of any scope: name a scope in the rule, and in every http.AnyOf alternative"

var stateChangingMethods = []h.Method{h.POST, h.PUT, h.PATCH, h.DELETE}

func scopelessPermission() auth.Permission[authAccount] {
	return auth.DefinePermission("editorial.publish", func(context.Context, authAccount) (bool, error) { return true, nil })
}

// scopeRuleRegistrations declares one route of the given method through every
// public constructor that takes an access rule for authAccount and has a
// state-changing form: typed, raw and ticket-authenticated. A ticket route admits
// only GET, so its entry is built only for the methods whose access refusal fires
// before the GET-only refusal.
func scopeRuleRegistrations(binding h.GuardBinding[authAccount], tickets h.GuardBinding[authAccount], redeemer auth.TicketRedeemer, method h.Method, rule h.AccessRule[authAccount], ticketRule h.AccessRule[authAccount]) map[string]h.RouteRegistration {
	route := h.DefineRoute(h.RouteSpec{ID: "account.action", Method: method, Access: h.Guarded}, h.StaticPath("/account/action"))
	handle := func(context.Context, authAccount, authInput) (h.NoContent, error) { return h.NoContent{}, nil }
	endpoint := h.DefineEndpoint(route, h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
	registrations := map[string]h.RouteRegistration{
		"typed": h.Authenticated(endpoint, binding, rule).Handle(handle),
		"raw":   h.HandleAuthenticatedRaw(h.RouteAuthenticated(route, binding, rule), func(http.ResponseWriter, *http.Request, authAccount, h.NoPath) {}),
	}
	if ticketRule != nil {
		registrations["ticket"] = h.TicketAuthenticated(endpoint, tickets, redeemer, ticketRule).Handle(handle)
	}
	return registrations
}

func TestPermissionOnlyRuleIsRefusedOnEveryStateChangingRouteOfATokenGuard(t *testing.T) {
	permission := scopelessPermission()
	binding, _ := alternativeBinding(t, alternativeScopes(t, "editorial.write"), permission.Registration())
	ticketBinding, redeemer := ticketEndpointSetup(t)
	permissionOnly := h.AllOf(h.Permissions(permission))
	for _, method := range stateChangingMethods {
		t.Run(string(method), func(t *testing.T) {
			located := fmt.Sprintf("%s /account/action (account.action): invalid: %s", method, scopelessRefusal)
			for constructor, registration := range scopeRuleRegistrations(binding, ticketBinding, redeemer, method, permissionOnly, h.AllOf(h.Permissions(permission))) {
				_, err := h.NewRouter(registration)
				if !errors.Is(err, fault.Invalid) || err == nil || !strings.Contains(err.Error(), located) {
					t.Fatalf("%s: want %q, got %v", constructor, located, err)
				}
			}
		})
	}
}

func TestPermissionOnlyRuleStaysValidOnReadsOfATokenGuard(t *testing.T) {
	permission := scopelessPermission()
	binding, _ := alternativeBinding(t, alternativeScopes(t, "editorial.write"), permission.Registration())
	for _, method := range []h.Method{h.GET, h.HEAD} {
		t.Run(string(method), func(t *testing.T) {
			for constructor, registration := range scopeRuleRegistrations(binding, h.GuardBinding[authAccount]{}, nil, method, h.AllOf(h.Permissions(permission)), nil) {
				if _, err := h.NewRouter(registration); err != nil {
					t.Fatalf("%s rejected a permission-only read: %v", constructor, err)
				}
			}
		})
	}
}

func TestEveryAlternativeOfAnAnyOfRuleNamesAScopeOnAWrite(t *testing.T) {
	permission := scopelessPermission()
	binding, _ := alternativeBinding(t, alternativeScopes(t, "editorial.write", "editorial.approve"), permission.Registration())
	write := h.AllOf(h.Scopes(alternativeScopes(t, "editorial.write")), h.Permissions(permission))
	approve := h.AllOf(h.Scopes(alternativeScopes(t, "editorial.approve")))
	permissionOnly := h.AllOf(h.Permissions(permission))
	for _, method := range stateChangingMethods {
		t.Run(string(method), func(t *testing.T) {
			located := fmt.Sprintf("%s /account/action (account.action): invalid: %s", method, scopelessRefusal)
			for name, rule := range map[string]h.AccessRule[authAccount]{
				"scope then permission-only": h.AnyOf(write, permissionOnly),
				"permission-only then scope": h.AnyOf(permissionOnly, write),
				"permission-only alone":      h.AnyOf(permissionOnly),
			} {
				for constructor, registration := range scopeRuleRegistrations(binding, h.GuardBinding[authAccount]{}, nil, method, rule, nil) {
					_, err := h.NewRouter(registration)
					if !errors.Is(err, fault.Invalid) || err == nil || !strings.Contains(err.Error(), located) {
						t.Fatalf("%s %s: want %q, got %v", name, constructor, located, err)
					}
				}
			}
			for name, rule := range map[string]h.AccessRule[authAccount]{
				"scope in the only conjunction":  h.AllOf(h.Scopes(alternativeScopes(t, "editorial.write")), h.Permissions(permission)),
				"scope without a permission":     h.AllOf(h.Scopes(alternativeScopes(t, "editorial.write"))),
				"scope in every alternative":     h.AnyOf(write, approve),
				"one alternative with one scope": h.AnyOf(approve),
			} {
				for constructor, registration := range scopeRuleRegistrations(binding, h.GuardBinding[authAccount]{}, nil, method, rule, nil) {
					if _, err := h.NewRouter(registration); err != nil {
						t.Fatalf("%s %s rejected a rule naming a scope: %v", name, constructor, err)
					}
				}
			}
		})
	}
}

// A session guard's credentials carry no scopes, so the permission is the whole
// rule on every method.
func TestPermissionOnlyRuleStaysValidOnEveryMethodOfASessionGuard(t *testing.T) {
	permission := scopelessPermission()
	binding, _, _ := sessionGuardBinding(t, permission.Registration())
	rules := map[string]h.AccessRule[authAccount]{
		"all-of": h.AllOf(h.Permissions(permission)),
		"any-of": h.AnyOf(h.AllOf(h.Permissions(permission))),
	}
	for name, rule := range rules {
		for _, method := range []h.Method{h.GET, h.POST, h.PUT, h.PATCH, h.DELETE} {
			for constructor, registration := range scopeRuleRegistrations(binding, h.GuardBinding[authAccount]{}, nil, method, rule, nil) {
				if _, err := h.NewRouter(registration); err != nil {
					t.Fatalf("%s %s %s: session guard rejected a permission-only rule: %v", name, method, constructor, err)
				}
			}
		}
	}
}

// The request-time meaning of scopes and permissions is unchanged: a token below
// the named scope is refused before the permission is asked, and a token that
// carries the scope still needs the permission.
func TestWriteRouteAdmitsOnlyATokenCarryingTheScopeAndAnActorHoldingThePermission(t *testing.T) {
	permitted := true
	permission := auth.DefinePermission("editorial.publish", func(context.Context, authAccount) (bool, error) { return permitted, nil })
	binding, _ := alternativeBinding(t, alternativeScopes(t, "editorial.write"), permission.Registration())
	called := false
	endpoint := h.DefineEndpoint(h.DefineRoute(h.RouteSpec{ID: "account.publish", Method: h.POST, Access: h.Guarded}, h.StaticPath("/account/publish")), h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
	router := newAuthRouter(t, h.Authenticated(endpoint, binding, h.AllOf(h.Scopes(alternativeScopes(t, "editorial.write")), h.Permissions(permission))).Handle(func(context.Context, authAccount, authInput) (h.NoContent, error) {
		called = true
		return h.NoContent{}, nil
	}))
	serve := func(token string) int {
		called = false
		request := httptest.NewRequest(http.MethodPost, "/account/publish", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response.Code
	}
	for token, want := range map[string]int{"empty": 403, "unscoped": 403, "valid": 204} {
		if got := serve(token); got != want || called != (want == 204) {
			t.Fatalf("token %q holding permission: status %d, handler called %t, want status %d", token, got, called, want)
		}
	}
	permitted = false
	if got := serve("valid"); got != 403 || called {
		t.Fatalf("token carrying the scope without the permission: status %d, handler called %t", got, called)
	}
}

// A zero GuardAlternative inside AnyOf is an unconstructed alternative, not a
// permission-only rule; it gets the same located declaration error on every
// method and credential kind.
func TestZeroAlternativeInsideAnyOfGetsTheDeclarationErrorOnEveryMethodAndGuard(t *testing.T) {
	const want = "HTTP access rule was not built by AllOf"
	tokenBinding, _ := alternativeBinding(t, alternativeScopes(t, "editorial.write"))
	sessionBinding, _, _ := sessionGuardBinding(t)
	scoped := h.AllOf(h.Scopes(alternativeScopes(t, "editorial.write")))
	rules := map[string]h.AccessRule[authAccount]{
		"zero alone":       h.AnyOf(h.GuardAlternative[authAccount]{}),
		"scoped then zero": h.AnyOf(scoped, h.GuardAlternative[authAccount]{}),
	}
	guards := map[string]h.GuardBinding[authAccount]{
		"token":   tokenBinding,
		"session": sessionBinding,
	}
	for guardName, binding := range guards {
		for _, method := range []h.Method{h.GET, h.POST} {
			located := fmt.Sprintf("%s /account/action (account.action): invalid: %s", method, want)
			for ruleName, rule := range rules {
				for constructor, registration := range scopeRuleRegistrations(binding, h.GuardBinding[authAccount]{}, nil, method, rule, nil) {
					_, err := h.NewRouter(registration)
					if !errors.Is(err, fault.Invalid) || err == nil || !strings.Contains(err.Error(), located) || strings.Contains(err.Error(), "http.Permissions") {
						t.Fatalf("%s %s %s %s: want %q, got %v", guardName, method, ruleName, constructor, located, err)
					}
				}
			}
		}
	}
}
