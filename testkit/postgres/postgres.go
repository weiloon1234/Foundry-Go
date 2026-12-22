// Package postgres provides opt-in PostgreSQL acceptance helpers. Callers supply
// only their isolated test database. Passing tests remove only their own schemas;
// failed tests retain them for inspection. No helper resets or drops a database.
package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/internal/testcleanup"
	"github.com/weiloon1234/Foundry-Go/secret"
)

const (
	// URLVariable names the environment variable holding the URL of an isolated test database.
	// Config skips the test when it is empty, unless RequiredVariable is "1".
	URLVariable = "FOUNDRY_TEST_POSTGRES_URL"
	// RequiredVariable names the environment variable that, set to "1", makes Config fail the test
	// instead of skipping it when URLVariable is empty.
	RequiredVariable = "FOUNDRY_TEST_POSTGRES_REQUIRED"
	// KeepSchemasVariable names the environment variable that, set to "1", keeps test schemas even
	// when the test passes. A failed or panicking test keeps them without it.
	KeepSchemasVariable = "FOUNDRY_TEST_KEEP_SCHEMAS"
)

const namespacePrefix = "foundry_test_"

const dropQueueTimeout = 2 * time.Minute

// dropLockKey serialises schema drops across test processes in each database
// until commit frees their slots in PostgreSQL's server-wide shared lock table.
const dropLockKey int64 = 0x466f756e64727944

// KeepSchemas reports whether test-owned PostgreSQL artifacts must be retained.
// Call it during cleanup so subtest and already-run cleanup failures are included.
// A cleanup registered before the namespace runs after its drop and cannot retain it.
func KeepSchemas(t testing.TB) bool {
	t.Helper()
	return testcleanup.Keep(t, KeepSchemasVariable)
}

// Config reads the explicitly opted-in URL. Ordinary test runs skip without it;
// the required acceptance command fails if it is missing. Errors omit credentials.
func Config(t testing.TB) postgres.Config {
	t.Helper()
	value := os.Getenv(URLVariable)
	if value == "" {
		if os.Getenv(RequiredVariable) == "1" {
			t.Fatal("required PostgreSQL acceptance URL is missing")
		}
		t.Skip("PostgreSQL acceptance is opt-in; set " + URLVariable + " to an isolated test database URL, or set " + RequiredVariable + "=1 to fail instead of skipping")
	}
	config, err := postgres.ParseURL(secret.New(value))
	if err != nil {
		t.Fatalf("PostgreSQL test configuration: %v", err)
	}
	return config
}

// Open owns one test pool and registers bounded cleanup immediately. Optional
// adjustments operate on this test's independent settings before construction.
func Open(t testing.TB, adjust ...func(*postgres.Config)) *database.DB {
	t.Helper()
	config := Config(t)
	for _, fn := range adjust {
		if fn == nil {
			t.Fatal("nil PostgreSQL test configuration adjustment")
		}
		fn(&config)
	}
	db, err := postgres.Open(t.Context(), config)
	if err != nil {
		t.Fatalf("open PostgreSQL test database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.Close(ctx); err != nil {
			t.Errorf("close PostgreSQL test database: %v", err)
		}
	})
	return db
}

// Namespace creates a unique schema in the caller's isolated test database.
// The returned identifier contains only safe ASCII letters, digits and underscores.
// Cleanup removes only this schema when the test passes and KeepSchemas is false.
// The caller owns db and its closure. Register application cleanup later so
// LIFO cleanup shuts it down before schema cleanup.
func Namespace(t testing.TB, db *database.DB) string {
	t.Helper()
	name, create := PrepareNamespace(t)
	create(db)
	return name
}

