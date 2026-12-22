package http_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	h "github.com/weiloon1234/Foundry-Go/http"
)

func TestHoldsIsTheScopeAndThePermissionOfOneName(t *testing.T) {
	permission := auth.DefinePermission("profile.manage", func(context.Context, authAccount) (bool, error) { return true, nil })
	capability := auth.NewCapability(permission, auth.ScopeWrites)
	required := alternativeScopes(t, "profile.manage")
	binding, _ := alternativeBinding(t, required, permission.Registration())
	describe := func(rule h.AccessRule[authAccount]) *h.AuthenticationInfo {
		t.Helper()
		description, err := h.InspectAuthenticated(h.Authenticated(authEndpoint(h.Guarded), binding, rule))
		if err != nil {
			t.Fatal(err)
		}
		return description.Route.Authentication
	}
	held := describe(h.AllOf(h.Holds(capability)))
	written := describe(h.AllOf(h.Scopes(required), h.Permissions(permission)))
	if !slices.Equal(held.RequiredScopes, written.RequiredScopes) || !slices.Equal(held.RequiredPermissions, written.RequiredPermissions) {
		t.Fatal(held, written)
	}
	export := auth.DefinePermission("profile.export", func(context.Context, authAccount) (bool, error) { return true, nil })
	both := alternativeScopes(t, "profile.export", "profile.manage")
	binding, _ = alternativeBinding(t, both, permission.Registration(), export.Registration())
	held = describe(h.AllOf(h.Holds(capability, auth.NewCapability(export, auth.ScopeExports))))
	written = describe(h.AllOf(h.Scopes(both), h.Permissions(permission, export)))
	if len(held.RequiredScopes) != 2 || !slices.Equal(held.RequiredScopes, written.RequiredScopes) || !slices.Equal(held.RequiredPermissions, written.RequiredPermissions) {
		t.Fatal(held, written)
	}
	for name, rule := range map[string]h.GuardAlternative[authAccount]{
		"none":           h.AllOf(h.Holds[authAccount]()),
		"same one twice": h.AllOf(h.Holds(capability, capability)),
	} {
		if err := h.ValidateAuthenticated(h.Authenticated(authEndpoint(h.Guarded), binding, rule)); err == nil {
			t.Fatal("accepted", name)
		}
	}
	for name, rule := range map[string]h.GuardAlternative[authAccount]{
		"twice":            h.AllOf(h.Holds(capability), h.Holds(capability)),
		"with scopes":      h.AllOf(h.Holds(capability), h.Scopes(required)),
		"with permissions": h.AllOf(h.Permissions(permission), h.Holds(capability)),
	} {
		err := h.ValidateAuthenticated(h.Authenticated(authEndpoint(h.Guarded), binding, rule))
		if err == nil || !strings.Contains(err.Error(), "already declared") {
			t.Fatal(name, err)
		}
	}
	err := h.ValidateAuthenticated(h.Authenticated(authEndpoint(h.Guarded), binding, h.AllOf(h.Holds(auth.Capability[authAccount]{}))))
	if err == nil || !strings.Contains(err.Error(), `capability ""`) {
		t.Fatal(err)
	}
}
