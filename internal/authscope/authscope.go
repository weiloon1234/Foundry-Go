// Package authscope carries one static fact of an authentication strategy
// across packages without public API: whether the credentials it verifies can
// carry access-scope grants. A token strategy can; a session strategy never does.
package authscope

// Strategy is embedded via an unexported type alias in auth.Strategy.
// Its zero value counts as scope-carrying.
type Strategy struct{ unscoped bool }

func (s *Strategy) withoutScopes()     { s.unscoped = true }
func (s Strategy) carriesScopes() bool { return !s.unscoped }

// Guard is embedded via an unexported type alias in auth.Guard.
// Its zero value is an undefined guard.
type Guard struct {
	defined  bool
	unscoped bool
}

func (g Guard) scopeKind() (defined, carriesScopes bool) {
	return g.defined, g.defined && !g.unscoped
}

// NewGuard records the static scope capability of a defined guard's strategy.
func NewGuard[S interface{ carriesScopes() bool }](strategy S) Guard {
	return Guard{defined: true, unscoped: !strategy.carriesScopes()}
}

// Unscoped marks a framework strategy whose verifier can never return a scoped
// proof (the browser session family).
func Unscoped[S interface{ carriesScopes() bool }, P interface {
	*S
	withoutScopes()
}](strategy S) S {
	P(&strategy).withoutScopes()
	return strategy
}

// Carries reports whether guard is defined and whether its credentials can
// carry access-scope grants. Defined is false for a zero guard; every other
// guard carries scopes unless its strategy was marked Unscoped.
func Carries[G interface{ scopeKind() (bool, bool) }](guard G) (defined, carriesScopes bool) {
	return guard.scopeKind()
}
