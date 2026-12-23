package database_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	dbcommand "github.com/weiloon1234/Foundry-Go/database/command"
	"github.com/weiloon1234/Foundry-Go/database/migrate"
	"github.com/weiloon1234/Foundry-Go/fault"
)

// This protocol fixture verifies runner sequencing and failure handling. It is
// deliberately not a PostgreSQL compatibility or durability test.
type migrationServer struct {
	progressTable         bool
	progress              map[migrate.Key]migrate.Progress
	pendingProgressDelete map[int]migrate.Key
	loseStatement         string
	mu                    sync.Mutex
	table                 bool
	locks                 map[int64]int
	history               []migrate.Applied
	inTransaction         map[int]bool
	readSnapshots         map[int]migrationSnapshot
	pending               map[int][]migrate.Applied
	statements            map[int][]string
	committedSQL          []string
	ddl                   []string
	failStatement         string
	failUnlock            bool
	loseCommit            bool
	waitStarted           chan struct{}
	proceed               chan struct{}
	contended             chan struct{}
	startOnce             sync.Once
	contentionOnce        sync.Once
	// lockQueryOutlivesDeadline names a session whose advisory lock query is
	// interrupted by its deadline and fails as a closed connection.
	lockQueryOutlivesDeadline int
	// limits records per-session migration limit statements and their values.
	limits [][]any
}

type migrationSnapshot struct {
	history  []migrate.Applied
	progress map[migrate.Key]migrate.Progress
}

func newMigrationServer() *migrationServer {
	return &migrationServer{progress: make(map[migrate.Key]migrate.Progress), pendingProgressDelete: make(map[int]migrate.Key), locks: make(map[int64]int), inTransaction: make(map[int]bool), readSnapshots: make(map[int]migrationSnapshot), pending: make(map[int][]migrate.Applied), statements: make(map[int][]string)}
}

