package datatable

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/fault"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/i18n"
)

// restrictSpec is the report table with the guard as its authority.
func restrictSpec() Spec[reportRecord, ReportRow, auth.Guard[routeActor]] {
	return specFor[auth.Guard[routeActor]]()
}

func specFor[A any]() Spec[reportRecord, ReportRow, A] {
	base := reportSpec()
	return Spec[reportRecord, ReportRow, A]{
		ID: base.ID, Row: base.Row, Columns: base.Columns, DefaultSort: base.DefaultSort, Stable: base.Stable, Exports: true,
		Source: func(context.Context, A) (rows.SelectionSource[reportRecord], error) { return reportBase(7), nil },
	}
}

// routeManager holds one table for declaring routes; nothing connects to its database.
func routeManager(t *testing.T, table Registration) *Manager {
	t.Helper()
	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		t.Fatal(err)
	}
	manager, err := New(Dependencies{Database: new(database.DB), Locales: locales, Labels: func(context.Context, i18n.LocaleID, i18n.MessageKey) (string, error) { return "label", nil }}, DefaultConfig(), table)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return manager
}

func TestRestrictRefusesIncompleteDeclarations(t *testing.T) {
	declare := func(name auth.PermissionName) auth.Capability[routeActor] {
		return auth.NewCapability(auth.DefinePermission(name, func(context.Context, routeActor) (bool, error) { return true, nil }), auth.ScopeReads)
	}
	read, export := declare("members.read"), declare("members.export")
	var none auth.Capability[routeActor]
	readOnly, noSource := restrictSpec(), restrictSpec()
	readOnly.Exports, noSource.Source = false, nil
	type table = Restricted[reportRecord, ReportRow, routeActor]
	for name, tc := range map[string]struct {
		table table
		code  error
		want  string
	}{
		"export capability missing":    {Restrict(restrictSpec(), read), fault.Invalid, "datatable reports.members is exportable and requires an export capability: name one after the read capability in datatable.Restrict, or remove Exports"},
		"export capability unused":     {Restrict(readOnly, read, export), fault.Invalid, "datatable reports.members names an export capability but does not export: set Exports, or remove the capability"},
		"zero read capability":         {Restrict(restrictSpec(), none, export), fault.Invalid, `datatable reports.members: capability ""`},
		"zero export capability":       {Restrict(restrictSpec(), read, none), fault.Invalid, `datatable reports.members: capability ""`},
		"two declarations of one name": {Restrict(restrictSpec(), read, declare("members.read")), fault.Duplicate, "datatable reports.members: "},
		"error of the specification":   {Restrict(noSource, read), fault.Invalid, "invalid datatable declaration"},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.table.Validate()
			if !errors.Is(err, tc.code) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v, want %s", err, tc.want)
			}
			if _, registered := NewRegistry(tc.table.Registration()); registered == nil || !strings.Contains(registered.Error(), tc.want) {
				t.Fatal("registered", registered)
			}
		})
	}
	for name, valid := range map[string]table{
		"read only":             Restrict(readOnly, read),
		"one capability twice":  Restrict(restrictSpec(), read, read),
		"several to export":     Restrict(restrictSpec(), read, export, declare("members.contact")),
		"capability of its own": Restrict(restrictSpec(), read, export),
	} {
		if err := valid.Validate(); err != nil {
			t.Fatal(name, err)
		}
	}
}

func TestRestrictedRoutesAreTheWrittenOnes(t *testing.T) {
	read, export := auth.NewCapability(routeReadPermission, auth.ScopeReads), auth.NewCapability(routeUnavailablePermission, auth.ScopeExports)
	table := Restrict(restrictSpec(), read, export)
	manager := routeManager(t, table.Registration())
	base, _ := routeConfig(t, manager)
	config := RoutesConfig[routeActor, auth.Guard[routeActor]]{Manager: manager, Guard: base.Guard, Tickets: base.Tickets, Clock: base.Clock, Quota: base.Quota}
	group := h.DefineScope("/tables", "tables")
	describe := func(registrations []h.RouteRegistration, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		router, err := h.NewRouter(registrations...)
		if err != nil {
			t.Fatal(err)
		}
		description, err := json.Marshal(router.Routes())
		if err != nil {
			t.Fatal(err)
		}
		return string(description)
	}
	restricted := describe(table.Routes(group, config))
	written := describe(Routes(group, table.Table, config, ReadAccess(h.AllOf(h.Holds(read))), ExportAccess(h.AllOf(h.Holds(read, export)))))
	if restricted != written || strings.Count(restricted, `["table.read"]`) != 2 || strings.Count(restricted, `["table.read","table.unavailable"]`) != 4 {
		t.Fatalf("restricted %s\nwritten %s", restricted, written)
	}
}

// Only the guard itself stands in for a missing Authority, not an interface that it implements.
func TestRoutesRequireAnAuthorityOtherThanTheGuard(t *testing.T) {
	t.Run("any", refuseMissingAuthority[any])
	t.Run("an interface of the guard", refuseMissingAuthority[interface{ Name() auth.GuardName }])
}

func refuseMissingAuthority[A any](t *testing.T) {
	spec := specFor[A]()
	spec.Authorize = func(context.Context, A, Action) error { return nil }
	table := Define(spec)
	manager := routeManager(t, table.Registration())
	base, _ := routeConfig(t, manager)
	config := RoutesConfig[routeActor, A]{Manager: manager, Guard: base.Guard, Tickets: base.Tickets, Clock: base.Clock, Quota: base.Quota}
	anyActor := base.Guard.AnyActor()
	registrations, err := Routes(h.Scope{}, table, config, ReadAccess(anyActor), ExportAccess(anyActor))
	if registrations != nil || !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "datatable routes require authority") {
		t.Fatal("registered without an authority", len(registrations), err)
	}
	config.Authority = func(context.Context, routeActor) (A, error) { return any(base.Guard.Guard()).(A), nil }
	if _, err := Routes(h.Scope{}, table, config, ReadAccess(anyActor), ExportAccess(anyActor)); err != nil {
		t.Fatal("refused with an authority", err)
	}
}
