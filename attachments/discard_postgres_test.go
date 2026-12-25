package attachments

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/storage"
)

// Every way in which a publishing transaction ends without a commit removes the
// stored file at once and returns the error of the transaction itself.
func TestPostgresDiscardOnRollbackRemovesTheUnpublishedFile(t *testing.T) {
	f := openAttachments(t)
	owner := member(t, 1)
	taken := errors.New("name is taken")
	for name, test := range map[string]struct {
		fail func(ctx context.Context, tx *database.Tx, cancel func()) error
		want error
	}{
		"application error": {func(context.Context, *database.Tx, func()) error { return taken }, taken},
		"constraint": {func(ctx context.Context, tx *database.Tx, _ func()) error {
			_, err := tx.Exec(ctx, `UPDATE "`+f.Schema+`".foundry_attachments SET size=-1`)
			return err
		}, database.CheckViolation},
		"request ended": {func(ctx context.Context, _ *database.Tx, cancel func()) error { cancel(); return ctx.Err() }, context.Canceled},
		"panic":         {func(context.Context, *database.Tx, func()) error { panic("private") }, fault.Panicked},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			prepared, err := testSingle.Prepare(ctx, f.manager, owner, uploadText("draft"))
			if err != nil {
				t.Fatal(err)
			}
			err = f.Store.Database().Transaction(ctx, func(tx *database.Tx) error {
				if _, err := testSingle.ReplaceIn(ctx, tx, f.manager, owner, prepared); err != nil {
					return err
				}
				return test.fail(ctx, tx, cancel)
			})
			// Services usually add context before they return the error.
			wrapped := fmt.Errorf("create member: %w", err)
			if got := testSingle.DiscardOnRollback(ctx, f.manager, prepared, wrapped); got != wrapped || !errors.Is(got, test.want) {
				t.Fatal("discard changed the error of the write", got)
			}
			if row := journal(t, f, prepared.Operation()); row.State != string(Cleaned) || storedObject(t, f, row.ObjectKey) {
				t.Fatal("rolled back upload remained", row.State)
			}
		})
	}
}

// An unknown outcome proves nothing, and neither does an error after the commit.
func TestPostgresDiscardOnRollbackKeepsAnUncertainOrPublishedFile(t *testing.T) {
	var next atomic.Int32
	f := openAttachmentsWithConnector(t, func(base driver.Connector) driver.Connector { return commitConnector{Connector: base, mode: &next} })
	owner := member(t, 1)
	publish := func(end func(*database.Tx) error) (Prepared[extensiontest.Member, int64], error) {
		t.Helper()
		prepared, err := testSingle.Prepare(t.Context(), f.manager, owner, uploadText("draft"))
		if err != nil {
			t.Fatal(err)
		}
		return prepared, f.Store.Database().Transaction(t.Context(), func(tx *database.Tx) error {
			if _, err := testSingle.ReplaceIn(t.Context(), tx, f.manager, owner, prepared); err != nil {
				return err
			}
			return end(tx)
		})
	}
	kept := func(prepared Prepared[extensiontest.Member, int64], state State) {
		t.Helper()
		if row := journal(t, f, prepared.Operation()); row.State != string(state) || !storedObject(t, f, row.ObjectKey) {
			t.Fatal("file without a proven rollback was discarded", row.State)
		}
	}
	for mode, state := range map[int32]State{1: Ready, 2: Stored} {
		prepared, err := publish(func(*database.Tx) error { next.Store(mode); return nil })
		if got := testSingle.DiscardOnRollback(t.Context(), f.manager, prepared, err); got != err || !errors.Is(got, database.CommitUnknown) {
			t.Fatal("unknown commit lost its error", got)
		}
		kept(prepared, state)
		// Discard finds out: it refuses the published file and removes the other one.
		err = testSingle.Discard(t.Context(), f.manager, prepared)
		if state == Ready {
			if !errors.Is(err, fault.Conflict) {
				t.Fatal("published upload was not refused", err)
			}
			kept(prepared, state)
		} else if row := journal(t, f, prepared.Operation()); err != nil || row.State != string(Cleaned) || storedObject(t, f, row.ObjectKey) {
			t.Fatal("rolled back upload remained", err, row.State)
		}
	}
	prepared, err := publish(func(tx *database.Tx) error {
		return tx.AfterCommit(func(context.Context) error { return errors.New("mail server is down") })
	})
	if got := testSingle.DiscardOnRollback(t.Context(), f.manager, prepared, err); got != err || !errors.Is(got, database.AfterCommitFailed) {
		t.Fatal("after-commit failure lost its error", got)
	}
	kept(prepared, Ready)

	prepared, err = publish(func(*database.Tx) error { return nil })
	if err != nil || testSingle.DiscardOnRollback(t.Context(), f.manager, prepared, err) != nil {
		t.Fatal("successful write was reported as failed", err)
	}
	kept(prepared, Ready)
	// An application error that hides a commit cannot remove the published file either.
	hidden := errors.New("render response")
	if got := testSingle.DiscardOnRollback(t.Context(), f.manager, prepared, hidden); !errors.Is(got, hidden) || !errors.Is(got, fault.Conflict) {
		t.Fatal("published upload was not refused", got)
	}
	kept(prepared, Ready)
	// Nothing was prepared, for example because the form had no file.
	if got := testSingle.DiscardOnRollback(t.Context(), f.manager, Prepared[extensiontest.Member, int64]{}, hidden); got != hidden {
		t.Fatal("missing upload changed the error", got)
	}
}

