package typescript

import (
	"bytes"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

func requirementDocument() manifest.Document {
	return manifest.Document{HTTP: []manifest.Operation{
		{Name: "accountsUpdate", Route: foundryhttp.RouteInfo{Authentication: &foundryhttp.AuthenticationInfo{AnyOf: []foundryhttp.GuardAlternativeInfo{
			{RequiredScopes: []auth.AccessScopeName{"accounts.write"}, RequiredPermissions: []auth.PermissionName{"accounts.manage"}},
			{RequiredPermissions: []auth.PermissionName{"accounts.own"}},
		}}}},
		{Name: "accountsShow", Route: foundryhttp.RouteInfo{Authentication: &foundryhttp.AuthenticationInfo{RequiredPermissions: []auth.PermissionName{"accounts.manage"}}}},
		{Name: "profile", Route: foundryhttp.RouteInfo{Authentication: &foundryhttp.AuthenticationInfo{}}},
		{Name: "health"},
	}}
}

func TestOperationRequirementsNeedNamedRequirements(t *testing.T) {
	r := renderer{document: manifest.Document{HTTP: []manifest.Operation{{Name: "health"}, {Name: "profile", Route: foundryhttp.RouteInfo{Authentication: &foundryhttp.AuthenticationInfo{}}}}}}
	r.requirements()
	if r.out.Len() != 0 {
		t.Fatal("unguarded entry acquired requirement code", r.out.String())
	}
}

func TestOperationRequirementsAreLiteralTyped(t *testing.T) {
	r := renderer{document: requirementDocument()}
	r.requirements()
	output := bytes.Clone(r.out.Bytes())
	for _, want := range []string{
		`readonly ("accounts.write")[]`,
		`readonly ("accounts.manage" | "accounts.own")[]`,
		`"accountsShow": [{ scopes: [], permissions: ["accounts.manage"] }],`,
		"export function operationRequirements(",
		"export function meetsRequirements(",
	} {
		if !strings.Contains(string(output), want) {
			t.Fatal("missing", want, string(output))
		}
	}
	for _, name := range []string{`"profile": [`, `"health": [`} {
		if strings.Contains(string(output), name) {
			t.Fatal("operation without requirements listed", name)
		}
	}
	source := append([]byte(`export interface Operations { readonly accountsUpdate: unknown; readonly accountsShow: unknown; readonly profile: unknown; readonly health: unknown }
`), output...)
	source = append(source, []byte(`
function check() {
  const needed = operationRequirements("accountsUpdate");
  meetsRequirements(needed, { permission: (name) => name === "accounts.own", scope: (name) => name === "accounts.write" });
  // A portal's wider permission enum answers for the required names.
  const held: ("accounts.manage" | "accounts.own" | "unused")[] = [];
  meetsRequirements(needed, { permission: (name) => held.includes(name) });
  // @ts-expect-error An unknown permission literal is not a required name.
  meetsRequirements(needed, { permission: (name) => name === "accounts.mange" });
  // @ts-expect-error An unknown permission literal is not listed.
  needed[0]?.permissions.includes("accounts.mange");
  // @ts-expect-error Only this entry's operation names are accepted.
  operationRequirements("missing");
}
`)...)
	runReleaseTypeScript(t, source, `
const only=(...names)=>(name)=>names.includes(name);
const update=sdk.operationRequirements("accountsUpdate");
assert(sdk.meetsRequirements(update,{permission:only("accounts.own")}));
assert(sdk.meetsRequirements(update,{permission:only("accounts.manage"),scope:only("accounts.write")}));
assert(!sdk.meetsRequirements(update,{permission:only("accounts.manage")}));
assert(!sdk.meetsRequirements(update,{}));
assert(sdk.meetsRequirements(sdk.operationRequirements("health"),{}));
`)
}
