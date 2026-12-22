package modelcheck

import (
	"fmt"
	"go/token"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/internal/generate"
)

func TestEscapeStringsAreDecodedExactly(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"hex", `E'vo\x69d'`, "void"},
		{"single letters", `E'a\nb\tc\\d\'e\bf\fg\rh'`, "a\nb\tc\\d'e\bf\fg\rh"},
		{"octal", `E'\101\60'`, "A0"},
		{"unicode", `E'A\U00000042'`, "AB"},
		{"surrogate pair", `E'😀'`, "\U0001F600"},
		{"any other character is itself", `E'x\qy'`, "xqy"},
		{"hex without digits is the letter", `E'\xg'`, "xg"},
		{"doubled quote", `E'it''s'`, "it's"},
		{"lower case prefix", `e'a\nb'`, "a\nb"},
		{"multibyte text", `E'éé'`, "éé"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokens := scanned(t, tc.src)
			if len(tokens) != 1 || tokens[0].kind != sqlString || tokens[0].text != tc.want {
				t.Fatalf("%q read as %+v, want %q", tc.src, tokens, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, src string }{
		{"short unicode escape", `E'\u12'`},
		{"zero octal", `E'\0'`},
		{"octal above 255", `E'\400'`},
		{"zero hex", `E'\x00'`},
		{"invalid UTF-8 from a byte", `E'\xff'`},
		{"lone high surrogate", `E'\uD800'`},
		{"lone low surrogate", `E'\uDC00'`},
		{"unterminated escape", `E'abc\`},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			if _, err := scanSQL(tc.src); err == nil || !strings.Contains(err.Error(), "escape string") {
				t.Fatalf("%q: %v", tc.src, err)
			}
		})
	}
	if got := strings.Join(evaluateCheck(t, `status IN (E'vo\x69d', E'a\nb')`, "status", false, strs("void", "a\nb", "x")...), " "); got != "true true false" {
		t.Fatalf("a list holding escape strings decides %s", got)
	}
}

func TestIdentifiersAreComparedAsPostgreSQLDoes(t *testing.T) {
	watch := map[string]map[string]bool{"invoices": {"status": true}}
	good := `CREATE TABLE invoices (id uuid, status text CHECK (status IN ('draft', 'paid', 'void')))`
	t.Run("another schema's table is another table", func(t *testing.T) {
		h, _ := replay(watch, []string{good, `CREATE TABLE archive.invoices (id uuid, status text CHECK (status IN ('draft', 'paid')))`})
		if got := lists(h, "invoices", "status"); !slices.Equal(got, []string{`unnamed=draft paid void`}) {
			t.Fatalf("public invoices: %q", got)
		}
		if got := lists(h, "archive.invoices", "status"); !slices.Equal(got, []string{`unnamed=draft paid`}) {
			t.Fatalf("archive.invoices: %q", got)
		}
	})
	t.Run("a statement about another schema never touches the model's history", func(t *testing.T) {
		h, _ := replay(watch, []string{good}, []string{`ALTER TABLE archive.invoices DROP CONSTRAINT invoices_status_check`, `DROP TABLE archive.invoices`, `ALTER TABLE other.invoices RENAME COLUMN status TO state`})
		if got := lists(h, "invoices", "status"); len(got) != 1 || tableOf(h, "invoices").dynamic["status"] != "" {
			t.Fatalf("public invoices changed: %q %v", got, tableOf(h, "invoices").dynamic)
		}
	})
	t.Run("a public qualifier is the default schema", func(t *testing.T) {
		h, _ := replay(watch, []string{good}, []string{`ALTER TABLE public.invoices DROP CONSTRAINT invoices_status_check`})
		if got := lists(h, "invoices", "status"); len(got) != 0 {
			t.Fatalf("the drop must reach the public table: %q", got)
		}
	})
	t.Run("a model table declared with its schema", func(t *testing.T) {
		keyed := map[string]map[string]bool{"archive.invoices": {"status": true}}
		h, _ := replay(keyed, []string{good, `CREATE TABLE archive.invoices (id uuid, status text CHECK (status IN ('draft')))`})
		if got := lists(h, "archive.invoices", "status"); !slices.Equal(got, []string{`unnamed=draft`}) {
			t.Fatalf("archive.invoices: %q", got)
		}
	})
	t.Run("a quoted column keeps its case and an unquoted one is folded", func(t *testing.T) {
		h, _ := replay(nil, []string{`CREATE TABLE t ("Status" text CHECK ("Status" IN ('a')), status text CHECK (STATUS IN ('b')))`})
		if got := lists(h, "t", "status"); len(got) != 1 || !strings.HasSuffix(got[0], `=b`) {
			t.Fatalf("status: %q", got)
		}
		if got := lists(h, "t", "Status"); len(got) != 1 || !strings.HasSuffix(got[0], `=a`) {
			t.Fatalf("Status: %q", got)
		}
	})
	t.Run("a quoted lower-case name is the unquoted name", func(t *testing.T) {
		h, _ := replay(nil, []string{`CREATE TABLE "t" ("status" text CHECK (status IN ('a')))`}, []string{`ALTER TABLE T DROP CONSTRAINT "t_status_check"`})
		if got := lists(h, "t", "status"); len(got) != 0 {
			t.Fatalf("%q", got)
		}
	})
	t.Run("a constraint name is case-sensitive when quoted", func(t *testing.T) {
		h, _ := replay(nil, []string{`CREATE TABLE t (status text CONSTRAINT "T_Check" CHECK (status IN ('a')))`}, []string{`ALTER TABLE t DROP CONSTRAINT t_check`})
		if got := lists(h, "t", "status"); len(got) != 1 {
			t.Fatalf("a different name must not drop the constraint: %q", got)
		}
		h, _ = replay(nil, []string{`CREATE TABLE t (status text CONSTRAINT "T_Check" CHECK (status IN ('a')))`}, []string{`ALTER TABLE t DROP CONSTRAINT "T_Check"`})
		if got := lists(h, "t", "status"); len(got) != 0 {
			t.Fatalf("the exact name drops it: %q", got)
		}
	})
	t.Run("search_path makes unqualified names unreadable for its migration", func(t *testing.T) {
		for _, set := range []string{`SET search_path TO archive`, `SET LOCAL search_path = archive, public`, `SELECT set_config('search_path', 'archive', true)`} {
			h, _ := replay(watch, []string{good}, []string{`ALTER TABLE invoices DROP CONSTRAINT invoices_status_check`, set, `ALTER TABLE invoices ADD CONSTRAINT invoices_status_check CHECK (status IN ('draft'))`})
			state := tableOf(h, "invoices")
			if state.dynamic["status"] == "" || !strings.Contains(state.dynamic["status"], "a search_path change at m2.go:") {
				t.Fatalf("%s: dynamic %v", set, state.dynamic)
			}
		}
		h, _ := replay(watch, []string{good}, []string{`SET search_path TO archive`, `ALTER TABLE public.invoices DROP CONSTRAINT invoices_status_check`})
		if len(lists(h, "invoices", "status")) != 0 || tableOf(h, "invoices").dynamic["status"] != "" {
			t.Fatalf("a qualified name is still exact: %q %v", lists(h, "invoices", "status"), tableOf(h, "invoices").dynamic)
		}
		h, _ = replay(watch, []string{good}, []string{`SET search_path TO archive`}, []string{`ALTER TABLE invoices ADD CONSTRAINT other CHECK (status IN ('draft'))`})
		if tableOf(h, "invoices").dynamic["status"] != "" {
			t.Fatalf("search_path applies to its own migration only: %v", tableOf(h, "invoices").dynamic)
		}
	})
	t.Run("SET SCHEMA and schema statements are not followed", func(t *testing.T) {
		h, _ := replay(watch, []string{good}, []string{`ALTER TABLE invoices SET SCHEMA archive`})
		if !strings.Contains(tableOf(h, "invoices").dynamic["status"], "SET SCHEMA at m2.go:") {
			t.Fatalf("dynamic %v", tableOf(h, "invoices").dynamic)
		}
		h, _ = replay(watch, []string{good}, []string{`ALTER SCHEMA public RENAME TO old`})
		if !strings.Contains(tableOf(h, "invoices").dynamic["status"], "ALTER SCHEMA at m2.go:") {
			t.Fatalf("dynamic %v", tableOf(h, "invoices").dynamic)
		}
		h, _ = replay(watch, []string{`CREATE TABLE s.invoices (status text CHECK (status IN ('a')))`}, []string{`DROP SCHEMA s CASCADE`})
		if tableOf(h, "s.invoices") != nil {
			t.Fatal("DROP SCHEMA drops its tables")
		}
	})
}

// TestUnnamedCheckNamesAreNeverGuessed shows an unnamed constraint stays unnamed:
// PostgreSQL chooses its name over the whole schema, which the rule cannot see.
func TestUnnamedCheckNamesAreNeverGuessed(t *testing.T) {
	for _, tc := range []struct {
		name       string
		migrations [][]string
	}{
		{"a column constraint", [][]string{{`CREATE TABLE t (id int, status text CHECK (status IN ('a')))`}}},
		{"a table constraint", [][]string{{`CREATE TABLE t (status text, paid int, CHECK (status IN ('a') AND paid > 0))`}}},
		{"a name another table's constraint may have taken", [][]string{{`CREATE TABLE other (status text CONSTRAINT t_status_check CHECK (status IN ('a')))`}, {`CREATE TABLE t (status text CHECK (status IN ('a')))`}}},
		{"added later", [][]string{{`CREATE TABLE t (status text)`}, {`ALTER TABLE t ADD CHECK (status IN ('a'))`}}},
		{"a table the history did not create", [][]string{{`ALTER TABLE t ADD CHECK (status IN ('a'))`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, problems := replay(nil, tc.migrations...)
			if len(problems) != 0 {
				t.Fatal(problems)
			}
			for _, c := range tableOf(h, "t").checks {
				if c.known() || c.name != "" {
					t.Fatalf("an unnamed constraint got the name %q", c.name)
				}
			}
		})
	}
	t.Run("an explicit name is known", func(t *testing.T) {
		h, _ := replay(nil, []string{`CREATE TABLE t (status text CONSTRAINT keep_me CHECK (status IN ('a')))`})
		if c := tableOf(h, "t").checks[0]; !c.known() || c.name != "keep_me" {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("a drop removes an unnamed constraint only by its exact default name", func(t *testing.T) {
		const oneColumn = `CREATE TABLE t (status text, paid int, CHECK (status IN ('a')))`
		const twoColumns = `CREATE TABLE t (status text, paid int, CHECK (status IN ('a') AND paid > 0))`
		for _, tc := range []struct {
			name, create, drop string
			kept               int
		}{
			{"one column, its default name", oneColumn, `DROP CONSTRAINT t_status_check`, 0},
			{"one column, IF EXISTS and its default name", oneColumn, `DROP CONSTRAINT IF EXISTS t_status_check`, 0},
			{"one column, the other default name (review X2)", oneColumn, `DROP CONSTRAINT IF EXISTS t_check`, 1},
			{"two columns, its default name", twoColumns, `DROP CONSTRAINT t_check`, 0},
			{"two columns, the single-column name (review X1)", twoColumns, `DROP CONSTRAINT IF EXISTS t_status_check`, 1},
			{"two columns, a name over a column it does not use", twoColumns, `DROP CONSTRAINT IF EXISTS t_other_check`, 1},
			{"a name that is not a default name at all", oneColumn, `DROP CONSTRAINT IF EXISTS keep_me`, 1},
		} {
			h, _ := replay(nil, []string{tc.create}, []string{`ALTER TABLE t ` + tc.drop})
			if got := len(tableOf(h, "t").checks); got != tc.kept {
				t.Fatalf("%s: %d constraints left, want %d", tc.name, got, tc.kept)
			}
		}
		// Two unnamed checks and a drop of the name only one of them has (review X5).
		h, _ := replay(nil, []string{`CREATE TABLE t (status text, paid int, CHECK (status IN ('a')), CHECK (status IN ('a') AND paid > 0))`}, []string{`ALTER TABLE t DROP CONSTRAINT IF EXISTS t_check`})
		if checks := tableOf(h, "t").checks; len(checks) != 1 || checks[0].defaultName != "t_status_check" {
			t.Fatalf("t_check is the name of the two-column check only: %+v", checks)
		}
		// Two unnamed single-column checks: PostgreSQL names the second t_status_check1
		// (review X5), so a drop of t_check removes neither and a drop of
		// t_status_check removes the first only.
		const twoUnnamed = `CREATE TABLE t (status text, CHECK (status IN ('a')), CHECK (status IN ('a', 'b')))`
		h, _ = replay(nil, []string{twoUnnamed}, []string{`ALTER TABLE t DROP CONSTRAINT IF EXISTS t_check`})
		checks := tableOf(h, "t").checks
		if len(checks) != 2 || checks[0].defaultName != "t_status_check" || checks[1].defaultName != "t_status_check1" {
			t.Fatalf("%+v", checks)
		}
		h, _ = replay(nil, []string{twoUnnamed}, []string{`ALTER TABLE t DROP CONSTRAINT t_status_check`})
		if checks := tableOf(h, "t").checks; len(checks) != 1 || checks[0].defaultName != "t_status_check1" {
			t.Fatalf("%+v", checks)
		}
	})
	t.Run("the default name is shortened as PostgreSQL does", func(t *testing.T) {
		table := strings.Repeat("t", 40)
		column := strings.Repeat("c", 40)
		got := defaultCheckName(table, map[string]bool{column: true}, 0)
		if len(got) != maxIdentifier || !strings.HasSuffix(got, "_check") || !strings.HasPrefix(got, strings.Repeat("t", 28)) {
			t.Fatalf("%q (%d bytes)", got, len(got))
		}
		if multibyte := defaultCheckName(strings.Repeat("é", 40), nil, 0); !utf8.ValidString(multibyte) || len(multibyte) != 62 {
			t.Fatalf("a shortened name stays whole characters: %q (%d bytes)", multibyte, len(multibyte))
		}
	})
}

func TestUnnamedConstraintIsDescribedByItsPlace(t *testing.T) {
	watch := map[string]map[string]bool{"admins": {"permissions": true}}
	field := enumField{model: "Admin", field: "Permissions", table: "admins", column: "permissions", enum: "Permission",
		cases: enumCases("a", "b"), expected: enumCases("a", "b"), enumPackage: &generate.AnalysisPackage{Fset: token.NewFileSet()}}
	t.Run("a missing case", func(t *testing.T) {
		h, _ := replay(watch, []string{`ALTER TABLE admins ADD CHECK (permissions IN ('a'))`})
		findings, _ := compareField(field, h)
		if len(findings) != 1 || !strings.Contains(findings[0].Problem, "is rejected by the unnamed CHECK on admins.permissions, last written at m1.go:10") ||
			strings.Contains(findings[0].Problem, "admins_permissions_check") ||
			!strings.Contains(findings[0].Fix, "add a new migration that drops the unnamed CHECK (ALTER TABLE admins DROP CONSTRAINT IF EXISTS admins_permissions_check, PostgreSQL's default name for it) and re-declares the constraint with this list: 'a', 'b'") {
			t.Fatalf("%v", findings)
		}
	})
	t.Run("an unreadable list names PostgreSQL's default and never asks for a database", func(t *testing.T) {
		h, _ := replay(watch, []string{`ALTER TABLE admins ADD CHECK (lower(permissions) IN ('a'))`})
		findings, _ := compareField(field, h)
		if len(findings) != 1 || !strings.Contains(findings[0].Problem, "the unnamed CHECK at m1.go:10: the column is used in a function call") ||
			!strings.Contains(findings[0].Fix, `ALTER TABLE admins DROP CONSTRAINT IF EXISTS admins_permissions_check (admins_permissions_check is PostgreSQL's default name for this unnamed CHECK`) ||
			!strings.Contains(findings[0].Fix, `ALTER TABLE admins ADD CONSTRAINT admins_permissions_values CHECK (...)`) ||
			strings.Contains(findings[0].Problem+findings[0].Fix, `\d`) || strings.Contains(findings[0].Problem+findings[0].Fix, "psql") {
			t.Fatalf("%v", findings)
		}
	})
	t.Run("a table constraint over two columns gets the table's default name", func(t *testing.T) {
		h, _ := replay(watch, []string{`CREATE TABLE admins (permissions text, other int, CHECK (lower(permissions) IN ('a') AND other > 0))`})
		findings, _ := compareField(field, h)
		if len(findings) != 1 || !strings.Contains(findings[0].Fix, `DROP CONSTRAINT IF EXISTS admins_check (admins_check is PostgreSQL's default name`) {
			t.Fatalf("%v", findings)
		}
	})
	t.Run("a name that needs quotes is quoted", func(t *testing.T) {
		h, _ := replay(watch, []string{`CREATE TABLE admins (permissions text CONSTRAINT "Perm Check" CHECK (lower(permissions) IN ('a')))`})
		findings, _ := compareField(field, h)
		if len(findings) != 1 || !strings.Contains(findings[0].Fix, `DROP CONSTRAINT "Perm Check" and`) {
			t.Fatalf("%v", findings)
		}
	})
}

func TestTypesAndCopiedTablesAreUnreadable(t *testing.T) {
	watch := map[string]map[string]bool{"t": {"status": true}, "u": {"status": true}}
	field := enumField{model: "Row", field: "Status", table: "t", column: "status", enum: "Status",
		cases: enumCases("a"), expected: enumCases("a"), enumPackage: &generate.AnalysisPackage{Fset: token.NewFileSet()}}
	for _, tc := range []struct {
		name, want string
		migrations [][]string
	}{
		{"database enum type", "a database enum type created at m1.go:10", [][]string{{`CREATE TYPE st AS ENUM ('a')`, `CREATE TABLE t (id int, status st)`}}},
		{"domain", "a domain created at m1.go:10", [][]string{{`CREATE DOMAIN st AS text CHECK (VALUE IN ('a'))`, `CREATE TABLE t (id int, status st NOT NULL)`}}},
		{"qualified domain", "a domain created at m1.go:10", [][]string{{`CREATE DOMAIN public.st AS text`, `CREATE TABLE t (status public.st)`}}},
		{"column added with the type", "a database enum type", [][]string{{`CREATE TYPE st AS ENUM ('a')`, `CREATE TABLE t (id int)`}, {`ALTER TABLE t ADD COLUMN status st`}}},
		{"column changed to the type", "a database enum type", [][]string{{`CREATE TYPE st AS ENUM ('a')`, `CREATE TABLE t (status text)`}, {`ALTER TABLE t ALTER COLUMN status TYPE st USING status::st`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := replay(watch, tc.migrations...)
			findings, compared := compareField(field, h)
			if compared || len(findings) != 1 || !strings.Contains(findings[0].Problem, "cannot be read statically: the column's type st is "+tc.want) ||
				!strings.Contains(findings[0].Fix, "constrain the column with a literal list in a new migration: ALTER TABLE t ADD CONSTRAINT t_status_values CHECK (status IN (...))") {
				t.Fatalf("%v", findings)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		later []string
	}{
		{"a column changed away from the type", []string{`ALTER TABLE t ALTER COLUMN status TYPE text USING status::text`}},
		{"a column of the type dropped and added again as text", []string{`ALTER TABLE t DROP COLUMN status`, `ALTER TABLE t ADD COLUMN status text`}},
	} {
		t.Run(tc.name+" is not a finding", func(t *testing.T) {
			h, _ := replay(watch, []string{`CREATE TYPE st AS ENUM ('a')`, `CREATE TABLE t (id int, status st)`}, tc.later)
			if findings, _ := compareField(field, h); len(findings) != 0 {
				t.Fatalf("%v", findings)
			}
		})
	}
	t.Run("a renamed table keeps what its column's type says", func(t *testing.T) {
		h, _ := replay(watch, []string{`CREATE TYPE st AS ENUM ('a')`, `CREATE TABLE old (status st)`}, []string{`ALTER TABLE old RENAME TO t`})
		findings, compared := compareField(field, h)
		if compared || len(findings) != 1 || !strings.Contains(findings[0].Problem, "the column's type st is a database enum type") {
			t.Fatalf("%v compared=%v", findings, compared)
		}
	})
	t.Run("an ordinary type is not a finding", func(t *testing.T) {
		h, _ := replay(watch, []string{`CREATE TYPE other AS ENUM ('a')`, `CREATE TABLE t (status text, note other)`})
		if findings, _ := compareField(field, h); len(findings) != 0 {
			t.Fatalf("%v", findings)
		}
	})
	for _, tc := range []struct{ name, create string }{
		{"LIKE", `CREATE TABLE u (LIKE t INCLUDING ALL)`},
		{"INHERITS", `CREATE TABLE u (id int) INHERITS (t)`},
		{"PARTITION OF", `CREATE TABLE u PARTITION OF t FOR VALUES IN (1)`},
	} {
		t.Run(tc.name+" copies constraints the rule cannot see", func(t *testing.T) {
			h, _ := replay(watch, []string{`CREATE TABLE t (status text CHECK (status IN ('a')))`, tc.create})
			if tableOf(h, "u").unread("status") == "" {
				t.Fatalf("%+v", tableOf(h, "u"))
			}
		})
	}
	for _, tc := range []struct{ name, create string }{
		{"LIKE", `CREATE TABLE draft (LIKE source INCLUDING ALL)`},
		{"INHERITS", `CREATE TABLE draft (id int) INHERITS (source)`},
		{"CREATE TABLE AS", `CREATE TABLE draft AS SELECT * FROM source`},
	} {
		const rename, bound = `ALTER TABLE draft RENAME TO t`, `ALTER TABLE %s ADD CONSTRAINT s CHECK (status IN ('a'))`
		t.Run(tc.name+" stays unreadable when the table takes the model's name", func(t *testing.T) {
			h, _ := replay(watch, []string{tc.create}, []string{rename})
			findings, compared := compareField(field, h)
			if compared || len(findings) != 1 || !strings.Contains(findings[0].Problem, "cannot be read statically") {
				t.Fatalf("%v compared=%v", findings, compared)
			}
		})
		t.Run(tc.name+" is readable once a literal list bounds the column", func(t *testing.T) {
			for name, migrations := range map[string][][]string{
				"before the rename": {{tc.create, fmt.Sprintf(bound, "draft")}, {rename}},
				"after the rename":  {{tc.create}, {rename, fmt.Sprintf(bound, "t")}},
			} {
				h, _ := replay(watch, migrations...)
				if findings, compared := compareField(field, h); !compared || len(findings) != 0 {
					t.Fatalf("%s: %v compared=%v", name, findings, compared)
				}
			}
		})
	}
	for _, tc := range []struct {
		name  string
		later []string
	}{
		{"a dropped column's name is taken by a copied one", []string{`ALTER TABLE draft DROP COLUMN status`, `ALTER TABLE draft RENAME COLUMN legacy TO status`}},
		{"a DO block follows the literal list", []string{`ALTER TABLE draft ADD CHECK (status IN ('a'))`, `DO $$ BEGIN ALTER TABLE draft ADD CONSTRAINT x CHECK (status <> 'a'); END $$`}},
	} {
		t.Run("a copied table stays unreadable when "+tc.name, func(t *testing.T) {
			h, _ := replay(watch, []string{`CREATE TABLE draft (LIKE source INCLUDING ALL)`}, tc.later, []string{`ALTER TABLE draft RENAME TO t`})
			if findings, compared := compareField(field, h); compared || len(findings) != 1 {
				t.Fatalf("%v compared=%v", findings, compared)
			}
		})
	}
	t.Run("a statement that changes pg_constraint touches every table", func(t *testing.T) {
		h, _ := replay(watch, []string{`CREATE TABLE t (status text CHECK (status IN ('a')))`}, []string{`UPDATE pg_constraint SET consrc = 'x'`})
		if !strings.Contains(tableOf(h, "t").dynamic["status"], "a statement that changes pg_constraint at m2.go:10") {
			t.Fatalf("%v", tableOf(h, "t").dynamic)
		}
	})
}

// TestARenameConcernsOnlyWhatItCanChange shows a renamed column or constraint is a
// finding only where a tracked CHECK concerns it, or where what is recorded about
// the column moves to an enum column.
func TestARenameConcernsOnlyWhatItCanChange(t *testing.T) {
	watch := map[string]map[string]bool{"t": {"status": true}}
	const keyed = `CREATE TABLE t (id int, name text, status text)`
	const bounded = `CREATE TABLE t (name text, status text, amount int CHECK (amount > 0))`
	for _, tc := range []struct {
		name   string
		before []string
		rename string
		want   string
	}{
		{"another column", []string{keyed}, `ALTER TABLE t RENAME COLUMN name TO full_name`, ""},
		{"a key", []string{keyed}, `ALTER TABLE t RENAME CONSTRAINT t_pkey1 TO t_pkey`, ""},
		{"a column beside a CHECK on another", []string{bounded}, `ALTER TABLE t RENAME COLUMN name TO full_name`, ""},
		{"a key beside a CHECK", []string{bounded}, `ALTER TABLE t RENAME CONSTRAINT t_pkey1 TO t_pkey`, ""},
		{"a replacement column", []string{`CREATE TABLE t (status text)`, `ALTER TABLE t ADD COLUMN status_new text`, `ALTER TABLE t DROP COLUMN status`},
			`ALTER TABLE t RENAME COLUMN status_new TO status`, ""},
		{"a CHECK constraint", []string{`CREATE TABLE t (status text CONSTRAINT c CHECK (status IN ('a')))`}, `ALTER TABLE t RENAME CONSTRAINT c TO d`,
			"constraint c was added at m1.go:10, and a RENAME at m2.go:10 may have changed it"},
		{"a column its CHECK mentions", []string{`CREATE TABLE t (status_new text CHECK (status_new IN ('a')))`}, `ALTER TABLE t RENAME COLUMN status_new TO status`,
			"a RENAME at m2.go:10, so the rule cannot tell"},
		{"a column of a database enum type", []string{`CREATE TYPE st AS ENUM ('a')`, `CREATE TABLE t (status_new st)`}, `ALTER TABLE t RENAME COLUMN status_new TO status`,
			"the column's type st is a database enum type"},
		{"a column a DO block constrained", []string{`CREATE TABLE t (status_new text)`, `DO $$ BEGIN ALTER TABLE t ADD CONSTRAINT c CHECK (status_new IN ('a')); END $$`},
			`ALTER TABLE t RENAME COLUMN status_new TO status`, "a DO block at m1.go:11"},
		{"a column a DO block added", []string{`CREATE TABLE t (status text)`, `DO $$ BEGIN ALTER TABLE t ADD COLUMN status_new text CHECK (status_new IN ('a')); END $$`, `ALTER TABLE t DROP COLUMN status`},
			`ALTER TABLE t RENAME COLUMN status_new TO status`, "a RENAME at m2.go:10, so the rule cannot tell"},
		{"a column a search_path migration constrained", []string{`CREATE TABLE public.t (status text, status_new text)`, `SET search_path TO public`, `ALTER TABLE t ADD CHECK (status_new IN ('a'))`, `ALTER TABLE public.t DROP COLUMN status`},
			`ALTER TABLE public.t RENAME COLUMN status_new TO status`, "a search_path change at m1.go:11"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := replay(watch, tc.before, []string{tc.rename})
			findings, _ := compareField(textField("t", "status", "a"), h)
			if tc.want == "" && len(findings) != 0 || tc.want != "" && (len(findings) != 1 || !strings.Contains(findings[0].Problem, tc.want)) {
				t.Fatalf("%v", findings)
			}
		})
	}
}

// registrationModule exercises how a migration is recognised and registered.
var registrationModule = map[string]string{
	"enums.go": `package app

//foundry:enum
type Kind string

const (
	KindX Kind = "x"
)
`,
	"models.go": `package app

import "github.com/weiloon1234/Foundry-Go/model"

//foundry:model table=notes var=Notes key=ID
type Note struct {
	ID   model.ID[Note]
	Kind Kind
}
`,
	"migrations.go": `package app

import "github.com/weiloon1234/Foundry-Go/database/migrate"

func First() migrate.Definition {
	return migrate.Definition{Key: migrate.Key{Origin: "app", ID: "001_first"}, Version: "v0.1.0", SQL: []string{
		§CREATE TABLE notes (id uuid PRIMARY KEY, kind text)§,
	}}
}

// Registered by a function value, not a call.
func ByValue() migrate.Definition {
	return migrate.Definition{Key: migrate.Key{Origin: "app", ID: "002_by_value"}, Version: "v0.1.0", SQL: []string{§SELECT 1§}}
}

// Builds the definition in a local and returns it; never registered.
func LocalNeverRegistered() migrate.Definition {
	d := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "003_local"}, Version: "v0.1.0", SQL: []string{§SELECT 2§}}
	return d
}

// The same shape with a var declaration, registered by a call.
func LocalRegistered() migrate.Definition {
	var d migrate.Definition = migrate.Definition{Key: migrate.Key{Origin: "app", ID: "004_local_registered"}, Version: "v0.1.0", SQL: []string{§SELECT 3§}}
	return d
}

// A helper: it changes the definition, so the rule cannot call it a migration.
func Helper() migrate.Definition {
	d := migrate.Definition{Key: migrate.Key{Origin: "app", ID: "005_helper"}, Version: "v0.1.0", SQL: []string{§SELECT 4§}}
	d.Version = "v0.2.0"
	return d
}

// A helper with a parameter.
func Parameterised(id string) migrate.Definition {
	return migrate.Definition{Key: migrate.Key{Origin: "app", ID: "006_param"}, Version: "v0.1.0", SQL: []string{§SELECT 5§}}
}

var byValue = []func() migrate.Definition{ByValue}

func All() []migrate.Definition {
	list := []migrate.Definition{First(), LocalRegistered()}
	for _, f := range byValue {
		list = append(list, f())
	}
	return list
}
`,
}

func TestMigrationRegistrationShapes(t *testing.T) {
	dir := enumModule(t, source(registrationModule))
	report, err := Check(t.Context(), dir, []string{"./..."})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range report.Findings {
		got = append(got, strings.TrimPrefix(d.String(), dir+"/"))
	}
	want := []string{
		(`migrations.go:17:6: [migration-unregistered] migration LocalNeverRegistered (app/003_local): is never listed with the application's other migrations, so it never runs; add LocalNeverRegistered() to the list of migrate.Definition values the application registers, or delete the file. Foundry guide: migrations-and-seeding#recipe-register-migration`),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("findings\n got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func integerCases(values ...string) []generate.EnumCase {
	var cases []generate.EnumCase
	for _, v := range values {
		cases = append(cases, generate.EnumCase{Name: "Level" + v, Value: v, Integer: true})
	}
	return cases
}

// TestFindingsReadAsSentences holds the three message defects of the review: the
// verb agrees with the number of values, an opaque CREATE TABLE is a noun phrase
// that fits its sentence, and a domain or database enum type is named once.
func TestFindingsReadAsSentences(t *testing.T) {
	level := func(table string) enumField {
		return enumField{model: "Member", field: "Level", table: table, column: "level", enum: "Level",
			cases: integerCases("0", "1", "2", "4"), expected: integerCases("0", "1", "2", "4"), enumPackage: &generate.AnalysisPackage{Fset: token.NewFileSet()}}
	}
	watch := map[string]map[string]bool{"members": {"level": true}, "t": {"level": true}}
	for _, tc := range []struct{ name, expr, want string }{
		{"one value", `level IN (0, 1, 2, 4, 5)`, "holds 5, which is not an enum case"},
		{"two values", `level IN (0, 1, 2, 3, 4, 5)`, "holds 3, 5, which are not enum cases"},
		{"one value in a list", `level IN (0, 1, 2, 3, 4)`, "holds 3, which is not an enum case"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := replay(watch, []string{`CREATE TABLE members (level integer CONSTRAINT members_level CHECK (` + tc.expr + `))`})
			findings, _ := compareField(level("members"), h)
			if len(findings) != 1 || !strings.Contains(findings[0].Problem, tc.want) {
				t.Fatalf("%v", findings)
			}
		})
	}
	t.Run("a range is not a list, so the column is open and holds no value", func(t *testing.T) {
		h, _ := replay(watch, []string{`CREATE TABLE members (level integer CHECK (level BETWEEN 0 AND 5))`})
		if findings, _ := compareField(level("members"), h); len(findings) != 0 {
			t.Fatalf("%v", findings)
		}
	})
	t.Run("a range between cases is not a value the column holds", func(t *testing.T) {
		h, _ := replay(watch, []string{`CREATE TABLE members (level integer CHECK (level BETWEEN 0 AND 4))`})
		if findings, compared := compareField(level("members"), h); len(findings) != 0 || !compared {
			t.Fatalf("%v compared=%v", findings, compared)
		}
	})
	field := enumField{model: "Row", field: "Status", table: "t", column: "status", enum: "Status",
		cases: enumCases("a"), expected: enumCases("a"), enumPackage: &generate.AnalysisPackage{Fset: token.NewFileSet()}}
	watch = map[string]map[string]bool{"t": {"status": true}}
	for _, tc := range []struct{ name, sql, want string }{
		{"CREATE TABLE AS", `CREATE TABLE t AS SELECT 1 AS status`, "a CREATE TABLE at m1.go:10 that does not list its columns, so the rule cannot tell which constraints the column has"},
		{"LIKE", `CREATE TABLE t (LIKE other INCLUDING ALL)`, "a CREATE TABLE at m1.go:10 that copies columns and constraints with LIKE, so the rule cannot tell which constraints the column has"},
		{"INHERITS", `CREATE TABLE t (id int) INHERITS (other)`, "a CREATE TABLE at m1.go:10 that inherits constraints from another table, so the rule cannot tell which constraints the column has"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := replay(watch, []string{tc.sql})
			findings, _ := compareField(field, h)
			if len(findings) != 1 || !strings.HasSuffix(findings[0].Problem, "cannot be read statically: "+tc.want) {
				t.Fatalf("%v", findings)
			}
		})
	}
	t.Run("a domain is named once", func(t *testing.T) {
		h, _ := replay(watch, []string{`CREATE DOMAIN st AS text`, `CREATE TABLE t (status st)`})
		findings, _ := compareField(field, h)
		const want = "cannot be read statically: the column's type st is a domain created at m1.go:10, whose values the rule does not read"
		if len(findings) != 1 || !strings.HasSuffix(findings[0].Problem, want) {
			t.Fatalf("%v", findings)
		}
	})
}

// TestATaintedConstraintMattersOnlyForItsColumns shows a statement the rule cannot
// read makes a column unreadable only where a constraint the statement may have
// changed compares that column with literals.
func TestATaintedConstraintMattersOnlyForItsColumns(t *testing.T) {
	watch := map[string]map[string]bool{"offers": {"basis": true, "unit": true}}
	create := `CREATE TABLE offers (basis text, unit text, CONSTRAINT offers_shape CHECK ((basis = 'fixed' AND unit IS NULL) OR (basis = 'per_unit' AND unit IS NOT NULL)))`
	do := `DO $$ BEGIN ALTER TABLE offers DROP CONSTRAINT offers_shape; END $$`
	h, _ := replay(watch, []string{create}, []string{do})
	field := func(column string, cases ...string) enumField {
		return enumField{model: "Offer", field: "F", table: "offers", column: column, enum: "E",
			cases: enumCases(cases...), expected: enumCases(cases...), enumPackage: &generate.AnalysisPackage{Fset: token.NewFileSet()}}
	}
	if findings, _ := compareField(field("basis", "fixed", "per_unit"), h); len(findings) != 1 || !strings.Contains(findings[0].Problem, "cannot be read statically: constraint offers_shape was added at m1.go:10, and a DO block at m2.go:10 may have changed it") {
		t.Fatalf("basis is compared with literals by the constraint the block may have changed: %v", findings)
	}
	if findings, _ := compareField(field("unit", "kg"), h); len(findings) != 0 {
		t.Fatalf("unit is only tested for NULL there, so the block changes nothing about its values: %v", findings)
	}
}

// TestTheRuleDoesNotReasonAcrossColumns states the limit by design: a constraint
// that ties the enum column to another column whose own values are restricted by a
// second constraint is not detected, because the rule evaluates one column at a time.
func TestTheRuleDoesNotReasonAcrossColumns(t *testing.T) {
	watch := map[string]map[string]bool{"invoices": {"status": true}}
	h, _ := replay(watch, []string{`CREATE TABLE invoices (status text, other text,
		CONSTRAINT tie CHECK (status = other AND status IN ('draft','paid','void')),
		CONSTRAINT other_fixed CHECK (other = 'draft'))`})
	field := enumField{model: "Invoice", field: "Status", table: "invoices", column: "status", enum: "Status",
		cases: enumCases("draft", "paid", "void"), expected: enumCases("draft", "paid", "void"), enumPackage: &generate.AnalysisPackage{Fset: token.NewFileSet()}}
	if findings, _ := compareField(field, h); len(findings) != 0 {
		t.Fatalf("status can only be draft, which the rule does not see: %v", findings)
	}
}

// TestACaseTwoConstraintsRejectIsReportedOnce shows one finding names every
// constraint that rejects a case.
func TestACaseTwoConstraintsRejectIsReportedOnce(t *testing.T) {
	watch := map[string]map[string]bool{"t": {"status": true}}
	h, _ := replay(watch, []string{`CREATE TABLE t (status text, CONSTRAINT one CHECK (status IN ('a','b')), CONSTRAINT two CHECK (status <> 'c' AND status <> 'z'))`})
	field := enumField{model: "Row", field: "Status", table: "t", column: "status", enum: "Status",
		cases: enumCases("a", "b", "c"), expected: enumCases("a", "b", "c"), enumPackage: &generate.AnalysisPackage{Fset: token.NewFileSet()}}
	findings, _ := compareField(field, h)
	if len(findings) != 1 || !strings.Contains(findings[0].Problem, "case \"c\" (CaseC) can never be stored: it is rejected by constraint one on t.status, last written at m1.go:10 and constraint two on t.status, last written at m1.go:10") {
		t.Fatalf("%v", findings)
	}
}
