// Package ormcore shares sealed metadata between orm, expr and rows.
package ormcore

import (
	"context"
	"database/sql/driver"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"reflect"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/codec"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
	"github.com/weiloon1234/Foundry-Go/internal/sqlowner"
)

// Source is a validated model/alias/join input without a result decoder.
type Source struct {
	// Scope is the static row type of the source; a Reference that carries a Scope must carry this one.
	Scope reflect.Type
	// Node is the SQL select of the source: its table or alias, joins and clauses.
	Node querycore.SelectNode
	// Owners maps each table name or alias of the source to its declaration, for ownership checks.
	Owners map[string]any
	// Aliases maps each alias to its scope type. It is nil for a source without an alias, which cannot
	// be joined.
	Aliases map[string]reflect.Type
	// Err is the deferred construction error; executing a query over the source returns it.
	Err error
	// Checks are deferred declaration checks that run before the query executes; nil entries are skipped.
	Checks []func() error
}

// Reference retains runtime declaration ownership after static scope checking.
type Reference struct {
	// Scope is compared with the scope of the source; nil skips the comparison.
	Scope reflect.Type
	// Table is the table name or alias under which the declaration is read.
	Table string
	// Owner is the declaration identity that must equal the source's owner of Table. It may be nil only
	// with an empty Table and a non-nil Scope, for a reference that asserts the scope alone.
	Owner any
}

// Scope identifies one preserved model inside a query source.
type Scope struct {
	// Reference is the table or alias and the declaration of the preserved model.
	Reference
	// Columns retains SQL output capabilities independently of the decoder declaration.
	Columns []querycore.Column
	// Err is the deferred scope error, carried into the expressions built through the scope.
	Err error
}

// Column retains typed closures without a heavy codec field.
type Column[V any] struct {
	// AggregateInput is issued by a declared ordered result field, never a promoted marker.
	AggregateInput bool
	// Text permits text operations such as pattern matching. A model column follows its column kind, so
	// an enum column has it false; a column built from a codec has it when Kind is codec.TypeText.
	Text bool
	// Collatable reports that the SQL value accepts an explicit collation.
	Collatable bool
	// Sensitive marks a value from a sensitive codec, such as an encrypted column; it cannot be a
	// cursor key.
	Sensitive bool
	// Reference names the table or alias and the declaration the value is read from.
	Reference
	// Field is the SQL column reference of the value; zero for a codec that is not bound to a column.
	Field querycore.FieldRef
	// Kind is the SQL representation of the codec, used to cast bound parameters; zero when undeclared.
	Kind codec.ParameterType
	// Nullable reports that the value can be SQL NULL; a record column built from it declares the same.
	Nullable bool
	// Bind converts a Go value to its SQL driver value.
	Bind func(V) (driver.Value, error)
	// Clone copies a captured argument under the codec's ownership policy; a custom codec's values
	// keep ordinary Go copy semantics.
	Clone func(V) V
	// Scan returns the database scan destination that decodes into the given value.
	Scan func(*V) any
	// Check is the deferred declaration check, such as enum metadata; nil when there is none.
	Check func() error
	// Err is the deferred declaration error of the column, carried into the expressions built from it.
	Err error
}

// Expression carries SQL and the referenced declarations for ownership checks.
type Expression struct {
	// NonCollatable reports that the SQL result cannot take an explicit collation.
	NonCollatable bool
	// Sensitive marks a result that depends on a sensitive column or codec.
	Sensitive bool
	// Node is the SQL value; nil in an uninitialized expression.
	Node querycore.ValueExpression
	// Refs are the declarations the expression reads, checked against the query source.
	Refs []Reference
	// ReferenceFree marks a constructed expression with no SQL column dependencies.
	ReferenceFree bool
	// Err is the deferred construction error of the expression.
	Err error
}

// Predicate carries a scoped SQL condition.
type Predicate struct {
	// Node is the SQL boolean condition.
	Node querycore.Expression
	// Refs are the declarations the condition reads, checked against the query source.
	Refs []Reference
	// ReferenceFree marks a constructed expression with no SQL column dependencies.
	ReferenceFree bool
	// Err is the deferred construction error of the condition.
	Err error
}

// Order carries a scoped ordering.
type Order struct {
	// Node is the ordering term: its expression, direction and NULL placement.
	Node querycore.OrderNode
	// Refs are the declarations the ordering reads, checked against the query source.
	Refs []Reference
	// ReferenceFree marks a constructed expression with no SQL column dependencies.
	ReferenceFree bool
	// Err is the deferred construction error of the ordering.
	Err error
}

