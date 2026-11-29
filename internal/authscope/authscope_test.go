package authscope

import "testing"

type sampleStrategy struct {
	Strategy
}

type sampleGuard struct {
	Guard
}

func TestMarkersCarryScopeCapabilityStatically(t *testing.T) {
	var zeroStrategy sampleStrategy
	if !zeroStrategy.carriesScopes() {
		t.Fatal("zero strategy must count as scope-carrying")
	}

	unscoped := Unscoped(zeroStrategy)
	if unscoped.carriesScopes() {
		t.Fatal("Unscoped strategy still counted as scope-carrying")
	}
	if !zeroStrategy.carriesScopes() {
		t.Fatal("Unscoped mutated its caller's copy")
	}

	var zeroGuard sampleGuard
	if defined, carries := Carries(zeroGuard); defined || carries {
		t.Fatalf("zero guard reported defined=%t carries=%t", defined, carries)
	}

	scopedGuard := sampleGuard{Guard: NewGuard(zeroStrategy)}
	if defined, carries := Carries(scopedGuard); !defined || !carries {
		t.Fatalf("scoped guard reported defined=%t carries=%t", defined, carries)
	}

	unscopedGuard := sampleGuard{Guard: NewGuard(unscoped)}
	if defined, carries := Carries(unscopedGuard); !defined || carries {
		t.Fatalf("unscoped guard reported defined=%t carries=%t", defined, carries)
	}
}
