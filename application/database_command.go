package application

import (
	"context"
	"io"
	"slices"

	"github.com/weiloon1234/Foundry-Go/database"
	dbcommand "github.com/weiloon1234/Foundry-Go/database/command"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/database/prune"
	"github.com/weiloon1234/Foundry-Go/database/seed"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/internal/connectfailure"
	"github.com/weiloon1234/Foundry-Go/internal/namedservice"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// DatabaseCommandResources supplies the application registries used by the
// seed and prune commands. Both are optional; migration commands use neither.
type DatabaseCommandResources struct {
	// Seeders is the registry for seed list and seed run; those commands fail when it is nil.
	Seeders *seed.Registry
	// Prunables is the registry for prune list and prune run; those commands fail when it is nil.
	Prunables *prune.Registry
}

// RunDatabaseCommand runs one parsed database command against the connection it
// selects with --database, or the default connection. Prune run uses the
// assembled database with model observers. It borrows a running app or runs
// a prepared app as a one-shot CLI command. Migration and seeding commands prepare and close only the
// selected primary pool without booting providers. Migrate show, seed list and
// prune list read their registries without connecting.
// Both pools use the application clock and, if configured, its encryption key ring.
// Migration commands use one runner per App.MigrationHistory() group on that
// database. Each runner keeps history in <schema>.schema_migrations and uses
// that schema as its search path. Use --schema to select one group. Status
// stays read-only. Up runs the schemas in order and stops at the first failure.
func (a *App) RunDatabaseCommand(ctx context.Context, invocation dbcommand.Command, resources DatabaseCommandResources, output io.Writer) (err error) {
	if a == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "database command requires a built application and context")
	}
	name := invocation.Database()
	if name == "" {
		name = a.databases.Default
	}
	connection, ok := a.databases.Connections[name]
	if !ok {
		return namedservice.Unknown("--database", name, "services.database.connections")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if invocation.RunsPruning() {
		return a.runPruningCommand(ctx, invocation, name, resources.Prunables, output)
	}
	var selected []infrastructure.MigrationGroup
	var registries []*migrate.Registry
	for _, group := range a.migrations {
		if !slices.Contains(group.Connections, name) {
			continue
		}
		selected, registries = append(selected, group.MigrationGroup), append(registries, group.registry)
	}
	pool := connection.Primary.Config()
	adapter, err := postgres.New(pool)
	if err != nil {
		return err
	}
	// The pool shares the application clock and key ring so seeders stamp rows
	// and write and hydrate encrypted model fields as they do in the running app.
	options := []database.Option{database.WithClock(a.resources.clock)}
	if a.queryObserver != nil {
		options = append(options, database.WithQueryObserver(a.queryObserver))
	}
	if a.encryption != nil {
		options = append(options, database.WithEncryption(a.encryption))
	}
	db, err := database.Prepare(adapter, pool.Pool, options...)
	if err != nil {
		return err
	}
	config := migrate.DefaultPostgresConfig()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), config.CleanupTimeout)
		defer cancel()
		err = safeerror.Join("operation failed", err, db.Close(cleanup))
	}()
	if invocation.NeedsDatabase() {
		if err := db.Start(ctx); err != nil {
			return connectfailure.AtStart("services.database.connections."+string(name), err)
		}
	}
	targets := make([]dbcommand.MigrationTarget, 0, len(registries))
	for i, group := range selected {
		runner, err := migrate.NewPostgres(db, registries[i], group.PostgresConfig(config))
		if err != nil {
			return err
		}
		targets = append(targets, dbcommand.MigrationTarget{Schema: group.Schema, Runner: runner})
	}
	return invocation.Run(ctx, dbcommand.Resources{MigrationTargets: targets, Seeders: resources.Seeders, Prunables: resources.Prunables, Database: db, DatabaseName: name}, output)
}

func (a *App) runPruningCommand(ctx context.Context, invocation dbcommand.Command, name database.ConnectionName, prunables *prune.Registry, output io.Writer) error {
	run := func(ctx context.Context) error {
		db, err := a.Resources().Databases.Connection(name)
		if err != nil {
			return err
		}
		return invocation.Run(ctx, dbcommand.Resources{Prunables: prunables, Database: db, DatabaseName: name}, output)
	}
	if a.State() == foundation.Running {
		return run(ctx)
	}
	return a.App.RunCLI(ctx, run)
}
