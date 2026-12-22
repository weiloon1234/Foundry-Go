package application

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
)

// Application is satisfied by *application.App without importing application
// assembly into a feature helper. Build it from Environment.Settings through
// application.Settings.WithDatabaseScopes before handing it to Start.
type Application interface {
	// Start starts the application using the supplied context.
	Start(context.Context) error
	// Shutdown shuts down the application using the supplied context.
	Shutdown(context.Context) error
	// ShutdownTimeout returns the application's shutdown timeout.
	ShutdownTimeout() time.Duration
	// Done closes only after all owned work and dependency cleanup finish.
	Done() <-chan struct{}
	// Migrations returns runnable application migration targets. Start uses
	// MigrationHistory when the application also exposes complete history.
	Migrations() []infrastructure.MigrationTarget
}

// Start owns cleanup before migration/startup. Framework and explicit domain
// migrations commit through the ordinary runner before providers start. A failed
// attempt also shuts down immediately. HTTP/worker lifetimes remain app-owned;
// register test clients afterward so their cleanup precedes app shutdown.
//
// Concurrency is bounded to DefaultConcurrency (8) per test process, or to
// FOUNDRY_TEST_APP_CONCURRENCY when set. All apps started within a single
// top-level test (including subtests) share that test's single concurrency
// slot. The slot is released after the application has completely shut down.
func (e *Environment) Start(t testing.TB, app Application, domain ...infrastructure.MigrationTarget) error {
	t.Helper()
	if app == nil || (reflect.ValueOf(app).Kind() == reflect.Pointer && reflect.ValueOf(app).IsNil()) || app.ShutdownTimeout() <= 0 {
		return fault.New(fault.Invalid, "test environment requires a prepared application")
	}
	done := app.Done()
	if done == nil {
		return fault.New(fault.Invalid, "test application requires a completion signal")
	}
	release, err := acquireSlot(t)
	if err != nil {
		return err
	}
	stop := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), app.ShutdownTimeout())
		defer cancel()
		return app.Shutdown(ctx)
	}
	var cleanup sync.Once
	var cleanupErr error
	closeCleanup := func(startupErr error) error {
		cleanup.Do(func() {
			cleanupErr = stop()
			select {
			case <-done:
				// A completed application can return its original boot error
				// from Shutdown. Store only failures of shutdown itself.
				if startupErr != nil && reflect.ValueOf(startupErr).Comparable() && cleanupErr == startupErr {
					cleanupErr = nil
				}
				release()
			default:
				// A shutdown deadline bounds the caller's wait, not resource
				// ownership. Keep capacity until actual cleanup completion.
				go func() {
					<-done
					release()
				}()
			}
		})
		return cleanupErr
	}
	closeFailed := func(cause error) error {
		return errors.Join(cause, closeCleanup(nil))
	}
	t.Cleanup(func() {
		if err := closeCleanup(nil); err != nil {
			t.Errorf("shutdown scoped application: %v", err)
		}
		select {
		case <-done:
		default:
			t.Error("scoped application is still shutting down; retaining its PostgreSQL test schema")
		}
	})
	started := time.Now()
	targets, err := e.applicationTargets(app)
	if err != nil {
		return closeFailed(err)
	}
	targets = append(targets, domain...)
	if err := e.Migrate(t.Context(), targets...); err != nil {
		return closeFailed(err)
	}
	t.Logf("Scoped migration preparation: %s", time.Since(started))
	if err := app.Start(t.Context()); err != nil {
		return errors.Join(err, closeCleanup(err))
	}
	return nil
}

// applicationTargets uses complete history for configured apps, including
// disabled-only history in the connection's scoped schema, which an explicit
// domain target may extend. Disabled-only history in another schema is skipped.
// Custom Application implementations can still supply ordinary targets alone.
func (e *Environment) applicationTargets(app Application) ([]infrastructure.MigrationTarget, error) {
	history, ok := app.(interface {
		MigrationHistory() []infrastructure.MigrationGroup
	})
	if !ok {
		return app.Migrations(), nil
	}
	if e == nil || len(e.settings.Connections) == 0 {
		return nil, fault.New(fault.Invalid, "uninitialized PostgreSQL test environment")
	}
	var targets []infrastructure.MigrationTarget
	for _, group := range history.MigrationHistory() {
		if len(group.Connections) == 0 {
			return nil, fault.New(fault.Invalid, "migration history requires a connection")
		}
		connection := group.Connections[0]
		_, schema, err := e.settings.ScopedSchema(connection)
		if err != nil {
			return nil, err
		}
		// WithDatabaseScopes preserves archive settings, including public.
		// Never open an unowned namespace merely to inspect disabled history.
		if group.Schema != schema && !slices.ContainsFunc(group.Definitions, func(d migrate.Definition) bool {
			return d.Availability != migrate.FeatureDisabled
		}) {
			continue
		}
		targets = append(targets, infrastructure.MigrationTarget{Connection: connection, Schema: group.Schema, Definitions: group.Definitions})
	}
	return targets, nil
}

// migrationGroups keeps every target inside its test namespace, then reuses the
// application grouping: one registry and history per physical namespace.
func (e *Environment) migrationGroups(targets []infrastructure.MigrationTarget) ([]infrastructure.MigrationGroup, error) {
	if e == nil || len(e.settings.Connections) == 0 {
		return nil, fault.New(fault.Invalid, "uninitialized PostgreSQL test environment")
	}
	for _, target := range targets {
		_, schema, err := e.settings.ScopedSchema(target.Connection)
		if err != nil {
			return nil, err
		}
		if target.Schema != "" && target.Schema != schema {
			return nil, fault.New(fault.Invalid, "migration target escapes its test namespace")
		}
	}
	return e.settings.MigrationGroups(targets...)
}

// Migrate validates all targets first, then applies one registry/history per
// physical namespace. Each short-lived primary pool closes before the next opens.
// Successful migrations and data remain committed if a later group fails.
func (e *Environment) Migrate(ctx context.Context, targets ...infrastructure.MigrationTarget) error {
	if ctx == nil {
		return fault.New(fault.Invalid, "test migration requires a context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	groups, err := e.migrationGroups(targets)
	if err != nil {
		return err
	}
	for _, group := range groups {
		if err := e.migrateGroup(ctx, group); err != nil {
			return err
		}
	}
	return nil
}
func (e *Environment) migrateGroup(ctx context.Context, group infrastructure.MigrationGroup) (err error) {
	registry, err := migrate.New(group.Definitions...)
	if err != nil {
		return err
	}
	db, err := postgres.Open(ctx, e.settings.Connections[group.Connections[0]].Primary.Config())
	if err != nil {
		return err
	}
	c := migrate.DefaultPostgresConfig()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), c.CleanupTimeout)
		defer cancel()
		err = errors.Join(err, db.Close(cleanup))
	}()
	runner, err := migrate.NewPostgres(db, registry, group.PostgresConfig(c))
	if err != nil {
		return err
	}
	_, err = runner.Up(ctx)
	return err
}
