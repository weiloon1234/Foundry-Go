package postgres

import (
	"context"
	"database/sql/driver"
	"errors"
	pgx "github.com/jackc/pgx/v5"
	"reflect"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/connectfailure"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/sqlcallback"
)

type protectedConnector struct {
	source        driver.Connector
	registerTypes func(context.Context, *TypeRegistry) error
	customTLSRand bool
}

// Driver returns the underlying connector's driver.
func (c protectedConnector) Driver() driver.Driver { return c.source.Driver() }

// Connect opens a connection and initializes its protected type registry before returning it.
// Registry initialization failure discards the connection.
func (c protectedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	source, err := c.source.Connect(ctx)
	if err != nil {
		if refusedTLS(err) {
			err = &connectfailure.NoTLS{Cause: err}
		}
		return nil, err
	}
	native := source.(*stdlib.Conn)
	if err := initializeTypeRegistry(ctx, native.Conn(), c.registerTypes); err != nil {
		discardRewriterConnection(ctx, native.Conn())
		return nil, err
	}
	return &protectedConnection{Conn: native, codecs: codecRegistryFor(native.Conn().TypeMap()), customTLSRand: c.customTLSRand}, nil
}

// refusedTLS recognizes the answer of a server without TLS. The driver has no type
// for it, only this text, which no message repeats. TestStartNamesAServerWithoutTLS
// fails when a newer driver words it otherwise.
func refusedTLS(err error) bool {
	var failure *pgconn.ConnectError
	if !errors.As(err, &failure) {
		return false
	}
	refused := false
	// The cause can be an error of the application's own TLS configuration.
	inspect := callback.Isolated("inspect connection failure", func() error {
		errorgraph.Walk(failure, func(current error) bool {
			refused = current.Error() == "server refused TLS connection"
			return !refused
		})
		return nil
	})
	return refused && inspect == nil
}

type protectedConnection struct {
	*stdlib.Conn
	codecs        *codecRegistry
	customTLSRand bool
}

// ContainsCallbacks reports that CheckNamedValue calls no code of an application.
func (*protectedConnection) ContainsCallbacks(sqlcallback.Contained) {}

// CheckNamedValue forwards argument checking to the underlying pgx connection.
func (c *protectedConnection) CheckNamedValue(v *driver.NamedValue) error {
	return c.Conn.CheckNamedValue(v)
}

// ExecContext executes through pgx with protected argument wrappers.
func (c *protectedConnection) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.ExecContext(ctx, q, c.arguments(args))
}

// QueryContext queries through pgx with protected arguments and wraps returned rows for protected scanning.
func (c *protectedConnection) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.QueryContext(ctx, q, c.arguments(args))
	if rows == nil {
		return nil, err
	}
	return &protectedRows{Rows: rows.(*stdlib.Rows), codecs: c.codecs}, err
}
func (c *protectedConnection) arguments(args []driver.NamedValue) []driver.NamedValue {
	copied := append([]driver.NamedValue(nil), args...)
	prefix := true
	for i := range copied {
		value := copied[i].Value
		if prefix {
			switch v := value.(type) {
			case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
				continue
			case pgx.QueryRewriter:
				copied[i].Value = protectedRewriter{source: v, types: c.Conn.Conn().TypeMap()}
				continue
			}
			prefix = false
		}
		copied[i].Value = protectValue(c.Conn.Conn().TypeMap(), value)
	}
	return copied
}

type protectedRewriter struct {
	source pgx.QueryRewriter
	types  *pgtype.Map
}

// RewriteQuery isolates the source rewriter and protects its returned arguments.
// Custom rewriters that fail or alter protected type registration cause connection discard.
func (r protectedRewriter) RewriteQuery(ctx context.Context, conn *pgx.Conn, query string, args []any) (result string, values []any, err error) {
	custom := true
	switch r.source.(type) {
	case pgx.NamedArgs, pgx.StrictNamedArgs:
		custom = false
	}
	var before *registrationPlan
	if custom {
		// The rewriter can reach the connection's type map and leave functions
		// there that the sentinel below cannot see.
		codecRegistryFor(r.types).exposed = true
		before, err = registrySentinel(r.types)
		if err != nil {
			discardRewriterConnection(ctx, conn)
			return "", nil, err
		}
	}
	original := make([]any, len(args))
	for i, v := range args {
		if original, ok := inputValue(v); ok {
			v = original
		}
		original[i] = v
	}
	err = sqlcallback.Invoke("rewrite PostgreSQL query", func() error {
		var e error
		result, values, e = r.source.RewriteQuery(ctx, conn, query, original)
		return e
	})
	if err != nil {
		if custom {
			discardRewriterConnection(ctx, conn)
		}
		return "", nil, err
	}
	if custom {
		after, failure := registrySentinel(r.types)
		if failure != nil || after != before {
			discardRewriterConnection(ctx, conn)
			return "", nil, registrationFailure()
		}
	}
	err = sqlcallback.Invoke("protect rewritten PostgreSQL arguments", func() error {
		values = append([]any(nil), values...)
		for i, v := range values {
			values[i] = protectValue(conn.TypeMap(), v)
		}
		return nil
	})
	if err != nil {
		discardRewriterConnection(ctx, conn)
		return "", nil, err
	}
	return
}

type protectedRows struct {
	*stdlib.Rows
	codecs *codecRegistry
}

// ContainsCallbacks reports that ScanColumn contains the application code it reaches.
func (*protectedRows) ContainsCallbacks(sqlcallback.Contained) {}

// ScanColumn preserves ordinary SQL destination rules and isolates pgx column scanning
// that can reach application code. Custom destinations receive protected wrappers.
func (r *protectedRows) ScanColumn(ctx driver.ScanContext, index int, dest any) error {
	kind := ordinaryDestination
	if !sqlcallback.IsOwnedScanner(dest) {
		kind = destinationOf(reflect.TypeOf(dest))
	}
	if kind == ordinaryDestination && !r.codecs.exposed {
		return sqlcallback.Direct("scan PostgreSQL column", func() error { return r.Rows.ScanColumn(ctx, index, dest) })
	}
	if kind == nativeDestination {
		dest = protectTarget(dest)
	}
	return r.scanIsolated(ctx, index, dest)
}

// scanIsolated is a function of its own, because its closure moves what it uses to the heap.
func (r *protectedRows) scanIsolated(ctx driver.ScanContext, index int, dest any) error {
	return sqlcallback.Invoke("scan PostgreSQL column", func() error { return r.Rows.ScanColumn(ctx, index, dest) })
}

// Prepare prepares a protected statement using a background context.
func (c *protectedConnection) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

// PrepareContext prepares a pgx statement and wraps it to protect execution arguments and result scans.
func (c *protectedConnection) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.Conn.PrepareContext(ctx, query)
	if stmt == nil {
		return nil, err
	}
	return protectedStatement{Stmt: stmt.(*stdlib.Stmt), owner: c}, err
}

type protectedStatement struct {
	*stdlib.Stmt
	owner *protectedConnection
}

// ExecContext executes the prepared statement with protected arguments.
func (s protectedStatement) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.Stmt.ExecContext(ctx, s.owner.arguments(args))
}

// QueryContext executes the prepared query with protected arguments and wraps returned rows for protected scanning.
func (s protectedStatement) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := s.Stmt.QueryContext(ctx, s.owner.arguments(args))
	if rows == nil {
		return nil, err
	}
	return &protectedRows{Rows: rows.(*stdlib.Rows), codecs: s.owner.codecs}, err
}
