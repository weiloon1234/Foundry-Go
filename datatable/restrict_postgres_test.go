package datatable

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdhttp "net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/token"
	"github.com/weiloon1234/Foundry-Go/clock"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/value"
)

func TestPostgresRestrictedTableAsksForOneSetEverywhere(t *testing.T) {
	fixture := reportPostgres(t)
	store, err := token.NewStore(ticketBackend(t, fixture), token.DefaultConfig(keyspace.Namespace{Application: "restricted", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	provider := auth.DefineProvider("table.actors", routeReference(0), func(_ context.Context, id int64) (value.Optional[routeActor], error) {
		return value.Set(routeActor{ID: id}), nil
	}, func(context.Context, routeActor) (bool, error) { return true, nil })
	// granted is what the actor may do now. The scopes of an issued credential stay.
	granted := map[auth.PermissionName]bool{}
	declare := func(name auth.PermissionName, effect auth.ScopeEffect) auth.Capability[routeActor] {
		return auth.NewCapability(auth.DefinePermission(name, func(context.Context, routeActor) (bool, error) { return granted[name], nil }), effect)
	}
	read, export := declare("members.read", auth.ScopeReads), declare("members.export", auth.ScopeExports)
	scopes, err := auth.NewAccessScopes(read.Scope(), export.Scope())
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := token.New(store, "table.guard", provider, "tables.bearer", scopes)
	if err != nil {
		t.Fatal(err)
	}
	guard := tokens.Guard()
	registry, err := auth.NewRegistry(auth.DefaultConfig(), guard.Registration(), read.Permission().Registration(), export.Permission().Registration())
	if err != nil {
		t.Fatal(err)
	}
	transport, err := h.NewAuthentication(registry, h.BearerCredential(tokens.TicketSource()))
	if err != nil {
		t.Fatal(err)
	}
	binding, err := h.BindGuard(transport, guard)
	if err != nil {
		t.Fatal(err)
	}
	spec := restrictSpec()
	var additional []Action
	var refusal error
	spec.Authorize = func(_ context.Context, _ auth.Guard[routeActor], action Action) error {
		additional = append(additional, action)
		return refusal
	}
	table := Restrict(spec, read, export)
	manager := tableManager(t, fixture, table.Registration(), nil)
	registrations, err := table.Routes(h.DefineScope("/tables", "tables"), RoutesConfig[routeActor, auth.Guard[routeActor]]{
		Manager: manager, Guard: binding, Tickets: TokenTickets(tokens), Clock: clock.System{},
		Quota: h.DefineMiddleware("table.quota", func(next stdhttp.Handler) (stdhttp.Handler, error) { return next, nil }),
	})
	if err != nil {
		t.Fatal(err)
	}
	router, err := h.NewRouter(registrations...)
	if err != nil {
		t.Fatal(err)
	}
	const base = "https://example.test/tables/reports.members"
	issue := func(scopes ...auth.AccessScope[routeActor]) secret.String {
		t.Helper()
		carried, err := auth.NewAccessScopes(scopes...)
		if err != nil {
			t.Fatal(err)
		}
		proof, err := auth.NewProof(routeReference(7), auth.Authenticated)
		if err != nil {
			t.Fatal(err)
		}
		issued, err := tokens.Issue(t.Context(), proof, token.IssueOptions[routeActor]{Scopes: carried})
		if err != nil {
			t.Fatal(err)
		}
		return issued.AccessSecret()
	}
	signedIn := func(t *testing.T, access secret.String) context.Context {
		t.Helper()
		credentials, err := auth.NewCredentials(auth.Credential{Name: tokens.TicketSource(), Secret: access})
		if err != nil {
			t.Fatal(err)
		}
		scope, err := registry.NewScope(t.Context(), credentials)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = scope.Close() })
		return scope.Context()
	}
	grant := func(names ...auth.PermissionName) {
		clear(granted)
		for _, name := range names {
			granted[name] = true
		}
	}
	const rows = "Alpha"

	for carried := range 4 {
		for held := range 4 {
			// Bit 1 is the read capability and bit 2 the export capability.
			mayRead, mayExport := carried&held&1 != 0, carried&held == 3
			t.Run(fmt.Sprintf("scopes %02b permissions %02b", carried, held), func(t *testing.T) {
				var scopes []auth.AccessScope[routeActor]
				var names []auth.PermissionName
				for i, capability := range []auth.Capability[routeActor]{read, export} {
					if carried&(1<<i) != 0 {
						scopes = append(scopes, capability.Scope())
					}
					if held&(1<<i) != 0 {
						names = append(names, capability.Permission().Name())
					}
				}
				grant(names...)
				access := issue(scopes...)
				status := func(allowed bool) int {
					if allowed {
						return 200
					}
					return 403
				}
				routeRequest(t, router, "POST", base, `{}`, access.Reveal(), status(mayRead))
				routeRequest(t, router, "POST", base+"/export", `{"format":"csv","request":{}}`, access.Reveal(), status(mayExport))
				ticket, err := tokens.IssueTicket(signedIn(t, access))
				if err != nil {
					t.Fatal(err)
				}
				file := routeRequest(t, router, "GET", base+"/download?format=csv&request=%7B%7D&ticket="+url.QueryEscape(ticket.Secret().Reveal()), "", "ignored", status(mayExport))
				if strings.Contains(file.Body.String(), rows) != mayExport {
					t.Fatal("download body", file.Body.String())
				}
				// The table alone, without the rule of a route in front of it.
				additional = nil
				ctx, options := signedIn(t, access), ExportOptions{Format: CSV}
				_, queried := table.Query(ctx, manager, guard, Request{})
				_, inspected := table.Inspect(ctx, manager, guard)
				artifact, exported := table.Export(ctx, manager, guard, Request{}, options)
				if exported == nil {
					if err := artifact.Close(); err != nil {
						t.Fatal(err)
					}
				}
				asked := 0
				for _, one := range []struct {
					name    string
					err     error
					allowed bool
				}{{"query", queried, mayRead}, {"inspect", inspected, mayRead}, {"export", exported, mayExport}} {
					if one.allowed && one.err != nil || !one.allowed && !errors.Is(one.err, auth.Forbidden) {
						t.Fatal(one.name, one.allowed, one.err)
					}
					if one.allowed {
						asked++
					}
				}
				if len(additional) != asked {
					t.Fatal("Spec.Authorize ran without the capabilities, or not at all", additional)
				}
			})
		}
	}

	access := issue(read.Scope(), export.Scope())
	all := []auth.PermissionName{"members.read", "members.export"}
	for i, lost := range all {
		t.Run(string(lost)+" lost before the download", func(t *testing.T) {
			grant(all...)
			var ticket ExportTicket
			if err := json.Unmarshal(routeRequest(t, router, "POST", base+"/export", `{"format":"csv","request":{}}`, access.Reveal(), 200).Body.Bytes(), &ticket); err != nil {
				t.Fatal(err)
			}
			grant(all[1-i])
			if file := routeRequest(t, router, "GET", "https://example.test"+ticket.URL, "", "ignored", 403); strings.Contains(file.Body.String(), rows) {
				t.Fatal("rows sent", file.Body.String())
			}
		})
	}
	t.Run("lost before a queued export runs", func(t *testing.T) {
		delivered := 0
		handler, err := ExportHandler(table.Table, manager, func(context.Context, string) (auth.Guard[routeActor], Request, ExportOptions, error) {
			return guard, Request{}, ExportOptions{Format: CSV}, nil
		}, func(_ context.Context, _ string, artifact *Artifact) error {
			delivered++
			_, err := io.Copy(io.Discard, artifact)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		grant(all...)
		if err := handler(signedIn(t, access), "report"); err != nil || delivered != 1 {
			t.Fatal(delivered, err)
		}
		grant("members.read")
		if err := handler(signedIn(t, access), "report"); !errors.Is(err, auth.Forbidden) || delivered != 1 {
			t.Fatal(delivered, err)
		}
		grant(all...)
		// A job has no credential, so nothing shows which scopes it may use.
		if err := handler(t.Context(), "report"); err == nil || delivered != 1 {
			t.Fatal(delivered, err)
		}
	})
	t.Run("the own rule refuses more", func(t *testing.T) {
		grant(all...)
		refusal = auth.Forbidden
		routeRequest(t, router, "POST", base, `{}`, access.Reveal(), 403)
		routeRequest(t, router, "POST", base+"/export", `{"format":"csv","request":{}}`, access.Reveal(), 403)
	})
	assertExportCapacity(t, manager)
	noReportFiles(t, manager)
}
