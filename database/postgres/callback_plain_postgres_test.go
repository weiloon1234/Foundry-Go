package postgres_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	pgx "github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/goroutinetest"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
	"github.com/weiloon1234/Foundry-Go/value"
)

func oneConnection(config *postgres.Config) { config.Pool.MaxOpen, config.Pool.MaxIdle = 1, 1 }

func collect(t *testing.T, db *database.DB, statement string, arguments []any, scan func(database.Row) error) (int, error) {
	t.Helper()
	stream, err := db.Query(t.Context(), statement, arguments...)
	if err != nil {
		return 0, err
	}
	return stream.FoundryCollect(sqlowner.Collections(), t.Context(), scan)
}

func accepted(string) error { return nil }

// One goroutine for each column, row and argument once made a read fifteen times
// as slow as the driver, and most of the work of a test run with race detection.
// The runtime may start a few goroutines of its own meanwhile.
func TestPlainRowsAndArgumentsStartNoGoroutineEach(t *testing.T) {
	db := pgtest.Open(t, oneConnection)
	const few, many, allowed = 1, 200, 50
	for name, column := range map[string]struct {
		sql         string
		destination func() any
	}{
		"bigint":          {"i::bigint", func() any { return new(int64) }},
		"integer":         {"i::integer", func() any { return new(int) }},
		"smallint":        {"i::smallint", func() any { return new(int16) }},
		"text":            {"i::text", func() any { return new(string) }},
		"varchar":         {"i::varchar", func() any { return new(string) }},
		"boolean":         {"true", func() any { return new(bool) }},
		"double":          {"i::float8", func() any { return new(float64) }},
		"real":            {"i::float4", func() any { return new(float32) }},
		"numeric":         {"i::numeric", func() any { return new(string) }},
		"uuid":            {"md5(i::text)::uuid", func() any { return new(string) }},
		"timestamptz":     {"now()", func() any { return new(time.Time) }},
		"timestamp":       {"now()::timestamp", func() any { return new(time.Time) }},
		"date":            {"now()::date", func() any { return new(time.Time) }},
		"time":            {"now()::time", func() any { return new(string) }},
		"interval":        {"'1 day'::interval", func() any { return new(string) }},
		"json":            {"'{}'::json", func() any { return new([]byte) }},
		"jsonb":           {"'{}'::jsonb", func() any { return new([]byte) }},
		"bytea":           {"'x'::bytea", func() any { return new([]byte) }},
		"nullable":        {"NULL::text", func() any { return new(*string) }},
		"any":             {"i::text", func() any { return new(any) }},
		"framework codec": {"i::text", func() any { return codec.String[string]().Scan(new(string)) }},
		"checked codec":   {"i::text", func() any { return codec.String[string]().Validated(accepted).Scan(new(string)) }},
		"nullable codec": {"i::text", func() any {
			return codec.Nullable(codec.String[string]().Validated(accepted)).Scan(new(value.Nullable[string]))
		}},
		"custom scanner": {"i::text", func() any { return new(quietScanner) }},
	} {
		t.Run("scan "+name, func(t *testing.T) {
			read := func(rows int) int {
				return goroutinetest.Started(func() {
					count, err := collect(t, db, "SELECT "+column.sql+" FROM generate_series(1, $1::integer) AS i", []any{rows}, func(row database.Row) error { return row.Scan(column.destination()) })
					if err != nil || count != rows {
						t.Fatal(count, err)
					}
				})
			}
			read(few)
			if one, more := read(few), read(many); more-one > allowed {
				t.Fatalf("%d goroutines for %d rows, %d for %d", more, many, one, few)
			}
		})
	}
	now, text, number := time.Now(), "value", int64(1)
	for name, argument := range map[string]struct {
		sql   string
		value any
	}{
		"bigint":      {"bigint", int64(1)},
		"integer":     {"integer", int64(1)},
		"smallint":    {"smallint", 1},
		"text":        {"text", "value"},
		"boolean":     {"boolean", true},
		"double":      {"float8", 1.5},
		"real":        {"float4", 1.5},
		"numeric":     {"numeric", "1.5"},
		"uuid":        {"uuid", "7f2c1f6e-2f0f-4b53-9f5c-0d2f8f1f1a11"},
		"timestamptz": {"timestamptz", now},
		"timestamp":   {"timestamp", now},
		"date":        {"date", now},
		"time":        {"time", "10:00"},
		"interval":    {"interval", "1 day"},
		"json":        {"json", []byte("{}")},
		"jsonb":       {"jsonb", "{}"},
		"bytea":       {"bytea", []byte("value")},
		"null":        {"text", nil},

		"pointer to text":   {"text", &text},
		"pointer to number": {"bigint", &number},
		"pointer to time":   {"timestamptz", &now},
	} {
		t.Run("bind "+name, func(t *testing.T) {
			bind := func(count int) int {
				statement, values := strings.Builder{}, make([]any, count)
				statement.WriteString("SELECT 1")
				for i := range values {
					fmt.Fprintf(&statement, ", $%d::%s", i+1, argument.sql)
					values[i] = argument.value
				}
				created := 0
				// The first execution prepares the statement and its conversions.
				for range 2 {
					created = goroutinetest.Started(func() {
						if _, err := db.Exec(t.Context(), statement.String(), values...); err != nil {
							t.Fatal(err)
						}
					})
				}
				return created
			}
			if one, more := bind(few), bind(many); more-one > allowed {
				t.Fatalf("%d goroutines for %d arguments, %d for %d", more, many, one, few)
			}
		})
	}
	for name, elements := range map[string][2]any{
		"bigint[]":      {make([]int64, few), make([]int64, many)},
		"text[]":        {make([]string, few), make([]string, many)},
		"timestamptz[]": {make([]time.Time, few), make([]time.Time, many)},
	} {
		t.Run("bind "+name, func(t *testing.T) {
			bind := func(value any) int {
				created := 0
				for range 2 {
					created = goroutinetest.Started(func() {
						if _, err := db.Exec(t.Context(), "SELECT $1::"+name, value); err != nil {
							t.Fatal(err)
						}
					})
				}
				return created
			}
			if one, more := bind(elements[0]), bind(elements[1]); more-one > allowed {
				t.Fatalf("%d goroutines for %d elements, %d for %d", more, many, one, few)
			}
		})
		t.Run("scan "+name, func(t *testing.T) {
			read := func(value any) int {
				created := 0
				for range 2 {
					target := reflect.New(reflect.TypeOf(value))
					created = goroutinetest.Started(func() {
						if err := database.ScanOne(t.Context(), db, "SELECT $1::"+name, []any{value}, target.Interface()); err != nil {
							t.Fatal(err)
						}
					})
					if target.Elem().Len() != reflect.ValueOf(value).Len() {
						t.Fatal("elements lost", target.Elem().Len())
					}
				}
				return created
			}
			if one, more := read(elements[0]), read(elements[1]); more-one > allowed {
				t.Fatalf("%d goroutines for %d elements, %d for %d", more, many, one, few)
			}
		})
	}
}

