package http

import (
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/httppath"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Scope is an immutable literal path and route-name prefix. Access remains
// explicit on each route. Paths containing parameters belong in the typed Path
// declaration so their bindings stay attached to their concrete parameter type.
type Scope struct {
	policy      *ErrorPolicy
	localPolicy bool
	noStore     bool
	prefix      string
	name        RouteID
	err         error
	middlewares []Middleware
}

// DefineScope creates a prefix such as /api/v1 and api.v1. Empty path/name
// prefixes are valid independently. A nonempty prefix has no trailing slash.
func DefineScope(prefix string, name RouteID) Scope {
	scope := Scope{prefix: prefix, name: name}
	if name != "" && !identifier.Semantic(string(name)) {
		scope.err = safeerror.NewFault(fault.Invalid, "route scope requires a semantic name prefix")
		return scope
	}
	if prefix == "" {
		return scope
	}
	segments, err := httppath.Parse(prefix)
	if err != nil {
		scope.err = err
		return scope
	}
	if strings.HasSuffix(prefix, "/") {
		scope.err = safeerror.NewFault(fault.Invalid, "route scope prefix cannot end in a slash")
	}
	for _, segment := range segments {
		if segment.Name != "" {
			scope.err = safeerror.NewFault(fault.Invalid, "route scope prefixes must be literal paths")
		}
	}
	return scope
}

func scopedName(prefix, name RouteID) RouteID {
	if prefix == "" {
		return name
	}
	if name == "" {
		return prefix
	}
	return prefix + "." + name
}

// WithErrorPolicy declares the error presentation inherited by operations in this scope.
func (s Scope) WithErrorPolicy(policy ErrorPolicy) Scope {
	if s.err == nil {
		switch {
		case s.localPolicy:
			s.err = safeerror.NewFault(fault.Duplicate, "scope "+string(s.name)+": duplicate HTTP error policy")
		case policy.err != nil:
			s.err = safeerror.WrapFault(fault.Invalid, "scope "+string(s.name)+": "+policy.err.Error(), policy.err)
		case policy.encode == nil:
			s.err = safeerror.NewFault(fault.Invalid, "scope requires a constructed HTTP error policy")
		default:
			s.policy, s.localPolicy = &policy, true
		}
	}
	return s
}

// WithNoStore pins Cache-Control to no-store for operations with an effective error policy.
func (s Scope) WithNoStore() Scope {
	s.noStore = true
	return s
}

// Within nests this scope under its parent without modifying either descriptor.
func (s Scope) Within(parent Scope) Scope {
	if s.err != nil {
		return s
	}
	if parent.err != nil {
		return parent
	}
	nested := DefineScope(parent.prefix+s.prefix, scopedName(parent.name, s.name))
	nested.noStore = parent.noStore || s.noStore
	nested.policy, nested.localPolicy = s.policy, s.localPolicy
	if nested.policy == nil {
		nested.policy = parent.policy
	}
	if nested.err == nil {
		nested.middlewares, nested.err = appendMiddlewares(parent.middlewares, s.middlewares)
	}
	return nested
}

// routeWithin returns a route whose path and name include the scope (the Within
// option). Store and reuse the returned descriptor so named URLs and registration
// share the full prefix.
// An empty route pattern, such as StaticPath(""), denotes the scope root itself:
// within /api it matches exactly /api, while "/" matches exactly /api/. An empty
// pattern is invalid outside a nonempty path scope.
func routeWithin[P any](r Route[P], scope Scope) Route[P] {
	if r.err != nil {
		return r
	}
	root := r.path.pattern == "" && scope.prefix != ""
	if !root {
		if err := ValidateRoute(r); err != nil {
			r.err = err
			return r
		}
	}
	if scope.err != nil {
		r.err = scope.err
		return r
	}
	r.spec.ID = scopedName(scope.name, r.spec.ID)
	if r.policy == nil {
		r.policy = scope.policy
	}
	r.noStore = r.noStore || scope.noStore
	r.path = pathPrefixed(r.path, scope.prefix)
	r.middlewares, r.err = appendMiddlewares(scope.middlewares, r.middlewares)
	if r.err == nil && root {
		r.err = ValidateRoute(r)
	}
	return r
}
