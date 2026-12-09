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
	return afterCommitFixtureFor(t, registration, lifecycle.Update, failing, cause, clockNow)
}

func afterCommitFixtureFor(t *testing.T, registration Registration, target lifecycle.Operation, failing *atomic.Bool, cause error, clockNow clock.Clock) *Manager {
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
			if operation == target && failing.Load() {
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

// A deferred constraint trigger rejects ResolveDelivery's UPDATE at COMMIT
// after the update succeeded inside the callback. The transaction rolled back,
// so ResolveDelivery must report changed=false beside the error.
func TestNotificationResolveDeliveryReportsFalseWhenCommitIsRejected(t *testing.T) {
	a := newAuthority(t)
	b := Bind(Define("invoice.sent", 1, textSchema[Input]()), a.recipient, customChannel("custom", func() Outcome { return Unknown }))
	m, w := fixture(t, b.Registration())
	p := captureNotification(t, b, 1, "invoice")
	if report, err := p.Send(t.Context(), m); err == nil || report.Channels[0].State != Uncertain {
		t.Fatalf("expected an uncertain delivery: %+v %v", report, err)
	}
	listed, err := m.Deliveries(t.Context(), Uncertain, 10, DeliveryID{})
	if err != nil || len(listed) != 1 {
		t.Fatalf("uncertain delivery not listed: %+v %v", listed, err)
	}
	// Objects of this test's own schema only; the schema is removed after a passing test.
	if err := w.Transaction(t.Context(), func(tx *database.Tx) error {
		for _, statement := range []string{
			`CREATE FUNCTION reject_delivery_resolve() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'delivery resolve rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_delivery_resolve AFTER UPDATE ON foundry_notification_deliveries DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_delivery_resolve()`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	changed, err := m.ResolveDelivery(t.Context(), listed[0].ID, Uncertain, ResolveResend)
	var failure *database.Error
	if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
		t.Fatalf("ResolveDelivery error = %v, want the rolled-back commit rejection", err)
	}
	if changed {
		t.Errorf("ResolveDelivery reported changed=true with a rolled-back transaction, want false")
	}
	remaining, err := m.Deliveries(t.Context(), Uncertain, 10, DeliveryID{})
	if err != nil || len(remaining) != 1 {
		t.Fatalf("uncertain deliveries after rolled-back resolve = %+v, %v, want 1", remaining, err)
	}
}

// ResolveDelivery must report changed=true beside an error when the update
// committed before a late after-commit observer failure.
func TestNotificationResolveDeliveryReportsTrueWhenCommitIsConfirmedBeforeLateError(t *testing.T) {
	var failing atomic.Bool
	cause := errors.New("delivery resolve after-commit failure")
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
	decl, err := orm.NewObserver[store.Delivery]("notifications.test.delivery_after_commit").Declare(func() orm.Hooks[store.Delivery] {
		return orm.Hooks[store.Delivery]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[store.Delivery]) error {
			if op == lifecycle.Update && failing.Load() {
				return cause
			}
			return nil
		}}
	})
	if err != nil {
		t.Fatal(err)
	}
	observers, err := lifecycle.NewObservers(decl)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.BindObservers(observers); err != nil {
		t.Fatal(err)
	}
	if err := db.Start(t.Context()); err != nil {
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
	a := newAuthority(t)
	b := Bind(Define("invoice.sent", 1, textSchema[Input]()), a.recipient, customChannel("custom", func() Outcome { return Unknown }))
	registry, err := NewRegistry(b.Registration())
	if err != nil {
		t.Fatal(err)
	}
	managerConfig := DefaultConfig()
	managerConfig.Schema = scope.Schema()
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
	p := captureNotification(t, b, 1, "invoice")
	if report, err := p.Send(t.Context(), m); err == nil || report.Channels[0].State != Uncertain {
		t.Fatalf("expected an uncertain delivery: %+v %v", report, err)
	}
	listed, err := m.Deliveries(t.Context(), Uncertain, 10, DeliveryID{})
	if err != nil || len(listed) != 1 {
		t.Fatalf("uncertain delivery not listed: %+v %v", listed, err)
	}

	failing.Store(true)
	changed, err := m.ResolveDelivery(t.Context(), listed[0].ID, Uncertain, ResolveResend)
	if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
		t.Fatalf("ResolveDelivery error = %v, want the committed resolve's after-commit failure", err)
	}
	if !changed {
		t.Errorf("ResolveDelivery reported changed=false after confirmed commit + late error, want true")
	}
	remaining, err := m.Deliveries(t.Context(), Uncertain, 10, DeliveryID{})
	if err != nil || len(remaining) != 0 {
		t.Fatalf("uncertain deliveries after confirmed resolve = %+v, %v, want 0", remaining, err)
	}
}

// Inbox.Delete must agree with the outer commit outcome: true when the delete
// committed before a late after-commit error, and false when rolled back.
func TestNotificationInboxDeleteMatchesCommitOutcome(t *testing.T) {
	t.Run("committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		a := newAuthority(t)
		b := Bind(Define("digest", 1, textSchema[Input]()), a.recipient, databaseChannel().Channel())
		cause := errors.New("after-commit delete failure")
		m := afterCommitFixtureFor(t, b.Registration(), lifecycle.Delete, &failing, cause, clock.System{})
		p := captureNotification(t, b, 1, "delete-me")
		if _, err := p.Send(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		inbox, err := a.recipient.Inbox(m)
		if err != nil {
			t.Fatal(err)
		}
		owner := a.context(t, 1)

		failing.Store(true)
		deleted, err := inbox.Delete(owner, p.ID())
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("Delete error = %v, want the committed delete's after-commit failure", err)
		}
		if !deleted {
			t.Errorf("Delete reported false after a confirmed commit + late error, want true")
		}
		if unread, err := inbox.UnreadCount(owner); err != nil || unread != 0 {
			t.Fatalf("unread after confirmed delete = %d, %v, want 0", unread, err)
		}
		failing.Store(false)
		if deleted, err := inbox.Delete(owner, p.ID()); err != nil || deleted {
			t.Fatalf("repeat Delete = %v, %v, want false, nil", deleted, err)
		}
	})

	t.Run("rolled back at commit", func(t *testing.T) {
		a := newAuthority(t)
		b := Bind(Define("digest", 1, textSchema[Input]()), a.recipient, databaseChannel().Channel())
		m, w := fixture(t, b.Registration())
		p := captureNotification(t, b, 1, "keep-me")
		if _, err := p.Send(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		inbox, err := a.recipient.Inbox(m)
		if err != nil {
			t.Fatal(err)
		}
		owner := a.context(t, 1)
		if err := w.Transaction(t.Context(), func(tx *database.Tx) error {
			for _, statement := range []string{
				`CREATE FUNCTION reject_inbox_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'inbox delete rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_inbox_delete AFTER DELETE ON foundry_notification_inbox DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_inbox_delete()`,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		deleted, err := inbox.Delete(owner, p.ID())
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("Delete error = %v, want the rolled-back commit rejection", err)
		}
		if deleted {
			t.Errorf("Delete reported true with a rolled-back transaction, want false")
		}
		if unread, err := inbox.UnreadCount(owner); err != nil || unread != 1 {
			t.Fatalf("records after rolled-back delete = %d, %v, want 1", unread, err)
		}
	})
}

// Inbox.MarkRead and MarkUnread must agree with the outer commit outcome: true
// when the update committed before a late after-commit error, false on rollback.
func TestNotificationInboxMarkReadMatchesCommitOutcome(t *testing.T) {
	t.Run("committed then after-commit observer fails", func(t *testing.T) {
		var failing atomic.Bool
		a := newAuthority(t)
		b := Bind(Define("digest", 1, textSchema[Input]()), a.recipient, databaseChannel().Channel())
		cause := errors.New("after-commit update failure")
		m := afterCommitFixtureFor(t, b.Registration(), lifecycle.Update, &failing, cause, clock.System{})
		p := captureNotification(t, b, 1, "mark-me")
		if _, err := p.Send(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		inbox, err := a.recipient.Inbox(m)
		if err != nil {
			t.Fatal(err)
		}
		owner := a.context(t, 1)

		failing.Store(true)
		marked, err := inbox.MarkRead(owner, p.ID())
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("MarkRead error = %v, want the committed update's after-commit failure", err)
		}
		if !marked {
			t.Errorf("MarkRead reported false after a confirmed commit + late error, want true")
		}
		if unread, err := inbox.UnreadCount(owner); err != nil || unread != 0 {
			t.Fatalf("unread after confirmed MarkRead = %d, %v, want 0", unread, err)
		}

		unmarked, err := inbox.MarkUnread(owner, p.ID())
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("MarkUnread error = %v, want the committed update's after-commit failure", err)
		}
		if !unmarked {
			t.Errorf("MarkUnread reported false after a confirmed commit + late error, want true")
		}
		if unread, err := inbox.UnreadCount(owner); err != nil || unread != 1 {
			t.Fatalf("unread after confirmed MarkUnread = %d, %v, want 1", unread, err)
		}
	})

	t.Run("rolled back at commit", func(t *testing.T) {
		a := newAuthority(t)
		b := Bind(Define("digest", 1, textSchema[Input]()), a.recipient, databaseChannel().Channel())
		m, w := fixture(t, b.Registration())
		p := captureNotification(t, b, 1, "stay-unread")
		if _, err := p.Send(t.Context(), m); err != nil {
			t.Fatal(err)
		}
		inbox, err := a.recipient.Inbox(m)
		if err != nil {
			t.Fatal(err)
		}
		owner := a.context(t, 1)
		if err := w.Transaction(t.Context(), func(tx *database.Tx) error {
			for _, statement := range []string{
				`CREATE FUNCTION reject_inbox_mark() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'inbox mark rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_inbox_mark AFTER UPDATE ON foundry_notification_inbox DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_inbox_mark()`,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		marked, err := inbox.MarkRead(owner, p.ID())
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("MarkRead error = %v, want the rolled-back commit rejection", err)
		}
		if marked {
			t.Errorf("MarkRead reported true with a rolled-back transaction, want false")
		}
		if unread, err := inbox.UnreadCount(owner); err != nil || unread != 1 {
			t.Fatalf("unread after rolled-back MarkRead = %d, %v, want 1", unread, err)
		}
	})
}
