package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/challenge"
	challengepg "github.com/weiloon1234/Foundry-Go/auth/challenge/postgres"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	databasepg "github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/internal/challengestore"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/testkit"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

type commitMember struct{ ID int64 }

func (m commitMember) reference() model.Reference[commitMember, int64] {
	return model.NewReference[commitMember]("challenge_commit_members", m.ID, codec.Signed[int64]())
}
func (m commitMember) FoundryIdentity() (model.Identity, error) { return m.reference().Identity() }

type challengeFixture struct {
	db     *database.DB
	schema string
	clock  *testkit.Clock
	flow   *challenge.Flow[commitMember, int64, challenge.PasswordReset]
}

func openChallengeFixture(t *testing.T, declarations ...lifecycle.Declaration) *challengeFixture {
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
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`", pg_temp`); err != nil {
			return err
		}
		for _, migration := range challengepg.Migrations() {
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
	clock := testkit.NewClock(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))
	backend, err := challengepg.New(db, challengepg.Config{Schema: schema, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	store, err := challenge.NewStore(backend, challenge.DefaultConfig(keyspace.Namespace{Application: "foundry-challenge-tests", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	provider := auth.DefineProvider("members", commitMember{}.reference(), func(_ context.Context, id int64) (value.Optional[commitMember], error) {
		return value.Set(commitMember{ID: id}), nil
	}, func(context.Context, commitMember) (bool, error) { return true, nil })
	flow, err := challenge.New[commitMember, int64, challenge.PasswordReset](store, provider, challenge.Model[commitMember, int64]{
		Lock: func(_ context.Context, _ *database.Tx, id int64) (value.Optional[commitMember], error) {
			return value.Set(commitMember{ID: id}), nil
		},
		Binding: func(m commitMember) (challenge.Binding, error) {
			return challenge.Bind(secret.New(fmt.Sprintf("member-%d@example.test", m.ID)))
		},
	}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return &challengeFixture{db: db, schema: schema, clock: clock, flow: flow}
}

func challengeCount(t *testing.T, f *challengeFixture) int64 {
	t.Helper()
	var count int64
	if err := database.ScanOne(t.Context(), f.db, `SELECT count(*) FROM "`+f.schema+`".foundry_challenges`, nil, &count); err != nil {
		t.Fatal(err)
	}
	return count
}

func rejectChallengeDelete(t *testing.T, f *challengeFixture) {
	t.Helper()
	// Objects of this test's own schema only; the schema is removed after a passing test.
	if err := f.db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+f.schema+`"`); err != nil {
			return err
		}
		for _, statement := range []string{
			`CREATE FUNCTION reject_challenge_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'challenge delete rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_challenge_delete AFTER DELETE ON foundry_challenges DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_challenge_delete()`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Challenge Revoke and Prune must agree with the outer commit outcome: report
// the removal beside a late error when the commit is confirmed, and return
// false/0 when rolled back.
func TestChallengeMaintenanceMatchesCommitOutcome(t *testing.T) {
	cases := []struct {
		name          string
		seedCount     int
		advance       time.Duration
		wantCommitted uint64
		run           func(t *testing.T, f *challengeFixture) (uint64, error)
	}{
		{
			name:          "Revoke",
			seedCount:     1,
			wantCommitted: 1,
			run: func(t *testing.T, f *challengeFixture) (uint64, error) {
				removed, err := f.flow.Revoke(t.Context(), commitMember{ID: 1}.reference())
				if removed {
					return 1, err
				}
				return 0, err
			},
		},
		{
			name:          "Prune",
			seedCount:     2,
			advance:       2 * time.Hour,
			wantCommitted: 2,
			run: func(t *testing.T, f *challengeFixture) (uint64, error) {
				return f.flow.Prune(t.Context(), 10)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/committed then after-commit failure", func(t *testing.T) {
			var failing atomic.Bool
			cause := errors.New("challenge delete after-commit failure")
			decl, err := orm.NewObserver[challengestore.Entry]("challenge.test.delete_after_commit").Declare(func() orm.Hooks[challengestore.Entry] {
				return orm.Hooks[challengestore.Entry]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[challengestore.Entry]) error {
					if op == lifecycle.Delete && failing.Load() {
						return cause
					}
					return nil
				}}
			})
			if err != nil {
				t.Fatal(err)
			}
			f := openChallengeFixture(t, decl)
			for i := range tc.seedCount {
				if _, err := f.flow.Issue(t.Context(), commitMember{ID: int64(i + 1)}.reference()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.advance > 0 {
				f.clock.Advance(tc.advance)
			}

			failing.Store(true)
			got, err := tc.run(t, f)
			if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
				t.Fatalf("error = %v, want committed after-commit failure", err)
			}
			if got != tc.wantCommitted {
				t.Errorf("reported = %d after confirmed commit + late error, want %d", got, tc.wantCommitted)
			}
			if remaining := challengeCount(t, f); remaining != 0 {
				t.Fatalf("challenges after confirmed commit = %d, want 0", remaining)
			}
		})

		t.Run(tc.name+"/rolled back at commit", func(t *testing.T) {
			f := openChallengeFixture(t)
			for i := range tc.seedCount {
				if _, err := f.flow.Issue(t.Context(), commitMember{ID: int64(i + 1)}.reference()); err != nil {
					t.Fatal(err)
				}
			}
			if tc.advance > 0 {
				f.clock.Advance(tc.advance)
			}
			rejectChallengeDelete(t, f)

			got, err := tc.run(t, f)
			var failure *database.Error
			if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
				t.Fatalf("error = %v, want rolled-back commit rejection", err)
			}
			if got != 0 {
				t.Errorf("reported = %d with rolled-back transaction, want 0", got)
			}
			if remaining := challengeCount(t, f); remaining != int64(tc.seedCount) {
				t.Fatalf("challenges after rolled-back delete = %d, want %d", remaining, tc.seedCount)
			}
		})
	}
}