func (s *migrationServer) state(owner int) *driverState {
	state := &driverState{}
	state.closeHook = func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		for key, holder := range s.locks {
			if holder == owner {
				delete(s.locks, key)
			}
		}
		delete(s.inTransaction, owner)
		delete(s.readSnapshots, owner)
		delete(s.pending, owner)
		delete(s.statements, owner)
		return nil
	}
	state.begin = func(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.inTransaction[owner] {
			return nil, errors.New("nested physical transaction")
		}
		s.inTransaction[owner] = true
		if options.ReadOnly && options.Isolation == driver.IsolationLevel(sql.LevelRepeatableRead) {
			s.readSnapshots[owner] = migrationSnapshot{slices.Clone(s.history), maps.Clone(s.progress)}
		}
		return migrationTransaction{s, owner, state}, nil
	}
	state.exec = func(ctx context.Context, statement string, args []driver.NamedValue) (driver.Result, error) {
		if statement == "WAIT" && s.waitStarted != nil {
			s.startOnce.Do(func() { close(s.waitStarted) })
			select {
			case <-s.proceed:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if statement == s.failStatement {
			s.failStatement = ""
			return nil, errors.New("injected migration statement failure")
		}
		if strings.HasPrefix(statement, "CREATE SCHEMA IF NOT EXISTS") || strings.HasPrefix(statement, "CREATE TABLE IF NOT EXISTS") {
			s.ddl = append(s.ddl, statement)
			if strings.HasPrefix(statement, "CREATE TABLE") {
				if strings.Contains(statement, "_progress_") {
					s.progressTable = true
				} else {
					s.table = true
				}
			}
			return driver.RowsAffected(0), nil
		}
		if strings.HasPrefix(statement, "SELECT pg_catalog.set_config('lock_timeout'") || strings.HasPrefix(statement, "RESET ") {
			values := []any{statement}
			for _, arg := range args {
				values = append(values, arg.Value)
			}
			s.limits = append(s.limits, values)
			return driver.RowsAffected(0), nil
		}
		if strings.HasPrefix(statement, "DELETE FROM") && strings.Contains(statement, "_progress_") {
			if !s.inTransaction[owner] {
				return nil, errors.New("progress finalized outside transaction")
			}
			key := migrate.Key{Origin: migrate.Origin(args[0].Value.(string)), ID: migrate.ID(args[1].Value.(string))}
			if _, ok := s.progress[key]; !ok {
				return driver.RowsAffected(0), nil
			}
			s.pendingProgressDelete[owner] = key
			return driver.RowsAffected(1), nil
		}
		if !s.inTransaction[owner] {
			if !s.progressTable {
				return nil, errors.New("migration SQL executed without transaction")
			}
			s.committedSQL = append(s.committedSQL, statement)
			if statement == s.loseStatement {
				s.loseStatement = ""
				return nil, errors.New("statement response lost after durable effect")
			}
			return driver.RowsAffected(1), nil
		}
		s.statements[owner] = append(s.statements[owner], statement)
		return driver.RowsAffected(1), nil
	}
	state.query = func(ctx context.Context, statement string, args []driver.NamedValue) (driver.Rows, error) {
		if owner == s.lockQueryOutlivesDeadline && strings.Contains(statement, "pg_try_advisory_lock") {
			<-ctx.Done()
			return nil, errors.New("closed")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows := &resultRows{state: state}
		history, progress := s.history, s.progress
		if snapshot, ok := s.readSnapshots[owner]; ok {
			history, progress = snapshot.history, snapshot.progress
		}
		switch {
		case strings.Contains(statement, "pg_try_advisory_lock"):
			key := args[0].Value.(int64)
			available := s.locks[key] == 0 || s.locks[key] == owner
			if available {
				s.locks[key] = owner
			} else if s.contended != nil {
				s.contentionOnce.Do(func() { close(s.contended) })
			}
			rows.values = [][]driver.Value{{available}}
		case strings.Contains(statement, "pg_advisory_unlock"):
			if s.failUnlock {
				return nil, errors.New("injected unlock failure")
			}
			key := args[0].Value.(int64)
			owned := s.locks[key] == owner
			if owned {
				delete(s.locks, key)
			}
			rows.values = [][]driver.Value{{owned}}
		case strings.Contains(statement, "pg_catalog.pg_class"):
			exists := s.table
			if strings.Contains(args[1].Value.(string), "_progress_") {
				exists = s.progressTable
			}
			if exists {
				rows.values = [][]driver.Value{{"r"}}
			}
		case strings.HasPrefix(statement, "SELECT origin,id,version"):
			rows.columns = []string{"origin", "id", "version", "checksum", "batch", "confirmed", "state", "revision", "updated_at"}
			for _, item := range progress {
				rows.values = append(rows.values, []driver.Value{string(item.Key.Origin), string(item.Key.ID), string(item.Version), item.Checksum.String(), item.Batch, int64(item.Confirmed), string(item.State), item.Revision, item.UpdatedAt})
			}
		case strings.HasPrefix(statement, "INSERT INTO") && strings.Contains(statement, "_progress_"):
			checksum, err := migrate.ParseChecksum(args[3].Value.(string))
			if err != nil {
				return nil, err
			}
			item := migrate.Progress{Key: migrate.Key{Origin: migrate.Origin(args[0].Value.(string)), ID: migrate.ID(args[1].Value.(string))}, Version: migrate.Version(args[2].Value.(string)), Checksum: checksum, Batch: args[4].Value.(int64), State: migrate.StepReady, Revision: 1, UpdatedAt: time.Now().UTC()}
			s.progress[item.Key] = item
			rows.values = [][]driver.Value{{item.UpdatedAt}}
		case strings.HasPrefix(statement, "UPDATE") && strings.Contains(statement, "_progress_"):
			key := migrate.Key{Origin: migrate.Origin(args[2].Value.(string)), ID: migrate.ID(args[3].Value.(string))}
			item, ok := s.progress[key]
			if ok && item.Revision == args[6].Value.(int64) && string(item.State) == args[7].Value.(string) {
				item.State = migrate.StepState(args[0].Value.(string))
				item.Confirmed = int(args[1].Value.(int64))
				item.Revision++
				item.UpdatedAt = time.Now().UTC()
				s.progress[key] = item
				rows.values = [][]driver.Value{{item.UpdatedAt}}
			}
		case strings.HasPrefix(statement, "SELECT origin, id, version"):
			rows.columns = []string{"origin", "id", "version", "checksum", "batch", "applied_at"}
			limit := int(args[0].Value.(int64))
			for _, entry := range history[:min(len(history), limit)] {
				rows.values = append(rows.values, []driver.Value{string(entry.Key.Origin), string(entry.Key.ID), string(entry.Version), entry.Checksum.String(), entry.Batch, entry.AppliedAt})
			}
		case strings.HasPrefix(statement, "INSERT INTO"):
			if !s.inTransaction[owner] {
				return nil, errors.New("history insert outside transaction")
			}
			checksum, err := migrate.ParseChecksum(args[3].Value.(string))
			if err != nil {
				return nil, err
			}
			entry := migrate.Applied{Key: migrate.Key{Origin: migrate.Origin(args[0].Value.(string)), ID: migrate.ID(args[1].Value.(string))}, Version: migrate.Version(args[2].Value.(string)), Checksum: checksum, Batch: args[4].Value.(int64), AppliedAt: time.Date(2026, 9, 11, 12, 0, 0, 0, time.UTC)}
			s.pending[owner] = append(s.pending[owner], entry)
			rows.values = [][]driver.Value{{entry.AppliedAt}}
		default:
			return nil, fmt.Errorf("unexpected protocol statement: %s", statement)
		}
		return rows, nil
	}
	return state
}

type migrationTransaction struct {
	server *migrationServer
	owner  int
	state  *driverState
}

func (tx migrationTransaction) Commit() error {
	tx.state.committed.Add(1)
	s := tx.server
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history = append(s.history, s.pending[tx.owner]...)
	if key, ok := s.pendingProgressDelete[tx.owner]; ok {
		delete(s.progress, key)
		delete(s.pendingProgressDelete, tx.owner)
	}
	s.committedSQL = append(s.committedSQL, s.statements[tx.owner]...)
	delete(s.pending, tx.owner)
	delete(s.statements, tx.owner)
	delete(s.inTransaction, tx.owner)
	delete(s.readSnapshots, tx.owner)
	if s.loseCommit {
		s.loseCommit = false
		return errors.New("commit response lost")
	}
	return nil
}
func (tx migrationTransaction) Rollback() error {
	tx.state.rolledBack.Add(1)
	s := tx.server
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pendingProgressDelete, tx.owner)
	delete(s.pending, tx.owner)
	delete(s.statements, tx.owner)
	delete(s.inTransaction, tx.owner)
	delete(s.readSnapshots, tx.owner)
	return nil
}

func migrationDefinitions() []migrate.Definition {
	first := migrate.Key{Origin: "app", ID: "0001_first"}
	return []migrate.Definition{{Key: first, Version: "v1", SQL: []string{"FIRST"}}, {Key: migrate.Key{Origin: "app", ID: "0002_second"}, Version: "v1", SQL: []string{"SECOND"}, Requires: []migrate.Key{first}}}
}

func migrationRunner(t *testing.T, server *migrationServer, owner int, definitions []migrate.Definition, configure func(*migrate.PostgresConfig)) (*migrate.Postgres, *driverState) {
	t.Helper()
	state := server.state(owner)
	db := open(t, state, func(c *database.PoolConfig) { c.MaxOpen = 1; c.MaxIdle = 1 })
	registry, err := migrate.New(definitions...)
	if err != nil {
		t.Fatal(err)
	}
	config := migrate.DefaultPostgresConfig()
	config.LockPollInterval = time.Millisecond
	if configure != nil {
		configure(&config)
	}
	runner, err := migrate.NewPostgres(db, registry, config)
	if err != nil {
		t.Fatal(err)
	}
	return runner, state
}

func TestMigrationStatusIsReadOnlyAndUpAppliesExactlyOnce(t *testing.T) {
	server := newMigrationServer()
	runner, state := migrationRunner(t, server, 1, migrationDefinitions(), nil)
	report, err := runner.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Statuses) != 2 || report.Statuses[0].State != migrate.Pending || len(server.ddl) != 0 || len(server.locks) != 0 {
		t.Fatal("status mutated database")
	}
	result, err := runner.Up(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Batch != 1 || len(result.Applied) != 2 || result.Interrupted != nil || state.committed.Load() != 3 || !reflect.DeepEqual(server.committedSQL, []string{"FIRST", "SECOND"}) || len(server.locks) != 0 {
		t.Fatalf("migration application: %+v", result)
	}
	report, err = runner.Status(t.Context())
	if err != nil || report.Check() != nil || report.Statuses[1].State != migrate.Complete {
		t.Fatal("committed status missing")
	}
	result, err = runner.Up(t.Context())
	if err != nil || result.Batch != 0 || len(result.Applied) != 0 || state.committed.Load() != 4 {
		t.Fatal("applied migration repeated")
	}
}

func TestMigrationFailureRetainsEarlierCommitsAndRetriesOnlyPending(t *testing.T) {
	server := newMigrationServer()
	server.failStatement = "SECOND"
	runner, state := migrationRunner(t, server, 1, migrationDefinitions(), nil)
	result, err := runner.Up(t.Context())
	if err == nil || len(result.Applied) != 1 || result.Interrupted == nil || result.Interrupted.ID != "0002_second" || len(server.history) != 1 || state.rolledBack.Load() != 1 || len(server.locks) != 0 {
		t.Fatalf("partial run: %+v %v", result, err)
	}
	// The failure names the migration and outcome instead of a generic session code.
	if !errors.Is(err, fault.Invalid) || !errors.Is(err, database.QueryFailed) || !strings.Contains(err.Error(), "migration app/0002_second failed and was not committed (query_failed, statement 1)") || strings.Contains(err.Error(), "injected") {
		t.Fatalf("migration failure is not actionable or leaked its cause: %v", err)
	}
	if len(server.limits) != 3 || server.limits[0][1] != "10000" || server.limits[0][2] != "0" || server.limits[1][0] != "RESET lock_timeout" || server.limits[2][0] != "RESET statement_timeout" {
		t.Fatalf("migration session limits were not applied and restored: %v", server.limits)
	}
	result, err = runner.Up(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Batch != 2 || len(result.Applied) != 1 || len(server.history) != 2 || !reflect.DeepEqual(server.committedSQL, []string{"FIRST", "SECOND"}) {
		t.Fatal("resume repeated committed work")
	}
}

func TestMigrationFailureNamesTheStatementAndThePublishedDatabaseCode(t *testing.T) {
	transactional := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "0001_tables"}, Version: "v1", SQL: []string{"FIRST", "SECOND"}}
	online := transactional
	online.Mode = migrate.NonTransactional
	const interrupted = "nontransactional migration interrupted; inspect progress and database state before resuming"
	for _, test := range []struct {
		name       string
		definition migrate.Definition
		state      string
		want       migrate.Failure
		text       string
	}{
		{"published code", transactional, "42P07", migrate.Failure{Statement: 2, Code: database.QueryFailed, SQLState: "42P07", Condition: "duplicate_table"},
			"migration app/0001_tables failed and was not committed (query_failed, SQLSTATE 42P07 duplicate_table, statement 2)"},
		{"code of a trigger", transactional, "HUNT2", migrate.Failure{Statement: 2, Code: database.QueryFailed},
			"migration app/0001_tables failed and was not committed (query_failed, statement 2)"},
		{"no code", transactional, "", migrate.Failure{Statement: 2, Code: database.QueryFailed},
			"migration app/0001_tables failed and was not committed (query_failed, statement 2)"},
		{"nontransactional", online, "42P07", migrate.Failure{Statement: 2, Code: database.QueryFailed, SQLState: "42P07", Condition: "duplicate_table"}, interrupted},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newMigrationServer()
			server.failStatement = "SECOND"
			classify := func(error) database.Detail {
				return database.Detail{Code: database.QueryFailed, SQLState: test.state, StatementRejected: true}
			}
			pool := database.DefaultPoolConfig()
			pool.MaxOpen, pool.MaxIdle = 1, 1
			db, err := database.Open(t.Context(), database.Adapter{Connector: connector{server.state(1)}, Classify: classify}, pool)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close(context.Background())
			registry, err := migrate.New(test.definition)
			if err != nil {
				t.Fatal(err)
			}
			runner, err := migrate.NewPostgres(db, registry, migrate.DefaultPostgresConfig())
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			err = databaseCommand(t, "migrate", "up", "--format", "json").Run(t.Context(), dbcommand.Resources{Migrations: runner}, &output)
			if err == nil || !strings.Contains(err.Error(), test.text) || strings.Contains(err.Error()+output.String(), "HUNT2") {
				t.Fatalf("failure text: %v", err)
			}
			var result migrate.RunResult
			if err := json.Unmarshal(output.Bytes(), &result); err != nil || result.Interrupted == nil || *result.Interrupted != test.definition.Key || result.Failure == nil || *result.Failure != test.want {
				t.Fatalf("failure report: %s %v", output.Bytes(), err)
			}
		})
	}
}