type quietScanner struct{ value any }

func (s *quietScanner) Scan(value any) error { s.value = value; return nil }

// interruption ends the callback of an application in one of three ways.
type interruption struct {
	mode  string
	cause *callbackPrivateError
}

func (i interruption) run() error {
	switch i.mode {
	case "panic":
		panic(i.cause)
	case "exit":
		runtime.Goexit()
	}
	return i.cause
}

type interruptedScanner struct{ interruption }

func (s *interruptedScanner) Scan(any) error { return s.run() }

type interruptedTextScanner struct{ interruption }

func (s *interruptedTextScanner) ScanText(pgtype.Text) error { return s.run() }

type interruptedTextValuer struct{ interruption }

func (v interruptedTextValuer) TextValue() (pgtype.Text, error) { return pgtype.Text{}, v.run() }

type interruptedValuer struct{ interruption }

func (v interruptedValuer) Value() (driver.Value, error) { return nil, v.run() }

// interruptedCodec is a registered codec of an application that converts plain Go
// values, for which one of pgx's own codecs needs no goroutine.
type interruptedCodec struct {
	pgtype.TextCodec
	interruption
}

type interruptedPlan struct{ interruption }

func (p interruptedPlan) Scan([]byte, any) error             { return p.run() }
func (p interruptedPlan) Encode(any, []byte) ([]byte, error) { return nil, p.run() }
func (c interruptedCodec) FormatSupported(int16) bool        { return true }
func (c interruptedCodec) PreferredFormat() int16            { return pgtype.BinaryFormatCode }
func (c interruptedCodec) PlanScan(*pgtype.Map, uint32, int16, any) pgtype.ScanPlan {
	return interruptedPlan{c.interruption}
}
func (c interruptedCodec) PlanEncode(*pgtype.Map, uint32, int16, any) pgtype.EncodePlan {
	return interruptedPlan{c.interruption}
}

// interruptedPlanner is such a codec that ends already while it makes a plan.
type interruptedPlanner struct{ interruptedCodec }

func (c interruptedPlanner) PlanScan(*pgtype.Map, uint32, int16, any) pgtype.ScanPlan {
	_ = c.run()
	return nil
}
func (c interruptedPlanner) PlanEncode(*pgtype.Map, uint32, int16, any) pgtype.EncodePlan {
	_ = c.run()
	return nil
}

