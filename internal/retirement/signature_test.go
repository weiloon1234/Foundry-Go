package retirement

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const kitPackage = framework + "kit"

// signatureCheck judges the exported API of after against a recorded release of
// before, as a root whose baseline is release. The sources are the body of
// package kit.
func signatureCheck(t *testing.T, release, before, after string) error {
	t.Helper()
	return signatureCheckFiles(t, release, map[string]string{"kit/kit.go": "package kit\n\n" + before}, map[string]string{"kit/kit.go": "package kit\n\n" + after})
}

// signatureCheckFiles is signatureCheck over whole files, keyed by path.
func signatureCheckFiles(t *testing.T, release string, before, after map[string]string) error {
	t.Helper()
	surfaceOfSource := func(files map[string]string) []byte {
		root := t.TempDir()
		writeSource(t, root, "go.mod", "module "+strings.TrimSuffix(framework, "/")+"\n\ngo 1.22\n")
		for name, text := range files {
			writeSource(t, root, name, text)
		}
		data, err := Surface(root)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	root := removalRoot(t, strings.TrimSuffix(framework, "/"), "# Recorded at release "+release+".\n", "{}")
	baseline := "# Recorded at release " + release + ".\n" + string(surfaceOfSource(before))
	if err := os.WriteFile(filepath.Join(root, ReleaseSurfaceFile), []byte(baseline), 0o644); err != nil {
		t.Fatal(err)
	}
	return CheckRemovalsOf(root, surfaceOfSource(after))
}

func TestStableLineRefusesAChangedSignature(t *testing.T) {
	for _, test := range []struct {
		name, before, after, want string
	}{
		{"a function gains a parameter", "func F(a int) {}", "func F(a, b int) {}", "kit.F (func) changed signature since v1.0.0: was `(int)`, now `(int, int)`"},
		{"a result type changes", "func F() int { return 0 }", "func F() string { return \"\" }", "kit.F (func) changed signature since v1.0.0: was `() int`, now `() string`"},
		{"a function becomes variadic", "func F(a []int) {}", "func F(a ...int) {}", "was `([]int)`, now `(...int)`"},
		{"a value receiver becomes a pointer receiver", "type T struct{}\n\nfunc (T) M() {}", "type T struct{}\n\nfunc (*T) M() {}", "kit.T.M (method) changed signature since v1.0.0: was `()`, now `method* ()`"},
		{"a pointer receiver becomes a value receiver", "type T struct{}\n\nfunc (*T) M() {}", "type T struct{}\n\nfunc (T) M() {}", "kit.T.M (method*) changed signature since v1.0.0: was `()`, now `method ()`"},
		{"a field changes type", "type T struct{ A int }", "type T struct{ A string }", "kit.T.A (field) changed signature since v1.0.0: was `int`, now `string`"},
		{"a field tag changes", "type T struct {\n\tA int `json:\"a\"`\n}", "type T struct {\n\tA int `json:\"b\"`\n}", "was `int \"json:\\\"a\\\"\"`, now `int \"json:\\\"b\\\"\"`"},
		{"an interface gains a method", "type I interface{ A() }", "type I interface {\n\tA()\n\tB()\n}", "kit.I (type) changed signature since v1.0.0: was `interface{A()}`, now `interface{A(); B()}`"},
		{"a constraint changes", "func F[T any](v T) {}", "func F[T comparable](v T) {}", "was `[$0 interface{}]($0)`, now `[$0 comparable]($0)`"},
		{"a typed constant changes type", "const C int = 1", "const C int64 = 1", "kit.C (const) changed signature since v1.0.0: was `int`, now `int64`"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := signatureCheck(t, "v1.0.0", test.before, test.after)
			if err == nil || !strings.Contains(err.Error(), "[signature-change-on-stable-line]") || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("want %q, got %v", test.want, err)
			}
			if strings.Contains(err.Error(), "removal-on-stable-line") || !strings.Contains(err.Error(), "v1 is a stable line") {
				t.Fatalf("a changed signature is not a removal: %v", err)
			}
		})
	}
}

