package database_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
)

// The driver holds every row in memory and never fails, as pgx does for a
// result that has already arrived, so only the stream can report the end of
// its context.
func TestCancelledStreamNeverLooksComplete(t *testing.T) {
	state := &driverState{}
	db := open(t, state, func(c *database.PoolConfig) { c.MaxOpen, c.MaxIdle = 1, 1 })
	state.query = func(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
		return &resultRows{state: state, values: [][]driver.Value{{int64(1)}, {int64(2)}, {int64(3)}}}, nil
	}
	scan := func(row database.Row) (value int64, err error) { return value, row.Scan(&value) }
	for range 500 {
		ctx, cancel := context.WithCancel(t.Context())
		seen := 0
		err := database.ForEach(ctx, db, "buffered rows", nil, scan, func(int64) error {
			seen++
			cancel()
			waitFor(t, func() bool { return db.Stats().Owners == 0 }, "cancellation did not close the stream")
			return nil
		})
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a stream cancelled after %d of 3 rows returned %v", seen, err)
		}
	}
	for range 500 {
		ctx, cancel := context.WithCancel(t.Context())
		rows, err := db.Query(ctx, "buffered rows")
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		waitFor(t, func() bool { return db.Stats().Owners == 0 }, "cancellation did not close the stream")
		if rows.Next() {
			t.Fatal("cancelled stream remained readable")
		}
		if err := rows.Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled stream reported %v", err)
		}
	}
}
