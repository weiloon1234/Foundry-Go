package generate

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestDirectiveMisspellings(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"model", "enum", "path", "dto", "query", "form", "multipart", "message", "config", "union"} {
		for _, prefix := range []string{"//foudry:", "// foundry:", "//foundry :", "//foundry-", "//foundry_"} {
			t.Run(prefix+kind, func(t *testing.T) {
				t.Parallel()
				comment := prefix + kind
				source := "package sample\n" + comment + "\ntype Record struct{}\n"
				if !mayDeclare([]byte(source)) {
					t.Fatal("prefilter skipped misspelling")
				}
				found, err := hasDeclarationDirective("models.go", []byte(source))
				if err != nil || !found {
					t.Fatalf("discovery: %t %v", found, err)
				}
				f, err := parser.ParseFile(token.NewFileSet(), "models.go", source, parser.ParseComments)
				if err != nil {
					t.Fatal(err)
				}
				_, _, err = directive(f.Decls[0].(*ast.GenDecl).Doc)
				if err == nil || !strings.Contains(err.Error(), "use //foundry:"+kind) {
					t.Fatalf("%s: %v", comment, err)
				}
			})
		}
	}
	group := &ast.CommentGroup{List: []*ast.Comment{{Text: "//foundry:unknown"}}}
	if _, _, err := directive(group); err == nil || !strings.Contains(err.Error(), "unsupported Foundry declaration directive") {
		t.Fatalf("unknown directive: %v", err)
	}
	dir := fixture(t, strings.Replace(simpleModel, "//foundry:model", "//foudry:model", 1))
	if _, err := generateFixture(t.Context(), Options{Dir: dir}); err == nil || !strings.Contains(err.Error(), "models.go:") {
		t.Fatalf("missing located typo error: %v", err)
	}
}

func TestModelCommentStaleness(t *testing.T) {
	t.Parallel()
	for name, changed := range map[string]string{
		"directive": strings.Replace(simpleModel, "table=accounts", "table=other_accounts", 1),
		"field":     strings.Replace(simpleModel, "Name string", "// Name is the revised label.\nName string", 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := fixture(t, simpleModel)
			if _, err := generateFixture(t.Context(), Options{Dir: dir}); err != nil {
				t.Fatal(err)
			}
			output := generatedSnapshot(t, dir)["models_foundry.gen.go"]
			if !strings.Contains(output, "Directives, field comments and the names of Mutate and Access methods are checked only by foundry generate --check.") {
				t.Fatal("missing limitation in generated header")
			}
			write(t, dir, "models.go", changed)
			if _, err := generateFixture(t.Context(), Options{Dir: dir, Check: true}); err == nil || !strings.Contains(err.Error(), "stale") {
				t.Fatalf("comment change: %v", err)
			}
			write(t, dir, "guard_test.go", `package sample
import("testing";"github.com/weiloon1234/Foundry-Go/database/orm")
func TestGuard(t *testing.T){if err:=orm.Check(Accounts);err!=nil{t.Fatal(err)}}`)
			if out, _, err := runFixtureGo(t, dir, "test", "-count=1", "-p", "4", "-run", "^TestGuard$", "."); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}
