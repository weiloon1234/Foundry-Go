package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

// cuttingPool loses its connection at the last of the armed texts, after it saw the others.
func cuttingPool(t *testing.T, config postgres.Config) (*database.DB, func(...string)) {
	t.Helper()
	var mu sync.Mutex
	var armed []string
	bridge, _ := postgresWatchedBridge(t, config, func(data []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if len(armed) == 0 || !bytes.Contains(data, []byte(armed[0])) {
			return nil
		}
		if armed = armed[1:]; len(armed) == 0 {
			return io.ErrClosedPipe
		}
		return nil
	})
	bridge(&config)
	db, err := postgres.Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return db, func(texts ...string) {
		mu.Lock()
		defer mu.Unlock()
		armed = texts
	}
}

func TestPostgresLostConnectionIsUnavailable(t *testing.T) {
	config := pgtest.Isolate(t).Config()
	for name, test := range map[string]struct {
		cut     string
		run     func(*database.DB) error
		outcome database.Outcome
	}{
		"statement without arguments": {"lost_statement", func(db *database.DB) error {
			_, err := db.Exec(t.Context(), "SELECT 1 AS lost_statement")
			return err
		}, database.Unspecified},
		"statement with an argument": {"lost_statement", func(db *database.DB) error {
			_, err := db.Exec(t.Context(), "SELECT $1::bigint AS lost_statement", int64(1))
			return err
		}, database.Unspecified},
		"statement in a transaction": {"lost_statement", func(db *database.DB) error {
			return db.Transaction(t.Context(), func(tx *database.Tx) error {
				_, err := tx.Exec(t.Context(), "SELECT 1 AS lost_statement")
				return err
			})
		}, database.NoCommit},
		"begin": {"begin", func(db *database.DB) error {
			return db.Transaction(t.Context(), func(*database.Tx) error { t.Error("callback ran without a transaction"); return nil })
		}, database.NoCommit},
	} {
		t.Run(name, func(t *testing.T) {
			db, cut := cuttingPool(t, config)
			cut(test.cut)
			err := test.run(db)
			var failure *database.Error
			if !errors.Is(err, database.Unavailable) || !errors.As(err, &failure) || failure.Outcome() != test.outcome {
				t.Fatal("lost connection was not reported as unavailable", err)
			}
		})
	}
	t.Run("migration", func(t *testing.T) {
		registry, err := migrate.New(migrate.Definition{Key: migrate.Key{Origin: "app", ID: "one"}, Version: "v1", SQL: []string{"SELECT 1", "SELECT 1 AS lost_statement"}})
		if err != nil {
			t.Fatal(err)
		}
		db, cut := cuttingPool(t, config)
		settings := migrate.DefaultPostgresConfig()
		settings.Schema = config.Schema
		runner, err := migrate.NewPostgres(db, registry, settings)
		if err != nil {
			t.Fatal(err)
		}
		cut("lost_statement")
		report, err := runner.Up(t.Context())
		if err == nil || report.Failure == nil || report.Failure.Code != database.Unavailable || report.Failure.Statement != 2 {
			t.Fatal("lost connection looks like a wrong statement", report.Failure, err)
		}
	})
}

// A migration and its history row are one transaction. When the connection is lost during
// COMMIT the message names the command that finds out, and nothing to reconcile.
func TestPostgresUnknownMigrationCommitNamesTheNextCommand(t *testing.T) {
	scope := pgtest.Isolate(t)
	registry, err := migrate.New(migrate.Definition{Key: migrate.Key{Origin: "app", ID: "one"}, Version: "v1", SQL: []string{"SELECT 1 AS up_step"}, Down: []string{"SELECT 1 AS down_step"}})
	if err != nil {
		t.Fatal(err)
	}
	db, cut := cuttingPool(t, scope.Config())
	settings := migrate.DefaultPostgresConfig()
	settings.Schema = scope.Schema()
	runner, err := migrate.NewPostgres(db, registry, settings)
	if err != nil {
		t.Fatal(err)
	}
	cut("up_step", "commit")
	if _, err := runner.Up(t.Context()); !errors.Is(err, database.CommitUnknown) || !strings.Contains(err.Error(), "run migrate up again") || strings.Contains(err.Error(), "reconcile") {
		t.Fatal("unclear next step after a lost migration commit", err)
	}
	if result, err := runner.Up(t.Context()); err != nil || len(result.Applied) != 1 {
		t.Fatal("the named command did not finish the migration", len(result.Applied), err)
	}
	cut("down_step", "commit")
	if _, err := runner.Rollback(t.Context(), 1); !errors.Is(err, database.CommitUnknown) || !strings.Contains(err.Error(), "run migrate status before another rollback") || strings.Contains(err.Error(), "reconcile") {
		t.Fatal("unclear next step after a lost rollback commit", err)
	}
}
