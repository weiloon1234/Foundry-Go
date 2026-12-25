package outbox_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/testkit"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

const insertMessages = `INSERT INTO foundry_outbox (id, kind, destination, name, version, payload, origin, publish_state)
SELECT gen_random_uuid(), 'event', 'default', 'test', 1, '{}', '{}', CASE WHEN n % 100 = 0 THEN 'failed' ELSE 'published' END
FROM generate_series(1, $1::bigint) AS n`

func migrationRunner(t *testing.T, db *database.DB, schema string, definitions []migrate.Definition, adjust ...func(*migrate.PostgresConfig)) *migrate.Postgres {
	t.Helper()
	registry, err := migrate.New(definitions...)
	if err != nil {
		t.Fatal(err)
	}
	config := migrate.DefaultPostgresConfig()
	config.Schema, config.SearchPath = schema, schema
	for _, change := range adjust {
		change(&config)
	}
	runner, err := migrate.NewPostgres(db, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	return runner
}

func outboxIndexes(t *testing.T, db *database.DB) []string {
	t.Helper()
	var names []string
	rows, err := db.Query(t.Context(), `SELECT c.relname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = 'foundry_outbox'::regclass AND i.indisvalid ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return names
}

// releasedOutbox migrates a schema to the state before the last migration and fills the table.
func releasedOutbox(t *testing.T, scope *pgtest.Scope, adjust ...func(*migrate.PostgresConfig)) (*database.DB, *migrate.Postgres) {
	t.Helper()
	db := scope.Open(t)
	definitions := outbox.Migrations()
	last := len(definitions) - 1
	if definitions[last].Key.ID != outbox.IndexFailedMessages {
		t.Fatal("unexpected last migration", definitions[last].Key)
	}
	if _, err := migrationRunner(t, db, scope.Schema(), definitions[:last]).Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(outboxIndexes(t, db), "foundry_outbox_order") {
		t.Fatal("the test does not start from the released schema")
	}
	if _, err := db.Exec(t.Context(), insertMessages, 5000); err != nil {
		t.Fatal(err)
	}
	return db, migrationRunner(t, db, scope.Schema(), definitions, adjust...)
}

func indexFailedMessages(t *testing.T, db *database.DB, runner *migrate.Postgres) {
	t.Helper()
	result, err := runner.Up(t.Context())
	if err != nil || len(result.Applied) != 1 {
		t.Fatal(len(result.Applied), err)
	}
	found := outboxIndexes(t, db)
	if !slices.Contains(found, "foundry_outbox_failed") || slices.Contains(found, "foundry_outbox_order") {
		t.Fatal("wrong indexes after the migration", found)
	}
}

// failedBuild leaves what PostgreSQL keeps of a concurrent build that failed: an index that no query uses.
func failedBuild(t *testing.T, db *database.DB) {
	t.Helper()
	if _, err := db.Exec(t.Context(), `CREATE UNIQUE INDEX CONCURRENTLY foundry_outbox_failed ON foundry_outbox (name)`); !errors.Is(err, database.UniqueViolation) {
		t.Fatal("the build did not fail", err)
	}
	if !unusableIndex(t, db) {
		t.Fatal("the failed build left no index")
	}
}

func unusableIndex(t *testing.T, db *database.DB) bool {
	t.Helper()
	var found bool
	if err := database.ScanOne(t.Context(), db, `SELECT EXISTS (SELECT FROM pg_catalog.pg_index WHERE indexrelid = to_regclass('foundry_outbox_failed') AND NOT indisvalid)`, nil, &found); err != nil {
		t.Fatal(err)
	}
	return found
}

// An open snapshot, such as a forgotten session or a dump, does not concern the migration,
// and an index that an operator built beforehand is kept.
func TestPostgresFailedMessageIndexReplacesTheOrderIndex(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		db, runner := releasedOutbox(t, pgtest.Isolate(t))
		if prepared {
			if _, err := db.Exec(t.Context(), `CREATE INDEX CONCURRENTLY foundry_outbox_failed ON foundry_outbox (created_at, id) WHERE publish_state = 'failed'`); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
			if _, err := tx.Exec(t.Context(), `SELECT count(*) FROM pg_catalog.pg_class`); err != nil {
				return err
			}
			indexFailedMessages(t, db, runner)
			return nil
		}, database.TxOptions{Isolation: database.RepeatableRead, ReadOnly: true}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPostgresFailedMessageIndexReplacesAFailedBuild(t *testing.T) {
	db, runner := releasedOutbox(t, pgtest.Isolate(t))
	failedBuild(t, db)
	indexFailedMessages(t, db, runner)
}

// The connection of an application can have the schema of another one on its search_path. There
// the names lead to the indexes of the other outbox when the own one lacks them.
func TestPostgresFailedMessageIndexLeavesTheOutboxOfAnotherSchema(t *testing.T) {
	own, other := pgtest.Isolate(t), pgtest.Isolate(t)
	foreign, _ := releasedOutbox(t, other)
	failedBuild(t, foreign)
	mine, _ := releasedOutbox(t, own)
	if _, err := mine.Exec(t.Context(), `DROP INDEX foundry_outbox_order`); err != nil {
		t.Fatal(err)
	}
	db := pgtest.Open(t, func(config *postgres.Config) {
		config.Schema, config.Pool.MaxOpen, config.Pool.MaxIdle = "", 1, 1
	})
	if _, err := db.Exec(t.Context(), `SET search_path TO "`+own.Schema()+`", "`+other.Schema()+`"`); err != nil {
		t.Fatal(err)
	}
	runner := migrationRunner(t, db, own.Schema(), outbox.Migrations(), func(config *migrate.PostgresConfig) { config.SearchPath = "" })
	indexFailedMessages(t, mine, runner)
	if !unusableIndex(t, foreign) || !slices.Contains(outboxIndexes(t, foreign), "foundry_outbox_order") {
		t.Error("the migration changed the outbox of another schema")
	}
}

// A publisher reads its rows and updates them later in the same transaction. The migration
// waits for it without a deadlock, and a producer that comes meanwhile waits for both.
func TestPostgresFailedMessageIndexWaitsForAPublisher(t *testing.T) {
	scope := pgtest.Isolate(t)
	db, runner := releasedOutbox(t, scope)
	producer := scope.Open(t) // The other two sessions fill the first pool.
	migrated, written := make(chan error, 1), make(chan error, 1)
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT id FROM foundry_outbox WHERE publish_state = 'failed' ORDER BY created_at, id LIMIT 5 FOR UPDATE SKIP LOCKED`); err != nil {
			return err
		}
		go func() { _, err := runner.Up(t.Context()); migrated <- err }()
		waitForLocks(t, tx, 1)
		go func() { _, err := producer.Exec(t.Context(), insertMessages, 1); written <- err }()
		waitForLocks(t, tx, 2)
		_, err := tx.Exec(t.Context(), `UPDATE foundry_outbox SET publish_attempts = publish_attempts + 1 WHERE publish_state = 'failed'`)
		return err
	}); err != nil {
		t.Fatal("the publisher failed beside the migration", err)
	}
	if err := errors.Join(<-migrated, <-written); err != nil {
		t.Fatal(err)
	}
	if found := outboxIndexes(t, db); !slices.Contains(found, "foundry_outbox_failed") || slices.Contains(found, "foundry_outbox_order") {
		t.Fatal("wrong indexes after the migration", found)
	}
}

