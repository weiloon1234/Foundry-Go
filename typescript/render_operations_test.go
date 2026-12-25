package typescript

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/idempotency"
)

func TestOperationCommentStatesRouteAccessAndOwnErrors(t *testing.T) {
	route := func(authentication *foundryhttp.AuthenticationInfo) foundryhttp.RouteInfo {
		return foundryhttp.RouteInfo{Method: foundryhttp.PUT, Path: "/pages/{page}", Authentication: authentication}
	}
	documented := route(nil)
	documented.Documentation = &foundryhttp.RouteDocumentation{Summary: "Save a page.", Description: "First */ line.\n\tSecond line.", Deprecated: true}
	signed := route(nil)
	signed.SignedURL = &foundryhttp.SignedURLInfo{Version: "v1"}
	for name, test := range map[string]struct {
		op   manifest.Operation
		want string
	}{
		"public":     {manifest.Operation{Route: route(nil)}, "  /** PUT /pages/{page}. Public. */\n"},
		"signed":     {manifest.Operation{Route: signed}, "  /** PUT /pages/{page}. Public, signed URL. */\n"},
		"any actor":  {manifest.Operation{Route: route(&foundryhttp.AuthenticationInfo{Guard: "admin"})}, "  /** PUT /pages/{page}. Guard admin. */\n"},
		"optional":   {manifest.Operation{Route: route(&foundryhttp.AuthenticationInfo{Guard: "admin", Optional: true})}, "  /** PUT /pages/{page}. Guard admin, optional. */\n"},
		"permission": {manifest.Operation{Route: route(&foundryhttp.AuthenticationInfo{Guard: "web", RequiredPermissions: []auth.PermissionName{"pages.manage", "pages.read"}})}, "  /** PUT /pages/{page}. Guard web with permission pages.manage, pages.read. */\n"},
		"same names": {manifest.Operation{Route: route(&foundryhttp.AuthenticationInfo{Guard: "admin", RequiredScopes: []auth.AccessScopeName{"pages.manage"}, RequiredPermissions: []auth.PermissionName{"pages.manage"}})}, "  /** PUT /pages/{page}. Guard admin with scope and permission pages.manage. */\n"},
		"alternatives": {manifest.Operation{Route: route(&foundryhttp.AuthenticationInfo{Guard: "admin", AnyOf: []foundryhttp.GuardAlternativeInfo{
			{RequiredScopes: []auth.AccessScopeName{"pages.write"}, RequiredPermissions: []auth.PermissionName{"pages.manage"}},
			{RequiredScopes: []auth.AccessScopeName{"pages.own"}},
		}})}, "  /** PUT /pages/{page}. Guard admin with scope pages.write and permission pages.manage or scope pages.own. */\n"},
		"own errors only": {manifest.Operation{Route: route(nil), Errors: []foundryhttp.ErrorCode{"pages.taken", "pages.locked", foundryhttp.NotFound, foundryhttp.ErrorCode(idempotency.InProgress)}}, "  /** PUT /pages/{page}. Public. Errors: pages.locked, pages.taken. */\n"},
		"strict errors": {manifest.Operation{Route: route(nil), Errors: []foundryhttp.ErrorCode{"pages.taken"}, ErrorVariants: &foundryhttp.NormalizedErrorPresentation{Variants: []foundryhttp.ErrorVariant{
			{Status: 409, Code: "busy"}, {Status: 503, Code: "busy"}, {Status: 404, Code: foundryhttp.NotFound},
		}}}, "  /** PUT /pages/{page}. Public. Errors: busy. */\n"},
		"documentation": {manifest.Operation{Route: documented, Errors: []foundryhttp.ErrorCode{"pages.taken"}},
			"  /**\n   * Save a page.\n   *\n   * First *\\/ line.\n   *   Second line.\n   *\n   * PUT /pages/{page}. Public. Errors: pages.taken.\n   * @deprecated\n   */\n"},
	} {
		if got := operationComment(test.op); got != test.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, test.want)
		}
	}
}
