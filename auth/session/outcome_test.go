package session

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/value"
)

type revocationBackend struct {
	fakeBackend
	saved  Record
	err    error
	others uint64
}

func (b *revocationBackend) Revoke(context.Context, Address, Digest) (bool, error) {
	return true, b.err
}
func (b *revocationBackend) RevokeID(context.Context, Address, model.Identity, model.ID[Record]) (bool, error) {
	return true, b.err
}
func (b *revocationBackend) RevokeAll(context.Context, Address, model.Identity) (uint64, error) {
	return b.others, b.err
}
func (b *revocationBackend) RevokeOthers(context.Context, Address, model.Identity, model.ID[Record]) (uint64, error) {
	return b.others, b.err
}

// A wrapper must never trust a removal flag or count beside an error that does
// not confirm an outer commit, and must emit no logout event.
func TestSessionWrapperDropsUnconfirmedRemovalReports(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"plain error", errors.New("unconfirmed revocation failure")},
		{"commit unknown", database.NewError("commit", database.CommitUnknown)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &revocationBackend{err: tc.cause, others: 3}
			b.create = func(_ context.Context, a Address, c Creation) (Record, error) {
				var err error
				b.saved, err = c.At(a, instant)
				return b.saved, err
			}
			b.lookup = func(_ context.Context, _ Address, h Digest, _ bool) (value.Optional[Record], error) {
				if !b.saved.Hash.Equal(h) {
					return value.Optional[Record]{}, nil
				}
				return value.Set(b.saved), nil
			}
			base := binding(t, b, settings())
			var events []auth.Event
			sessions, err := base.WithObserver(func(_ context.Context, event auth.Event) { events = append(events, event) })
			if err != nil {
				t.Fatal(err)
			}
			issued, err := sessions.Issue(t.Context(), proof(t), IssueOptions{})
			if err != nil {
				t.Fatal(err)
			}
			events = nil

			registry, err := auth.NewRegistry(auth.DefaultConfig(), sessions.Guard().Registration())
			if err != nil {
				t.Fatal(err)
			}
			creds, err := auth.NewCredentials(auth.Credential{Name: "session", Secret: issued.Secret()})
			if err != nil {
				t.Fatal(err)
			}
			scope, err := registry.NewScope(t.Context(), creds)
			if err != nil {
				t.Fatal(err)
			}
			defer scope.Close()
			if _, err := sessions.Guard().Require(scope.Context()); err != nil {
				t.Fatal(err)
			}

			if removed, err := sessions.Revoke(t.Context(), issued.Secret()); removed || !errors.Is(err, tc.cause) {
				t.Errorf("Revoke = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if removed, err := sessions.RevokeID(t.Context(), member{7}.reference(), issued.Info().ID()); removed || !errors.Is(err, tc.cause) {
				t.Errorf("RevokeID = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if count, err := sessions.RevokeAll(t.Context(), member{7}.reference()); count != 0 || !errors.Is(err, tc.cause) {
				t.Errorf("RevokeAll = %d, %v, want 0 and %v", count, err, tc.cause)
			}
			if removed, err := sessions.Logout(scope.Context(), issued.Secret()); removed || !errors.Is(err, tc.cause) {
				t.Errorf("Logout = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if removed, err := sessions.RevokeCurrent(scope.Context()); removed || !errors.Is(err, tc.cause) {
				t.Errorf("RevokeCurrent = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if count, err := sessions.RevokeOthers(scope.Context()); count != 0 || !errors.Is(err, tc.cause) {
				t.Errorf("RevokeOthers = %d, %v, want 0 and %v", count, err, tc.cause)
			}
			if len(events) != 0 {
				t.Errorf("observer received %d events for unconfirmed errors, want 0", len(events))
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

// Beside a confirmed-commit error, RevokeOthers emits EventOtherDevicesLoggedOut
// only when at least one other session was revoked; a zero count is not evidence
// that this revocation ran.
func TestSessionRevokeOthersConfirmedErrorRequiresPositiveCount(t *testing.T) {
	for _, tc := range []struct {
		name       string
		count      uint64
		wantEvents int
	}{
		{"zero count does not notify", 0, 0},
		{"positive count reports count and event", 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := errors.New("late after-commit failure")
			confirmed := confirmedCommitError(t, cause)
			b := &revocationBackend{err: confirmed, others: tc.count}
			b.create = func(_ context.Context, a Address, c Creation) (Record, error) {
				var err error
				b.saved, err = c.At(a, instant)
				return b.saved, err
			}
			b.lookup = func(_ context.Context, _ Address, h Digest, _ bool) (value.Optional[Record], error) {
				if !b.saved.Hash.Equal(h) {
					return value.Optional[Record]{}, nil
				}
				return value.Set(b.saved), nil
			}
			base := binding(t, b, settings())
			var events []auth.Event
			sessions, err := base.WithObserver(func(_ context.Context, event auth.Event) { events = append(events, event) })
			if err != nil {
				t.Fatal(err)
			}
			issued, err := sessions.Issue(t.Context(), proof(t), IssueOptions{})
			if err != nil {
				t.Fatal(err)
			}
			events = nil

			registry, err := auth.NewRegistry(auth.DefaultConfig(), sessions.Guard().Registration())
			if err != nil {
				t.Fatal(err)
			}
			creds, err := auth.NewCredentials(auth.Credential{Name: "session", Secret: issued.Secret()})
			if err != nil {
				t.Fatal(err)
			}
			scope, err := registry.NewScope(t.Context(), creds)
			if err != nil {
				t.Fatal(err)
			}
			defer scope.Close()
			if _, err := sessions.Guard().Require(scope.Context()); err != nil {
				t.Fatal(err)
			}

			got, err := sessions.RevokeOthers(scope.Context())
			if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
				t.Fatalf("RevokeOthers error = %v, want committed after-commit failure", err)
			}
			if got != tc.count {
				t.Errorf("RevokeOthers count = %d, want %d", got, tc.count)
			}
			if len(events) != tc.wantEvents {
				t.Fatalf("observer received %d events, want %d", len(events), tc.wantEvents)
			}
			if tc.wantEvents == 1 && (events[0].Kind != auth.EventOtherDevicesLoggedOut || events[0].Count != tc.count) {
				t.Errorf("event = %+v, want kind=%s count=%d", events[0], auth.EventOtherDevicesLoggedOut, tc.count)
			}
		})
	}
}
