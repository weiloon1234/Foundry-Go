// Package statementmeta carries compiler-owned diagnostics across execution.
package statementmeta

import "context"

type activeKey struct{}
type shapeKey struct{}
type controlKey struct{}
type compiled struct{ sql, shape string }

func Enable(ctx context.Context) context.Context { return context.WithValue(ctx, activeKey{}, true) }
func Active(ctx context.Context) bool            { active, _ := ctx.Value(activeKey{}).(bool); return active }

// With binds a compiler-owned shape to the exact statement, preventing a borrowed
// executor context from attributing different raw SQL to a trusted shape.
func With(ctx context.Context, sql, shape string) context.Context {
	if !Active(ctx) {
		return ctx
	}
	return context.WithValue(ctx, shapeKey{}, compiled{sql, shape})
}
func Shape(ctx context.Context, sql string) string {
	c, _ := ctx.Value(shapeKey{}).(compiled)
	if c.sql != sql {
		return ""
	}
	return c.shape
}

// Control marks one framework-issued session command, such as a schema switch
// around an infrastructure write. Like transaction commands it accompanies other
// statements and is not itself repeated work. It is bound to the exact statement.
func Control(ctx context.Context, sql string) context.Context {
	if !Active(ctx) {
		return ctx
	}
	return context.WithValue(ctx, controlKey{}, sql)
}

// IsControl reports whether sql is the command Control marked.
func IsControl(ctx context.Context, sql string) bool {
	marked, ok := ctx.Value(controlKey{}).(string)
	return ok && marked == sql
}
