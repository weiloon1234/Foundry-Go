package application

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/database"
)

type statementLogConnector struct{}

func (statementLogConnector) Connect(context.Context) (driver.Conn, error) {
	return statementLogConnection{}, nil
}
func (c statementLogConnector) Driver() driver.Driver { return c }
func (statementLogConnector) Open(string) (driver.Conn, error) {
	return nil, errors.New("test requires explicit connector")
}

type statementLogConnection struct{}

func (statementLogConnection) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (statementLogConnection) Begin() (driver.Tx, error)  { return nil, errors.New("not implemented") }
func (statementLogConnection) Close() error               { return nil }
func (statementLogConnection) Ping(context.Context) error { return nil }
func (statementLogConnection) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(2), nil
}

func TestStatementLogRecordsTextWithoutArguments(t *testing.T) {
	var output bytes.Buffer
	s := DefaultSettings()
	s.Log.Statements.Enabled = true
	observed := 0
	observer, err := prepareStatementLog(s, slog.New(slog.NewJSONHandler(&output, nil)), func(context.Context, database.QueryEvent) { observed++ })
	if err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(t.Context(), database.Adapter{Connector: statementLogConnector{}}, database.DefaultPoolConfig(), database.WithQueryObserver(observer))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), "UPDATE users SET name=$1 WHERE state='literal'", "argument-canary"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), "SELECT "+strings.Repeat("é", maxStatementLogBytes)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{`"msg":"database statement"`, "state='literal'", `"rows":2`, `"outcome":"ok"`, `"sql_truncated":true`} {
		if !strings.Contains(text, expected) {
			t.Fatal("missing", expected, text)
		}
	}
	if strings.Contains(text, "argument-canary") || observed != 2 {
		t.Fatal("arguments logged or observer skipped", observed)
	}
	sql, truncated := boundedStatement("a" + strings.Repeat("é", maxStatementLogBytes))
	if !truncated || len(sql) > maxStatementLogBytes || !utf8.ValidString(sql) {
		t.Fatal("unbounded or split text")
	}
}

func TestStatementLogIsLocalOnly(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := DefaultSettings()
	s.Services.Namespace.Environment = "production"
	if observer, err := prepareStatementLog(s, logger, nil); err != nil || observer != nil {
		t.Fatal("disabled log installed an observer", err)
	}
	s.Log.Statements.Enabled = true
	for _, environment := range []string{"production", "staging", "local", "test"} {
		s.Services.Namespace.Environment = environment
		if _, err := prepareStatementLog(s, logger, nil); err == nil || !strings.Contains(err.Error(), "log.statements.enabled") {
			t.Fatal(environment, err)
		}
	}
	for _, environment := range []string{"development", "testing"} {
		s.Services.Namespace.Environment = environment
		if observer, err := prepareStatementLog(s, logger, nil); err != nil || observer == nil {
			t.Fatal(environment, err)
		}
	}
}

// A migrate or seed database command does not boot the application, so no log
// channel is open; without a supplied logger its statements are then written to
// standard error.
func TestStatementLogWritesToStandardErrorBeforeLogChannelsOpen(t *testing.T) {
	stderr, err := os.Create(filepath.Join(t.TempDir(), "bootstrap.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = stderr
	t.Cleanup(func() {
		os.Stderr = previousStderr
		if err := stderr.Close(); err != nil {
			t.Error(err)
		}
	})
	s := DefaultSettings()
	s.HTTP.Enabled = false
	s.Services.Namespace.Environment = "testing"
	s.Log.Statements.Enabled = true
	app, err := New(s).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	app.queryObserver(t.Context(), database.QueryEvent{Statement: "SELECT 1"})
	written, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), `"msg":"database statement"`) {
		t.Fatal("statement was not logged", string(written))
	}
}
