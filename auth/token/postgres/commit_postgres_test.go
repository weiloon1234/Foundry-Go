package postgres_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/token"
	tokenpg "github.com/weiloon1234/Foundry-Go/auth/token/postgres"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	dbpg "github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/internal/tokenstore"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/secret"
	"github.com/weiloon1234/Foundry-Go/testkit"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

func prepareObserved(t *testing.T, declarations ...lifecycle.Declaration) *setup {
	t.Helper()
	scope := pgtest.Isolate(t)
	config := scope.Config()
	adapter, err := dbpg.New(config)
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
	s := &setup{db: db, schema: scope.Schema(), clock: testkit.NewClock(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))}
	s.enabled.Store(true)
	pgConfig := tokenpg.DefaultConfig()
	pgConfig.Schema = s.schema
	pgConfig.Clock = s.clock
	s.backend, err = tokenpg.New(s.db, pgConfig)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate.New(tokenpg.Migrations()...); err != nil {
		t.Fatal(err)
	}
	within(t, s, func(tx *database.Tx) error {
		for _, definition := range tokenpg.Migrations() {
			for _, sql := range definition.SQL {
				if _, err := tx.Exec(t.Context(), sql); err != nil {
					return err
				}
			}
		}
		return nil
	})
	s.config = token.DefaultConfig(keyspace.Namespace{Application: "foundry-token-tests", Environment: "test"})
	s.config.Personal = token.Lifetime{Access: 20 * time.Minute, Absolute: 20 * time.Minute}
	s.config.Renewable = token.Lifetime{Access: 2 * time.Minute, RefreshIdle: 10 * time.Minute, Absolute: 30 * time.Minute}
	s.config.MaxPerSubject = 2
	s.config.MaxRotations = 3
	s.store, err = token.NewStore(s.backend, s.config)
	if err != nil {
		t.Fatal(err)
	}
	s.provider = auth.DefineProvider("members", member{}.reference(), func(_ context.Context, id int64) (value.Optional[member], error) {
		s.loads.Add(1)
		return value.Set(member{ID: id, Enabled: s.enabled.Load()}), nil
	}, func(_ context.Context, m member) (bool, error) { return m.Enabled, nil })
	s.grants, err = auth.NewAccessScopes(auth.DefineAccessScope[member]("orders.read"))
	if err != nil {
		t.Fatal(err)
	}
	s.tokens, err = token.New(s.store, "members.api", s.provider, "api.bearer", s.grants)
	if err != nil {
		t.Fatal(err)
	}
	s.registry, err = auth.NewRegistry(auth.DefaultConfig(), s.tokens.Guard().Registration())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func rejectTokenFamilyDelete(t *testing.T, s *setup) {
	t.Helper()
	// Objects of this test's own schema only; the schema is removed after a passing test.
	within(t, s, func(tx *database.Tx) error {
		for _, statement := range []string{
			`CREATE FUNCTION reject_token_family_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'token family delete rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_token_family_delete AFTER DELETE ON foundry_token_families DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_token_family_delete()`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	})
}

func tokenFamilyCount(t *testing.T, s *setup) int64 {
	t.Helper()
	var count int64
	within(t, s, func(tx *database.Tx) error {
		return database.ScanOne(t.Context(), tx, `SELECT count(*) FROM foundry_token_families`, nil, &count)
	})
	return count
}

func tokenFamilyDeleteObserver(t *testing.T, failing *atomic.Bool, cause error) lifecycle.Declaration {
	t.Helper()
	decl, err := orm.NewObserver[tokenstore.Family]("token.test.delete_after_commit").Declare(func() orm.Hooks[tokenstore.Family] {
		return orm.Hooks[tokenstore.Family]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[tokenstore.Family]) error {
			if op == lifecycle.Delete && failing.Load() {
				return cause
			}
			return nil
		}}
	})
	if err != nil {
		t.Fatal(err)
	}
	return decl
}