func TestMigrationCommitAmbiguityRetainsUnconfirmedKeyAndReconcilesHistory(t *testing.T) {
	server := newMigrationServer()
	server.loseCommit = true
	runner, state := migrationRunner(t, server, 1, migrationDefinitions(), nil)
	result, err := runner.Up(t.Context())
	if !errors.Is(err, database.CommitUnknown) || len(result.Applied) != 0 || result.Interrupted == nil || len(server.history) != 1 || state.closed.Load() != 1 || len(server.locks) != 0 {
		t.Fatalf("ambiguous commit: %+v %v", result, err)
	}
	if result.Failure == nil || *result.Failure != (migrate.Failure{Code: database.CommitUnknown}) {
		t.Fatalf("a lost commit was blamed on a statement: %+v", result.Failure)
	}
	result, err = runner.Up(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Batch != 2 || len(result.Applied) != 1 || !reflect.DeepEqual(server.committedSQL, []string{"FIRST", "SECOND"}) {
		t.Fatal("uncertain committed migration was blindly repeated")
	}
}

func TestMigrationDriftAndHistoryLimitsPreventFurtherWrites(t *testing.T) {
	server := newMigrationServer()
	runner, _ := migrationRunner(t, server, 1, migrationDefinitions(), nil)
	if _, err := runner.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	changed := migrationDefinitions()
	changed[0].SQL[0] = "CHANGED"
	runner, _ = migrationRunner(t, server, 2, changed, nil)
	report, err := runner.Status(t.Context())
	if err != nil || len(report.Problems) == 0 {
		t.Fatal("status omitted drift")
	}
	if result, err := runner.Up(t.Context()); !errors.Is(err, fault.Conflict) || len(result.Applied) != 0 || len(server.committedSQL) != 2 {
		t.Fatal("drift allowed migration writes")
	} else if relabeled := new(database.Error); errors.As(err, &relabeled) || !strings.HasPrefix(err.Error(), "conflict: migration history has 1 conflict(s)") {
		t.Fatalf("checksum drift was relabeled as a database failure: %v", err)
	}
	limited, _ := migrationRunner(t, server, 3, migrationDefinitions(), func(c *migrate.PostgresConfig) { c.MaxHistory = 1 })
	if _, err := limited.Status(t.Context()); !errors.Is(err, fault.Invalid) {
		t.Fatal("history entry bound ignored")
	}
}

func TestMigrationUnlockFailureDiscardsLockedConnection(t *testing.T) {
	server := newMigrationServer()
	server.failUnlock = true
	runner, state := migrationRunner(t, server, 1, migrationDefinitions(), nil)
	result, err := runner.Up(t.Context())
	if err == nil || len(result.Applied) != 2 || result.Interrupted != nil || state.closed.Load() != 1 || len(server.locks) != 0 {
		t.Fatalf("unlock failure leaked lock or lost committed result: %+v %v", result, err)
	}
}

func TestMigrationConcurrentRunnersSerializeAndReloadHistory(t *testing.T) {
	server := newMigrationServer()
	server.waitStarted = make(chan struct{})
	server.proceed = make(chan struct{})
	server.contended = make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(server.proceed) }) })
	definitions := migrationDefinitions()
	definitions[0].SQL = []string{"WAIT"}
	first, _ := migrationRunner(t, server, 1, definitions, nil)
	second, _ := migrationRunner(t, server, 2, definitions, nil)
	type outcome struct {
		result migrate.RunResult
		err    error
	}
	one, two := make(chan outcome, 1), make(chan outcome, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	go func() { result, err := first.Up(ctx); one <- outcome{result, err} }()
	select {
	case <-server.waitStarted:
	case <-ctx.Done():
		t.Fatal("first runner did not reach migration")
	}
	go func() { result, err := second.Up(ctx); two <- outcome{result, err} }()
	select {
	case <-server.contended:
	case <-ctx.Done():
		t.Fatal("second runner did not contend for lock")
	}
	release.Do(func() { close(server.proceed) })
	a, b := <-one, <-two
	if a.err != nil || b.err != nil || len(a.result.Applied) != 2 || len(b.result.Applied) != 0 || len(server.history) != 2 || len(server.committedSQL) != 2 || len(server.locks) != 0 {
		t.Fatalf("concurrent runs: %+v %+v", a, b)
	}
}

