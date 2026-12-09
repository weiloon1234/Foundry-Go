package capturelog

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/temporal"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

type testCapture struct {
	ID         model.ID[testCapture]
	CapturedAt temporal.DateTime
}

type testCaptureTable struct {
	orm.Table[testCapture, model.ID[testCapture]]
	ID         orm.Key[testCapture, model.ID[testCapture]]
	CapturedAt orm.Time[testCapture, temporal.DateTime]
}

var testCaptures = orm.Define("capture_test_rows", func(b orm.Builder[testCapture], m *testCapture) testCaptureTable {
	table := orm.TableOf(b, &m.ID)
	return testCaptureTable{
		Table:      table,
		ID:         table.Key(),
		CapturedAt: orm.TimeOf(b, &m.CapturedAt),
	}
})

func openTestLog(t *testing.T, rows int) (*Log[struct{}, testCapture], *database.DB, string, temporal.DateTime) {
	t.Helper()
	scope := pgtest.Isolate(t)
	db := scope.Open(t)
	schema := scope.Schema()
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `CREATE TABLE capture_test_rows (id uuid PRIMARY KEY, captured_at timestamptz NOT NULL)`); err != nil {
			return err
		}
		for i := range rows {
			id, err := model.NewIDAt[testCapture](base.Add(time.Duration(i) * time.Second))
			if err != nil {
				return err
			}
			at, err := temporal.NewDateTime(base.Add(time.Duration(i) * time.Second))
			if err != nil {
				return err
			}
			if _, err := orm.Insert(t.Context(), tx, testCaptures.Table, orm.Set(testCaptures.ID, id), orm.Set(testCaptures.CapturedAt, at)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	table := Table[testCapture]{
		Name:   "capture_test_rows",
		Label:  "test capture",
		Lock:   "foundry.test.capturelog",
		Query:  testCaptures.Query,
		ID:     testCaptures.ID,
		At:     testCaptures.CapturedAt,
		Insert: func(context.Context, *database.Tx, []testCapture) error { return nil },
		Size:   func(testCapture) int { return 1 },
	}
	log, err := New[struct{}, testCapture](table, nil, nil, Dependencies{
		DB:     db,
		Schema: schema,
		Clock:  clock.System{},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, Limits{Retention: 24 * time.Hour, MaxRows: 1000})
	if err != nil {
		t.Fatal(err)
	}
	cutoff, err := temporal.NewDateTime(base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return log, db, schema, cutoff
}

func countTestCaptures(t *testing.T, log *Log[struct{}, testCapture]) int64 {
	t.Helper()
	var n int64
	if err := log.Transaction(t.Context(), true, func(tx *database.Tx) error {
		var err error
		n, err = orm.Count(t.Context(), tx, testCaptures.Query())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// pruneBatch must report removed rows only when its outer commit is confirmed:
// 0 on a rolled-back commit rejection, and the deleted count when a late
// after-commit error follows a confirmed commit.
func TestCaptureLogPruneBatchMatchesCommitOutcome(t *testing.T) {
	t.Run("rolled back at commit", func(t *testing.T) {
		log, db, schema, cutoff := openTestLog(t, 3)
		if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
			if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
				return err
			}
			for _, statement := range []string{
				`CREATE FUNCTION reject_capture_prune() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'capture prune rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_capture_prune AFTER DELETE ON capture_test_rows DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_capture_prune()`,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		removed, err := log.pruneBatch(t.Context(), func(ctx context.Context, tx *database.Tx) (int64, error) {
			return deleteBefore(ctx, tx, log.table, testCaptures.Query(), cutoff, 10)
		})
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("pruneBatch error = %v, want the rolled-back commit rejection", err)
		}
		if removed != 0 {
			t.Errorf("pruneBatch reported %d removed rows with a rolled-back transaction, want 0", removed)
		}
		if left := countTestCaptures(t, log); left != 3 {
			t.Fatalf("rows left after rolled-back pruneBatch = %d, want 3", left)
		}
	})

	t.Run("committed then after-commit callback fails", func(t *testing.T) {
		log, _, _, cutoff := openTestLog(t, 3)
		cause := errors.New("capture prune after-commit failure")

		removed, err := log.pruneBatch(t.Context(), func(ctx context.Context, tx *database.Tx) (int64, error) {
			n, err := deleteBefore(ctx, tx, log.table, testCaptures.Query(), cutoff, 10)
			if err != nil {
				return n, err
			}
			return n, tx.AfterCommit(func(context.Context) error { return cause })
		})
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("pruneBatch error = %v, want the committed after-commit failure", err)
		}
		if removed != 3 {
			t.Errorf("pruneBatch reported %d removed rows after confirmed commit + late error, want 3", removed)
		}
		if left := countTestCaptures(t, log); left != 0 {
			t.Fatalf("rows left after confirmed pruneBatch = %d, want 0", left)
		}
	})
}

// Prune runs deleteBefore (orm.DeleteAll, which skips ORM observers); this
// proves a rolled-back later batch leaves earlier committed batches counted
// and never counts the rolled-back batch.
func TestCaptureLogPruneReportsOnlyCommittedBatchesWhenLaterBatchRollsBack(t *testing.T) {
	log, db, schema, cutoff := openTestLog(t, 5)
	boundary := time.Date(2026, 1, 1, 12, 0, 2, 0, time.UTC)
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		for _, statement := range []string{
			`CREATE FUNCTION reject_later_capture_batch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'second capture batch rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_later_capture_batch AFTER DELETE ON capture_test_rows DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.captured_at >= '` + boundary.Format(time.RFC3339) + `'::timestamptz) EXECUTE FUNCTION reject_later_capture_batch()`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	removed, _, err := log.Prune(t.Context(), cutoff, false, 2, 10)
	var failure *database.Error
	if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
		t.Fatalf("Prune error = %v, want the second batch's rolled-back commit rejection", err)
	}
	if removed != 2 {
		t.Errorf("Prune reported %d removed rows, want 2 (only the committed first batch)", removed)
	}
	if left := countTestCaptures(t, log); left != 3 {
		t.Fatalf("rows left = %d, want 3", left)
	}
}