// refusingCodec offers no plan for a plain Go value, so that pgx asks the wrap
// functions of its type map.
type refusingCodec struct{ pgtype.Float8Codec }

func (refusingCodec) PlanScan(*pgtype.Map, uint32, int16, any) pgtype.ScanPlan { return nil }

func refused(_ context.Context, registry *postgres.TypeRegistry) error {
	return registry.RegisterType(&pgtype.Type{Name: "float8", OID: pgtype.Float8OID, Codec: refusingCodec{}})
}

// wrapRewriter leaves functions in the type map of its connection, which no
// registration of a type reveals.
type wrapRewriter struct{ interruption }

func (r wrapRewriter) RewriteQuery(_ context.Context, conn *pgx.Conn, query string, arguments []any) (string, []any, error) {
	types := conn.TypeMap()
	types.TryWrapScanPlanFuncs = append([]pgtype.TryWrapScanPlanFunc{func(any) (pgtype.WrappedScanPlanNextSetter, any, bool) { _ = r.run(); return nil, nil, false }}, types.TryWrapScanPlanFuncs...)
	types.TryWrapEncodePlanFuncs = append([]pgtype.TryWrapEncodePlanFunc{func(any) (pgtype.WrappedEncodePlanNextSetter, any, bool) { _ = r.run(); return nil, nil, false }}, types.TryWrapEncodePlanFuncs...)
	return query, arguments, nil
}