func Invalid(message string) error { return safeerror.NewFault(fault.Invalid, message) }
func CheckReferences(s Source, refs []Reference) error {
	if len(refs) == 0 || len(s.Owners) == 0 {
		return Invalid("expression requires an owned source")
	}
	if len(refs) > querycore.MaxExpressionNodes {
		return Invalid("expression references exceed their resource bound")
	}
	for _, r := range refs {
		if r.Scope != nil {
			if r.Scope != s.Scope {
				return Invalid("expression belongs to a different source scope")
			}
			if r.Table == "" && r.Owner == nil {
				continue
			}
		}
		if r.Owner == nil || !reflect.ValueOf(r.Owner).Comparable() || s.Owners[r.Table] != r.Owner {
			return Invalid("expression belongs to a different source declaration")
		}
	}
	return nil
}

// CheckReferenceSet distinguishes constructed constants from missing ownership.
func CheckReferenceSet(s Source, refs []Reference, referenceFree bool) error {
	if len(refs) == 0 && referenceFree {
		if len(s.Owners) == 0 {
			return Invalid("expression requires a declared source")
		}
		return nil
	}
	return CheckReferences(s, refs)
}

// NilDescriptor reports a nil interface or a nil pointer at public declaration
// boundaries. It accepts a nil map or function, whose methods can work;
// nilvalue.Is refuses those too.
func NilDescriptor(v any) bool {
	return v == nil || reflect.ValueOf(v).Kind() == reflect.Pointer && reflect.ValueOf(v).IsNil()
}

// RowSource is the in-memory/testable shape of database.Rows.
type RowSource interface {
	database.Row
	Next() bool
	Err() error
	Close() error
}

// Consume owns close/error handling for the rows that model writes read, returned or selected.
func Consume(ctx context.Context, rows RowSource, scan func(database.Row) error) (err error) {
	defer func() { err = safeerror.Join("operation failed", err, rows.Close()) }()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := scan(rows); err != nil {
			return err
		}
	}
	return safeerror.Join("operation failed", ctx.Err(), rows.Err())
}

// rowCollection is database.Rows, also inside a source that embeds it.
type rowCollection interface {
	FoundryCollect(sqlowner.CollectionSeal, context.Context, func(database.Row) error) (int, error)
}

// ConsumeMany is Consume for a statement that can return more than one row. The
// stream reads them all in one goroutine, instead of one for each. The failures are
// those of Consume: the stream names an operation of its own, and its source
// records the cause of a failed statement.
func ConsumeMany(ctx context.Context, rows RowSource, scan func(database.Row) error) (err error) {
	stream, ok := rows.(rowCollection)
	if !ok {
		return Consume(ctx, rows, scan)
	}
	defer func() { err = safeerror.Join("operation failed", err, rows.Close()) }()
	var scanned error
	_, failure := stream.FoundryCollect(sqlowner.Collections(), ctx, func(row database.Row) error {
		scanned = scan(row)
		return scanned
	})
	if scanned != nil {
		return scanned
	}
	if err := safeerror.Join("operation failed", ctx.Err(), rows.Err()); err != nil {
		return err
	}
	return failure
}

// Read centralizes projection/scalar execution and discards unfinished rows.
func Read(ctx context.Context, ex database.Executor, node querycore.SelectNode, planError error, checks []func() error, scan func(database.Row) error) (err error) {
	return ReadComplete(ctx, ex, node, planError, checks, scan, nil)
}

// ReadComplete retains complete-model callback ownership through row closure.
func ReadComplete(ctx context.Context, ex database.Executor, node querycore.SelectNode, planError error, checks []func() error, scan func(database.Row) error, callbacks *ReadCallbacks) (err error) {
	return readComplete(ctx, ex, node, planError, checks, scan, callbacks, false)
}

func readComplete(ctx context.Context, ex database.Executor, node querycore.SelectNode, planError error, checks []func() error, scan func(database.Row) error, callbacks *ReadCallbacks, transaction bool) (err error) {
	if ctx == nil || ex == nil {
		return Invalid("query execution requires a context and executor")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, check := range checks {
		if check != nil {
			planError = safeerror.Join("operation failed", planError, check())
		}
	}
	if transaction {
		if tx, ok := ex.(*database.Tx); !ok || tx == nil {
			return Invalid("record read requires a transaction")
		}
	}
	statement, err := querycore.CompileRead(node, ctx, transaction, planError, scan != nil)
	if err != nil {
		return err
	}
	rows, err := database.ReadQuery(statement.Context(ctx), ex, statement.SQLText, statement.Bindings...)
	if err != nil {
		return err
	}
	return Collect(ctx, rows, scan, callbacks)
}

// AppendChecks snapshots deferred declaration checks without specializing slice
// helpers in every generic join/projection consumer.
func AppendChecks(first []func() error, next ...func() error) []func() error {
	result := make([]func() error, len(first)+len(next))
	copy(result, first)
	copy(result[len(first):], next)
	return result
}