func TestMigrationLockDeadlineDuringLockQueryIsTimeout(t *testing.T) {
	server := newMigrationServer()
	server.lockQueryOutlivesDeadline = 1
	runner, _ := migrationRunner(t, server, 1, migrationDefinitions(), func(c *migrate.PostgresConfig) { c.LockTimeout = 5 * time.Millisecond })
	result, err := runner.Up(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || len(result.Applied) != 0 || len(server.ddl) != 0 {
		t.Fatalf("lock query deadline: %+v %v ddl=%v", result, err, server.ddl)
	}
}

func TestMigrationLockWaitHonorsTimeoutWithoutApplyingSchema(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server := newMigrationServer()
		server.waitStarted = make(chan struct{})
		server.proceed = make(chan struct{})
		server.contended = make(chan struct{})
		var release sync.Once
		t.Cleanup(func() { release.Do(func() { close(server.proceed) }) })
		definitions := migrationDefinitions()
		definitions[0].SQL = []string{"WAIT"}
		first, _ := migrationRunner(t, server, 1, definitions, nil)
		second, _ := migrationRunner(t, server, 2, definitions, func(c *migrate.PostgresConfig) { c.LockTimeout = 5 * time.Millisecond })
		done := make(chan error, 1)
		go func() { _, err := first.Up(t.Context()); done <- err }()
		<-server.waitStarted
		result, err := second.Up(t.Context())
		if !errors.Is(err, context.DeadlineExceeded) || len(result.Applied) != 0 {
			t.Fatalf("lock deadline: %+v %v", result, err)
		}
		release.Do(func() { close(server.proceed) })
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(server.ddl) != 2 {
			t.Fatal("contending runner changed schema before acquiring lock")
		}
	})
}