// waitForLocks returns when count sessions wait for a lock on the outbox table.
func waitForLocks(t *testing.T, executor database.Executor, count int) {
	t.Helper()
	testkit.Eventually(t, 5*time.Second, func() error {
		var waiting int
		err := database.ScanOne(t.Context(), executor, `SELECT count(*) FROM pg_catalog.pg_locks WHERE relation = 'foundry_outbox'::regclass AND NOT granted`, nil, &waiting)
		if err == nil && waiting != count {
			err = fmt.Errorf("%d of %d sessions wait", waiting, count)
		}
		return err
	})
}

// A transaction that keeps the table makes the migration fail, and nothing of it stays: the
// next run needs no reconciliation.
func TestPostgresFailedMessageIndexCanRunAgainAfterAFailure(t *testing.T) {
	db, runner := releasedOutbox(t, pgtest.Isolate(t), func(config *migrate.PostgresConfig) { config.StatementLockTimeout = 200 * time.Millisecond })
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), insertMessages, 1); err != nil {
			return err
		}
		if result, err := runner.Up(t.Context()); !errors.Is(err, database.LockNotAvailable) || len(result.Applied) != 0 {
			t.Error("the migration did not wait for the table", len(result.Applied), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if found := outboxIndexes(t, db); !slices.Contains(found, "foundry_outbox_order") || slices.Contains(found, "foundry_outbox_failed") {
		t.Fatal("the failed migration changed the indexes", found)
	}
	indexFailedMessages(t, db, runner)
}
