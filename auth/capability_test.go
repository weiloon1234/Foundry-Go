package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestScopeEffectIsDeclarationMetadata(t *testing.T) {
	plain := auth.DefineAccessScope[account]("orders.read")
	read := plain.WithEffect(auth.ScopeReads)
	if read.Name() != plain.Name() {
		t.Fatal("classification changed the scope name")
	}
	set, err := auth.NewAccessScopes(read, auth.DefineAccessScope[account]("orders.other"))
	if err != nil {
		t.Fatal(err)
	}
	// Sets identify a scope by name, classified or not.
	if !set.Contains(plain) || !set.Contains(read) || !set.ContainsAll(accountScopes(t, "orders.read")) {
		t.Fatal("effect changed set membership")
	}
	for name, want := range map[auth.AccessScopeName]auth.ScopeEffect{"orders.read": auth.ScopeReads, "orders.other": 0} {
		if effect, granted := auth.ScopeEffectOf(set, name); !granted || effect != want {
			t.Fatal(name, effect, granted)
		}
	}
	if _, granted := auth.ScopeEffectOf(set, "orders.write"); granted {
		t.Fatal("absent scope reported")
	}
	for _, restored := range []auth.AccessScopes[account]{set.Intersect(accountScopes(t, "orders.read")), accountScopes(t, "orders.read").Intersect(set)} {
		if effect, granted := auth.ScopeEffectOf(restored, "orders.read"); !granted || effect != auth.ScopeReads || restored.Len() != 1 {
			t.Fatal("intersection lost the declared effect", effect, granted)
		}
	}
	for _, other := range []auth.AccessScope[account]{plain, plain.WithEffect(auth.ScopeWrites)} {
		_, err := auth.NewAccessScopes(read, other)
		if !errors.Is(err, fault.Duplicate) || !strings.Contains(err.Error(), "orders.read is declared with two different effects") {
			t.Fatal(err)
		}
	}
	if _, err := auth.NewAccessScopes(plain.WithEffect(auth.ScopeWrites + 1)); !errors.Is(err, fault.Invalid) {
		t.Fatal("unknown effect accepted", err)
	}
}

func TestCapabilityDeclaresThePermissionAndItsScopeOnce(t *testing.T) {
	permission := auth.DefinePermission("orders.manage", func(context.Context, account) (bool, error) { return true, nil })
	capability := auth.NewCapability(permission, auth.ScopeWrites)
	if capability.Permission().Name() != "orders.manage" || capability.Scope().Name() != "orders.manage" {
		t.Fatal("capability names diverged")
	}
	if err := capability.Scope().Validate(); err != nil {
		t.Fatal(err)
	}
	scopes, err := auth.NewAccessScopes(capability.Scope())
	if err != nil {
		t.Fatal(err)
	}
	if effect, granted := auth.ScopeEffectOf(scopes, "orders.manage"); !granted || effect != auth.ScopeWrites {
		t.Fatal("capability lost its scope effect", effect, granted)
	}
	// The permission keeps its declaration identity, so one registration serves both.
	registry, err := auth.NewRegistry(auth.DefaultConfig(), permission.Registration())
	if err != nil {
		t.Fatal(err)
	}
	if err := capability.Permission().ValidateIn(registry); err != nil {
		t.Fatal(err)
	}
}