func TestMigrationConfigurationRejectsIdentifierAliasingAndInjection(t *testing.T) {
	for _, invalid := range []string{"", "schema.table", `name";SELECT 1`, strings.Repeat("x", 64)} {
		config := migrate.DefaultPostgresConfig()
		config.Table = invalid
		if !errors.Is(config.Validate(), fault.Invalid) {
			t.Fatal("unsafe or truncated identifier accepted")
		}
	}
}

func TestMigrationPlanCannotExceedItsOwnHistoryReadLimit(t *testing.T) {
	server := newMigrationServer()
	runner, _ := migrationRunner(t, server, 1, migrationDefinitions(), func(config *migrate.PostgresConfig) { config.MaxHistory = 1 })
	result, err := runner.Up(t.Context())
	if !errors.Is(err, fault.Invalid) || len(result.Applied) != 0 || len(server.history) != 0 || len(server.committedSQL) != 0 {
		t.Fatalf("runner produced history it cannot read: %+v %v", result, err)
	}
}

func TestNonTransactionalLostStatementRequiresExplicitReconciliation(t *testing.T) {
	server := newMigrationServer()
	server.loseStatement = "CONCURRENT_INDEX"
	definition := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "index"}, Version: "v1", Mode: migrate.NonTransactional, SQL: []string{"CONCURRENT_INDEX", "NEXT"}}
	runner, _ := migrationRunner(t, server, 1, []migrate.Definition{definition}, nil)
	result, err := runner.Up(t.Context())
	if !errors.Is(err, migrate.ErrReconciliationRequired) || result.Interrupted == nil || len(server.committedSQL) != 1 {
		t.Fatal("lost statement outcome hidden", result, err)
	}
	report, err := runner.Status(t.Context())
	if err != nil || report.Check() == nil || len(report.Statuses) != 1 || report.Statuses[0].Progress == nil {
		t.Fatal("uncertain checkpoint absent", err)
	}
	interrupted := *report.Statuses[0].Progress
	if interrupted.Confirmed != 0 || interrupted.State == migrate.StepReady {
		t.Fatal(interrupted)
	}
	if _, err := runner.Up(t.Context()); err == nil || len(server.committedSQL) != 1 {
		t.Fatal("uncertain statement automatically replayed")
	}
	ready, err := runner.Reconcile(t.Context(), interrupted, migrate.StatementApplied)
	if err != nil || ready.Confirmed != 1 || ready.State != migrate.StepReady {
		t.Fatal(ready, err)
	}
	if _, err := runner.Reconcile(t.Context(), interrupted, migrate.StatementNotApplied); !errors.Is(err, fault.Conflict) {
		t.Fatal("stale attestation accepted", err)
	}
	result, err = runner.Up(t.Context())
	if err != nil || len(result.Applied) != 1 || !reflect.DeepEqual(server.committedSQL, []string{"CONCURRENT_INDEX", "NEXT"}) || len(server.progress) != 0 {
		t.Fatal("confirmed SQL repeated or finalization lost", result, err)
	}
}
func TestNonTransactionalLostFinalizationDoesNotRepeatEffects(t *testing.T) {
	server := newMigrationServer()
	server.loseCommit = true
	definition := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "index"}, Version: "v1", Mode: migrate.NonTransactional, SQL: []string{"CONCURRENT_INDEX"}}
	runner, _ := migrationRunner(t, server, 1, []migrate.Definition{definition}, nil)
	if _, err := runner.Up(t.Context()); err == nil {
		t.Fatal("lost bookkeeping commit became success")
	}
	report, err := runner.Status(t.Context())
	if err != nil || report.Check() != nil || report.Statuses[0].State != migrate.Complete {
		t.Fatal("durable history not reconciled", err)
	}
	result, err := runner.Up(t.Context())
	if err != nil || len(result.Applied) != 0 || len(server.committedSQL) != 1 {
		t.Fatal("durable statement repeated", err)
	}
}

