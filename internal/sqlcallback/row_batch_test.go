package sqlcallback

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type batchContextConnection struct{ got context.Context }

func (*batchContextConnection) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (*batchContextConnection) Close() error                        { return nil }
func (*batchContextConnection) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c *batchContextConnection) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	c.got = ctx
	return batchContextRows{}, nil
}

type batchContextRows struct{}

func (batchContextRows) Columns() []string         { return []string{"n"} }
func (batchContextRows) Close() error              { return nil }
func (batchContextRows) Next([]driver.Value) error { return io.EOF }

func TestRowBatchCapabilityIsRemovedBeforeApplicationDriver(t *testing.T) {
	ctx, batch := WithRowBatch(t.Context())
	source := &batchContextConnection{}
	conn := &connection{source: source}
	got, err := conn.QueryContext(ctx, "SELECT 1", nil)
	if err != nil {
		t.Fatal(err)
	}
	stream := got.(*rows)
	if stream.batch != batch || rowBatch(source.got) != nil {
		t.Fatal("row lease escaped to driver context")
	}
	nested, err := conn.QueryContext(source.got, "SELECT 1", nil)
	if err != nil || nested.(*rows).batch != nil {
		t.Fatal("retained driver context borrowed a foreign row lease")
	}
	if batch.active.Load() {
		t.Fatal("lease active outside isolated collection")
	}
	if err, exited := batch.Run("collect", func() error {
		if !batch.active.Load() {
			t.Fatal("lease inactive inside collection")
		}
		if err := stream.Next(make([]driver.Value, 1)); err != io.EOF {
			t.Fatal("EOF semantics changed")
		}
		return nil
	}); err != nil || exited || batch.active.Load() {
		t.Fatal("row lease outlived collection")
	}
}

func TestRowBatchWaitsForDeferredApplicationExit(t *testing.T) {
	for _, exit := range []bool{false, true} {
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		_, batch := WithRowBatch(t.Context())
		go func() {
			err, _ := batch.Run("collect", func() error {
				return batch.call("iterate SQL rows", func() error {
					defer func() { close(entered); <-release }()
					if exit {
						runtime.Goexit()
					}
					panic("private batch panic")
				})
			})
			done <- err
		}()
		<-entered
		select {
		case <-done:
			t.Fatal("batch returned before application cleanup exited")
		default:
		}
		if !batch.active.Load() {
			t.Fatal("batch released containment while application still owned cleanup")
		}
		close(release)
		err := <-done
		err = safeerror.Reveal("collect failed", err)
		if !errors.Is(err, fault.Panicked) || batch.active.Load() {
			t.Fatal("batch exit classification or ownership changed")
		}
	}
}

type exitCheckConnection struct{ batchContextConnection }

func (*exitCheckConnection) CheckNamedValue(*driver.NamedValue) error { runtime.Goexit(); return nil }

func TestArgumentCheckOfAnApplicationDriverIsContained(t *testing.T) {
	var err error
	returned, ended := false, make(chan struct{})
	go func() {
		defer close(ended)
		err = (&connection{source: &exitCheckConnection{}}).CheckNamedValue(&driver.NamedValue{Value: 1})
		returned = true
	}()
	if <-ended; !returned || !errors.Is(safeerror.Reveal("driver failed", err), fault.Panicked) {
		t.Fatal("the check ended the goroutine of its caller", returned, err)
	}
}

type columnContextRows struct{ batchContextRows }

func (columnContextRows) NextRow() error { return io.EOF }
func (columnContextRows) ScanColumn(ctx driver.ScanContext, _ int, dst any) error {
	return sql.ConvertAssign(ctx, dst, "value")
}

type containedContextRows struct{ columnContextRows }

func (containedContextRows) ContainsCallbacks(Contained) {}

// A driver may call a destination from any goroutine, so that only the framework's
// own driver lends the goroutine which a collection's decoders share.
func TestDecodersShareAGoroutineOnlyInACollectionOfAContainedDriver(t *testing.T) {
	for _, contained := range []bool{false, true} {
		before := runtime.NumGoroutine()
		_, batch := WithRowBatch(t.Context())
		var source driver.Rows = columnContextRows{}
		if contained {
			source = containedContextRows{}
		}
		stream := protectRows(source, batch).(*columnRows)
		buffer := ScanBuffer{Batch: batch}
		exit := false
		var used []string
		var decoded string
		decoder := NewScanner(func(raw any) (string, error) {
			used = append(used, goroutineID())
			if exit {
				runtime.Goexit()
			}
			return raw.(string), nil
		}, nil, &decoded, false)
		custom := &identityScanner{used: &used}
		scan := func(destination any) error {
			decoded = ""
			return stream.ScanColumn(driver.ScanContext{}, 0, buffer.Prepare([]any{destination})[0])
		}
		if err := scan(decoder); err != nil || decoded != "value" {
			t.Fatal("decoding outside a collection changed", err)
		}
		if err, exited := batch.Run("collect", func() error {
			used = nil
			for _, destination := range []any{decoder, custom, decoder} {
				if err := scan(destination); err != nil {
					t.Error(err)
				}
			}
			distinct := map[string]bool{goroutineID(): true}
			for _, id := range used {
				distinct[id] = true
			}
			if want := map[bool]int{true: 2, false: 4}[contained]; len(used) != 3 || len(distinct) != want {
				t.Errorf("the collection and its decoders ran in %d goroutines, want %d", len(distinct), want)
			}
			exit = true
			if err := scan(decoder); err == nil || decoded != "" {
				t.Error("a decoder's exit was reported as a value")
			} else if !errors.Is(safeerror.Reveal("scan SQL native column failed", err), fault.Panicked) {
				t.Error("classification of a decoder's exit changed", err)
			}
			exit = false
			if err := scan(decoder); err != nil || decoded != "value" {
				t.Error("no value after a decoder's exit", err)
			}
			return nil
		}); err != nil || exited {
			t.Fatal("a decoder's exit ended the collection", err)
		}
		if batch.lends != contained {
			t.Fatal("the shared goroutine was lent to a driver that may call from anywhere")
		}
		for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > before; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d goroutines after the collection, %d before it", runtime.NumGoroutine(), before)
			}
		}
		if err := scan(decoder); err != nil || decoded != "value" {
			t.Fatal("a decoder kept after its collection is unusable", err)
		}
	}
}

type identityScanner struct{ used *[]string }

func (s *identityScanner) Scan(any) error {
	*s.used = append(*s.used, goroutineID())
	return nil
}

func goroutineID() string {
	var stack [64]byte
	return strings.Fields(string(stack[:runtime.Stack(stack[:], false)]))[1]
}
