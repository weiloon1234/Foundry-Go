package postgres_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/auth/session"
	sessionpg "github.com/weiloon1234/Foundry-Go/auth/session/postgres"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	databasepg "github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/internal/sessionstore"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/testkit"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

func prepareObserved(t *testing.T, declarations ...lifecycle.Declaration) *setup {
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
	clock := testkit.NewClock(time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC))
	pgConfig := sessionpg.DefaultConfig()
	pgConfig.Schema = schema
	pgConfig.Clock = clock
	backend, err := sessionpg.New(db, pgConfig)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrate.New(sessionpg.Migrations()...); err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		for _, definition := range sessionpg.Migrations() {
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
	s := &setup{backend: backend, clock: clock, db: db, schema: schema}
	s.enabled.Store(true)
	s.config = session.DefaultConfig(keyspace.Namespace{Application: "foundry-session-tests", Environment: "test"})
	s.config.Regular = session.Lifetime{Idle: 10 * time.Minute, Absolute: 20 * time.Minute, Sliding: true}
	s.config.Remembered = session.Lifetime{Idle: 30 * time.Minute, Absolute: 40 * time.Minute, Sliding: true}
	s.config.Pending = session.Lifetime{Idle: time.Minute, Absolute: time.Minute}
	s.config.MaxPerSubject = 2
	s.store, err = session.NewStore(backend, s.config)
	if err != nil {
		t.Fatal(err)
	}
	s.provider = auth.DefineProvider("members", (member{}).reference(), func(_ context.Context, id int64) (value.Optional[member], error) {
		s.loads.Add(1)
		return value.Set(member{ID: id, Enabled: s.enabled.Load()}), nil
	}, func(_ context.Context, m member) (bool, error) { return m.Enabled, nil })
	s.sessions, err = session.New(s.store, "members.web", s.provider, "web.session")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func rejectSessionDelete(t *testing.T, s *setup) {
	t.Helper()
	// Objects of this test's own schema only; the schema is removed after a passing test.
	if err := s.db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+s.schema+`"`); err != nil {
			return err
		}
		for _, statement := range []string{
			`CREATE FUNCTION reject_session_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'session delete rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_session_delete AFTER DELETE ON foundry_sessions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_session_delete()`,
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

func sessionDeleteObserver(t *testing.T, failing *atomic.Bool, cause error) lifecycle.Declaration {
	t.Helper()
	decl, err := orm.NewObserver[sessionstore.Entry]("session.test.delete_after_commit").Declare(func() orm.Hooks[sessionstore.Entry] {
		return orm.Hooks[sessionstore.Entry]{AfterCommit: func(_ context.Context, op lifecycle.Operation, _ orm.Changes[sessionstore.Entry]) error {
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

func sessionSubjectAfterCommitObserver(t *testing.T, failing *atomic.Bool, cause error) lifecycle.Declaration {
	t.Helper()
	decl, err := orm.NewRetrievalObserver[sessionstore.Subject]("session.test.subject_after_commit").Declare(func() orm.RetrievalHooks[sessionstore.Subject] {
		return orm.RetrievalHooks[sessionstore.Subject]{Retrieved: func(_ context.Context, ex database.Executor, _ sessionstore.Subject) error {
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

// Session revocation flags, counts and logout events must agree with the outer
// commit outcome: reported beside a late error when the commit is confirmed,
// and zeroed with no event when the commit is rejected.
func TestSessionRevocationsMatchCommitOutcome(t *testing.T) {
	cases := []struct {
		name              string
		subjectObserver   bool
		seedCount         int
		wantCommitted     uint64
		wantEvent         auth.EventKind
		wantEventCount    uint64
		wantRemainingGood int
		run               func(t *testing.T, s *setup, observed *session.Sessions[member, int64], issued []session.Issued[member, int64], arm func()) (uint64, error)
	}{
		{
			name:              "Revoke via Logout",
			seedCount:         1,
			wantCommitted:     1,
			wantEvent:         auth.EventLogout,
			wantRemainingGood: 0,
			run: func(t *testing.T, _ *setup, observed *session.Sessions[member, int64], issued []session.Issued[member, int64], arm func()) (uint64, error) {
				req := scoped(t, observed, issued[0].Secret())
				arm()
				removed, err := observed.Logout(req, issued[0].Secret())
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
			run: func(t *testing.T, s *setup, _ *session.Sessions[member, int64], issued []session.Issued[member, int64], arm func()) (uint64, error) {
				arm()
				removed, err := s.sessions.RevokeID(t.Context(), member{ID: 7}.reference(), issued[0].Info().ID())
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
			run: func(t *testing.T, _ *setup, observed *session.Sessions[member, int64], issued []session.Issued[member, int64], arm func()) (uint64, error) {
				req := scoped(t, observed, issued[0].Secret())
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
			run: func(t *testing.T, _ *setup, observed *session.Sessions[member, int64], issued []session.Issued[member, int64], arm func()) (uint64, error) {
				req := scoped(t, observed, issued[0].Secret())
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
			run: func(t *testing.T, s *setup, _ *session.Sessions[member, int64], _ []session.Issued[member, int64], arm func()) (uint64, error) {
				arm()
				return s.sessions.RevokeAll(t.Context(), member{ID: 7}.reference())
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/committed then after-commit failure", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			cause := errors.New("session revocation after-commit failure")
			var decl lifecycle.Declaration
			if tc.subjectObserver {
				decl = sessionSubjectAfterCommitObserver(t, &failing, cause)
			} else {
				decl = sessionDeleteObserver(t, &failing, cause)
			}
			s := prepareObserved(t, decl)
			issued := make([]session.Issued[member, int64], tc.seedCount)
			for i := range tc.seedCount {
				issued[i] = issue(t, s.sessions, 7, auth.Authenticated, false)
			}
			var events []auth.Event
			observed, err := s.sessions.WithObserver(func(_ context.Context, event auth.Event) { events = append(events, event) })
			if err != nil {
				t.Fatal(err)
			}

			got, err := tc.run(t, s, observed, issued, func() { failing.Store(true) })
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
			}
			if rows := stored(t, s); len(rows) != tc.wantRemainingGood {
				t.Fatalf("stored rows after confirmed commit = %d, want %d", len(rows), tc.wantRemainingGood)
			}
		})

		t.Run(tc.name+"/rolled back at commit", func(t *testing.T) {
			t.Parallel()
			s := prepareObserved(t)
			issued := make([]session.Issued[member, int64], tc.seedCount)
			for i := range tc.seedCount {
				issued[i] = issue(t, s.sessions, 7, auth.Authenticated, false)
			}
			var events []auth.Event
			observed, err := s.sessions.WithObserver(func(_ context.Context, event auth.Event) { events = append(events, event) })
			if err != nil {
				t.Fatal(err)
			}
			rejectSessionDelete(t, s)

			got, err := tc.run(t, s, observed, issued, func() {})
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
			if rows := stored(t, s); len(rows) != tc.seedCount {
				t.Fatalf("stored rows after rolled-back delete = %d, want %d", len(rows), tc.seedCount)
			}
		})
	}
}
