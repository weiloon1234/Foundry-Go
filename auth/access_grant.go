package auth

import (
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// accessScope and accessGrant hold what the typed scope declarations share, so
// their logic compiles once instead of once per subject model.
type accessScope struct {
	name   AccessScopeName
	effect ScopeEffect
}

func (s accessScope) validate() error {
	if !identifier.Semantic(string(s.name)) {
		return safeerror.NewFault(fault.Invalid, "access scope requires a semantic name without wildcards")
	}
	if s.effect > ScopeWrites {
		return safeerror.NewFault(fault.Invalid, "access scope "+string(s.name)+" has an unknown effect")
	}
	return nil
}

// accessGrant is an immutable set sorted by name. effects is parallel to names,
// and nil when no scope of the set is classified, as for grants restored from a
// credential store. A nil grant is empty.
type accessGrant struct {
	names   []AccessScopeName
	effects []ScopeEffect
}

func newAccessGrant(scopes []accessScope) (*accessGrant, error) {
	if len(scopes) > MaxAccessScopes {
		return nil, safeerror.NewFault(fault.Invalid, "access scope capacity exceeded")
	}
	names := make([]AccessScopeName, len(scopes))
	classified := false
	for i, scope := range scopes {
		if err := scope.validate(); err != nil {
			return nil, err
		}
		names[i] = scope.name
		classified = classified || scope.effect != 0
	}
	slices.Sort(names)
	for i := 1; i < len(names); i++ {
		if names[i] == names[i-1] {
			return nil, repeatedScope(scopes, names[i])
		}
	}
	grant := &accessGrant{names: names}
	if classified {
		grant.effects = make([]ScopeEffect, len(names))
		for _, scope := range scopes {
			index, _ := slices.BinarySearch(names, scope.name)
			grant.effects[index] = scope.effect
		}
	}
	return grant, nil
}

func repeatedScope(scopes []accessScope, name AccessScopeName) error {
	first := slices.IndexFunc(scopes, func(scope accessScope) bool { return scope.name == name })
	for _, scope := range scopes[first+1:] {
		if scope.name == name && scope.effect != scopes[first].effect {
			return safeerror.NewFault(fault.Duplicate, "access scope "+string(name)+" is declared with two different effects")
		}
	}
	return safeerror.NewFault(fault.Duplicate, "access scope is repeated")
}

func (g *accessGrant) scopeNames() []AccessScopeName {
	if g == nil {
		return nil
	}
	return g.names
}

func (g *accessGrant) effect(index int) ScopeEffect {
	if g.effects == nil {
		return 0
	}
	return g.effects[index]
}

func (g *accessGrant) effectOf(name AccessScopeName) (ScopeEffect, bool) {
	index, found := slices.BinarySearch(g.scopeNames(), name)
	if !found {
		return 0, false
	}
	return g.effect(index), true
}

func (g *accessGrant) intersect(other *accessGrant) *accessGrant {
	mine, theirs := g.scopeNames(), other.scopeNames()
	result := &accessGrant{names: make([]AccessScopeName, 0, min(len(mine), len(theirs)))}
	for i, name := range mine {
		j, found := slices.BinarySearch(theirs, name)
		if !found {
			continue
		}
		effect, declared := g.effect(i), other.effect(j)
		if effect == 0 {
			effect = declared
		} else if declared != 0 && declared != effect {
			effect = 0
		}
		if effect != 0 && result.effects == nil {
			result.effects = make([]ScopeEffect, len(result.names), cap(result.names))
		}
		result.names = append(result.names, name)
		if result.effects != nil {
			result.effects = append(result.effects, effect)
		}
	}
	return result
}
