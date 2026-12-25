package database_test

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestQueryObserverAndSlowLogReportStatementsWithoutArguments(t *testing.T) {
	var mu sync.Mutex
	var events []database.QueryEvent
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	state := &driverState{}
	state.exec = func(context.Context, string, []driver.NamedValue) (driver.Result, error) {
		time.Sleep(2 * time.Millisecond)
		return driver.RowsAffected(3), nil
	}
	state.query = func(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
		return &resultRows{state: state, columns: []string{"id"}, values: [][]driver.Value{{int64(1)}, {int64(2)}}}, nil
	}
	db, err := database.Open(t.Context(), database.Adapter{Connector: connector{state}}, database.DefaultPoolConfig(),
		database.WithQueryObserver(func(_ context.Context, event database.QueryEvent) {
			mu.Lock()
			defer mu.Unlock()
			events = append(events, event)
		}),
		database.WithSlowQueryLog(logger, time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	if _, err := db.Exec(t.Context(), "UPDATE records SET name = $1", "secret-argument"); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(t.Context(), "SELECT id FROM records WHERE name = $1", "secret-argument")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		_, err := tx.Exec(t.Context(), "DELETE FROM records")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) != 3 || events[0].Operation != "exec" || events[0].Rows != 3 || events[0].Duration < 2*time.Millisecond || events[0].Role != database.PrimaryPool ||
		events[1].Operation != "query" || events[1].Rows != 2 || events[1].Code != "" || events[2].PoolWait != 0 {
		t.Fatalf("unexpected statement events: %+v", events)
	}
	if !strings.Contains(logs.String(), "slow database statement") || !strings.Contains(logs.String(), "statement_fingerprint") ||
		strings.Contains(logs.String(), "secret-argument") || strings.Contains(logs.String(), "UPDATE records") {
		t.Fatal("slow log missing or exposed statement text/arguments", logs.String())
	}
	if !strings.Contains(logs.String(), `"code":""`) || strings.Contains(logs.String(), `"code":"query_failed"`) {
		t.Fatal("successful slow statement was classified as failure", logs.String())
	}
	for _, event := range events {
		if strings.Contains(event.Statement, "secret-argument") {
			t.Fatal("event exposed an argument value")
		}
	}
}

// Rows that a callback leaves open are closed after it. Their slow statement is logged all
// the same, also here, where no frame of an application is on the stack.
func TestSlowStatementOfOpenRowsIsLogged(t *testing.T) {
	leave := func(tx *database.Tx) error { _, err := tx.Query(t.Context(), "SELECT 1"); return err }
	for name, callback := range map[string]func(*database.Tx) error{
		"transaction": leave,
		"savepoint":   func(tx *database.Tx) error { return tx.Savepoint(t.Context(), leave) },
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			db, err := database.Open(t.Context(), database.Adapter{Connector: connector{&driverState{}}}, database.DefaultPoolConfig(),
				database.WithSlowQueryLog(slog.New(slog.NewTextHandler(&logs, nil)), time.Nanosecond))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close(context.Background())
			if err := db.Transaction(t.Context(), callback); err == nil {
				t.Fatal("open rows were accepted")
			}
			if strings.Count(logs.String(), "operation=query") != 1 {
				t.Fatal("the statement of the open rows is not in the log", logs.String())
			}
		})
	}
}

func TestQueryObserverPanicsAndFailuresAreContained(t *testing.T) {
	state := &driverState{}
	failure := errors.New("driver failure")
	state.exec = func(context.Context, string, []driver.NamedValue) (driver.Result, error) { return nil, failure }
	var codes []database.Code
	db, err := database.Open(t.Context(), database.Adapter{Connector: connector{state}, Classify: func(error) database.Detail {
		return database.Detail{Code: database.UniqueViolation, SQLState: "23505"}
	}}, database.DefaultPoolConfig(), database.WithQueryObserver(func(_ context.Context, event database.QueryEvent) {
		codes = append(codes, event.Code)
		panic("observer bug")
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	if _, err := db.Exec(t.Context(), "INSERT"); !errors.Is(err, database.UniqueViolation) {
		t.Fatal("observer panic changed the statement result", err)
	}
	if len(codes) != 1 || codes[0] != database.UniqueViolation {
		t.Fatal("failure classification not observed", codes)
	}
	// Outside a Module no application logger can be bound to a bare threshold.
	if _, err := database.Open(t.Context(), database.Adapter{Connector: connector{state}}, database.DefaultPoolConfig(), database.WithSlowQueryThreshold(time.Second)); !errors.Is(err, fault.Invalid) {
		t.Fatal("slow query threshold without a logger started", err)
	}
	for _, option := range []database.Option{database.WithQueryObserver(nil), database.WithSlowQueryLog(nil, time.Second), database.WithSlowQueryLog(slog.Default(), 0), database.WithSlowQueryThreshold(0)} {
		if _, err := database.Prepare(database.Adapter{Connector: connector{state}}, database.DefaultPoolConfig(), option); !errors.Is(err, fault.Invalid) {
			t.Fatal("invalid instrumentation accepted", err)
		}
	}
}

func TestQueryFailureObserverGoexitReleasesConnection(t *testing.T) {
	state := &driverState{}
	cause := errors.New("query failed")
	state.query = func(context.Context, string, []driver.NamedValue) (driver.Rows, error) { return nil, cause }
	db, err := database.Open(t.Context(), database.Adapter{Connector: connector{state}}, database.DefaultPoolConfig(), database.WithQueryObserver(func(context.Context, database.QueryEvent) { runtime.Goexit() }))
	if err != nil {
		t.Fatal(err)
	}
	returned := make(chan error, 1)
	go func() { _, err := db.Query(t.Context(), "failed query"); returned <- err }()
	select {
	case err := <-returned:
		if !errors.Is(err, cause) {
			t.Fatal("observer changed query failure")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("observer Goexit terminated query caller")
	}
	if db.Stats().Owners != 0 || db.Stats().InUse != 0 {
		t.Fatal("failed query retained its connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := db.Close(ctx); err != nil {
		t.Fatal("query observer stranded shutdown")
	}
}

func TestPoolShutdownWaitsForRunningQueryObserver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := &driverState{}
		state.query = func(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
			return &resultRows{state: state, columns: []string{"id"}, values: [][]driver.Value{{int64(1)}}}, nil
		}
		entered, release := make(chan struct{}), make(chan struct{})
		finish := sync.OnceFunc(func() { close(release) })
		config := database.DefaultPoolConfig()
		db, err := database.Open(t.Context(), database.Adapter{Connector: connector{state}}, config,
			database.WithQueryObserver(func(context.Context, database.QueryEvent) {
				close(entered)
				<-release
			}))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close(context.Background())
		defer finish()
		rows, err := db.Query(t.Context(), "SELECT id")
		if err != nil {
			t.Fatal(err)
		}
		closed := make(chan error, 1)
		go func() { closed <- rows.Close() }()
		<-entered
		expired, cancel := context.WithCancel(t.Context())
		cancel()
		if err := db.Close(expired); err == nil {
			t.Fatal("pool closed while the query observer was still running")
		}
		synctest.Wait()
		select {
		case <-db.Done():
			t.Fatal("pool reported closed while the query observer was still running")
		default:
		}
		finish()
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
		if err := db.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		<-db.Done()
	})
}
