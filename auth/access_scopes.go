package auth

import (
	"context"
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
)

// AccessScopeName is a persisted credential capability, not a model permission.
type AccessScopeName string

// MaxAccessScopes bounds both declarations and restored credential grants.
const MaxAccessScopes = 128

// ScopeEffect states what a route that names a scope may do. It classifies a
// declaration for review and tests; it changes no wire, stored grant or runtime
// decision. The zero value is unclassified.
type ScopeEffect uint8

const (
	// ScopeReads marks a scope that only reads application data.
	ScopeReads ScopeEffect = iota + 1
	// ScopeExports marks a scope that reads application data in bulk.
	ScopeExports
	// ScopeWrites marks a scope that may change application data.
	ScopeWrites
)

// AccessScope declares a credential capability owned by one subject model.
// Scope checks restrict credentials; policies still authorize current resources.
type AccessScope[M any] struct {
	_        [0]*M
	declared accessScope
}

// DefineAccessScope declares a credential capability for model M; Validate checks its
// name.
func DefineAccessScope[M any](name AccessScopeName) AccessScope[M] {
	return AccessScope[M]{declared: accessScope{name: name}}
}

// Name returns the declared capability name.
func (s AccessScope[M]) Name() AccessScopeName { return s.declared.name }

// WithEffect returns a copy of the declaration classified as effect.
//
// Example: auth.DefineAccessScope[models.User]("orders.read").WithEffect(auth.ScopeReads)
func (s AccessScope[M]) WithEffect(effect ScopeEffect) AccessScope[M] {
	s.declared.effect = effect
	return s
}

// Validate requires a semantic capability name without wildcards and a known effect.
func (s AccessScope[M]) Validate() error { return s.declared.validate() }

// AccessScopes is an immutable set owned by one subject model. Zero grants
// nothing. Names returns a copy; caller mutations cannot change a verified proof.
type AccessScopes[M any] struct {
	_     [0]*M
	grant *accessGrant
}

// NewAccessScopes builds an immutable sorted set, rejecting invalid names, duplicates
// (including one name declared with two different effects) and more than
// MaxAccessScopes entries.
func NewAccessScopes[M any](scopes ...AccessScope[M]) (AccessScopes[M], error) {
	declared := make([]accessScope, len(scopes))
	for i, scope := range scopes {
		declared[i] = scope.declared
	}
	grant, err := newAccessGrant(declared)
	return AccessScopes[M]{grant: grant}, err
}

// ScopeEffectOf reports whether scopes grants name, and the effect it was
// declared with. A set restored from a credential store is unclassified until it
// is intersected with a classified set, as token bindings do with their ceiling.
//
// Example: effect, granted := auth.ScopeEffectOf(scopes, "orders.read")
func ScopeEffectOf[M any](scopes AccessScopes[M], name AccessScopeName) (ScopeEffect, bool) {
	return scopes.grant.effectOf(name)
}
func (s AccessScopes[M]) names() []AccessScopeName {
	return s.grant.scopeNames()
}

// Names returns a copy of the sorted capability names.
func (s AccessScopes[M]) Names() []AccessScopeName { return slices.Clone(s.names()) }

// Len returns the number of granted capabilities.
func (s AccessScopes[M]) Len() int { return len(s.names()) }

// Contains reports whether the set grants scope; invalid scopes never match.
func (s AccessScopes[M]) Contains(scope AccessScope[M]) bool {
	if scope.Validate() != nil {
		return false
	}
	_, found := slices.BinarySearch(s.names(), scope.Name())
	return found
}

// ContainsAll reports set inclusion; every set includes the empty set. A guard
// requirement separately rejects an empty set to prevent an accidental no-op.
func (s AccessScopes[M]) ContainsAll(required AccessScopes[M]) bool {
	for _, name := range required.names() {
		if _, found := slices.BinarySearch(s.names(), name); !found {
			return false
		}
	}
	return true
}

// Intersect returns the scopes present in both sets. Credential adapters use
// it to apply a binding's current ceiling to stored grants: removing a scope
// from the ceiling withdraws it from existing credentials without making them
// unreadable. The result is never larger than either input. A scope keeps the
// effect either input declares for it, and is unclassified when the two disagree.
func (s AccessScopes[M]) Intersect(other AccessScopes[M]) AccessScopes[M] {
	return AccessScopes[M]{grant: s.grant.intersect(other.grant)}
}

// NewScopedProof is a trusted strategy boundary after credential verification.
// The immutable grants came from the authoritative credential store, never from
// unverified request scope names. Empty grants remain an explicitly scoped proof.
func NewScopedProof[M, K any](reference model.Reference[M, K], assurance Assurance, scopes AccessScopes[M]) (Proof[M, K], error) {
	proof, err := NewProof(reference, assurance)
	if err != nil {
		return Proof[M, K]{}, err
	}
	proof.grants = scopes.grant
	if proof.grants == nil {
		proof.grants = &accessGrant{}
	}
	return proof, nil
}

// AccessScopes returns verified credential restrictions and whether the proof
// carries scope grants. Unscoped proofs cannot satisfy RequireScopes.
func (p Proof[M, K]) AccessScopes() (AccessScopes[M], bool) {
	return AccessScopes[M]{grant: p.grants}, p.grants != nil
}

// RequireScopes returns the concrete model only when the credential explicitly
// grants every required scope. It rejects empty requirements, missing grants and
// pending MFA. Resolution shares Require/Optional's once-per-request model lookup.
// This does not replace a current model/resource policy decision.
func (g Guard[M]) RequireScopes(ctx context.Context, required AccessScopes[M]) (M, error) {
	subject, allowed, err := g.checkScopes(ctx, required)
	if err != nil {
		return *new(M), err
	}
	if !allowed {
		return *new(M), Forbidden.WithCause(nil)
	}
	return subject, nil
}

// AllowsScopes authenticates the selected guard and checks every required scope.
// Only missing or insufficient grants return false without an error. Empty
// requirements, absent or pending credentials and authority failures are errors.
// A scope match does not replace current permissions or resource authorization.
func (g Guard[M]) AllowsScopes(ctx context.Context, required AccessScopes[M]) (bool, error) {
	_, allowed, err := g.checkScopes(ctx, required)
	return allowed, err
}

func (g Guard[M]) checkScopes(ctx context.Context, required AccessScopes[M]) (M, bool, error) {
	if required.Len() == 0 {
		return *new(M), false, safeerror.NewFault(fault.Invalid, "scope requirement cannot be empty")
	}
	resolved, err := g.resolve(ctx)
	if err != nil {
		return *new(M), false, err
	}
	subject, present := resolved.subject.Get()
	if !present {
		return *new(M), false, Unauthenticated.WithCause(nil)
	}
	if resolved.grants == nil || !(AccessScopes[M]{grant: resolved.grants}).ContainsAll(required) {
		return *new(M), false, nil
	}
	return subject, true, nil
}
