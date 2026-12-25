package foundation

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
)

// A cleanup or task name is checked when the provider boots, so a wrong literal
// in a module that no test boots would stop every application that registers it.
func TestFrameworkCleanupAndTaskNamesAreValid(t *testing.T) {
	found := 0
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "node_modules" || name == "testdata" || path != ".." && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			method, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || method.Sel.Name != "OnShutdown" && method.Sel.Name != "Go" {
				return true
			}
			literal, ok := call.Args[0].(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			found++
			if name, err := strconv.Unquote(literal.Value); err != nil || !validName(name) {
				t.Errorf("%s: %s refuses the name %s", files.Position(literal.Pos()), method.Sel.Name, literal.Value)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found < 10 {
		t.Fatal("the search missed the framework's own modules", found)
	}
}

func TestRefusedCleanupAndTaskNameTheProblem(t *testing.T) {
	var refused []error
	app, err := NewBuilder().Register(Module{Name: "billing", OnBoot: func(_ context.Context, r *Runtime) error {
		refused = append(refused,
			r.OnShutdown("card reader", func(context.Context) error { return nil }),
			r.Go("card reader", func(context.Context) error { return nil }),
			r.OnShutdown("card-reader", nil))
		return refused[0]
	}}).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	if err = app.Start(t.Context()); err == nil {
		t.Fatal("an application booted with a refused cleanup")
	}
	for i, want := range []string{
		`invalid resource ID "card reader" of provider billing: it must not be empty or contain spaces or control characters`,
		`invalid task ID "card reader" of provider billing: it must not be empty or contain spaces or control characters`,
		"resource cleanup requires a callback",
	} {
		if len(refused) != 3 || !errors.Is(refused[i], fault.Invalid) || !strings.Contains(refused[i].Error(), want) {
			t.Fatal(refused, "want", want)
		}
	}
	if !strings.Contains(err.Error(), "card reader") {
		t.Fatal("the start error hides the refused name", err)
	}
}