func TestNonTransactionalProgressRejectsMissingPrerequisiteHistory(t *testing.T) {
	server := newMigrationServer()
	server.loseStatement = "ONLINE"
	first := migrate.Key{Origin: "app", ID: "first"}
	second := migrate.Key{Origin: "app", ID: "second"}
	runner, _ := migrationRunner(t, server, 1, []migrate.Definition{
		{Key: first, Version: "v1", SQL: []string{"FIRST"}},
		{Key: second, Version: "v1", Mode: migrate.NonTransactional, Requires: []migrate.Key{first}, SQL: []string{"ONLINE"}},
	}, nil)
	if _, err := runner.Up(t.Context()); !errors.Is(err, migrate.ErrReconciliationRequired) {
		t.Fatal(err)
	}
	report, err := runner.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	interrupted := *report.Statuses[1].Progress
	// Simulate history loss only in this in-memory protocol fixture.
	server.mu.Lock()
	history := server.history
	server.history = nil
	server.mu.Unlock()
	report, err = runner.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	missing := false
	for _, problem := range report.Problems {
		if problem.Code == migrate.DependencyNotApplied && problem.Key == second {
			missing = true
		}
	}
	if !missing {
		t.Fatal("unfinished migration lost prerequisite validation")
	}
	if _, err := runner.Reconcile(t.Context(), interrupted, migrate.StatementApplied); !errors.Is(err, fault.Conflict) {
		t.Fatal("reconciled inconsistent history", err)
	}
	server.mu.Lock()
	server.history = history
	server.mu.Unlock()
	if _, err := runner.Reconcile(t.Context(), interrupted, migrate.StatementApplied); err != nil {
		t.Fatal(err)
	}
	server.mu.Lock()
	server.history = nil
	server.mu.Unlock()
	if _, err := runner.Up(t.Context()); !errors.Is(err, fault.Conflict) {
		t.Fatal("ready checkpoint reran missing prerequisite", err)
	}
	if !reflect.DeepEqual(server.committedSQL, []string{"FIRST", "ONLINE"}) {
		t.Fatal("history drift repeated effects", server.committedSQL)
	}
}

func TestMigrationSearchPathAppliesToSessionAndIsRestored(t *testing.T) {
	server := newMigrationServer()
	runner, _ := migrationRunner(t, server, 1, migrationDefinitions(), func(c *migrate.PostgresConfig) { c.SearchPath = "tenant_a" })
	if _, err := runner.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(server.limits) != 4 || len(server.limits[0]) != 4 || server.limits[0][3] != `"tenant_a", pg_temp` || server.limits[3][0] != "RESET search_path" {
		t.Fatalf("migration search path was not applied and restored: %v", server.limits)
	}
	for _, invalid := range []string{"tenant-a", `"tenant"`, strings.Repeat("a", 64)} {
		config := migrate.DefaultPostgresConfig()
		config.SearchPath = invalid
		if err := config.Validate(); !errors.Is(err, fault.Invalid) {
			t.Fatalf("invalid search path %q accepted", invalid)
		}
	}
}

func TestDisabledPendingMigrationsDoNotCreateHistoryOrExecuteSQL(t *testing.T) {
	server := newMigrationServer()
	definitions := migrate.FeatureDefinitions(false, migrationDefinitions()...)
	runner, _ := migrationRunner(t, server, 1, definitions, nil)
	result, err := runner.Up(t.Context())
	if err != nil || len(result.Applied) != 0 || len(server.ddl) != 0 || len(server.committedSQL) != 0 {
		t.Fatal("disabled-only target wrote to database", result, err)
	}
	report, err := runner.Status(t.Context())
	if err != nil || report.Check() != nil || len(report.Statuses) != len(definitions) {
		t.Fatal("disabled-only status", report, err)
	}
	for _, status := range report.Statuses {
		if status.State != migrate.PendingDisabled {
			t.Fatal("disabled pending state lost", status)
		}
	}
}

