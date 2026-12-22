package application

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/foundation"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

// ScopeSet holds one guard's declared access scopes, whose effects classify what
// each scope may do. Build it with GuardScopes.
type ScopeSet struct {
	guard  auth.GuardName
	scopes []declaredScope
}

type declaredScope struct {
	name   auth.AccessScopeName
	effect auth.ScopeEffect
}

// GuardScopes snapshots the scope sets of guard for AssertWriteScopes. Declare
// each scope with AccessScope.WithEffect, or through auth.NewCapability.
// Example: appstest.GuardScopes(guards.Admin, adminScopes).
func GuardScopes[M any](guard auth.GuardName, sets ...auth.AccessScopes[M]) ScopeSet {
	result := ScopeSet{guard: guard}
	for _, set := range sets {
		for _, name := range set.Names() {
			effect, _ := auth.ScopeEffectOf(set, name)
			result.scopes = append(result.scopes, declaredScope{name: name, effect: effect})
		}
	}
	return result
}

type exceptionKind uint8

const (
	exceptionReadOverPost exceptionKind = iota + 1
	exceptionSigningOut
	exceptionTable
	exceptionSessionGuard
)

var exceptionNames = map[exceptionKind]string{
	exceptionReadOverPost: "ReadOverPost",
	exceptionSigningOut:   "SigningOut",
	exceptionTable:        "TableWithoutCapability",
	exceptionSessionGuard: "SessionGuard",
}

// AccessException is one reviewed departure from AssertWriteScopes, with the
// reason it is safe. An exception that matches nothing fails the assertion.
type AccessException struct {
	kind    exceptionKind
	subject string
	reason  string
}

// ReadOverPost excepts a state-changing method that changes no application data.
// The route names at least one scope, all of them read scopes.
// Example: appstest.ReadOverPost("admins.realtime-ticket", "mints a short-lived ticket").
func ReadOverPost(route foundryhttp.RouteID, reason string) AccessException {
	return AccessException{kind: exceptionReadOverPost, subject: string(route), reason: reason}
}

// SigningOut excepts a route that only ends the caller's own session, and so
// carries no scope and no permission.
// Example: appstest.SigningOut("admins.logout", "ends the caller's session").
func SigningOut(route foundryhttp.RouteID, reason string) AccessException {
	return AccessException{kind: exceptionSigningOut, subject: string(route), reason: reason}
}

// TableWithoutCapability excepts the query and export routes of a table that
// declares no scope.
// Example: appstest.TableWithoutCapability("projects", "example data").
func TableWithoutCapability(table contract.TableID, reason string) AccessException {
	return AccessException{kind: exceptionTable, subject: string(table), reason: reason}
}

// SessionGuard excepts every route of a guard whose sessions carry no scopes.
// Example: appstest.SessionGuard("web", "browser sessions carry no scopes").
func SessionGuard(guard auth.GuardName, reason string) AccessException {
	return AccessException{kind: exceptionSessionGuard, subject: string(guard), reason: reason}
}

// AssertWriteScopes fails the test when a registered route can change state with
// a credential that holds only read or export scopes. It reads the routes of the
// built application, raw ones included, and every AnyOf alternative of each
// guarded route whose method is not GET or HEAD:
//
//   - the rule names a write scope, unless an exception applies;
//   - a table query or export names a scope and no write scope;
//   - every scope it names, and every scope of the supplied sets, has an effect.
//
// Routes with optional authentication are not checked: an anonymous caller passes
// them, so they carry no scope rule. Disabled features register no routes, so
// build the application with every guarded route enabled. An application with no
// guarded write route fails the assertion too.
//
// Example: appstest.AssertWriteScopes(t, app, []appstest.ScopeSet{appstest.GuardScopes(guards.Admin, adminScopes)}, appstest.SigningOut("admins.logout", "ends the caller's session"))
func AssertWriteScopes(t testing.TB, app *application.App, scopes []ScopeSet, exceptions ...AccessException) {
	t.Helper()
	router, err := foundation.Resolve(app.Services(), application.RouterKey)
	if err != nil {
		t.Fatalf("resolve the application's HTTP router: %v", err)
	}
	tables := map[foundryhttp.RouteID]contract.TableOperationBinding{}
	for _, endpoint := range router.Endpoints() {
		if endpoint.TableOperation != nil {
			tables[endpoint.Route.ID] = *endpoint.TableOperation
		}
	}
	for _, finding := range writeScopeFindings(router.Routes(), tables, scopes, exceptions) {
		t.Errorf("%s", finding)
	}
}

type guardScope struct {
	guard auth.GuardName
	name  auth.AccessScopeName
}

type exceptionKey struct {
	kind    exceptionKind
	subject string
}

