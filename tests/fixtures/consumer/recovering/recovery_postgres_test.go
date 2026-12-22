package recovering_test

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"foundry.test/consumer/recovering"
	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/challenge"
	challengepg "github.com/weiloon1234/Foundry-Go/auth/challenge/postgres"
	"github.com/weiloon1234/Foundry-Go/auth/emailverification"
	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	lockoutmemory "github.com/weiloon1234/Foundry-Go/auth/lockout/memory"
	"github.com/weiloon1234/Foundry-Go/auth/password"
	"github.com/weiloon1234/Foundry-Go/auth/passwordreset"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/testkit"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

type fixture struct {
	provider      recovering.Provider
	namespace     keyspace.Namespace
	db            *database.DB
	schema        string
	clock         *testkit.Clock
	member        recovering.Member
	hasher        *password.Hasher
	reset         *recovering.Reset
	verification  *recovering.Verification
	invalidations atomic.Int32
	invalidate    func(context.Context, *database.Tx, recovering.Member) error
}

func (s *fixture) within(ctx context.Context, fn func(*database.Tx) error) error {
	return s.db.Transaction(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL search_path TO "`+s.schema+`", pg_temp`); err != nil {
			return err
		}
		return fn(tx)
	})
}
func prepare(t *testing.T) *fixture {
	t.Helper()
	s := &fixture{db: pgtest.Open(t), clock: testkit.NewClock(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))}
	s.schema = pgtest.Namespace(t, s.db)
	s.namespace = keyspace.Namespace{Application: "foundry-recovery-tests", Environment: "test"}
	if _, err := migrate.New(challengepg.Migrations()...); err != nil {
		t.Fatal(err)
	}
	config := password.DefaultConfig()
	config.Parameters = password.Parameters{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}
	var err error
	s.hasher, err = password.New(config)
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.hasher.Hash(t.Context(), plain(t, "old long password"))
	if err != nil {
		t.Fatal(err)
	}
	err = s.within(t.Context(), func(tx *database.Tx) error {
		for _, definition := range challengepg.Migrations() {
			for _, sql := range definition.SQL {
				if _, err := tx.Exec(t.Context(), sql); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(t.Context(), `CREATE TABLE recovery_members(id uuid PRIMARY KEY,email text NOT NULL,email_revision uuid NOT NULL,password text NOT NULL,email_verified boolean NOT NULL,enabled boolean NOT NULL)`); err != nil {
			return err
		}
		s.member, err = orm.Insert(t.Context(), tx, recovering.MemberRecords.Table, orm.Set(recovering.MemberRecords.Email, "member@example.test"), orm.Set(recovering.MemberRecords.Password, old), orm.Set(recovering.MemberRecords.EmailVerified, false), orm.Set(recovering.MemberRecords.Enabled, true))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := challengepg.New(s.db, challengepg.Config{Schema: s.schema, Clock: s.clock})
	if err != nil {
		t.Fatal(err)
	}
	store, err := challenge.NewStore(backend, challenge.DefaultConfig(s.namespace))
	if err != nil {
		t.Fatal(err)
	}
	// Test schemas use a scoped provider lookup so ordinary guards can resolve
	// current models. Recovery itself continues using the supplied tx lock.
	provider := auth.DefineProvider("recovery.members", recovering.MemberIdentity.ReferenceOf(recovering.Member{}), func(ctx context.Context, id model.ID[recovering.Member]) (value.Optional[recovering.Member], error) {
		var found value.Optional[recovering.Member]
		err := s.within(ctx, func(tx *database.Tx) error {
			var err error
			found, err = orm.Find(ctx, tx, recovering.MemberRecords.Table, id)
			return err
		})
		return found, err
	}, func(_ context.Context, member recovering.Member) (bool, error) { return member.Enabled, nil })
	s.provider = provider
	s.reset, err = recovering.NewReset(store, provider, s.hasher, func(ctx context.Context, tx *database.Tx, member recovering.Member) error {
		s.invalidations.Add(1)
		if tx == nil || member.ID != s.member.ID {
			return errors.New("wrong transactional invalidation target")
		}
		// Test spy only: real session/token invalidation integration has separate
		// acceptance requirements. This fixture proves callback/rollback ownership.
		if s.invalidate != nil {
			return s.invalidate(ctx, tx, member)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s.verification, err = recovering.NewVerification(store, provider)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func plain(t *testing.T, raw string) password.Plaintext {
	t.Helper()
	p, err := password.NewPlaintext(secret.New(raw))
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func current(t *testing.T, s *fixture) recovering.Member {
	t.Helper()
	var result recovering.Member
	err := s.within(t.Context(), func(tx *database.Tx) error {
		var err error
		result, err = orm.RequireKey(t.Context(), tx, recovering.MemberRecords.Table, s.member.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func update(t *testing.T, s *fixture, draft []orm.Assignment[recovering.Member]) {
	t.Helper()
	if err := s.within(t.Context(), func(tx *database.Tx) error {
		_, err := orm.Update(t.Context(), tx, recovering.MemberRecords.Table.Query(), recovering.MemberRecords.Table.Key(), s.member.ID, draft...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
func issue(t *testing.T, s *fixture) passwordreset.Issued[recovering.Member] {
	t.Helper()
	issued, err := s.reset.Issue(t.Context(), recovering.MemberIdentity.ReferenceOf(s.member))
	if err != nil {
		t.Fatal(err)
	}
	return issued
}
func TestResetAndVerificationOwnPurposeAndCurrentModel(t *testing.T) {
	s := prepare(t)
	first := issue(t, s)
	second := issue(t, s)
	next := plain(t, "new long password")
	if _, err := s.reset.Complete(t.Context(), first.Token(), next); !errors.Is(err, auth.Unauthenticated) {
		t.Fatal("replaced reset token accepted", err)
	}
	verify, err := s.verification.Issue(t.Context(), recovering.MemberIdentity.ReferenceOf(s.member))
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately reparse at the erased transport boundary: stored purpose still
	// rejects crossing even when a caller explicitly reconstructs a typed token.
	wrong, err := passwordreset.ParseToken[recovering.Member](verify.Token().Secret())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.reset.Complete(t.Context(), wrong, next); !errors.Is(err, auth.Unauthenticated) {
		t.Fatal("verification credential reset password", err)
	}
	changed, err := s.reset.Complete(t.Context(), second.Token(), next)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Password == s.member.Password || s.invalidations.Load() != 1 {
		t.Fatal("reset omitted password/invalidation")
	}
	if ok, err := s.hasher.Check(t.Context(), next, current(t, s).Password); err != nil || !ok {
		t.Fatal("password not stored", err)
	}
	if _, err := s.reset.Complete(t.Context(), second.Token(), next); !errors.Is(err, auth.Unauthenticated) {
		t.Fatal("reset token reused", err)
	}
	verified, err := s.verification.Complete(t.Context(), verify.Token())
	if err != nil || !verified.EmailVerified {
		t.Fatal("email verification failed after independent password change", err)
	}
	if _, err := s.verification.Complete(t.Context(), verify.Token()); !errors.Is(err, auth.Unauthenticated) {
		t.Fatal("verification reused", err)
	}
	if _, err := s.verification.Issue(t.Context(), recovering.MemberIdentity.ReferenceOf(s.member)); !errors.Is(err, auth.Unauthenticated) {
		t.Fatal("verified email issued another link", err)
	}
}
func TestResetFailureRollsBackPasswordAndLeavesLinkUsable(t *testing.T) {
	for _, failure := range []string{"error", "panic", "goexit", "cancel", "expiry"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			s := prepare(t)
			issued := issue(t, s)
			next := plain(t, "replacement password")
			cause := errors.New("invalidation failure")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s.invalidate = func(context.Context, *database.Tx, recovering.Member) error {
				switch failure {
				case "error":
					return cause
				case "panic":
					panic("private recovery details")
				case "goexit":
					runtime.Goexit()
				case "cancel":
					cancel()
				case "expiry":
					s.clock.Advance(passwordreset.DefaultLifetime)
				}
				return nil
			}
			result, err := s.reset.Complete(ctx, issued.Token(), next)
			if err == nil || !result.ID.IsZero() {
				t.Fatal("failure published result")
			}
			if failure == "error" && !errors.Is(err, cause) {
				t.Fatal("error identity lost", err)
			}
			if current(t, s).Password != s.member.Password {
				t.Fatal("failed reset committed password")
			}
			s.invalidate = nil
			if failure == "expiry" {
				if _, err := s.reset.Complete(t.Context(), issued.Token(), next); !errors.Is(err, auth.Unauthenticated) {
					t.Fatal("expired token accepted", err)
				}
				if count, err := s.reset.Prune(t.Context(), 1); err != nil || count != 1 {
					t.Fatal("expired token not retained for pruning", err)
				}
			} else {
				if _, err := s.reset.Complete(t.Context(), issued.Token(), next); err != nil {
					t.Fatal("rollback consumed token", err)
				}
			}
		})
	}
}
func TestRecoveryRejectsChangedEmailPasswordAndDisabledModels(t *testing.T) {
	for _, change := range []string{"email", "password", "disabled"} {
		t.Run(change, func(t *testing.T) {
			s := prepare(t)
			reset := issue(t, s)
			verification, err := s.verification.Issue(t.Context(), recovering.MemberIdentity.ReferenceOf(s.member))
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "email":
				update(t, s, []orm.Assignment[recovering.Member]{orm.Set(recovering.MemberRecords.Email, "changed@example.test")})
			case "password":
				hash, err := s.hasher.Hash(t.Context(), plain(t, "other long password"))
				if err != nil {
					t.Fatal(err)
				}
				update(t, s, []orm.Assignment[recovering.Member]{orm.Set(recovering.MemberRecords.Password, hash)})
			case "disabled":
				update(t, s, []orm.Assignment[recovering.Member]{orm.Set(recovering.MemberRecords.Enabled, false)})
			}
			if _, err := s.reset.Complete(t.Context(), reset.Token(), plain(t, "new long password")); !errors.Is(err, auth.Unauthenticated) {
				t.Fatal("stale reset accepted", err)
			}
			if change != "password" {
				if _, err := s.verification.Complete(t.Context(), verification.Token()); !errors.Is(err, auth.Unauthenticated) {
					t.Fatal("stale verification accepted", err)
				}
			}
			if s.invalidations.Load() != 0 {
				t.Fatal("invalid link reached invalidation")
			}
		})
	}
}
func TestConcurrentResetHasOneConsumer(t *testing.T) {
	s := prepare(t)
	issued := issue(t, s)
	next := plain(t, "new long password")
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() { <-start; _, err := s.reset.Complete(t.Context(), issued.Token(), next); results <- err }()
	}
	close(start)
	success, denied := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else if errors.Is(err, auth.Unauthenticated) {
			denied++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || denied != 1 || s.invalidations.Load() != 1 {
		t.Fatal("single use failed", success, denied, s.invalidations.Load())
	}
}
func TestRevocationAndPruningSeparatePurposeAndBoundWork(t *testing.T) {
	s := prepare(t)
	reset := issue(t, s)
	verify, err := s.verification.Issue(t.Context(), recovering.MemberIdentity.ReferenceOf(s.member))
	if err != nil {
		t.Fatal(err)
	}
	if removed, err := s.reset.Revoke(t.Context(), recovering.MemberIdentity.ReferenceOf(s.member)); err != nil || !removed {
		t.Fatal("revoke", err)
	}
	if _, err := s.reset.Complete(t.Context(), reset.Token(), plain(t, "new long password")); !errors.Is(err, auth.Unauthenticated) {
		t.Fatal("revoked link accepted", err)
	}
	if _, err := s.verification.Complete(t.Context(), verify.Token()); err != nil {
		t.Fatal("reset revoke affected verification", err)
	}
	update(t, s, []orm.Assignment[recovering.Member]{orm.Set(recovering.MemberRecords.EmailVerified, false)})
	_ = issue(t, s)
	if _, err := s.verification.Issue(t.Context(), recovering.MemberIdentity.ReferenceOf(s.member)); err != nil {
		t.Fatal(err)
	}
	s.clock.Advance(passwordreset.DefaultLifetime)
	if count, err := s.reset.Prune(t.Context(), 1); err != nil || count != 1 {
		t.Fatal("reset prune", err)
	}
	if count, err := s.verification.Prune(t.Context(), 1); err != nil || count != 0 {
		t.Fatal("live verification pruned", err)
	}
	s.clock.Advance(emailverification.DefaultLifetime)
	if count, err := s.verification.Prune(t.Context(), 1); err != nil || count != 1 {
		t.Fatal("verification prune", err)
	}
}

func TestAfterCommitFailureRetainsCommittedRecoveryOutcome(t *testing.T) {
	s := prepare(t)
	issued := issue(t, s)
	next := plain(t, "new long password")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cause := errors.New("after commit failed")
	s.invalidate = func(_ context.Context, tx *database.Tx, _ recovering.Member) error {
		return tx.AfterCommit(func(context.Context) error { cancel(); return cause })
	}
	result, err := s.reset.Complete(ctx, issued.Token(), next)
	var databaseError *database.Error
	if err == nil || result.ID != s.member.ID || !errors.Is(err, cause) || !errors.Is(err, context.Canceled) || !errors.As(err, &databaseError) || databaseError.Outcome() != database.Committed {
		t.Fatal("lost committed outcome", err)
	}
	if current(t, s).Password == s.member.Password {
		t.Fatal("committed password was lost")
	}
	if _, err := s.reset.Complete(t.Context(), issued.Token(), next); !errors.Is(err, auth.Unauthenticated) {
		t.Fatal("committed token consumed twice", err)
	}
}

// lateBackend makes every committed consumption report an after-commit failure
// and calls committed first.
type lateBackend struct {
	*challengepg.Backend
	cause     error
	committed func()
}

func (b lateBackend) Consume(ctx context.Context, address challenge.Address, hash challenge.Digest, apply func(context.Context, *database.Tx, challenge.Record) error) (value.Optional[challenge.Record], error) {
	return b.Backend.Consume(ctx, address, hash, func(ctx context.Context, tx *database.Tx, record challenge.Record) error {
		if err := apply(ctx, tx, record); err != nil {
			return err
		}
		return tx.AfterCommit(func(context.Context) error { b.committed(); return b.cause })
	})
}

// A reset or verification whose commit is confirmed by a late error still
// returns the model, clears the lockout and reports its event, also when the
// client disconnects during the commit.
func TestConfirmedCommitErrorStillCompletesRecovery(t *testing.T) {
	s := prepare(t)
	cause := errors.New("after commit failed")
	backend, err := challengepg.New(s.db, challengepg.Config{Schema: s.schema, Clock: s.clock})
	if err != nil {
		t.Fatal(err)
	}
	request, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	store, err := challenge.NewStore(lateBackend{Backend: backend, cause: cause, committed: disconnect}, challenge.DefaultConfig(s.namespace))
	if err != nil {
		t.Fatal(err)
	}
	memory, err := lockoutmemory.New(16, s.clock)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := lockout.NewStore(memory, lockout.DefaultConfig(s.namespace))
	if err != nil {
		t.Fatal(err)
	}
	throttle, err := lockout.Define("recovery.logins", keyspace.StringKeys[string](), lockout.Policy{MaxFailures: 1, Window: time.Minute, LockFor: time.Minute}).Bind(attempts)
	if err != nil {
		t.Fatal(err)
	}
	var events []auth.EventKind
	observe := func(_ context.Context, event auth.Event) { events = append(events, event.Kind) }
	reset, err := recovering.NewReset(store, s.provider, s.hasher, func(context.Context, *database.Tx, recovering.Member) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	reset, err = passwordreset.WithLockout(reset, throttle, func(m recovering.Member) string { return m.Email })
	if err != nil {
		t.Fatal(err)
	}
	reset, err = reset.WithObserver(observe)
	if err != nil {
		t.Fatal(err)
	}
	verification, err := recovering.NewVerification(store, s.provider)
	if err != nil {
		t.Fatal(err)
	}
	verification, err = verification.WithObserver(observe)
	if err != nil {
		t.Fatal(err)
	}
	accept := func(context.Context) (bool, error) { return true, nil }
	_, _ = throttle.Run(t.Context(), s.member.Email, func(context.Context) (bool, error) { return false, nil })
	if _, err := throttle.Run(t.Context(), s.member.Email, accept); !errors.Is(err, lockout.Locked) {
		t.Fatal("account was not locked", err)
	}

	issued, err := reset.Issue(t.Context(), recovering.MemberIdentity.ReferenceOf(s.member))
	if err != nil {
		t.Fatal(err)
	}
	changed, err := reset.Complete(request, issued.Token(), plain(t, "new long password"))
	if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) || changed.ID != s.member.ID || changed.Password == s.member.Password {
		t.Fatal("committed reset lost its model", err)
	}
	if matched, err := throttle.Run(t.Context(), s.member.Email, accept); err != nil || !matched {
		t.Fatal("committed reset kept the lockout", err)
	}

	verify, err := verification.Issue(t.Context(), recovering.MemberIdentity.ReferenceOf(s.member))
	if err != nil {
		t.Fatal(err)
	}
	verified, err := verification.Complete(t.Context(), verify.Token())
	if !errors.Is(err, database.AfterCommitFailed) || verified.ID != s.member.ID || !verified.EmailVerified {
		t.Fatal("committed verification lost its model", err)
	}
	if len(events) != 2 || events[0] != auth.EventPasswordReset || events[1] != auth.EventVerified {
		t.Fatal("committed recovery was not reported", events)
	}
}