func TestDisabledInterruptedMigrationPreservesReconciliationAndDoesNotResume(t *testing.T) {
	server := newMigrationServer()
	server.loseStatement = "CONCURRENT_INDEX"
	definition := migrate.Definition{Key: migrate.Key{Origin: "foundry.test", ID: "index"}, Version: "v1", Mode: migrate.NonTransactional, SQL: []string{"CONCURRENT_INDEX", "NEXT"}}
	enabled, _ := migrationRunner(t, server, 1, []migrate.Definition{definition}, nil)
	if _, err := enabled.Up(t.Context()); !errors.Is(err, migrate.ErrReconciliationRequired) {
		t.Fatal("interruption missing", err)
	}
	disabled, _ := migrationRunner(t, server, 2, migrate.FeatureDefinitions(false, definition), nil)
	report, err := disabled.Status(t.Context())
	if err != nil || report.Check() == nil || report.Statuses[0].State != migrate.Incomplete || report.Statuses[0].Definition.Availability != migrate.FeatureDisabled {
		t.Fatal("disabled feature hid uncertainty", report, err)
	}
	if _, err := disabled.Up(t.Context()); !errors.Is(err, fault.Conflict) {
		t.Fatal("uncertain disabled history accepted", err)
	}
	if _, err := disabled.Reconcile(t.Context(), *report.Statuses[0].Progress, migrate.StatementApplied); err != nil {
		t.Fatal(err)
	}
	result, err := disabled.Up(t.Context())
	if err != nil || len(result.Applied) != 0 || !reflect.DeepEqual(server.committedSQL, []string{"CONCURRENT_INDEX"}) || len(server.progress) != 1 {
		t.Fatal("disabled feature resumed SQL or lost its checkpoint", result, err)
	}
	result, err = enabled.Up(t.Context())
	if err != nil || len(result.Applied) != 1 || !reflect.DeepEqual(server.committedSQL, []string{"CONCURRENT_INDEX", "NEXT"}) || len(server.progress) != 0 {
		t.Fatal("re-enabled migration did not resume from checkpoint", result, err)
	}
}

func TestDisabledCheckpointDoesNotReuseBatchForUnrelatedMigrations(t *testing.T) {
	server := newMigrationServer()
	server.loseStatement = "CONCURRENT_INDEX"
	feature := migrate.Definition{Key: migrate.Key{Origin: "foundry.test", ID: "001"}, Version: "v1", Mode: migrate.NonTransactional, SQL: []string{"CONCURRENT_INDEX", "NEXT"}}
	runner, _ := migrationRunner(t, server, 1, []migrate.Definition{feature}, nil)
	if _, err := runner.Up(t.Context()); !errors.Is(err, migrate.ErrReconciliationRequired) {
		t.Fatal(err)
	}
	report, err := runner.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Reconcile(t.Context(), *report.Statuses[0].Progress, migrate.StatementApplied); err != nil {
		t.Fatal(err)
	}
	feature.Availability = migrate.FeatureDisabled
	first := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "100"}, Version: "v1", SQL: []string{"FIRST"}, Down: []string{"UNDO_FIRST"}}
	second := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "050"}, Version: "v1", SQL: []string{"SECOND"}, Down: []string{"UNDO_SECOND"}}
	runner, _ = migrationRunner(t, server, 2, []migrate.Definition{feature, first}, nil)
	earlier, err := runner.Up(t.Context())
	if err != nil || len(earlier.Applied) != 1 || earlier.Batch <= report.Statuses[0].Progress.Batch {
		t.Fatal("disabled checkpoint chose the batch", earlier, err)
	}
	runner, _ = migrationRunner(t, server, 3, []migrate.Definition{feature, first, second}, nil)
	later, err := runner.Up(t.Context())
	if err != nil || len(later.Applied) != 1 || later.Batch <= earlier.Batch {
		t.Fatal("later run reused an old batch", later, err)
	}
	feature.Availability = migrate.Available
	runner, _ = migrationRunner(t, server, 4, []migrate.Definition{feature, first, second}, nil)
	if _, err := runner.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	plan, err := runner.RollbackPlan(t.Context(), 1)
	if err != nil || len(plan) != 1 || plan[0].Key != second.Key {
		t.Fatal("rollback picked the older migration", plan, err)
	}
}

// Rollback undoes the newest applied migration first. A checkpoint resumed in
// the same Up as a brand-new migration must not backdate that migration below
// the prerequisite it requires.
func TestResumedCheckpointDoesNotBackdateNewDependentMigration(t *testing.T) {
	server := newMigrationServer()
	server.loseStatement = "CONCURRENT_INDEX"
	feature := migrate.Definition{Key: migrate.Key{Origin: "foundry.test", ID: "001"}, Version: "v1", Mode: migrate.NonTransactional, SQL: []string{"CONCURRENT_INDEX", "NEXT"}}
	runner, _ := migrationRunner(t, server, 1, []migrate.Definition{feature}, nil)
	if _, err := runner.Up(t.Context()); !errors.Is(err, migrate.ErrReconciliationRequired) {
		t.Fatal(err)
	}
	report, err := runner.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Reconcile(t.Context(), *report.Statuses[0].Progress, migrate.StatementApplied); err != nil {
		t.Fatal(err)
	}
	feature.Availability = migrate.FeatureDisabled
	prerequisite := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "100"}, Version: "v1", SQL: []string{"PREREQUISITE"}, Down: []string{"UNDO_PREREQUISITE"}}
	runner, _ = migrationRunner(t, server, 2, []migrate.Definition{feature, prerequisite}, nil)
	earlier, err := runner.Up(t.Context())
	if err != nil || len(earlier.Applied) != 1 || earlier.Batch <= report.Statuses[0].Progress.Batch {
		t.Fatal("disabled checkpoint chose the batch", earlier, err)
	}
	feature.Availability = migrate.Available
	dependent := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "200"}, Version: "v1", SQL: []string{"DEPENDENT"}, Down: []string{"UNDO_DEPENDENT"}, Requires: []migrate.Key{prerequisite.Key}}
	runner, _ = migrationRunner(t, server, 3, []migrate.Definition{feature, prerequisite, dependent}, nil)
	resumed, err := runner.Up(t.Context())
	if err != nil || len(resumed.Applied) != 2 {
		t.Fatal("re-enabled Up did not apply the checkpoint and the new migration", resumed, err)
	}
	if resumed.Batch <= earlier.Batch {
		t.Fatalf("new dependent migration was backdated to batch %d, not after its prerequisite's batch %d", resumed.Batch, earlier.Batch)
	}
	plan, err := runner.RollbackPlan(t.Context(), 1)
	if err != nil || len(plan) != 1 || plan[0].Key != dependent.Key {
		t.Fatal("one-step rollback did not select the newest migration", plan, err)
	}
}