func writeScopeFindings(routes []foundryhttp.RouteInfo, tables map[foundryhttp.RouteID]contract.TableOperationBinding, sets []ScopeSet, exceptions []AccessException) []string {
	var findings []string
	report := func(format string, args ...any) { findings = append(findings, fmt.Sprintf(format, args...)) }

	effects := map[guardScope]auth.ScopeEffect{}
	var declared []guardScope
	for _, set := range sets {
		for _, scope := range set.scopes {
			key := guardScope{set.guard, scope.name}
			current, known := effects[key]
			if !known {
				declared = append(declared, key)
			}
			switch {
			case current == 0:
				effects[key] = scope.effect
			case scope.effect != 0 && scope.effect != current:
				report("scope %q of guard %q is declared with two different effects: declare it once", scope.name, set.guard)
			}
		}
	}
	for _, key := range declared {
		if effects[key] == 0 {
			report("scope %q of guard %q is not classified as read, export or write: declare its effect with WithEffect", key.name, key.guard)
		}
	}

	reasons := map[exceptionKey]string{}
	for _, exception := range exceptions {
		key := exceptionKey{exception.kind, exception.subject}
		name, known := exceptionNames[exception.kind]
		switch {
		case !known || exception.subject == "":
			report("an access exception names nothing: build it with ReadOverPost, SigningOut, TableWithoutCapability or SessionGuard")
			continue
		case strings.TrimSpace(exception.reason) == "":
			report("%s(%q) has no reason: state why the exception is safe", name, exception.subject)
		}
		if _, repeated := reasons[key]; repeated {
			report("%s(%q) is listed more than once", name, exception.subject)
		}
		reasons[key] = exception.reason
	}
	used := map[exceptionKey]bool{}
	excepted := func(kind exceptionKind, subject string) (string, bool) {
		key := exceptionKey{kind, subject}
		reason, found := reasons[key]
		if found {
			used[key] = true
		}
		return reason, found
	}

	guarded := 0
	for _, route := range routes {
		table, isTable := tables[route.ID]
		if isTable {
			// A table's read routes keep its exception current even when they are GET.
			excepted(exceptionTable, string(table.Table))
		}
		authentication := route.Authentication
		if authentication == nil || authentication.Optional || route.Method == foundryhttp.GET || route.Method == foundryhttp.HEAD {
			continue
		}
		guarded++
		alternatives := authentication.AnyOf
		if len(alternatives) == 0 {
			alternatives = []foundryhttp.GuardAlternativeInfo{{RequiredScopes: authentication.RequiredScopes, RequiredPermissions: authentication.RequiredPermissions}}
		}
		describe := func(one foundryhttp.GuardAlternativeInfo) string {
			return fmt.Sprintf("%s %s (%s) with scopes %v and %d permissions", route.Method, route.Path, route.ID, one.RequiredScopes, len(one.RequiredPermissions))
		}
		if _, session := excepted(exceptionSessionGuard, string(authentication.Guard)); session {
			// Route exceptions of this guard are current, not stale.
			excepted(exceptionSigningOut, string(route.ID))
			excepted(exceptionReadOverPost, string(route.ID))
			for _, one := range alternatives {
				if len(one.RequiredScopes) != 0 {
					report("%s: guard %q is listed with SessionGuard but its route names scopes, so remove that exception and pass its scopes to GuardScopes", describe(one), authentication.Guard)
				}
			}
			continue
		}
		effect := func(scope auth.AccessScopeName) auth.ScopeEffect {
			return effects[guardScope{authentication.Guard, scope}]
		}
		writes := func(scope auth.AccessScopeName) bool { return effect(scope) == auth.ScopeWrites }
		for _, one := range alternatives {
			for _, scope := range one.RequiredScopes {
				if effect(scope) == 0 {
					report("%s names the unclassified scope %q: declare its effect with WithEffect and pass its set to GuardScopes(%q, ...)", describe(one), scope, authentication.Guard)
				}
			}
		}
		_, signingOut := excepted(exceptionSigningOut, string(route.ID))
		readReason, readOverPost := excepted(exceptionReadOverPost, string(route.ID))
		switch {
		case signingOut:
			for _, one := range alternatives {
				if len(one.RequiredScopes) != 0 || len(one.RequiredPermissions) != 0 {
					report("%s: a logout ends only the caller's session and carries no scope or permission; use AnyActorSigningOut()", describe(one))
				}
			}
		case isTable:
			// A table query or export reads; its scope names who may read it.
			_, without := reasons[exceptionKey{exceptionTable, string(table.Table)}]
			for _, one := range alternatives {
				switch {
				case without && len(one.RequiredScopes) != 0:
					report("%s: table %s now has a capability, so remove TableWithoutCapability(%q)", describe(one), table.Table, table.Table)
				case !without && len(one.RequiredScopes) == 0:
					report("%s names no scope: give the table a read capability, or except it with TableWithoutCapability(%q) and its reason", describe(one), table.Table)
				}
				for _, scope := range one.RequiredScopes {
					if !without && writes(scope) {
						report("%s: a table %s route reads and must not name the write scope %q", describe(one), table.Kind, scope)
					}
				}
			}
		case readOverPost:
			for _, one := range alternatives {
				if len(one.RequiredScopes) == 0 {
					report("%s names no scope: a read over POST (%s) names the guard's read scope", describe(one), readReason)
				}
				for _, scope := range one.RequiredScopes {
					if effect(scope) != auth.ScopeReads {
						report("%s names the non-read scope %q although %s is allowed as a read over POST: keep it on a read scope or remove ReadOverPost", describe(one), scope, route.ID)
					}
				}
			}
		default:
			for _, one := range alternatives {
				if !slices.ContainsFunc(one.RequiredScopes, writes) {
					report("%s changes state without a write scope: a rule without a write scope (such as read or export scopes only) lets a read-only token change state; name the guard's write scope or the feature's capability scope, use AnyActorSigningOut() with SigningOut for a logout, or except it with ReadOverPost and the reason it changes no application data", describe(one))
				}
			}
		}
	}

	reported := map[exceptionKey]bool{}
	for _, exception := range exceptions {
		key := exceptionKey{exception.kind, exception.subject}
		if _, listed := reasons[key]; !listed || used[key] || reported[key] {
			continue
		}
		reported[key] = true
		subject := "guarded write route"
		switch exception.kind {
		case exceptionTable:
			subject = "table"
		case exceptionSessionGuard:
			subject = "guard of a guarded write route"
		}
		report("%s names %q, which is no %s of this application: remove the stale entry", exceptionNames[exception.kind], exception.subject, subject)
	}
	if guarded == 0 {
		report("the application registers no guarded write route")
	}
	return findings
}
