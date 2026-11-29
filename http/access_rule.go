package http

import (
	"fmt"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/authscope"
	"github.com/weiloon1234/Foundry-Go/internal/httpaccess"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// AccessRule is the access decision of a guarded route. AllOf, AnyOf,
// GuardBinding.AnyActor and GuardBinding.AnyActorSigningOut produce rules. Every
// guarded constructor requires one, so a route states who may call it.
//
// Example: http.Authenticated(endpoint, binding, http.AllOf(http.Scopes(read)))
type AccessRule[M any] interface {
	applyAccess(authenticationBinding[M]) authenticationBinding[M]
}

type anyActorRule[M any] struct{ signingOut bool }

func (rule anyActorRule[M]) applyAccess(binding authenticationBinding[M]) authenticationBinding[M] {
	binding.accessDeclared = true
	binding.openAccess = true
	binding.signingOut = rule.signingOut
	return binding
}

// AnyActor is the access rule of a route open to every authenticated actor of
// this guard: no scope and no permission is required. On a guard whose credentials
// carry scopes (tokens), POST, PUT, PATCH and DELETE routes must name a scope
// instead, except framework-owned reads. A session guard has no scopes and may use
// AnyActor on every method.
//
// Example: http.Authenticated(profileEndpoint, admins, admins.AnyActor())
func (b GuardBinding[M]) AnyActor() AccessRule[M] { return anyActorRule[M]{} }

// AnyActorSigningOut is the access rule of a route that only ends the caller's
// own session on a guard whose credentials carry scopes (tokens). Every authenticated
// actor of this guard may call it, regardless of credential scopes. Read and
// non-state-changing routes use AnyActor instead, and a session guard uses AnyActor
// on every method.
//
// Example: http.Authenticated(logoutEndpoint, admins, admins.AnyActorSigningOut())
func (b GuardBinding[M]) AnyActorSigningOut() AccessRule[M] {
	return anyActorRule[M]{signingOut: true}
}

// accessRuleMissing is the one text of the refusal of a guarded route declared
// without a rule; the located refusal prefixes it with the route.
const accessRuleMissing = "a guarded route requires an access rule: http.AllOf, http.AnyOf, binding.AnyActor() or binding.AnyActorSigningOut()"

const accessRuleOpenWrite = "binding.AnyActor() opens a state-changing route to a token of any scope: name the scope with http.AllOf(http.Scopes(...)), or use binding.AnyActorSigningOut() for a route that only ends the caller's own session"
const accessRuleSigningOutSession = "binding.AnyActorSigningOut() is for a guard whose credentials carry scopes: this guard's sessions carry none, use binding.AnyActor()"
const accessRuleSigningOutRead = "binding.AnyActorSigningOut() is for a route that only ends the caller's own session: use binding.AnyActor() for a read or non-state-changing route"

func isStateChangingMethod(method Method) bool {
	switch method {
	case POST, PUT, PATCH, DELETE:
		return true
	default:
		return false
	}
}

// withAccess records the rule on a fresh binding. A rule that is nil or reports its
// own declaration error is retained as accessError, so validation can name the
// route that declared it.
func (b authenticationBinding[M]) withAccess(rule AccessRule[M]) authenticationBinding[M] {
	if rule == nil {
		return b
	}
	b = rule.applyAccess(b)
	_, b.frameworkRead = rule.(httpaccess.ReadOnly)
	b.accessError, b.requirementError = b.requirementError, nil
	return b
}

// accessRefusal is the registration refusal of an absent or invalid access rule,
// located by the route's method, pattern and ID.
func (b authenticationBinding[M]) accessRefusal(method Method, pattern string, id RouteID) error {
	route := fmt.Sprintf("%s %s (%s)", method, pattern, id)
	if b.accessError != nil {
		return safeerror.Prefix(route, b.accessError)
	}
	message := ""
	// An undefined guard has no credential kind; its own validation refuses it.
	defined, carriesScopes := authscope.Carries(b.guard)
	switch {
	case !b.accessDeclared:
		message = accessRuleMissing
	case !defined:
	case b.signingOut && !carriesScopes:
		message = accessRuleSigningOutSession
	case b.signingOut && (b.frameworkRead || !isStateChangingMethod(method)):
		message = accessRuleSigningOutRead
	case b.openAccess && !b.signingOut && !b.frameworkRead && carriesScopes && isStateChangingMethod(method):
		message = accessRuleOpenWrite
	}
	if message == "" {
		return nil
	}
	return safeerror.Prefix(route, safeerror.NewFault(fault.Invalid, message))
}
