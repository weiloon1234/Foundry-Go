package notifications

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	store "github.com/weiloon1234/Foundry-Go/internal/notificationstore"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

// afterCommitFixture builds a manager over a database whose inbox update
// observer fails after the commit while failing is true. The pool is prepared,
// bound to the observer and started the way database's own hook tests do it.
func afterCommitFixture(t *testing.T, registration Registration, failing *atomic.Bool, cause error, clockNow clock.Clock) *Manager {
	t.Helper()
	scope := pgtest.Isolate(t)
	config := scope.Config()
	adapter, err := postgres.New(config)
	if err != nil {
		t.Fatal(err)
	}
	db, err := database.Prepare(adapter, config.Pool)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	declaration, err := orm.NewObserver[store.Inbox]("notifications.test.after_commit").Declare(func() orm.Hooks[store.Inbox] {
		return orm.Hooks[store.Inbox]{AfterCommit: func(_ context.Context, operation lifecycle.Operation, _ orm.Changes[store.Inbox]) error {
			if operation == lifecycle.Update && failing.Load() {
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
	if err = db.BindObservers(observers); err != nil {
		t.Fatal(err)
	}
	if err = db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+scope.Schema()+`"`); err != nil {
			return err
		}
		for _, migration := range Migrations() {
			for _, statement := range migration.SQL {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	registry, err := NewRegistry(registration)
	if err != nil {
		t.Fatal(err)
	}
	managerConfig := DefaultConfig()
	managerConfig.Schema = scope.Schema()
	managerConfig.Clock = clockNow
	m, err := New(db, registry, managerConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return m
}

// A batch whose transaction commits and then returns an error (here an
// after-commit callback fails) is persisted, so MarkAllRead must report its
// rows together with the error, not only the rows of earlier batches.
func TestNotificationInboxMarkAllReadCountsBatchCommittedBeforeLaterFailure(t *testing.T) {
	cases := []struct {
		name        string
		rows        int
		failedBatch int32 // the batch whose commit is followed by the failure
		want        int
	}{
		{"first batch fails after commit", 3, 1, 3},
		{"later batch fails after commit", inboxBatch + 5, 2, inboxBatch + 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var failing, armed atomic.Bool
			var batches atomic.Int32
			// MarkAllRead reads the clock once per non-empty batch, before updating it.
			batchClock := inboxBatchClock(func() time.Time {
				if armed.Load() && batches.Add(1) == tc.failedBatch {
					failing.Store(true)
				}
				return time.Now()
			})
			a := newAuthority(t)
			b := Bind(Define("digest", 1, textSchema[Input]()), a.recipient, databaseChannel().Channel())
			cause := errors.New("after-commit failure")
			m := afterCommitFixture(t, b.Registration(), &failing, cause, batchClock)
			for index := range tc.rows {
				if _, err := captureNotification(t, b, 1, "n"+strconv.Itoa(index)).Send(t.Context(), m); err != nil {
					t.Fatal(err)
				}
			}
			inbox, err := a.recipient.Inbox(m)
			if err != nil {
				t.Fatal(err)
			}
			owner := a.context(t, 1)
			if unread, err := inbox.UnreadCount(owner); err != nil || unread != int64(tc.rows) {
				t.Fatalf("initial unread count = %d, want %d (err %v)", unread, tc.rows, err)
			}

			armed.Store(true)
			changed, err := inbox.MarkAllRead(owner)
			if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
				t.Fatalf("MarkAllRead error = %v, want the committed batch's after-commit failure", err)
			}
			if changed != tc.want {
				t.Errorf("MarkAllRead reported %d changed records with the error, want %d: every committed batch counts", changed, tc.want)
			}
			// The rows the count claims are really read in the database.
			if unread, err := inbox.UnreadCount(owner); err != nil || unread != int64(tc.rows-tc.want) {
				t.Fatalf("unread after the failed call = %d, want %d (err %v)", unread, tc.rows-tc.want, err)
			}

			// With the failure gone the same call finds nothing left to change.
			failing.Store(false)
			if changed, err := inbox.MarkAllRead(owner); err != nil || changed != 0 {
				t.Fatalf("repeat MarkAllRead = %d, %v, want 0, nil", changed, err)
			}
		})
	}
}

// A deferred constraint trigger rejects the delete when the transaction commits,
// after PruneInbox's DELETE already reported removed rows. The transaction is
// rolled back, so PruneInbox must report no deleted records with the error.
func TestNotificationPruneInboxReportsNothingWhenTheDeleteIsRolledBack(t *testing.T) {
	a := newAuthority(t)
	b := Bind(Define("digest", 1, textSchema[Input]()), a.recipient, databaseChannel().Channel())
	m, w := fixture(t, b.Registration())
	const rows = 3
	for index := range rows {
		if _, err := captureNotification(t, b, 1, "n"+strconv.Itoa(index)).Send(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	inbox, err := a.recipient.Inbox(m)
	if err != nil {
		t.Fatal(err)
	}
	owner := a.context(t, 1)
	// Objects of this test's own schema only; the schema is removed after a passing test.
	if err := w.Transaction(t.Context(), func(tx *database.Tx) error {
		for _, statement := range []string{
			`CREATE FUNCTION reject_inbox_prune() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'inbox prune rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_inbox_prune AFTER DELETE ON foundry_notification_inbox DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_inbox_prune()`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)

	// Nothing is read, so nothing is deleted and the trigger never fires.
	if deleted, err := m.PruneInbox(t.Context(), future, true, 10); err != nil || deleted != 0 {
		t.Fatalf("read-only prune of unread records = %d, %v, want 0, nil", deleted, err)
	}
	deleted, err := m.PruneInbox(t.Context(), future, false, 10)
	var failure *database.Error
	if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
		t.Fatalf("PruneInbox error = %v, want the rolled-back commit rejection", err)
	}
	if deleted != 0 {
		t.Errorf("PruneInbox reported %d deleted records with a rolled-back transaction, want 0", deleted)
	}
	if unread, err := inbox.UnreadCount(owner); err != nil || unread != rows {
		t.Fatalf("records after the rolled-back prune = %d, want %d (err %v)", unread, rows, err)
	}
}
