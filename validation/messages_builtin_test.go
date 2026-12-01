package validation

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestEveryBuiltinMessageHasAValidOwnedRecipe(t *testing.T) {
	seen := map[RuleID]bool{}
	for _, m := range builtinMessages {
		if seen[m.id] {
			t.Fatal("duplicate message", m.id)
		}
		seen[m.id] = true
		spec := Spec{ID: m.id, Parameters: []Parameter{parameter("min", 1), parameter("max", 1), parameter("bytes", 1), parameter("value", "2026-01-01"), parameter("divisor", 2), parameter("places", 2), parameter("format", "2006-01-02")}}
		prepared, err := builtinPrepared(spec)
		if err != nil {
			t.Fatal(m.id, err)
		}
		result, err := prepared.Format(context.Background(), nil, "")
		if err != nil || result.Text == "" {
			t.Fatal(m.id, result, err)
		}
		if _, err := prepared.Description().Prepare(); err != nil {
			t.Fatal(m.id, err)
		}
	}
}

// Every built-in message is produced by a rule constructor and every rule
// constructor's built-in key has a message: both sides come from the package's
// own message table and its non-test sources.
func TestBuiltinMessagesMatchTheRulesThatProduceThem(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	produced := map[string]bool{}
	fileSet := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "messages_builtin.go" {
			continue
		}
		parsed, err := parser.ParseFile(fileSet, name, nil, 0)
		if err != nil {
			t.Fatal(name, err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			literal, ok := n.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(literal.Value)
			if err == nil && strings.HasPrefix(value, "foundry.") && value != "foundry." {
				produced[value] = true
			}
			return true
		})
	}
	messages := map[string]bool{}
	for _, m := range builtinMessages {
		messages[string(m.id)] = true
		if !produced[string(m.id)] {
			t.Error("built-in message produced by no rule:", m.id)
		}
	}
	for id := range produced {
		if !messages[id] {
			t.Error("rule key without a built-in message:", id)
		}
	}
}