// After an unknown commit the transaction can still be open on the server.
func TestPostgresDiscardWaitsForThePublishingTransaction(t *testing.T) {
	f := openAttachments(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	taken := errors.New("name is taken")
	for i, end := range []error{nil, taken} {
		owner := member(t, int64(i+1))
		prepared, err := testSingle.Prepare(ctx, f.manager, owner, uploadText("draft"))
		if err != nil {
			t.Fatal(err)
		}
		discarded := make(chan error, 1)
		if err := f.Store.Database().Transaction(ctx, func(tx *database.Tx) error {
			if _, err := testSingle.ReplaceIn(ctx, tx, f.manager, owner, prepared); err != nil {
				return err
			}
			go func() { discarded <- testSingle.Discard(ctx, f.manager, prepared) }()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for {
				var blocked bool
				if err := database.ScanOne(ctx, tx, `SELECT EXISTS (
SELECT FROM pg_catalog.pg_locks AS waiting WHERE NOT waiting.granted
AND pg_catalog.pg_backend_pid() = ANY(pg_catalog.pg_blocking_pids(waiting.pid)))`, nil, &blocked); err != nil || blocked {
					return errors.Join(err, end)
				}
				select {
				case <-ticker.C:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}); !errors.Is(err, end) {
			t.Fatal("discard did not wait for the transaction", err)
		}
		err = <-discarded
		row := journal(t, f, prepared.Operation())
		if stored := storedObject(t, f, row.ObjectKey); end == nil && (!errors.Is(err, fault.Conflict) || !stored) || end != nil && (err != nil || stored) {
			t.Fatal("discard decided before the transaction ended", err, row.State, stored)
		}
	}
}

// A CleanupGrace protects a discarded file too: the sweep deletes it after that time.
func TestPostgresDiscardOnRollbackWaitsForTheCleanupGrace(t *testing.T) {
	f := openAttachments(t)
	const grace = 72 * time.Hour
	now := time.Now().UTC()
	manager := cleanupManagerAt(t, f, now, grace, testSingle.Registration())
	prepared, err := testSingle.Prepare(t.Context(), manager, member(t, 1), uploadText("draft"))
	if err != nil {
		t.Fatal(err)
	}
	taken := errors.New("name is taken")
	if got := testSingle.DiscardOnRollback(t.Context(), manager, prepared, taken); got != taken {
		t.Fatal("discard changed the error of the write", got)
	}
	if row := journal(t, f, prepared.Operation()); row.State != string(CleanupPending) || !storedObject(t, f, row.ObjectKey) {
		t.Fatal("discarded file did not wait for its grace", row.State)
	}
	mature := cleanupManagerAt(t, f, now.Add(grace+time.Minute), grace, testSingle.Registration())
	if _, err := mature.ReconcilePending(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	if row := journal(t, f, prepared.Operation()); row.State != string(Cleaned) || storedObject(t, f, row.ObjectKey) {
		t.Fatal("discarded file remained after its grace", row.State)
	}
}

func TestPostgresDiscardOnRollbackReportsAStorageFailure(t *testing.T) {
	f := openAttachments(t)
	prepared, err := testSingle.Prepare(t.Context(), f.manager, member(t, 1), uploadText("draft"))
	if err != nil {
		t.Fatal(err)
	}
	f.backend.setDelete(func(context.Context, storage.ObjectKey, storage.DeleteOptions) error {
		return storage.Failure(storage.Unavailable, storage.DeleteOperation, storage.Unchanged, nil)
	})
	taken := errors.New("name is taken")
	if got := testSingle.DiscardOnRollback(t.Context(), f.manager, prepared, taken); !errors.Is(got, taken) || !errors.Is(got, storage.Unavailable) {
		t.Fatal("discard hid a failure", got)
	}
	f.backend.setDelete(nil)
	if _, err := f.manager.ReconcilePending(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	if row := journal(t, f, prepared.Operation()); row.State != string(Cleaned) {
		t.Fatal("sweep did not finish the discard", row.State)
	}
}