func TestRollbackPlanRespectsDependenciesInLegacyBatches(t *testing.T) {
	checkpoint := migrate.Key{Origin: "foundry.test", ID: "001"}
	prerequisite := migrate.Key{Origin: "app", ID: "100"}
	dependent := migrate.Key{Origin: "app", ID: "200"}
	server := newMigrationServer()
	runner, _ := migrationRunner(t, server, 1, []migrate.Definition{
		{Key: checkpoint, Version: "v1", Mode: migrate.NonTransactional, SQL: []string{"CHECKPOINT"}},
		{Key: prerequisite, Version: "v1", SQL: []string{"PREREQUISITE"}, Down: []string{"UNDO_PREREQUISITE"}},
		{Key: dependent, Version: "v1", Requires: []migrate.Key{prerequisite}, SQL: []string{"DEPENDENT"}, Down: []string{"UNDO_DEPENDENT"}},
	}, nil)
	server.table = true
	for _, entry := range runner.Registry().Entries() {
		batch := int64(1)
		if entry.Key == prerequisite {
			batch = 2
		}
		server.history = append(server.history, migrate.Applied{Key: entry.Key, Version: entry.Version, Checksum: entry.Checksum, Batch: batch, AppliedAt: time.Now().UTC()})
	}
	if _, err := runner.RollbackPlan(t.Context(), 1); !errors.Is(err, fault.Conflict) {
		t.Fatalf("rollback selected a prerequisite alone: %v", err)
	}
	plan, err := runner.RollbackPlan(t.Context(), 2)
	if err != nil || len(plan) != 2 || plan[0].Key != dependent || plan[0].Batch != 1 || plan[1].Key != prerequisite || plan[1].Batch != 2 {
		t.Fatalf("legacy rollback plan: %+v, %v", plan, err)
	}
}

// Audit 4 claim 6: Status reports a definition missing from its registry while the
// migration is unfinished (progress) and after it finished (history). Finalization
// committing between the two reads must not make the definition disappear.
func TestStatusDetectsMissingDefinitionAcrossConcurrentFinalization(t *testing.T) {
	server := newMigrationServer()
	key := migrate.Key{Origin: "app", ID: "index"}
	definition := migrate.Definition{Key: key, Version: "v1", Mode: migrate.NonTransactional, SQL: []string{"FIRST_ONLINE", "SECOND_ONLINE"}}
	other := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "other"}, Version: "v1", SQL: []string{"OTHER"}}
	newer, _ := migrationRunner(t, server, 1, []migrate.Definition{definition}, nil)
	server.failStatement = "SECOND_ONLINE"
	if _, err := newer.Up(t.Context()); err == nil {
		t.Fatal("injected failure did not interrupt the migration")
	}
	if len(server.progress) != 1 || len(server.history) != 0 {
		t.Fatalf("no unfinished checkpoint: progress %v history %v", server.progress, server.history)
	}
	interrupted, err := newer.Status(t.Context())
	if err != nil || len(interrupted.Statuses) != 1 || interrupted.Statuses[0].Progress == nil {
		t.Fatal("checkpoint not reported", err)
	}
	if _, err := newer.Reconcile(t.Context(), *interrupted.Statuses[0].Progress, migrate.StatementNotApplied); err != nil {
		t.Fatal(err)
	}
	older, state := migrationRunner(t, server, 2, []migrate.Definition{other}, nil)
	if report, err := older.Status(t.Context()); err != nil || report.Check() == nil {
		t.Fatal("older registry did not report the checkpointed definition as missing", err)
	}
	reads, finalized := 0, false
	query := state.query
	state.query = func(ctx context.Context, statement string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.HasPrefix(statement, "SELECT origin,id,version") {
			if reads++; reads == 1 && !finalized {
				finalized = true
				if _, err := newer.Up(ctx); err != nil {
					t.Error("finalization failed", err)
				}
			}
		}
		return query(ctx, statement, args)
	}
	report, err := older.Status(t.Context())
	if err != nil || !finalized || len(server.history) != 1 || len(server.progress) != 0 {
		t.Fatal("finalization did not run between the reads", err, finalized, server.history, server.progress)
	}
	if report.Check() == nil {
		t.Fatalf("a definition missing from the registry vanished from Status while its migration finalized: %+v", report)
	}
}
