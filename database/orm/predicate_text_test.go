package orm

import (
	"context"
	"strings"
	"testing"
)

// A predicate with an error says it once, however deep it is nested, also from a global scope.
func TestPredicateErrorIsReportedOnce(t *testing.T) {
	f := orderedUpdates()
	other := Eq(orderedUpdates().Name, "Ada")
	for name, p := range map[string]Predicate[orderedUpdateRow]{
		"empty Or":    Or[orderedUpdateRow](),
		"nested Or":   And(Eq(f.Name, "Ada"), Or[orderedUpdateRow]()),
		"negated":     Not(Or[orderedUpdateRow]()),
		"deep":        Or(Not(And(Or[orderedUpdateRow](), Eq(f.Amount, 1))), Eq(f.Name, "Ada")),
		"other table": And(Eq(f.Name, "Ada"), other),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Compile(f.Query().Where(Eq(f.Amount, 1), p))
			if err == nil {
				t.Fatal("invalid predicate was accepted")
			}
			if text := err.Error(); strings.Contains(text, "\n") || strings.Contains(text, "belongs to a different") && name != "other table" {
				t.Fatalf("the cause is not the only message: %q", text)
			}
		})
	}
}

func TestGlobalScopePredicateErrorIsReportedOnce(t *testing.T) {
	f := Define("ordered_updates", func(b Builder[orderedUpdateRow], m *orderedUpdateRow) orderedUpdateTable {
		return orderedUpdateTable{TableOf(b, &m.ID), TextOf(b, &m.Name), NumberOf(b, &m.Amount), CreatedAtOf(b, &m.CreatedAt), UpdatedAtOf(b, &m.UpdatedAt)}
	}, WithGlobalScopes(func(f orderedUpdateTable) []GlobalScope[orderedUpdateRow] {
		return []GlobalScope[orderedUpdateRow]{Scope(f.Table, "visible", func(context.Context) (Predicate[orderedUpdateRow], error) {
			return Or[orderedUpdateRow](), nil
		})}
	}))
	_, err := Compile(WithScopeContext(f.Query(), t.Context()))
	if err == nil || !strings.Contains(err.Error(), "need at least one predicate") || strings.Contains(err.Error(), "\n") || strings.Contains(err.Error(), "belongs to a different") {
		t.Fatal("the scope does not name its empty Or as the only cause", err)
	}
}
