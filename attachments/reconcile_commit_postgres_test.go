package attachments

import (
	"context"
	"database/sql/driver"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/extensions"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/storage"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

// Start with a real stored object, then arrange the journal at the point of
// interruption in this test's schema. A size mismatch forces automatic ambiguity.
func interruptedReconcile(t *testing.T, f attachmentFixture, state State, sizeDelta int) OperationID {
	t.Helper()
	prepared, err := testSingle.Prepare(t.Context(), f.manager, member(t, 1), uploadText("candidate"))
	if err != nil {
		t.Fatal(err)
	}
	id := prepared.Operation()
	if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE foundry_attachments SET state=$1, size=size+$2,
			updated_at=updated_at-interval '2 hours' WHERE id=$3`, string(state), sizeDelta, id.String())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPostgresReconcileRejectedCommit(t *testing.T) {
	for _, tc := range []struct {
		name        string
		start       State
		sizeDelta   int
		wantFailure string
	}{
		{"abandon stored", Stored, 0, ""},
		{"fence writer", Writing, 0, ""},
		{"mark ambiguous", Writing, 1, "automatic_settlement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := openAttachments(t)
			ctx := t.Context()
			id := interruptedReconcile(t, f, tc.start, tc.sizeDelta)
			if err := f.Store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
				for _, sql := range []string{
					`CREATE FUNCTION reject_reconcile() RETURNS trigger LANGUAGE plpgsql AS $$
						BEGIN RAISE EXCEPTION 'reconciliation rejected at commit' USING ERRCODE='23505'; END $$`,
					`CREATE CONSTRAINT TRIGGER reject_reconcile AFTER UPDATE ON foundry_attachments
						DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
						WHEN (NEW.last_failure IN ('publication_abandoned','operator_settlement','settlement_ambiguous'))
						EXECUTE FUNCTION reject_reconcile()`,
				} {
					if _, err := tx.Exec(ctx, sql); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			var got ReconcileResult
			var err error
			wantState := tc.start
			switch {
			case tc.start == Stored:
				got, err = f.manager.Reconcile(ctx, id)
			case tc.sizeDelta == 0:
				got, err = f.manager.Settle(ctx, id, WriterStoppedAndStorageSettled, nil)
			default:
				var results []ReconcileResult
				results, err = f.manager.ReconcilePending(ctx, 1)
				if len(results) != 1 {
					t.Fatalf("sweep returned %d results, want one (err %v)", len(results), err)
				}
				got = results[0]
				wantState = Uncertain // the earlier automatic fence committed
			}
			var failure *database.Error
			if !errors.Is(err, database.UniqueViolation) || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
				t.Fatalf("error = %v, want rejected commit", err)
			}
			want := ReconcileResult{Operation: id, State: wantState, Failure: tc.wantFailure}
			if persisted := status(journal(t, f, id)); persisted != want || got != want {
				t.Fatalf("reported %+v, persisted %+v, want %+v", got, persisted, want)
			}
		})
	}
}

// Observe file updates through a second pool bound to the fixture's schema.
// The fixture's original pool can independently read the committed row.
func managerWithReconcileObserver(t *testing.T, f attachmentFixture, state State, cause error) *Manager {
	t.Helper()
	config := pgtest.Config(t)
	config.Schema = f.Schema
	adapter, err := postgres.New(config)
	if err != nil {
		t.Fatal(err)
	}
	db, err := database.Prepare(adapter, config.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	declaration, err := orm.NewObserver[store.File]("attachments.test.reconcile_commit").Declare(func() orm.Hooks[store.File] {
		return orm.Hooks[store.File]{AfterCommit: func(_ context.Context, op lifecycle.Operation, changes orm.Changes[store.File]) error {
			if row, ok := changes.After().Get(); ok && op == lifecycle.Update && row.State == string(state) {
				return cause
			}
			return nil
		}}
	})
	if err != nil {
		t.Fatal(err)
	}
	observers, err := lifecycle.NewObservers(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.BindObservers(observers); err != nil {
		t.Fatal(err)
	}
	if err := db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	settings := extensions.DefaultConfig()
	settings.Schema = f.Schema
	f.Store, err = extensions.New(db, f.Store.Registry(), settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Store.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return peerAttachments(t, f, testSingle.Registration())
}

func TestPostgresReconcileAfterCommitFailure(t *testing.T) {
	t.Run("detach pending list", func(t *testing.T) {
		t.Parallel()
		f := openAttachments(t)
		owner := member(t, 1)
		added := addText(t, f, testSingle, owner, "retired")
		cause := errors.New("after-commit observer failure")
		manager := managerWithReconcileObserver(t, f, Cleaned, cause)
		result, err := testSingle.Detach(t.Context(), manager, owner, attachmentOf(t, added).ID())
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("detach error = %v, want committed observer failure", err)
		}
		if row := journal(t, f, added.Operation); row.State != string(Cleaned) || len(result.PendingCleanup) != 0 {
			t.Fatalf("journal state %q, %d pending operations, want cleaned and zero", row.State, len(result.PendingCleanup))
		}
	})
	for _, tc := range []struct {
		name        string
		start, want State
		deleteFails bool
	}{
		{"journal cleaned", CleanupPending, Cleaned, false},
		{"journal failed delete", CleanupPending, CleanupPending, true},
		{"settle matching object", Writing, CleanupPending, false},
		{"settle absent object", Writing, Cleaned, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := openAttachments(t)
			ctx := t.Context()
			id := interruptedReconcile(t, f, tc.start, 0)
			cause := errors.New("after-commit observer failure")
			manager := managerWithReconcileObserver(t, f, tc.want, cause)
			deleteErr := storage.Failure(storage.Unavailable, storage.DeleteOperation, storage.Unchanged, nil)
			if tc.deleteFails {
				f.backend.setDelete(func(context.Context, storage.ObjectKey, storage.DeleteOptions) error { return deleteErr })
			}
			want := ReconcileResult{Operation: id, State: tc.want}
			var got ReconcileResult
			var err error
			if tc.start == Writing {
				if tc.want == Cleaned {
					row := journal(t, f, id)
					key, err := storage.ParseKey(row.ObjectKey)
					if err != nil {
						t.Fatal(err)
					}
					if err := f.disk.Delete(ctx, key, pinnedDelete(row.ObjectVersion, row.ETag)); err != nil {
						t.Fatal(err)
					}
				}
				got, err = manager.Settle(ctx, id, WriterStoppedAndStorageSettled, nil)
			} else {
				want.Attempts = 1
				if tc.deleteFails {
					want.Failure = "storage_delete_failed"
				}
				got, err = manager.Reconcile(ctx, id)
			}
			if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
				t.Fatalf("error = %v, want committed observer failure", err)
			}
			if tc.deleteFails && !errors.Is(err, storage.Unavailable) {
				t.Fatalf("error = %v, want the storage failure as well", err)
			}
			if persisted := status(journal(t, f, id)); persisted != want || got != want {
				t.Fatalf("reported %+v, persisted %+v, want %+v", got, persisted, want)
			}
		})
	}
}

func TestPostgresReconcileUnknownCommit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      int32
		persisted State
	}{
		{"committed", 1, CleanupPending},
		{"rolled back", 2, Stored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var next atomic.Int32
			f := openAttachmentsWithConnector(t, func(base driver.Connector) driver.Connector {
				return commitConnector{Connector: base, mode: &next}
			})
			id := interruptedReconcile(t, f, Stored, 0)
			next.Store(tc.mode)
			got, err := f.manager.Reconcile(t.Context(), id)
			if !errors.Is(err, database.CommitUnknown) {
				t.Fatalf("error = %v, want unknown commit", err)
			}
			row := journal(t, f, id)
			if State(row.State) != tc.persisted {
				t.Fatalf("persisted %q, want %q", row.State, tc.persisted)
			}
			key, err := storage.ParseKey(row.ObjectKey)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.disk.Stat(t.Context(), key, storage.ReadOptions{}); err != nil {
				t.Fatalf("object after lost acknowledgement: %v", err)
			}
			if got != (ReconcileResult{Operation: id}) {
				t.Fatalf("unknown commit reported %+v, want operation identity only", got)
			}
		})
	}
}

func TestPostgresReconcileRollbackReportsLatestLockedRow(t *testing.T) {
	f := openAttachments(t)
	ctx := t.Context()
	id := interruptedReconcile(t, f, CleanupPending, 0)
	// Reject the journal update itself, after the other worker's seventh attempt.
	if err := f.Store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
		_, err := tx.Exec(ctx, `ALTER TABLE foundry_attachments ADD CHECK (attempts < 8)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.backend.setDelete(func(ctx context.Context, key storage.ObjectKey, options storage.DeleteOptions) error {
		if err := f.Store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE foundry_attachments SET attempts=7, last_failure='storage_delete_failed' WHERE id=$1`, id.String())
			return err
		}); err != nil {
			return err
		}
		return f.backend.Backend.Delete(ctx, key, options)
	})
	got, err := f.manager.Reconcile(ctx, id)
	var failure *database.Error
	if !errors.Is(err, database.CheckViolation) || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
		t.Fatalf("error = %v, want rolled-back journal update", err)
	}
	want := ReconcileResult{Operation: id, State: CleanupPending, Attempts: 7, Failure: "storage_delete_failed"}
	if persisted := status(journal(t, f, id)); persisted != want || got != want {
		t.Fatalf("reported %+v, persisted %+v, want %+v", got, persisted, want)
	}
}