func tokenSubjectAfterCommitObserver(t *testing.T, failing *atomic.Bool, cause error) lifecycle.Declaration {
	t.Helper()
	decl, err := orm.NewRetrievalObserver[tokenstore.Subject]("token.test.subject_after_commit").Declare(func() orm.RetrievalHooks[tokenstore.Subject] {
		return orm.RetrievalHooks[tokenstore.Subject]{Retrieved: func(_ context.Context, ex database.Executor, _ tokenstore.Subject) error {
			if tx, ok := ex.(*database.Tx); ok && failing.Load() {
				return tx.AfterCommit(func(context.Context) error { return cause })
			}
			return nil
		}}
	})
	if err != nil {
		t.Fatal(err)
	}
	return decl
}

// Token revocation flags, counts, refresh-logout subject reports and logout
// events must agree with the outer commit outcome: reported beside a late error
// when the commit is confirmed, and zeroed with no event when the commit is
// rejected.
func TestTokenRevocationsMatchCommitOutcome(t *testing.T) {
	subjectID, err := member{ID: 7}.FoundryIdentity()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name              string
		subjectObserver   bool
		seedCount         int
		wantCommitted     uint64
		wantEvent         auth.EventKind
		wantEventCount    uint64
		wantEventSubject  bool
		wantRemainingGood int64
		run               func(t *testing.T, s *setup, observed *token.Tokens[member, int64], issued []token.Issued[member, int64], consumed secret.String, arm func()) (uint64, error)
	}{
		{
			name:              "Revoke via Logout",
			seedCount:         1,
			wantCommitted:     1,
			wantEvent:         auth.EventLogout,
			wantRemainingGood: 0,
			run: func(t *testing.T, s *setup, observed *token.Tokens[member, int64], issued []token.Issued[member, int64], _ secret.String, arm func()) (uint64, error) {
				req := scoped(t, s, observed, issued[0].AccessSecret())
				arm()
				removed, err := observed.Logout(req, issued[0].AccessSecret())
				if removed {
					return 1, err
				}
				return 0, err
			},
		},
		{
			name:              "RevokeRefresh current",
			seedCount:         1,
			wantCommitted:     1,
			wantEvent:         auth.EventLogout,
			wantEventSubject:  true,
			wantRemainingGood: 0,
			run: func(t *testing.T, _ *setup, observed *token.Tokens[member, int64], issued []token.Issued[member, int64], _ secret.String, arm func()) (uint64, error) {
				raw := refreshSecret(t, issued[0])
				arm()
				removed, err := observed.LogoutRefresh(t.Context(), raw)
				if removed {
					return 1, err
				}
				return 0, err
			},
		},
		{
			name:              "RevokeRefresh consumed",
			subjectObserver:   true,
			seedCount:         1,
			wantCommitted:     1,
			wantEvent:         auth.EventLogout,
			wantEventSubject:  true,
			wantRemainingGood: 0,
			run: func(t *testing.T, _ *setup, observed *token.Tokens[member, int64], _ []token.Issued[member, int64], consumed secret.String, arm func()) (uint64, error) {
				arm()
				removed, err := observed.LogoutRefresh(t.Context(), consumed)
				if removed {
					return 1, err
				}
				return 0, err
			},
		},
		{
			name:              "RevokeID",
			seedCount:         1,
			wantCommitted:     1,
			wantRemainingGood: 0,
			run: func(t *testing.T, s *setup, _ *token.Tokens[member, int64], issued []token.Issued[member, int64], _ secret.String, arm func()) (uint64, error) {
				arm()
				removed, err := s.tokens.RevokeID(t.Context(), member{ID: 7}.reference(), issued[0].Info().ID())
				if removed {
					return 1, err
				}
				return 0, err
			},
		},
		{
			name:              "RevokeCurrent",
			seedCount:         1,
			wantCommitted:     1,
			wantEvent:         auth.EventLogout,
			wantRemainingGood: 0,
			run: func(t *testing.T, s *setup, observed *token.Tokens[member, int64], issued []token.Issued[member, int64], _ secret.String, arm func()) (uint64, error) {
				req := scoped(t, s, observed, issued[0].AccessSecret())
				arm()
				removed, err := observed.RevokeCurrent(req)
				if removed {
					return 1, err
				}
				return 0, err
			},
		},
		{
			name:              "RevokeOthers",
			subjectObserver:   true,
			seedCount:         2,
			wantCommitted:     1,
			wantEvent:         auth.EventOtherDevicesLoggedOut,
			wantEventCount:    1,
			wantRemainingGood: 1,
			run: func(t *testing.T, s *setup, observed *token.Tokens[member, int64], issued []token.Issued[member, int64], _ secret.String, arm func()) (uint64, error) {
				req := scoped(t, s, observed, issued[0].AccessSecret())
				arm()
				return observed.RevokeOthers(req)
			},
		},
		{
			name:              "RevokeAll",
			subjectObserver:   true,
			seedCount:         2,
			wantCommitted:     2,
			wantRemainingGood: 0,
			run: func(t *testing.T, s *setup, _ *token.Tokens[member, int64], _ []token.Issued[member, int64], _ secret.String, arm func()) (uint64, error) {
				arm()
				return s.tokens.RevokeAll(t.Context(), member{ID: 7}.reference())
			},
		},
	}

	seed := func(t *testing.T, s *setup, name string, count int) ([]token.Issued[member, int64], secret.String) {
		t.Helper()
		issued := make([]token.Issued[member, int64], count)
		for i := range count {
			issued[i] = issue(t, s, 7, true)
		}
		var consumed secret.String
		if name == "RevokeRefresh consumed" {
			consumed = refreshSecret(t, issued[0])
			second, err := s.tokens.Refresh(t.Context(), consumed)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.tokens.Refresh(t.Context(), refreshSecret(t, second)); err != nil {
				t.Fatal(err)
			}
		}
		return issued, consumed
	}

	for _, tc := range cases {
		t.Run(tc.name+"/committed then after-commit failure", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			cause := errors.New("token revocation after-commit failure")
			var decl lifecycle.Declaration
			if tc.subjectObserver {
				decl = tokenSubjectAfterCommitObserver(t, &failing, cause)
			} else {
				decl = tokenFamilyDeleteObserver(t, &failing, cause)
			}
			s := prepareObserved(t, decl)
			issued, consumed := seed(t, s, tc.name, tc.seedCount)
			var events []auth.Event
			observed, err := s.tokens.WithObserver(func(_ context.Context, event auth.Event) { events = append(events, event) })
			if err != nil {
				t.Fatal(err)
			}

			got, err := tc.run(t, s, observed, issued, consumed, func() { failing.Store(true) })
			if !errors.Is(err, database.AfterCommitFailed) || !errors.Is(err, cause) {
				t.Fatalf("error = %v, want committed after-commit failure", err)
			}
			if got != tc.wantCommitted {
				t.Errorf("reported = %d after confirmed commit + late error, want %d", got, tc.wantCommitted)
			}
			if tc.wantEvent != "" {
				if len(events) != 1 || events[0].Kind != tc.wantEvent || events[0].Count != tc.wantEventCount {
					t.Errorf("events = %+v, want 1 event kind=%s count=%d", events, tc.wantEvent, tc.wantEventCount)
				}
				if tc.wantEventSubject && len(events) == 1 {
					if gotSubject, ok := events[0].Subject.Get(); !ok || gotSubject != subjectID {
						t.Errorf("event subject = %v (present=%v), want %v", gotSubject, ok, subjectID)
					}
				}
			}
			if remaining := tokenFamilyCount(t, s); remaining != tc.wantRemainingGood {
				t.Fatalf("families after confirmed commit = %d, want %d", remaining, tc.wantRemainingGood)
			}
		})

		t.Run(tc.name+"/rolled back at commit", func(t *testing.T) {
			t.Parallel()
			s := prepareObserved(t)
			issued, consumed := seed(t, s, tc.name, tc.seedCount)
			var events []auth.Event
			observed, err := s.tokens.WithObserver(func(_ context.Context, event auth.Event) { events = append(events, event) })
			if err != nil {
				t.Fatal(err)
			}
			rejectTokenFamilyDelete(t, s)

			got, err := tc.run(t, s, observed, issued, consumed, func() {})
			var failure *database.Error
			if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
				t.Fatalf("error = %v, want rolled-back commit rejection", err)
			}
			if got != 0 {
				t.Errorf("reported = %d with rolled-back transaction, want 0", got)
			}
			if len(events) != 0 {
				t.Errorf("events = %+v on rolled-back transaction, want none", events)
			}
			if remaining := tokenFamilyCount(t, s); remaining != int64(tc.seedCount) {
				t.Fatalf("families after rolled-back delete = %d, want %d", remaining, tc.seedCount)
			}
		})
	}
}
