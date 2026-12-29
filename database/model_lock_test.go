package database_test

import orm "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm/rows"
	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestLockedReadsRequireTransactionAndDiscardPartialHydration(t *testing.T) {
	q := orm.Lock(mutationModel())
	if _, err := orm.AllLocked(t.Context(), nil, q); !errors.Is(err, fault.Invalid) {
		t.Fatal("nil lock transaction accepted", err)
	}
	for _, test := range []struct {
		name       string
		values     [][]driver.Value
		closeError error
	}{
		{"codec", [][]driver.Value{{int64(1), "one"}, {"bad", "two"}}, nil},
		{"close", [][]driver.Value{{int64(1), "one"}}, errors.New("close failed")},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := &driverState{}
			state.query = func(_ context.Context, sql string, _ []driver.NamedValue) (driver.Rows, error) {
				if !strings.HasSuffix(sql, " FOR UPDATE") {
					t.Error("read lost row lock", sql)
				}
				return &resultRows{state: state, columns: []string{"id", "name"}, values: test.values, closeError: test.closeError}, nil
			}
			db := open(t, state, nil)
			err := db.Transaction(t.Context(), func(tx *database.Tx) error {
				items, err := orm.AllLocked(t.Context(), tx, q)
				if err == nil || items != nil {
					t.Fatal("failed locked read exposed partial models", err)
				}
				if state.rowsClosed.Load() != 1 || state.rolledBack.Load() != 0 {
					t.Fatal("locked read did not close rows or took over transaction")
				}
				return err
			})
			if err == nil || state.rolledBack.Load() != 1 {
				t.Fatal("caller rollback missing", err)
			}
		})
	}
}

func TestLockedFirstSharesOrderingAndCallerTransaction(t *testing.T) {
	state := mutationDriver([][]driver.Value{{int64(7), "seven"}})
	read := state.query
	state.query = func(ctx context.Context, sql string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(sql, `ORDER BY "records"."id" ASC LIMIT $1 FOR KEY SHARE`) || len(args) != 1 || args[0].Value != int64(1) {
			t.Error("locked First lacks default ordering/limit", sql)
		}
		return read(ctx, sql, args)
	}
	db := open(t, state, nil)
	var escaped *database.Tx
	err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		escaped = tx
		m, err := orm.RequireLocked(t.Context(), tx, orm.ForKeyShare(mutationModel()))
		if err != nil || m.ID != 7 {
			t.Fatal("locked hydration failed", err)
		}
		return nil
	})
	if err != nil || state.committed.Load() != 1 {
		t.Fatal("lock read owns another transaction", err)
	}
	if _, err := orm.AllLocked(t.Context(), escaped, orm.Lock(mutationModel())); !errors.Is(err, database.Closed) {
		t.Fatal("escaped transaction reused", err)
	}
	if _, err := orm.AllLocked(nil, escaped, orm.Lock(mutationModel())); !errors.Is(err, fault.Invalid) {
		t.Fatal("nil context accepted", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := orm.AllLocked(ctx, escaped, orm.Lock(mutationModel())); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled query changed error", err)
	}
	id := mutationFields.Key()
	if _, err := rows.ForUpdate(rows.Read(rows.SelectValue(mutationModel(), id))).All(t.Context(), nil); !errors.Is(err, fault.Invalid) {
		t.Fatal("scalar locked read accepted nil transaction", err)
	}
}

func TestRequireKeyLockedLocksExactlyTheKey(t *testing.T) {
	table := mutationFields.Table
	if _, err := orm.RequireKeyLocked(t.Context(), nil, table, 7); !errors.Is(err, fault.Invalid) {
		t.Fatal("nil lock transaction accepted", err)
	}
	for _, test := range []struct {
		name  string
		found [][]driver.Value
	}{{"found", [][]driver.Value{{int64(7), "seven"}}}, {"missing", nil}} {
		t.Run(test.name, func(t *testing.T) {
			state := mutationDriver(test.found)
			read := state.query
			var statements []string
			state.query = func(ctx context.Context, sql string, args []driver.NamedValue) (driver.Rows, error) {
				statements = append(statements, sql)
				if len(args) == 0 || args[0].Value != int64(7) {
					t.Error("the key is not the first bound value", args)
				}
				return read(ctx, sql, args)
			}
			err := open(t, state, nil).Transaction(t.Context(), func(tx *database.Tx) error {
				record, err := orm.RequireKeyLocked(t.Context(), tx, table, 7)
				if err == nil && record.ID != 7 {
					t.Error("another record was returned", record.ID)
				}
				return err
			})
			if found := test.found != nil; found != (err == nil) || !found && !errors.Is(err, database.NotFound) {
				t.Fatal("unexpected result", err)
			}
			if len(statements) != 1 || !strings.Contains(statements[0], `WHERE ("records"."id" = $1) ORDER BY`) || !strings.HasSuffix(statements[0], " FOR UPDATE") {
				t.Fatal("the read is not one statement that locks the key", statements)
			}
		})
	}
}