// PrepareNamespace reserves a generated name and registers cleanup before any
// application or pool cleanup. Call create once, with a pool in the configured
// test database, when setup is ready to create the schema. Until then cleanup
// owns nothing. This permits assertions that startup does not create schemas.
func PrepareNamespace(t testing.TB) (name string, create func(*database.DB)) {
	t.Helper()
	config := Config(t)
	name = namespacePrefix + strings.ToLower(rand.Text())
	created := false
	t.Cleanup(func() {
		if !created || KeepSchemas(t) {
			return
		}
		if err := dropNamespace(config, name); err != nil {
			t.Logf("could not drop PostgreSQL test namespace %s; retained for inspection: %v", name, err)
		}
	})
	return name, func(db *database.DB) {
		t.Helper()
		if created {
			t.Fatal("PostgreSQL test namespace already created")
		}
		if _, err := db.Exec(t.Context(), `CREATE SCHEMA "`+name+`"`); err != nil {
			t.Fatalf("create PostgreSQL test namespace: %v", err)
		}
		created = true
		t.Logf("PostgreSQL test namespace: %s (dropped after a passing test; kept on failure or with %s=1)", name, KeepSchemasVariable)
	}
}

func dropNamespace(config postgres.Config, name string) error {
	if !strings.HasPrefix(name, namespacePrefix) || len(name) <= len(namespacePrefix) || !sqlname.Valid(name) {
		return errors.New("refusing to drop a non-generated PostgreSQL test namespace")
	}
	ctx, cancel := context.WithTimeout(context.Background(), dropQueueTimeout+cleanupTimeout)
	defer cancel()
	// Use an independent pool: the test's own pool may already have closed,
	// changed its search path, or retained a connection holding a table lock.
	config.Schema = ""
	config.Pool.MaxOpen, config.Pool.MaxIdle = 1, 1
	config.Pool.CommitTimeout = cleanupTimeout
	config.StatementTimeout = cleanupTimeout
	config.LockTimeout = 100 * time.Millisecond
	db, err := postgres.Open(ctx, config)
	if err != nil {
		return err
	}
	defer closePool(db)
	// Namespace catalogs cover relations (including columns, indexes and sequences),
	// types/domains, routines, operators/classes/families, collations, conversions,
	// constraints, text search objects and statistics. Include relation parts and
	// operator family members too: identify_object decides which have a schema.
	// Extension, ACL and publication candidates preserve unknown-owner refusal.
	// Materialize candidates and their indexed reference lookups before identifying
	// anything, so unrelated pg_depend rows never reach pg_identify_object.
	// Resolve schema-less parts (such as view rules) and TOAST through their
	// automatic/internal owner. Unknown ownership conservatively keeps the schema.
	var outside bool
	if err := database.ScanOne(ctx, db, `WITH ns AS MATERIALIZED (
 SELECT oid FROM pg_catalog.pg_namespace WHERE nspname=$1
), relations AS MATERIALIZED (
 SELECT oid FROM pg_catalog.pg_class WHERE relnamespace=(SELECT oid FROM ns)
), candidates AS MATERIALIZED (
 SELECT 'pg_catalog.pg_namespace'::regclass AS classid, oid FROM ns
 UNION ALL
 SELECT 'pg_catalog.pg_class'::regclass, oid FROM pg_catalog.pg_class WHERE relnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_type'::regclass, oid FROM pg_catalog.pg_type WHERE typnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_proc'::regclass, oid FROM pg_catalog.pg_proc WHERE pronamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_operator'::regclass, oid FROM pg_catalog.pg_operator WHERE oprnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_opclass'::regclass, oid FROM pg_catalog.pg_opclass WHERE opcnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_opfamily'::regclass, oid FROM pg_catalog.pg_opfamily WHERE opfnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_collation'::regclass, oid FROM pg_catalog.pg_collation WHERE collnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_conversion'::regclass, oid FROM pg_catalog.pg_conversion WHERE connamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_constraint'::regclass, oid FROM pg_catalog.pg_constraint WHERE connamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_ts_config'::regclass, oid FROM pg_catalog.pg_ts_config WHERE cfgnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_ts_dict'::regclass, oid FROM pg_catalog.pg_ts_dict WHERE dictnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_ts_parser'::regclass, oid FROM pg_catalog.pg_ts_parser WHERE prsnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_ts_template'::regclass, oid FROM pg_catalog.pg_ts_template WHERE tmplnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_statistic_ext'::regclass, oid FROM pg_catalog.pg_statistic_ext WHERE stxnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_extension'::regclass, oid FROM pg_catalog.pg_extension WHERE extnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_default_acl'::regclass, oid FROM pg_catalog.pg_default_acl WHERE defaclnamespace=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_publication_namespace'::regclass, oid FROM pg_catalog.pg_publication_namespace WHERE pnnspid=(SELECT oid FROM ns)
 UNION ALL
 SELECT 'pg_catalog.pg_rewrite'::regclass, oid FROM pg_catalog.pg_rewrite WHERE ev_class IN (SELECT oid FROM relations)
 UNION ALL
 SELECT 'pg_catalog.pg_trigger'::regclass, oid FROM pg_catalog.pg_trigger WHERE tgrelid IN (SELECT oid FROM relations)
 UNION ALL
 SELECT 'pg_catalog.pg_attrdef'::regclass, oid FROM pg_catalog.pg_attrdef WHERE adrelid IN (SELECT oid FROM relations)
 UNION ALL
 SELECT 'pg_catalog.pg_policy'::regclass, oid FROM pg_catalog.pg_policy WHERE polrelid IN (SELECT oid FROM relations)
 UNION ALL
 SELECT 'pg_catalog.pg_amop'::regclass, oid FROM pg_catalog.pg_amop WHERE amopfamily IN (SELECT oid FROM pg_catalog.pg_opfamily WHERE opfnamespace=(SELECT oid FROM ns))
 UNION ALL
 SELECT 'pg_catalog.pg_amproc'::regclass, oid FROM pg_catalog.pg_amproc WHERE amprocfamily IN (SELECT oid FROM pg_catalog.pg_opfamily WHERE opfnamespace=(SELECT oid FROM ns))
 UNION ALL
 SELECT 'pg_catalog.pg_publication_rel'::regclass, oid FROM pg_catalog.pg_publication_rel WHERE prrelid IN (SELECT oid FROM relations)
), dependencies AS MATERIALIZED (
 SELECT d.* FROM candidates c
 CROSS JOIN LATERAL (
  SELECT * FROM pg_catalog.pg_depend
  WHERE refclassid=c.classid AND refobjid=c.oid OFFSET 0
 ) d
)
SELECT EXISTS (
		SELECT 1 FROM dependencies d
		CROSS JOIN LATERAL pg_catalog.pg_identify_object(d.refclassid, d.refobjid, d.refobjsubid) referenced
		CROSS JOIN LATERAL pg_catalog.pg_identify_object(d.classid, d.objid, d.objsubid) dependent
		LEFT JOIN pg_catalog.pg_depend ownership ON ownership.classid=d.classid AND ownership.objid=d.objid
			AND ownership.deptype IN ('a', 'i') AND (dependent.schema IS NULL OR dependent.schema='pg_toast')
		LEFT JOIN LATERAL pg_catalog.pg_identify_object(ownership.refclassid, ownership.refobjid, ownership.refobjsubid) owner ON true
		WHERE (referenced.schema=$1 OR (d.refclassid='pg_catalog.pg_namespace'::regclass
			AND d.refobjid=(SELECT oid FROM pg_catalog.pg_namespace WHERE nspname=$1)))
		AND COALESCE(NULLIF(dependent.schema, 'pg_toast'), owner.schema) IS DISTINCT FROM $1
	)`, []any{name}, &outside); err != nil {
		return err
	}
	if outside {
		return errors.New("outside dependency prevents PostgreSQL test namespace cleanup")
	}

	// Random schema names make concurrent dependency changes vanishingly unlikely
	// in tests; protecting against them is out of scope.
	wait, stopWaiting := context.WithTimeout(ctx, dropQueueTimeout)
	defer stopWaiting()
	for {
		acquired := false
		err := db.Transaction(ctx, func(tx *database.Tx) error {
			if err := database.ScanOne(wait, tx, "SELECT pg_catalog.pg_try_advisory_xact_lock($1)", []any{dropLockKey}, &acquired); err != nil {
				return err
			}
			if !acquired {
				return nil
			}
			_, err := tx.Exec(ctx, `DROP SCHEMA "`+name+`" CASCADE`)
			return err
		})
		if err != nil || acquired {
			return err
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-timer.C:
		case <-wait.Done():
			timer.Stop()
			return wait.Err()
		}
	}
}
