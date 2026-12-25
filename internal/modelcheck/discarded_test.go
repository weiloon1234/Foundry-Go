package modelcheck

import (
	"go/ast"
	"strings"
	"testing"
)

func TestDiscardedBuilderResult(t *testing.T) {
	const pre = `package sample
import "github.com/weiloon1234/Foundry-Go/database/orm"
type User struct{ ID int64 }
type Filter struct{ orm.Query[User] }
type Plain struct{}
func (p Plain) With() Plain { return p }
var Users orm.Table[User, int64]
var shared orm.Query[User]
var active orm.Predicate[User]
func record(q orm.Query[User]) orm.Query[User] { return q }
func list(q orm.Query[User], filter Filter, plain Plain, narrow bool) ([]User, error) {
`
	const assign = "assign the result: "
	const use = "use the returned value, for example in the call that runs the query"
	for _, tc := range []struct{ name, body, subject, fix string }{
		{"method", "if narrow { q.Where(active) }", "orm.Query.Where", assign + "q = q.Where(...)"},
		{"parenthesized", "(q.Where(active))", "orm.Query.Where", assign + "q = q.Where(...)"},
		{"package function", "orm.OrderBy(q, \"id\")", "orm.OrderBy", assign + "q = orm.OrderBy(q, ...)"},
		{"explicit instance", "orm.OrderBy[User](q, \"id\")", "orm.OrderBy", assign + "q = orm.OrderBy[User](q, ...)"},
		{"chain", "Users.Query().Where(active)", "orm.Query.Where", use},
		{"package variable", "shared.Where(active)", "orm.Query.Where", use},
		{"embedded query", "filter.Where(active)", "orm.Query.Where", use},
		{"assigned", "q = q.Where(active)", "", ""},
		{"explicitly dropped", "_ = q.Where(active)", "", ""},
		{"argument", "orm.All(q.Where(active))", "", ""},
		{"pointer receiver", "q.Reset()", "", ""},
		{"other result", "q.Check()", "", ""},
		{"other package", "plain.With()", "", ""},
		{"application function", "record(q)", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, file := range []string{"sample.go", "sample_test.go"} {
				a, syntax := testAnalysisNamed(t, file, pre+tc.body+"\nreturn orm.All(q)\n}\n")
				got := a.CheckPackage([]*ast.File{syntax})
				if tc.subject == "" {
					if len(got) != 0 {
						t.Fatalf("%s: unexpected findings %v", file, got)
					}
					continue
				}
				if len(got) != 1 || got[0].Subject != tc.subject || got[0].Fix != tc.fix || got[0].Line != 12 {
					t.Fatalf("%s: findings %v; want %s, %q", file, got, tc.subject, tc.fix)
				}
				if text := got[0].String(); !strings.Contains(text, "[query-discarded] ") || !strings.HasSuffix(text, "Foundry guide: model-queries#recipe-read-models") {
					t.Fatalf("%s: finding lost its rule or guide: %s", file, text)
				}
			}
		})
	}
}
