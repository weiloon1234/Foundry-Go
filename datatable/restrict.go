package datatable

import (
	"context"
	"fmt"
	"slices"

	"github.com/weiloon1234/Foundry-Go/auth"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Restricted is a table with the capabilities that reading and exporting it need.
// Build it with Restrict. It embeds its Table, so it is registered, queried and
// exported like any other table, and its Routes method declares the HTTP routes.
// M is the model of the signed-in actor.
//
// Example: var Users datatable.Restricted[models.User, UserRow, models.Admin] = usersTable()
type Restricted[S, R, M any] struct {
	Table[S, R, auth.Guard[M]]
	reads, exports heldCapabilities[M]
}

// Restrict defines a table that asks for capabilities. Reading needs read.
// Exporting needs read and every capability in export. The routes of
// Restricted.Routes and the table itself ask for the same set: the table asks
// again for each query, for an export ticket, and when the export file is
// generated. An actor who loses a capability after the ticket was issued gets
// no file.
//
// The table's authority is the guard of the current request. spec.Authorize is
// optional here. It runs after the capabilities and can only refuse more.
//
// A table with Exports needs an export capability; pass read again when everyone
// who may read may also export. A table without Exports takes none. Restrict
// retains these errors like Define does, and datatable.New returns them.
//
// Use Define for a table that every signed-in actor may read, for a session guard
// (its credentials carry no scopes), or for an authority other than the guard,
// such as the actor of a queued ExportHandler.
//
// Example: datatable.Restrict(spec, policies.UsersRead, policies.UsersExport)
func Restrict[S, R, M any](spec Spec[S, R, auth.Guard[M]], read auth.Capability[M], export ...auth.Capability[M]) Restricted[S, R, M] {
	reads, _ := holdCapabilities(read)
	exports, err := holdCapabilities(append([]auth.Capability[M]{read}, export...)...)
	additional := spec.Authorize
	spec.Authorize = func(ctx context.Context, guard auth.Guard[M], action Action) error {
		required := reads
		if action == ExportAction {
			required = exports
		}
		if err := required.authorize(ctx, guard); err != nil || additional == nil {
			return err
		}
		return additional(ctx, guard, action)
	}
	table := Define(spec)
	if table.definition.err == nil {
		switch {
		case err != nil:
			table.definition.err = safeerror.Prefix("datatable "+string(spec.ID), err)
		case spec.Exports && len(export) == 0:
			table.definition.err = invalid("datatable " + string(spec.ID) + " is exportable and requires an export capability: name one after the read capability in datatable.Restrict, or remove Exports")
		case !spec.Exports && len(export) != 0:
			table.definition.err = invalid("datatable " + string(spec.ID) + " names an export capability but does not export: set Exports, or remove the capability")
		}
	}
	return Restricted[S, R, M]{Table: table, reads: reads, exports: exports}
}

// Routes declares the same routes as the function Routes. ReadAccess and
// ExportAccess follow from the capabilities of the table, so config is all it
// needs. Leave config.Authority nil: the table receives config.Guard.
//
// Example: routes, err := datatables.Users.Routes(group, config)
func (t Restricted[S, R, M]) Routes(group foundryhttp.Scope, config RoutesConfig[M, auth.Guard[M]]) ([]foundryhttp.RouteRegistration, error) {
	return Routes(group, t.Table, config, ReadAccess(t.reads.rule()), ExportAccess(t.exports.rule()))
}

// heldCapabilities is one set of capabilities. The route rule and the table's own
// check are both made from it, so they cannot ask for different things.
type heldCapabilities[M any] struct {
	capabilities []auth.Capability[M]
	scopes       auth.AccessScopes[M]
}

func holdCapabilities[M any](capabilities ...auth.Capability[M]) (heldCapabilities[M], error) {
	var held heldCapabilities[M]
	var scopes []auth.AccessScope[M]
	for _, capability := range capabilities {
		scope, err := capability.Scope(), capability.Permission().Validate()
		if err == nil {
			err = scope.Validate()
		}
		if err != nil {
			return heldCapabilities[M]{}, safeerror.Prefix(fmt.Sprintf("capability %q", string(scope.Name())), err)
		}
		if !slices.Contains(held.capabilities, capability) {
			held.capabilities, scopes = append(held.capabilities, capability), append(scopes, scope)
		}
	}
	var err error
	held.scopes, err = auth.NewAccessScopes(scopes...)
	return held, err
}

func (h heldCapabilities[M]) rule() foundryhttp.AccessRule[M] {
	return foundryhttp.AllOf(foundryhttp.Holds(h.capabilities...))
}

func (h heldCapabilities[M]) authorize(ctx context.Context, guard auth.Guard[M]) error {
	if _, err := guard.RequireScopes(ctx, h.scopes); err != nil {
		return err
	}
	for _, capability := range h.capabilities {
		if err := capability.Permission().Authorize(ctx, guard); err != nil {
			return err
		}
	}
	return nil
}
