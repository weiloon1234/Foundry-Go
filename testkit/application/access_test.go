package application

import (
	"context"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

type accessActor struct{ ID int64 }

func (a accessActor) FoundryIdentity() (model.Identity, error) {
	return model.NewReference[accessActor]("access_actors", a.ID, codec.Signed[int64]()).Identity()
}

var (
	accessRead   = auth.DefineAccessScope[accessActor]("notes.read").WithEffect(auth.ScopeReads)
	accessExport = auth.DefineAccessScope[accessActor]("notes.export").WithEffect(auth.ScopeExports)
	accessWrite  = auth.DefineAccessScope[accessActor]("notes.write").WithEffect(auth.ScopeWrites)
)

func accessScopes(t *testing.T, scopes ...auth.AccessScope[accessActor]) auth.AccessScopes[accessActor] {
	t.Helper()
	set, err := auth.NewAccessScopes(scopes...)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

type accessRoute struct {
	id   foundryhttp.RouteID
	rule func(foundryhttp.GuardBinding[accessActor]) foundryhttp.AccessRule[accessActor]
}

func accessScoped(t *testing.T, scopes ...auth.AccessScope[accessActor]) func(foundryhttp.GuardBinding[accessActor]) foundryhttp.AccessRule[accessActor] {
	set := accessScopes(t, scopes...)
	return func(foundryhttp.GuardBinding[accessActor]) foundryhttp.AccessRule[accessActor] {
		return foundryhttp.AllOf(foundryhttp.Scopes(set))
	}
}

func accessSigningOut(binding foundryhttp.GuardBinding[accessActor]) foundryhttp.AccessRule[accessActor] {
	return binding.AnyActorSigningOut()
}

// accessRoutes registers token-guarded POST routes and returns their snapshots.
func accessRoutes(t *testing.T, declarations ...accessRoute) []foundryhttp.RouteInfo {
	t.Helper()
	provider := auth.DefineProvider("actors", model.NewReference[accessActor]("access_actors", int64(0), codec.Signed[int64]()), func(_ context.Context, id int64) (value.Optional[accessActor], error) {
		return value.Set(accessActor{ID: id}), nil
	}, func(context.Context, accessActor) (bool, error) { return true, nil })
	strategy := auth.DefineStrategy("bearer", func(context.Context, secret.String) (value.Optional[auth.Proof[accessActor, int64]], error) {
		return value.Optional[auth.Proof[accessActor, int64]]{}, nil
	})
	guard := auth.DefineGuard("api", provider, strategy)
	registry, err := auth.NewRegistry(auth.DefaultConfig(), guard.Registration())
	if err != nil {
		t.Fatal(err)
	}
	transport, err := foundryhttp.NewAuthentication(registry, foundryhttp.BearerCredential("bearer"))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := foundryhttp.BindGuard(transport, guard)
	if err != nil {
		t.Fatal(err)
	}
	registrations := make([]foundryhttp.RouteRegistration, len(declarations))
	for i, declaration := range declarations {
		route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: declaration.id, Method: foundryhttp.POST, Access: foundryhttp.Guarded}, foundryhttp.StaticPath("/"+string(declaration.id)))
		endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), foundryhttp.EmptyBody(), foundryhttp.EmptyResponse(204))
		registrations[i] = foundryhttp.Authenticated(endpoint, binding, declaration.rule(binding)).Handle(func(context.Context, accessActor, foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, foundryhttp.NoBody]) (foundryhttp.NoContent, error) {
			return foundryhttp.NoContent{}, nil
		})
	}
	router, err := foundryhttp.NewRouter(registrations...)
	if err != nil {
		t.Fatal(err)
	}
	return router.Routes()
}

func assertFindings(t *testing.T, findings []string, want ...string) {
	t.Helper()
	if len(findings) != len(want) {
		t.Fatalf("got %d findings, want %d: %q", len(findings), len(want), findings)
	}
	for i := range want {
		if !strings.Contains(findings[i], want[i]) {
			t.Fatalf("finding %d is %q, want it to contain %q", i, findings[i], want[i])
		}
	}
}