// A plain value is converted without a goroutine of its own. That must not reach
// a callback of an application: its exit would leave the locks of database/sql
// held, and the connection could never be closed or used again.
func TestApplicationCallbacksStayContainedBesidePlainValues(t *testing.T) {
	const rows = "SELECT i::bigint AS id, i::text AS name FROM generate_series(1, 3) AS i ORDER BY id"
	setup := pgtest.Open(t)
	schema := pgtest.Namespace(t, setup)
	if _, err := setup.Exec(t.Context(), `CREATE TYPE "`+schema+`".plain_kind AS ENUM ('value')`); err != nil {
		t.Fatal("create isolated type failed")
	}
	kind := schema + ".plain_kind"
	middle := func(destination func() any) func(*testing.T, *database.DB) error {
		return func(t *testing.T, db *database.DB) error {
			row := 0
			_, err := collect(t, db, rows, nil, func(source database.Row) error {
				var id int64
				var text any = new(string)
				if row++; row == 2 {
					text = destination()
				}
				return source.Scan(&id, text)
			})
			return err
		}
	}
	one := func(statement string, destination any, arguments ...any) func(*testing.T, *database.DB) error {
		return func(t *testing.T, db *database.DB) error {
			return database.ScanOne(t.Context(), db, statement, arguments, destination)
		}
	}
	for _, mode := range []string{"error", "panic", "exit"} {
		failure := interruption{mode: mode, cause: &callbackPrivateError{}}
		check := func(string) error { return failure.run() }
		interrupted := interruptedCodec{interruption: failure}
		registered := func(name string, codec pgtype.Codec) func(context.Context, *postgres.TypeRegistry) error {
			return func(ctx context.Context, registry *postgres.TypeRegistry) error {
				typ := &pgtype.Type{Name: name, OID: pgtype.Float8OID}
				if name == kind {
					loaded, err := registry.LoadType(ctx, name)
					if err != nil {
						return err
					}
					typ.OID = loaded.OID
				}
				typ.Codec = codec
				return registry.RegisterType(typ)
			}
		}
		// The element of a loaded type is the connection's own descriptor of it.
		element := func(ctx context.Context, registry *postgres.TypeRegistry) error {
			typ, err := registry.LoadType(ctx, "_float8")
			if err != nil {
				return err
			}
			typ.Codec.(*pgtype.ArrayCodec).ElementType.Codec = interrupted
			return registry.RegisterType(typ)
		}
		for name, test := range map[string]struct {
			register func(context.Context, *postgres.TypeRegistry) error
			run      func(*testing.T, *database.DB) error
			// operation is the step around the callback that has a goroutine of its own.
			// A wider one would also contain the callback, but in the middle of pgx.
			operation string
			// silent callbacks have no error to return.
			silent bool
		}{
			"checked codec": {operation: "database value scanning", run: middle(func() any { return codec.String[string]().Validated(check).Scan(new(string)) })},
			"nullable codec": {operation: "database value decoding", run: middle(func() any {
				return codec.Nullable(codec.String[string]().Validated(check)).Scan(new(value.Nullable[string]))
			})},
			"custom codec": {operation: "database value scanning", run: middle(func() any {
				return codec.New(func(v string) (driver.Value, error) { return v, nil }, func(any) (string, error) { return "", failure.run() }).Scan(new(string))
			})},
			"scanner":                {operation: "scan SQL value", run: middle(func() any { return &interruptedScanner{failure} })},
			"text scanner":           {operation: "scan PostgreSQL destination", run: middle(func() any { return &interruptedTextScanner{failure} })},
			"scanner alone":          {operation: "scan SQL value", run: one("SELECT 'value'::text", &interruptedScanner{failure})},
			"valuer":                 {operation: "convert PostgreSQL argument", run: one("SELECT $1::text", new(string), interruptedValuer{failure})},
			"text valuer":            {operation: "encode PostgreSQL argument", run: one("SELECT $1::text", new(string), interruptedTextValuer{failure})},
			"text valuer list":       {operation: "encode PostgreSQL value", run: one("SELECT ($1::text[])[1]", new(string), []interruptedTextValuer{{failure}})},
			"own type, bind":         {operation: "encode PostgreSQL value", register: registered(kind, interrupted), run: one("SELECT ($1::"+kind+")::text", new(string), []byte("value"))},
			"replaced type, scan":    {operation: "scan PostgreSQL value", register: registered("float8", interrupted), run: one("SELECT 1.5::float8", new(float64))},
			"replaced type, bind":    {operation: "encode PostgreSQL value", register: registered("float8", interrupted), run: one("SELECT ($1::float8)::text", new(string), 1.5)},
			"replaced element, scan": {operation: "scan PostgreSQL value", register: element, run: one("SELECT 1.5::float8", new(float64))},
			"replaced element, bind": {operation: "encode PostgreSQL value", register: element, run: one("SELECT ($1::float8)::text", new(string), 1.5)},
			"own plan, scan":         {operation: "plan PostgreSQL scanning", silent: true, register: registered("float8", interruptedPlanner{interrupted}), run: one("SELECT 1.5::float8", new(float64))},
			"own plan, bind":         {operation: "plan PostgreSQL encoding", silent: true, register: registered("float8", interruptedPlanner{interrupted}), run: one("SELECT ($1::float8)::text", new(string), 1.5)},
			"rewritten map, scan":    {operation: "scan PostgreSQL column", silent: true, register: refused, run: afterRewrite(failure, one("SELECT 1.5::float8", new(float64)))},
			"rewritten map, bind":    {operation: "encode PostgreSQL argument", silent: true, run: afterRewrite(failure, one("SELECT ($1::timestamptz)::text", new(string), time.Now()))},
		} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				if test.silent && mode == "error" {
					t.Skip("this callback cannot return an error")
				}
				db := pgtest.Open(t, oneConnection, func(config *postgres.Config) { config.RegisterTypes = test.register })
				done := make(chan error, 1)
				go func() {
					err := errors.New("the callback ended the goroutine of its caller")
					defer func() { done <- err }()
					err = test.run(t, db)
				}()
				var err error
				select {
				case err = <-done:
				case <-time.After(20 * time.Second):
					t.Fatal("the callback left the connection locked")
				}
				var fatal *fault.Error
				if err == nil || errors.Is(err, fault.Panicked) != (mode != "error") || errors.Is(err, failure.cause) != (mode == "error") {
					t.Fatal("outcome of the callback changed", err)
				}
				if mode != "error" && !errors.As(err, &fatal) {
					t.Fatal("classification lost")
				}
				if mode == "exit" && !strings.HasSuffix(err.Error(), ": "+test.operation+" exited without returning") {
					t.Fatalf("contained by another step than %q: %v", test.operation, err)
				}
				if text := fmt.Sprintf("%v %+v %#v", err, err, err); strings.Contains(text, "private") || failure.cause.calls.Load() != 0 {
					t.Fatal("application text formatted")
				}
				if used := db.Stats().InUse; used != 0 {
					t.Fatalf("%d connections still in use", used)
				}
				var answer int64
				if err := database.ScanOne(t.Context(), db, "SELECT 42::bigint", nil, &answer); err != nil || answer != 42 {
					t.Fatal("the connection is unusable after the callback", err)
				}
			})
		}
	}
}

func afterRewrite(failure interruption, run func(*testing.T, *database.DB) error) func(*testing.T, *database.DB) error {
	return func(t *testing.T, db *database.DB) error {
		if _, err := db.Exec(t.Context(), "SELECT 1", wrapRewriter{failure}); err != nil {
			t.Error("rewriting failed", err)
		}
		return run(t, db)
	}
}
