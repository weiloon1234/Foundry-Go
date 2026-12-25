package http

import (
	"context"
	"database/sql/driver"
	"errors"
	stdhttp "net/http"
	"net/http/httptest"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
)

var errOutage = errors.New("private-connection-lost")

// outageDatabase is a pool whose connections open but fail where a case sets it.
type outageDatabase struct{ connect, statement, commit, rollback error }

func (d *outageDatabase) Connect(context.Context) (driver.Conn, error) {
	return outageConnection{d}, d.connect
}
func (d *outageDatabase) Driver() driver.Driver { return nil }

type outageConnection struct{ *outageDatabase }

func (c outageConnection) Prepare(string) (driver.Stmt, error) { return nil, errOutage }
func (c outageConnection) Close() error                        { return nil }
func (c outageConnection) Begin() (driver.Tx, error)           { return c, nil }
func (c outageConnection) Commit() error                       { return c.commit }
func (c outageConnection) Rollback() error                     { return c.rollback }
func (c outageConnection) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(1), c.statement
}

// chain behaves as the errors of github.com/hashicorp/go-multierror: it answers Is and
// As for its first error and unwraps to the others.
type chain []error

func (c chain) Error() string        { return c[0].Error() }
func (c chain) Is(target error) bool { return errors.Is(c[0], target) }
func (c chain) As(target any) bool   { return errors.As(c[0], target) }
func (c chain) Unwrap() error {
	if len(c) == 1 {
		return nil
	}
	return c[1:]
}

func outageFailure(t *testing.T, state *outageDatabase, use func(*database.DB) error) error {
	t.Helper()
	// The pool opens before the outage and keeps no idle connection.
	connect, config := state.connect, database.DefaultPoolConfig()
	state.connect, config.MaxIdle = nil, 0
	db, err := database.Open(t.Context(), database.Adapter{Connector: state, Classify: func(error) database.Detail {
		return database.Detail{Code: database.Unavailable}
	}}, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	state.connect = connect
	return use(db)
}

func TestDatabaseOutageAnswersUnavailableOnlyWhenNothingWasWritten(t *testing.T) {
	statement := func(db *database.DB) error { _, err := db.Exec(t.Context(), "statement"); return err }
	transaction := func(db *database.DB) error {
		return db.Transaction(t.Context(), func(tx *database.Tx) error { _, err := tx.Exec(t.Context(), "statement"); return err })
	}
	ordinary := outageFailure(t, &outageDatabase{statement: errOutage}, statement)
	unreachable := outageFailure(t, &outageDatabase{connect: errOutage}, statement)
	rolledBack := outageFailure(t, &outageDatabase{statement: errOutage}, transaction)
	lost := outageFailure(t, &outageDatabase{statement: errOutage, rollback: errOutage}, transaction)
	uncertain := outageFailure(t, &outageDatabase{commit: errOutage}, transaction)
	for _, test := range []struct {
		name        string
		err         error
		outcome     database.Outcome
		read, write int
	}{
		{"ordinary operation", ordinary, database.Unspecified, 503, 500},
		{"no connection for an ordinary operation", unreachable, database.NoCommit, 503, 503},
		{"rolled back", rolledBack, database.RolledBack, 503, 503},
		{"connection lost in a transaction", lost, database.NoCommit, 503, 503},
		{"connection lost in a transaction, before a cleanup without one", errors.Join(lost, unreachable), database.NoCommit, 503, 503},
		{"ordinary operation, before a cleanup without a connection", errors.Join(ordinary, unreachable), "", 503, 500},
		{"ordinary operation, after one without a connection", errors.Join(unreachable, ordinary), "", 503, 500},
		{"ordinary operation, first of a chain", chain{ordinary, unreachable}, "", 503, 500},
		{"ordinary operation, last of a chain", chain{unreachable, ordinary}, "", 503, 500},
		{"ordinary operation, hidden in a member of a chain", chain{errors.Join(unreachable, ordinary), errOutage}, "", 503, 500},
		{"rolled back, in a chain, which could hide another failure", chain{rolledBack, unreachable}, "", 503, 500},
		{"uncertain commit", uncertain, database.Unknown, 500, 500},
		{"rolled back beside an uncertain commit", errors.Join(rolledBack, uncertain), "", 500, 500},
		{"declared answer", Conflict.WithCause(rolledBack), "", 409, 409},
		{"other failure", database.NewError("load page", database.QueryFailed), "", 500, 500},
	} {
		var failure *database.Error
		if test.outcome != "" && (!errors.As(test.err, &failure) || failure.Outcome() != test.outcome) {
			t.Fatalf("%s: unexpected failure %v", test.name, test.err)
		}
		for method, want := range map[string]int{stdhttp.MethodGet: test.read, stdhttp.MethodHead: test.read, stdhttp.MethodPost: test.write} {
			response := httptest.NewRecorder()
			if err := WriteError(response, httptest.NewRequest(method, "/pages", nil), test.err); err != nil || response.Code != want {
				t.Errorf("%s, %s: %d, want %d (%v)", test.name, method, response.Code, want, err)
			}
		}
	}
}