func TestWriteScopeFindings(t *testing.T) {
	all := []ScopeSet{GuardScopes("api", accessScopes(t, accessRead, accessExport, accessWrite))}
	write := accessRoute{"save", accessScoped(t, accessWrite)}

	assertFindings(t, writeScopeFindings(accessRoutes(t, write,
		accessRoute{"ticket", accessScoped(t, accessRead)},
		accessRoute{"logout", accessSigningOut},
	), nil, all, []AccessException{ReadOverPost("ticket", "mints a ticket"), SigningOut("logout", "ends the session")}))

	for _, readOnly := range [][]auth.AccessScope[accessActor]{{accessRead}, {accessExport}, {accessRead, accessExport}} {
		findings := writeScopeFindings(accessRoutes(t, accessRoute{"save", accessScoped(t, readOnly...)}), nil, all, nil)
		assertFindings(t, findings, "POST /save (save)")
		assertFindings(t, findings, "changes state without a write scope")
	}

	assertFindings(t, writeScopeFindings(accessRoutes(t, accessRoute{"save", accessSigningOut}), nil, all, nil),
		"with scopes [] and 0 permissions changes state without a write scope")

	assertFindings(t, writeScopeFindings(accessRoutes(t, write), nil, all, []AccessException{
		SigningOut("gone", "ended"), ReadOverPost("removed", "read"), TableWithoutCapability("missing", "none"), SessionGuard("web", "cookies"),
	}),
		`SigningOut names "gone", which is no guarded write route`,
		`ReadOverPost names "removed"`,
		`TableWithoutCapability names "missing", which is no table`,
		`SessionGuard names "web"`,
	)

	assertFindings(t, writeScopeFindings(accessRoutes(t, write,
		accessRoute{"ticket", accessScoped(t, accessExport)},
	), nil, all, []AccessException{ReadOverPost("ticket", " ")}),
		`ReadOverPost("ticket") has no reason`,
		`names the non-read scope "notes.export"`,
	)

	unclassified := auth.DefineAccessScope[accessActor]("notes.other")
	assertFindings(t, writeScopeFindings(accessRoutes(t, accessRoute{"save", accessScoped(t, accessWrite, unclassified)}), nil,
		[]ScopeSet{GuardScopes("api", accessScopes(t, accessWrite, unclassified))}, nil),
		`scope "notes.other" of guard "api" is not classified`,
		`names the unclassified scope "notes.other"`,
	)

	conflicting := []ScopeSet{all[0], GuardScopes("api", accessScopes(t, accessRead.WithEffect(auth.ScopeWrites)))}
	assertFindings(t, writeScopeFindings(accessRoutes(t, write), nil, conflicting, nil), "two different effects")

	assertFindings(t, writeScopeFindings(accessRoutes(t, accessRoute{"logout", accessSigningOut}), nil, nil,
		[]AccessException{SessionGuard("api", "no scopes")}))
	assertFindings(t, writeScopeFindings(accessRoutes(t, write), nil, all,
		[]AccessException{SessionGuard("api", "no scopes")}), "is listed with SessionGuard")

	assertFindings(t, writeScopeFindings(nil, nil, all, nil), "registers no guarded write route")
}

func TestWriteScopeFindingsTableRoutes(t *testing.T) {
	tables := map[foundryhttp.RouteID]contract.TableOperationBinding{"query": {Table: "notes", Kind: contract.TableQuery}}
	all := []ScopeSet{GuardScopes("api", accessScopes(t, accessRead, accessWrite))}
	read := accessRoutes(t, accessRoute{"query", accessScoped(t, accessRead)})
	assertFindings(t, writeScopeFindings(read, tables, all, nil))
	assertFindings(t, writeScopeFindings(read, tables, all, []AccessException{TableWithoutCapability("notes", "example")}),
		"now has a capability")
	assertFindings(t, writeScopeFindings(accessRoutes(t, accessRoute{"query", accessScoped(t, accessWrite)}), tables, all, nil),
		"must not name the write scope")
	open := accessRoutes(t, accessRoute{"query", accessSigningOut})
	assertFindings(t, writeScopeFindings(open, tables, all, nil), "names no scope: give the table a read capability")
	assertFindings(t, writeScopeFindings(open, tables, all, []AccessException{TableWithoutCapability("notes", "example")}))
}
