package challenge

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

type unconfirmedChallengeBackend struct {
	fakeBackend
	err error
}

func (b *unconfirmedChallengeBackend) Revoke(context.Context, Address, model.Identity) (bool, error) {
	return true, b.err
}
func (b *unconfirmedChallengeBackend) Prune(context.Context, Address, int) (uint64, error) {
	return 2, b.err
}

// Challenge Flow wrappers must drop a backend's removal flag or count when the
// returned error does not confirm an outer commit.
func TestChallengeWrapperDropsUnconfirmedRemovalReports(t *testing.T) {
	m := member{ID: 1, Email: "one@example.test", Enabled: true}
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"plain error", errors.New("unconfirmed challenge failure")},
		{"commit unknown", database.NewError("commit", database.CommitUnknown)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow := setup(t, &unconfirmedChallengeBackend{err: tc.cause}, &m)
			if removed, err := flow.Revoke(t.Context(), m.reference()); removed || !errors.Is(err, tc.cause) {
				t.Errorf("Revoke = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if count, err := flow.Prune(t.Context(), 10); count != 0 || !errors.Is(err, tc.cause) {
				t.Errorf("Prune = %d, %v, want 0 and %v", count, err, tc.cause)
			}
		})
	}
}

type committedConnector struct{}

func (committedConnector) Connect(context.Context) (driver.Conn, error) { return committedConn{}, nil }
func (committedConnector) Driver() driver.Driver                        { return nil }

type committedConn struct{}

func (committedConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (committedConn) Close() error                        { return nil }
func (committedConn) Begin() (driver.Tx, error)           { return committedTx{}, nil }

type committedTx struct{}

func (committedTx) Commit() error   { return nil }
func (committedTx) Rollback() error { return nil }

func confirmedCommitError(t *testing.T, cause error) error {
	t.Helper()
	db, err := database.Open(t.Context(), database.Adapter{Connector: committedConnector{}}, database.DefaultPoolConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	err = db.Transaction(t.Context(), func(tx *database.Tx) error {
		return tx.AfterCommit(func(context.Context) error { return cause })
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		t.Fatalf("expected committed error, got %v", err)
	}
	return err
}

// Consume keeps the changed model beside an error that confirms its commit, and
// drops it beside any other error.
func TestChallengeConsumeKeepsModelOnlyBesideConfirmedCommit(t *testing.T) {
	m := member{ID: 1, Email: "one@example.test", Enabled: true}
	for _, tc := range []struct {
		name  string
		cause error
		kept  bool
	}{
		{"confirmed commit", confirmedCommitError(t, errors.New("late after-commit failure")), true},
		{"plain error", errors.New("unconfirmed consumption failure"), false},
		{"commit unknown", database.NewError("commit", database.CommitUnknown), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stored Record
			backend := &fakeBackend{issue: func(op context.Context, a Address, id model.Identity, h Digest, l time.Duration, fn func(context.Context, *database.Tx) (Binding, error)) (Record, error) {
				record, err := issueBackend(op, a, id, h, l, fn)
				stored = record
				return record, err
			}}
			backend.consume = func(ctx context.Context, _ Address, _ Digest, fn func(context.Context, *database.Tx, Record) error) (value.Optional[Record], error) {
				if err := fn(ctx, &database.Tx{}, stored); err != nil {
					return value.Optional[Record]{}, err
				}
				return value.Optional[Record]{}, tc.cause
			}
			flow := setup(t, backend, &m)
			issued, err := flow.Issue(t.Context(), m.reference())
			if err != nil {
				t.Fatal(err)
			}
			result, err := flow.Consume(t.Context(), issued.Token(), func(_ context.Context, _ *database.Tx, m member) (member, error) { return m, nil })
			if !errors.Is(err, tc.cause) {
				t.Fatal("cause lost", err)
			}
			if (result.ID == m.ID) != tc.kept {
				t.Errorf("Consume returned model %d beside %v, want kept=%t", result.ID, err, tc.kept)
			}
		})
	}
}
