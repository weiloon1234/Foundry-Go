package tenantqueries_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"foundry.test/consumer/tenantqueries"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (b *lockedBuffer) take() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	defer b.data.Reset()
	return b.data.String()
}

// nextLine returns the line below its caller.
func nextLine() int {
	_, _, line, _ := runtime.Caller(1)
	return line + 1
}

// inTransaction stands for the helper that many applications have around their transactions.
func inTransaction(ctx context.Context, db *database.DB, fn func(*database.Tx) error) error {
	return db.Transaction(ctx, fn)
}

// The slow statement log names the line of the application that started the statement,
// whichever goroutine ran it, and keeps the order of the statements.
func TestSlowStatementLogNamesTheApplicationLine(t *testing.T) {
	var logs lockedBuffer
	db := tenantDB(t, database.WithSlowQueryLog(slog.New(slog.NewJSONHandler(&logs, nil)), time.Nanosecond))
	ctx := tenantqueries.WithTenant(t.Context(), alpha)
	f := tenantqueries.Documents
	document := seedDocument(t, db, alpha, "slow", true)
	views := func(n int64) orm.Assignment[tenantqueries.Document] { return orm.Set(f.Views, n) }
	// Each case returns the lines of its statements.
	for name, run := range map[string]func() ([]int, error){
		"collected read": func() ([]int, error) {
			line := nextLine()
			_, err := orm.All(ctx, db, f.Query())
			return []int{line}, err
		},
		"streamed read": func() ([]int, error) {
			line := nextLine()
			err := orm.Each(ctx, db, f.Query(), func(tenantqueries.Document) error { return nil })
			return []int{line}, err
		},
		"execute": func() ([]int, error) {
			line := nextLine()
			_, err := db.Exec(ctx, "SELECT 1")
			return []int{line}, err
		},
		"write": func() ([]int, error) {
			line := nextLine()
			_, err := orm.Update(ctx, db, f.Query(), f.Key(), document.ID, views(2))
			return []int{line}, err
		},
		"framework transaction": func() ([]int, error) {
			line := nextLine()
			_, err := orm.UpdateEach(ctx, db, f.Query(), 5, func(context.Context, *database.Tx, tenantqueries.Document) ([]orm.Assignment[tenantqueries.Document], error) {
				return []orm.Assignment[tenantqueries.Document]{views(3)}, nil
			})
			return []int{line, line}, err // The locked read and the update.
		},
		"own transaction": func() (lines []int, err error) {
			err = inTransaction(ctx, db, func(tx *database.Tx) error {
				update := nextLine()
				if _, err := orm.Update(ctx, tx, f.Query(), f.Key(), document.ID, views(4)); err != nil {
					return err
				}
				read := nextLine()
				if _, err := orm.All(ctx, tx, f.Query()); err != nil {
					return err
				}
				execute := nextLine()
				_, err := tx.Exec(ctx, "SELECT 1")
				// The write also sets and releases its savepoint.
				lines = []int{update, update, update, read, execute}
				return err
			})
			return lines, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs.take()
			lines, err := run()
			if err != nil {
				t.Fatal(err)
			}
			var got, want []string
			for _, line := range lines {
				want = append(want, "slow_statement_postgres_test.go:"+strconv.Itoa(line))
			}
			for text := range strings.Lines(logs.take()) {
				var record struct {
					Site string `json:"call_site"`
				}
				if err := json.Unmarshal([]byte(text), &record); err != nil {
					t.Fatal(err)
				}
				got = append(got, path.Base(record.Site))
			}
			if !slices.Equal(got, want) {
				t.Fatalf("slow statements at %v, want %v", got, want)
			}
		})
	}
}
