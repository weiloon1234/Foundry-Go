package token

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

type unconfirmedRevocationBackend struct {
	*memoryBackend
	err     error
	subject model.Identity
	count   uint64
}

func (b *unconfirmedRevocationBackend) Revoke(context.Context, Address, Digest) (bool, error) {
	return true, b.err
}
func (b *unconfirmedRevocationBackend) RevokeRefresh(context.Context, Address, Digest) (value.Optional[model.Identity], error) {
	return value.Set(b.subject), b.err
}
func (b *unconfirmedRevocationBackend) RevokeID(context.Context, Address, model.Identity, model.ID[Record]) (bool, error) {
	return true, b.err
}
func (b *unconfirmedRevocationBackend) RevokeAll(context.Context, Address, model.Identity) (uint64, error) {
	return b.count, b.err
}
func (b *unconfirmedRevocationBackend) RevokeOthers(context.Context, Address, model.Identity, model.ID[Record]) (uint64, error) {
	return b.count, b.err
}

// A wrapper must never trust a removal flag, subject or count beside an error
// that does not confirm an outer commit, and must emit no logout event.
func TestTokenWrapperDropsUnconfirmedRemovalReports(t *testing.T) {
	subjectID, err := (member{7}).FoundryIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"plain error", errors.New("unconfirmed revocation failure")},
		{"commit unknown", database.NewError("commit", database.CommitUnknown)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &unconfirmedRevocationBackend{memoryBackend: newMemoryBackend(), err: tc.cause, subject: subjectID, count: 3}
			base := bindingWithin(t, b, settings(), scopes(t, "orders.read"))
			var events []auth.Event
			tokens, err := base.WithObserver(func(_ context.Context, event auth.Event) { events = append(events, event) })
			if err != nil {
				t.Fatal(err)
			}
			issued, err := tokens.Issue(t.Context(), proof(t, auth.Authenticated), IssueOptions[member]{Scopes: scopes(t, "orders.read"), Refresh: true})
			if err != nil {
				t.Fatal(err)
			}
			events = nil
			refresh, ok := issued.RefreshSecret().Get()
			if !ok {
				t.Fatal("missing refresh secret")
			}
			ctx := authenticated(t, tokens, issued.AccessSecret())

			if removed, err := tokens.Revoke(t.Context(), issued.AccessSecret()); removed || !errors.Is(err, tc.cause) {
				t.Errorf("Revoke = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if removed, err := tokens.RevokeID(t.Context(), member{7}.reference(), issued.Info().ID()); removed || !errors.Is(err, tc.cause) {
				t.Errorf("RevokeID = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if count, err := tokens.RevokeAll(t.Context(), member{7}.reference()); count != 0 || !errors.Is(err, tc.cause) {
				t.Errorf("RevokeAll = %d, %v, want 0 and %v", count, err, tc.cause)
			}
			if removed, err := tokens.Logout(ctx, issued.AccessSecret()); removed || !errors.Is(err, tc.cause) {
				t.Errorf("Logout = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if removed, err := tokens.LogoutRefresh(t.Context(), refresh); removed || !errors.Is(err, tc.cause) {
				t.Errorf("LogoutRefresh = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if removed, err := tokens.RevokeCurrent(ctx); removed || !errors.Is(err, tc.cause) {
				t.Errorf("RevokeCurrent = %v, %v, want false and %v", removed, err, tc.cause)
			}
			if count, err := tokens.RevokeOthers(ctx); count != 0 || !errors.Is(err, tc.cause) {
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
// only when at least one other token family was revoked; a zero count is not
// evidence that this revocation ran.
func TestTokenRevokeOthersConfirmedErrorRequiresPositiveCount(t *testing.T) {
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
			b := &unconfirmedRevocationBackend{memoryBackend: newMemoryBackend(), err: confirmed, count: tc.count}
			base := bindingWithin(t, b, settings(), scopes(t, "orders.read"))
			var events []auth.Event
			tokens, err := base.WithObserver(func(_ context.Context, event auth.Event) { events = append(events, event) })
			if err != nil {
				t.Fatal(err)
			}
			issued, err := tokens.Issue(t.Context(), proof(t, auth.Authenticated), IssueOptions[member]{Scopes: scopes(t, "orders.read"), Refresh: true})
			if err != nil {
				t.Fatal(err)
			}
			events = nil
			ctx := authenticated(t, tokens, issued.AccessSecret())

			got, err := tokens.RevokeOthers(ctx)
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
