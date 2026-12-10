package postgres_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	lockoutmemory "github.com/weiloon1234/Foundry-Go/auth/lockout/memory"
	"github.com/weiloon1234/Foundry-Go/auth/mfa"
	mfapg "github.com/weiloon1234/Foundry-Go/auth/mfa/postgres"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	databasepg "github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/encryption"
	"github.com/weiloon1234/Foundry-Go/internal/mfastore"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/temporal"
	"github.com/weiloon1234/Foundry-Go/testkit"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

type pruneMember struct{ ID int64 }

func (m pruneMember) reference() model.Reference[pruneMember, int64] {
	return model.NewReference[pruneMember]("mfa_prune_members", m.ID, codec.Signed[int64]())
}
func (m pruneMember) FoundryIdentity() (model.Identity, error) { return m.reference().Identity() }

type mfaPruneFixture struct {
	db      *database.DB
	schema  string
	clock   *testkit.Clock
	backend *mfapg.Backend
	keys    *encryption.Keyring
	factors *mfa.Factors[pruneMember, int64]
	address mfa.Address
}

func openMFAPruneFixture(t *testing.T, declarations ...lifecycle.Declaration) *mfaPruneFixture {
	t.Helper()
	scope := pgtest.Isolate(t)
	config := scope.Config()
	adapter, err := databasepg.New(config)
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
	if len(declarations) > 0 {
		observers, err := lifecycle.NewObservers(declarations...)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.BindObservers(observers); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	schema := scope.Schema()
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		for _, definition := range mfapg.Migrations() {
			for _, statement := range definition.SQL {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clock := testkit.NewClock(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))
	pgConfig := mfapg.DefaultConfig()
	pgConfig.Schema = schema
	pgConfig.Clock = clock
	backend, err := mfapg.New(db, pgConfig)
	if err != nil {
		t.Fatal(err)
	}
	k := key(t, "mfa_prune_2026")
	keys := ring(t, "mfa_prune_2026", k)
	namespace := keyspace.Namespace{Application: "mfa-prune-tests", Environment: "test"}
	store, err := mfa.NewStore(backend, keys, mfa.DefaultConfig(namespace, "Foundry"))
	if err != nil {
		t.Fatal(err)
	}
	provider := auth.DefineProvider("members", pruneMember{}.reference(), func(_ context.Context, id int64) (value.Optional[pruneMember], error) {
		return value.Set(pruneMember{ID: id}), nil
	}, func(context.Context, pruneMember) (bool, error) { return true, nil })
	memory, err := lockoutmemory.New(16, clock)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := lockout.NewStore(memory, lockout.DefaultConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	throttle, err := lockout.Define("mfa.prune.members", keyspace.SignedKeys[int64](), lockout.DefaultPolicy()).Bind(attempts)
	if err != nil {
		t.Fatal(err)
	}
	factors, err := mfa.New(store, provider, mfa.Model[pruneMember, int64]{
		Lock: func(_ context.Context, _ *database.Tx, id int64) (value.Optional[pruneMember], error) {
			return value.Set(pruneMember{ID: id}), nil
		},
		Enabled:      func(pruneMember) bool { return false },
		SetEnabled:   func(_ context.Context, _ *database.Tx, m pruneMember, _ bool) (pruneMember, error) { return m, nil },
		AccountLabel: func(pruneMember) (string, error) { return "member@example.test", nil },
		CanDisable:   func(context.Context, pruneMember) (bool, error) { return true, nil },
		Invalidate:   func(context.Context, *database.Tx, pruneMember) error { return nil },
	}, throttle)
	if err != nil {
		t.Fatal(err)
	}
	address := mfa.Address{Namespace: namespace, Provider: provider.Name(), Model: provider.ModelName()}
	return &mfaPruneFixture{db: db, schema: schema, clock: clock, backend: backend, keys: keys, factors: factors, address: address}
}

func seedPendingFactors(t *testing.T, f *mfaPruneFixture, count int) {
	t.Helper()
	for i := range count {
		identity, err := (pruneMember{ID: int64(i + 1)}).FoundryIdentity()
		if err != nil {
			t.Fatal(err)
		}
		owner, err := f.address.SubjectKey(identity)
		if err != nil {
			t.Fatal(err)
		}
		generation, err := model.NewIDAt[mfa.Record](time.Now())
		if err != nil {
			t.Fatal(err)
		}
		binding, err := encryption.NewContext("auth.mfa.totp.v1", secret.New(owner+":"+generation.String()))
		if err != nil {
			t.Fatal(err)
		}
		ciphertext, err := f.keys.Encrypt(t.Context(), binding, secret.New("JBSWY3DPEHPK3PXP"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.backend.Within(t.Context(), f.address, identity, func(context.Context, *database.Tx) error { return nil }, func(_ context.Context, _ *database.Tx, _ value.Optional[mfa.Record], now temporal.DateTime) (mfa.Change, error) {
			expiry, err := now.Add(10 * time.Minute)
			if err != nil {
				return mfa.Change{}, err
			}
			return mfa.Replace(mfa.Record{
				ID:           generation,
				Address:      f.address,
				Subject:      identity,
				Ciphertext:   ciphertext,
				CreatedAt:    now,
				PendingUntil: value.Set(expiry),
			}), nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func factorCount(t *testing.T, f *mfaPruneFixture) int64 {
	t.Helper()
	var count int64
	if err := database.ScanOne(t.Context(), f.db, `SELECT count(*) FROM "`+f.schema+`".foundry_mfa_factors`, nil, &count); err != nil {
		t.Fatal(err)
	}
	return count
}

// MFA factor Prune must agree with the outer commit outcome: return the pruned
// count beside a late error when the commit is confirmed, and return 0 when
// rolled back.
func TestMFAPruneMatchesCommitOutcome(t *testing.T) {
	t.Run("committed then after-commit failure", func(t *testing.T) {
		var failing atomic.Bool
		cause := errors.New("mfa prune after-commit failure")
		decl, err := orm.NewObserver[mfastore.Factor]("mfa.test.prune_after_commit").Declare(func() orm.Hooks[mfastore.Factor] {
			return orm.Hooks[mfastore.Factor]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[mfastore.Factor]) error {
				if op == lifecycle.Delete && failing.Load() {
					return cause
				}
				return nil
			}}
		})
		if err != nil {
			t.Fatal(err)
		}
		f := openMFAPruneFixture(t, decl)
		seedPendingFactors(t, f, 2)
		f.clock.Advance(15 * time.Minute)

		failing.Store(true)
		removed, err := f.factors.Prune(t.Context(), 10)
		if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
			t.Fatalf("Prune error = %v, want committed after-commit failure", err)
		}
		if removed != 2 {
			t.Errorf("Prune reported %d after confirmed commit + late error, want 2", removed)
		}
		if remaining := factorCount(t, f); remaining != 0 {
			t.Fatalf("factors after confirmed prune = %d, want 0", remaining)
		}
	})

	t.Run("rolled back at commit", func(t *testing.T) {
		f := openMFAPruneFixture(t)
		seedPendingFactors(t, f, 2)
		f.clock.Advance(15 * time.Minute)
		// Objects of this test's own schema only; the schema is removed after a passing test.
		if err := f.db.Transaction(t.Context(), func(tx *database.Tx) error {
			if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+f.schema+`"`); err != nil {
				return err
			}
			for _, statement := range []string{
				`CREATE FUNCTION reject_mfa_prune() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'mfa prune rejected at commit' USING ERRCODE = '23505'; END $$`,
				`CREATE CONSTRAINT TRIGGER reject_mfa_prune AFTER DELETE ON foundry_mfa_factors DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_mfa_prune()`,
			} {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		removed, err := f.factors.Prune(t.Context(), 10)
		var failure *database.Error
		if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
			t.Fatalf("Prune error = %v, want rolled-back commit rejection", err)
		}
		if removed != 0 {
			t.Errorf("Prune reported %d with rolled-back transaction, want 0", removed)
		}
		if remaining := factorCount(t, f); remaining != 2 {
			t.Fatalf("factors after rolled-back prune = %d, want 2", remaining)
		}
	})
}