func TestStableLineAcceptsCompatibleRespellings(t *testing.T) {
	for _, test := range []struct {
		name, before, after string
	}{
		{"a parameter is renamed", "func F(a int) (n int) { return 0 }", "func F(b int) (m int) { return 0 }"},
		{"a type parameter is renamed", "func F[T any](v T) T { return v }\n\ntype B[T any] struct{ V T }\n\nfunc (b B[T]) Get() T { return b.V }", "func F[U any](w U) U { return w }\n\ntype B[E any] struct{ V E }\n\nfunc (b B[X]) Get() X { return b.V }"},
		{"a type is respelled through an alias", "type T struct{ A int }\n\nfunc F(v T) {}", "type T struct{ A int }\n\ntype U = T\n\nfunc F(v U) {}"},
		{"byte and uint8 are one type", "func F(b byte) {}", "func F(b uint8) {}"},
		{"a struct gains a field", "type T struct{ A int }", "type T struct {\n\tA int\n\tB int\n}"},
		{"a function is added", "func F() {}", "func F() {}\n\nfunc G(a int) {}"},
		{"a constant changes value", "const C = 1\nconst D int = 1", "const C = 2\nconst D int = 2"},
		{"union terms are reordered", "func F[T ~int | ~string](T) {}", "func F[T ~string | ~int](T) {}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := signatureCheck(t, "v1.0.0", test.before, test.after); err != nil {
				t.Fatalf("a compatible edit was refused: %v", err)
			}
		})
	}
}

func TestSignatureRuleDoesNotRunBeforeV1(t *testing.T) {
	if err := signatureCheck(t, "v0.69.0", "func F(a int) {}", "func F(a, b int) {}"); err != nil {
		t.Fatalf("a 0.x baseline does not run the rule: %v", err)
	}
}

