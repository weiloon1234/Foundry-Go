package typescript

import (
	"fmt"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

// requirements writes each operation's permission and scope requirement with
// literal-typed names, from the route metadata the manifest already exports.
// An entry whose operations name none gains no output. The declarations are
// side-effect free, so a bundle that does not use them drops them, and they add
// no capitalized module name a consumer schema could collide with.
func (r *renderer) requirements() {
	var table strings.Builder
	var scopes, permissions []string
	for _, op := range r.document.HTTP {
		alternatives := operationAlternatives(op)
		if len(alternatives) == 0 {
			continue
		}
		rows := make([]string, len(alternatives))
		for i, alternative := range alternatives {
			scopeNames, permissionNames := []string{}, []string{}
			for _, name := range alternative.RequiredScopes {
				scopeNames = append(scopeNames, quote(string(name)))
				scopes = append(scopes, string(name))
			}
			for _, name := range alternative.RequiredPermissions {
				permissionNames = append(permissionNames, quote(string(name)))
				permissions = append(permissions, string(name))
			}
			rows[i] = fmt.Sprintf("{ scopes: [%s], permissions: [%s] }", strings.Join(scopeNames, ", "), strings.Join(permissionNames, ", "))
		}
		fmt.Fprintf(&table, "  %s: [%s],\n", quote(op.Name), strings.Join(rows, ", "))
	}
	if table.Len() == 0 {
		return
	}
	slices.Sort(scopes)
	slices.Sort(permissions)
	scope, permission := unionOf(slices.Compact(scopes)), unionOf(slices.Compact(permissions))
	requirement := fmt.Sprintf("{ readonly scopes: readonly (%s)[]; readonly permissions: readonly (%s)[] }", scope, permission)
	fmt.Fprintf(&r.out, `
const accessRequirements: { readonly [operation in keyof Operations]?: readonly %[1]s[] } = {
%[2]s};
/**
 * The alternatives that admit a caller to an operation: any one suffices, and
 * each needs all of its scopes and permissions. An operation naming none has a
 * single empty alternative; this says nothing about whether it needs sign-in.
 * This only decides what a UI shows; the server still authorizes every request.
 */
export function operationRequirements(operation: keyof Operations): readonly %[1]s[] {
  return (Object.hasOwn(accessRequirements, operation) ? accessRequirements[operation] : undefined) ?? [{ scopes: [], permissions: [] }];
}
/**
 * Reports whether the held scopes and permissions satisfy one alternative. Each
 * callback answers whether one name is held; an omitted callback holds none.
 * This only decides what a UI shows; the server still authorizes every request.
 */
export function meetsRequirements(requirements: readonly %[1]s[], held: { readonly scope?: (name: %[3]s) => boolean; readonly permission?: (name: %[4]s) => boolean }): boolean {
  return requirements.some((one) => one.scopes.every((name) => held.scope?.(name) === true) && one.permissions.every((name) => held.permission?.(name) === true));
}
`, requirement, table.String(), scope, permission)
}

// operationAlternatives returns the alternatives of an operation that names at
// least one scope or permission.
func operationAlternatives(op manifest.Operation) []foundryhttp.GuardAlternativeInfo {
	authentication := op.Route.Authentication
	if authentication == nil {
		return nil
	}
	if authentication.AnyOf != nil {
		return authentication.AnyOf
	}
	if len(authentication.RequiredScopes)+len(authentication.RequiredPermissions) == 0 {
		return nil
	}
	return []foundryhttp.GuardAlternativeInfo{{RequiredScopes: authentication.RequiredScopes, RequiredPermissions: authentication.RequiredPermissions}}
}