func TestThreeColumnSurfaceIsRejected(t *testing.T) {
	root := removalRoot(t, strings.TrimSuffix(framework, "/"), "# Recorded at release v1.0.0.\n", "{}")
	if err := os.WriteFile(filepath.Join(root, ReleaseSurfaceFile), []byte("# Recorded at release v1.0.0.\nkit\tfunc\tF\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := CheckRemovalsOf(root, []byte("kit\tfunc\tF\t()\n"))
	if err == nil || !strings.Contains(err.Error(), ReleaseSurfaceFile+":2: want package, kind, name and signature separated by tabs") {
		t.Fatalf("a three-column baseline must be rejected clearly: %v", err)
	}
}

func TestSignatureGrammar(t *testing.T) {
	root := t.TempDir()
	writeSource(t, root, "go.mod", "module "+strings.TrimSuffix(framework, "/")+"\n\ngo 1.22\n")
	writeSource(t, root, "kit/kit.go", "package kit\n\n"+`
import "io"

type Number interface{ ~int | ~int64 }

type Box[K comparable, V any] struct {
	Key  K `+"`json:\"key\"`"+`
	io.Reader
}

func (b *Box[K, V]) Put(k K, v ...V) (V, error) { var z V; return z, nil }

type Sink interface {
	io.Writer
	Close() error
}

type Handler func(in <-chan []byte, out chan<- map[string]*Box[string, int]) error

func Sum[N Number](values ...N) N { var z N; return z }

func Pick[N ~int | ~string](N) {}

var Global = [2]rune{}

type Level int

const Typed Level = 0
`)
	data, err := Surface(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"kit\tfield\tBox.Key\t$0 \"json:\\\"key\\\"\"",
		"kit\tfield\tBox.Reader\tembedded io.Reader",
		"kit\tmethod*\tBox.Put\t($0, ...$1) ($1, error)",
		"kit\ttype\tBox\t[$0 comparable, $1 interface{}]struct",
		"kit\ttype\tNumber\t~int|~int64",
		"kit\ttype\tSink\tinterface{Close() error; Write([]uint8) (int, error)}",
		"kit\ttype\tHandler\tfunc(<-chan []uint8, chan<- map[string]*" + kitPackage + ".Box[string, int]) error",
		"kit\tfunc\tSum\t[$0 " + kitPackage + ".Number](...$0) $0",
		"kit\tfunc\tPick\t[$0 ~int|~string]($0)",
		"kit\tvar\tGlobal\t[2]int32",
		"kit\tconst\tTyped\t" + kitPackage + ".Level",
	} {
		if !strings.Contains(string(data), want+"\n") {
			t.Errorf("missing row %q in:\n%s", want, data)
		}
	}
}

const hiddenKit = `
type hidden struct{}

func (hidden) Foo() {}
func (hidden) Bar() {}
`

func TestStableLineCoversTypesThatSignaturesName(t *testing.T) {
	const internalBefore = "package in\n\ntype T struct{ N int }\n\nfunc (T) M(a int) {}\nfunc (T) K() {}\n"
	use := "package kit\n\nimport \"" + kitPackage + "/internal/in\"\n\nfunc Get() in.T { return in.T{} }\n"
	for _, test := range []struct {
		name          string
		before, after map[string]string
		want          []string
	}{
		{"a method of an unexported type that a function returns is removed",
			map[string]string{"kit/kit.go": "package kit\n" + hiddenKit + "\nfunc New() hidden { return hidden{} }\n"},
			map[string]string{"kit/kit.go": "package kit\n\ntype hidden struct{}\n\nfunc (hidden) Foo() {}\n\nfunc New() hidden { return hidden{} }\n"},
			[]string{"[removal-on-stable-line] kit.hidden.Bar (method) was removed since v1.0.0"}},
		{"a method of a type of an internal package changes signature",
			map[string]string{"kit/kit.go": use, "kit/internal/in/in.go": internalBefore},
			map[string]string{"kit/kit.go": use, "kit/internal/in/in.go": strings.Replace(internalBefore, "M(a int)", "M(a, b int)", 1)},
			[]string{"[signature-change-on-stable-line] kit/internal/in.T.M (method) changed signature since v1.0.0: was `(int)`, now `(int, int)`"}},
		{"a method of a type of an internal package is removed",
			map[string]string{"kit/kit.go": use, "kit/internal/in/in.go": internalBefore},
			map[string]string{"kit/kit.go": use, "kit/internal/in/in.go": strings.Replace(internalBefore, "func (T) K() {}\n", "", 1)},
			[]string{"[removal-on-stable-line] kit/internal/in.T.K (method) was removed since v1.0.0"}},
		{"a member promoted through an unexported embedded type is removed",
			map[string]string{"kit/kit.go": "package kit\n" + hiddenKit + "\ntype Emb struct{ hidden }\n"},
			map[string]string{"kit/kit.go": "package kit\n\ntype hidden struct{}\n\nfunc (hidden) Foo() {}\n\ntype Emb struct{ hidden }\n"},
			[]string{"[removal-on-stable-line] kit.hidden.Bar (method) was removed since v1.0.0"}},
		{"an embedded field is removed",
			map[string]string{"kit/kit.go": "package kit\n" + hiddenKit + "\ntype Emb struct{ hidden }\n"},
			map[string]string{"kit/kit.go": "package kit\n" + hiddenKit + "\ntype Emb struct{}\n"},
			[]string{"kit.Emb.hidden (field) was removed since v1.0.0"}},
		{"a type becomes an alias",
			map[string]string{"kit/kit.go": "package kit\n\ntype T struct{ A int }\n"},
			map[string]string{"kit/kit.go": "package kit\n\ntype U struct{ A int }\n\ntype T = U\n"},
			[]string{"[signature-change-on-stable-line] kit.T (type) changed signature since v1.0.0: was `struct`, now `alias " + kitPackage + ".U`"}},
		{"a signature differs on one platform only",
			map[string]string{"kit/kit_unix.go": "//go:build !windows\n\npackage kit\n\nfunc F(a int) {}\n", "kit/kit_windows.go": "package kit\n\nfunc F(a int) {}\n"},
			map[string]string{"kit/kit_unix.go": "//go:build !windows\n\npackage kit\n\nfunc F(a int) {}\n", "kit/kit_windows.go": "package kit\n\nfunc F(a int64) {}\n"},
			[]string{"[signature-change-on-stable-line] kit.F (func) changed signature since v1.0.0: was `(int)`, now `(int)` and `(int64)`"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := signatureCheckFiles(t, "v1.0.0", test.before, test.after)
			if err == nil {
				t.Fatal("the change must be refused")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("want %q, got %v", want, err)
				}
			}
		})
	}
}

func TestReachableRowsAreNotLedgerNames(t *testing.T) {
	before := map[string]string{"kit/kit.go": "package kit\n" + hiddenKit + "\nfunc New() hidden { return hidden{} }\n"}
	after := map[string]string{"kit/kit.go": "package kit\n\ntype hidden struct{}\n\nfunc (hidden) Foo() {}\n\nfunc New() hidden { return hidden{} }\n"}
	if err := signatureCheckFiles(t, "v0.69.0", before, after); err != nil {
		t.Fatalf("a ledger line does not ask for entries about a type that a signature merely names: %v", err)
	}
	for _, test := range []struct {
		entry     surfaceEntry
		reachable bool
	}{
		{surfaceEntry{"kit", "func", "New", "()"}, false},
		{surfaceEntry{"kit", "method", "Box.Open", "()"}, false},
		{surfaceEntry{"kit", "type", "hidden", "struct"}, true},
		{surfaceEntry{"kit", "method", "hidden.Foo", "()"}, true},
		{surfaceEntry{"kit", "field", "Box.embedded", "embedded kit.embedded"}, true},
		{surfaceEntry{"kit/internal/in", "type", "T", "struct"}, true},
		{surfaceEntry{"internal/sqlowner", "type", "Owner", "struct"}, true},
	} {
		if got := test.entry.reachable(); got != test.reachable {
			t.Errorf("%v reachable = %v, want %v", test.entry, got, test.reachable)
		}
	}
	names, err := liveTopLevelNames()
	if err != nil {
		t.Fatal(err)
	}
	if names["selected"] || !names["New"] {
		t.Fatalf("a reachable type is not a live top-level name (selected: %v, New: %v)", names["selected"], names["New"])
	}
}

func TestAMalformedCurrentFileIsRejected(t *testing.T) {
	root := removalRoot(t, strings.TrimSuffix(framework, "/"), "# Recorded at release v1.0.0.\n", "{}")
	err := CheckRemovalsOf(root, []byte("kit\tfunc\tF\n"))
	if err == nil || !strings.Contains(err.Error(), SurfaceFile+":1: want package, kind, name and signature separated by tabs") {
		t.Fatalf("a malformed current file must be rejected clearly: %v", err)
	}
}

func TestConstraintsHaveOneSpelling(t *testing.T) {
	rowOf := func(source string) string {
		root := t.TempDir()
		writeSource(t, root, "go.mod", "module "+strings.TrimSuffix(framework, "/")+"\n\ngo 1.22\n")
		writeSource(t, root, "kit/kit.go", "package kit\n\n"+source)
		data, err := Surface(root)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimPrefix(string(data), surfaceHeader)
	}
	implicit := rowOf("func F[T ~int | ~string](v T) {}")
	explicit := rowOf("func F[T interface{ ~string | ~int }](v T) {}")
	if implicit != explicit || !strings.Contains(implicit, "[$0 ~int|~string]($0)") {
		t.Fatalf("spellings differ:\n%s\n%s", implicit, explicit)
	}
}
