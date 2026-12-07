package docsource

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
)

const (
	exampleBegin = "<!-- app-owned:begin worked-example -->\n"
	exampleEnd   = "<!-- app-owned:end worked-example -->\n"
	exampleNone  = "This application has no worked example for this task yet.\n\nFoundry guides: `orm#recipe-declare-table`\n"
)

func workedExampleFindings(t *testing.T, text string) string {
	t.Helper()
	src := source{language: "go", regions: map[string]excerpt{
		"example": {text: "x := 1\n", first: 1, last: 1},
		"blank":   {text: "\n\n", first: 1, last: 2},
		"comment": {text: "// only a note\n", first: 1, last: 1},
		"block":   {text: "/* a\n b */\n\n// c\n", first: 1, last: 4},
		"mixed":   {text: "// a note\n/* block */ x := 1\n", first: 1, last: 2},
	}}
	document, err := parseDocument(ApplicationPolicy(), nil, ".claude/skills/model/SKILL.md", []byte(text), func(string) (source, error) { return src, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckBindings([]Document{document}); err != nil {
		return err.Error()
	}
	return ""
}

func TestWorkedExampleRegionStates(t *testing.T) {
	const bound = "<!-- compiled-source: internal/a/a.go#example -->\n```go\nx := 1\n```\n"
	for _, test := range []struct{ name, text, want string }{
		{"bound block directly after the marker", exampleBegin + bound + exampleEnd, ""},
		{"bound block with a lead sentence", exampleBegin + "How the pages model does it.\n\n" + bound + "\n" + exampleEnd, ""},
		{"explicit none", exampleBegin + exampleNone + exampleEnd, ""},
		{"explicit none, adjacent lines", exampleBegin + strings.Replace(exampleNone, "\n\n", "\n", 1) + exampleEnd, ""},
		{"no region at all", "# Skill\n", ""},
		{"empty", exampleBegin + exampleEnd, "worked-example region is empty"},
		{"blank only", exampleBegin + "\n\n" + exampleEnd, "worked-example region is empty"},
		{"vague none", exampleBegin + "None yet.\n" + exampleEnd, "neither binds a block nor makes the explicit statement"},
		{"statement without a guide", exampleBegin + "This application has no worked example for this task yet.\n" + exampleEnd, "neither binds a block nor makes the explicit statement"},
		{"guide without the statement", exampleBegin + "Foundry guides: `orm#recipe-declare-table`\n" + exampleEnd, "neither binds a block nor makes the explicit statement"},
		{"guide is not a recipe anchor", exampleBegin + strings.Replace(exampleNone, "recipe-declare-table", "agent-entry", 1) + exampleEnd, "neither binds a block nor makes the explicit statement"},
		{"guide without an anchor", exampleBegin + strings.Replace(exampleNone, "#recipe-declare-table", "", 1) + exampleEnd, "neither binds a block nor makes the explicit statement"},
		{"two guides", exampleBegin + exampleNone + "Foundry guides: `orm#recipe-other`\n" + exampleEnd, "neither binds a block nor makes the explicit statement"},
		{"extra prose with the statement", exampleBegin + exampleNone + "\nSee later.\n" + exampleEnd, "neither binds a block nor makes the explicit statement"},
		{"statement beside a bound block", exampleBegin + exampleNone + "\n" + bound + exampleEnd, "holds a bound block and also says there is no worked example"},
		{"bound region of blank lines", exampleBegin + "<!-- compiled-source: internal/a/a.go#blank -->\n```go\n```\n" + exampleEnd, "binds a block that holds no code"},
		{"bound region of one comment", exampleBegin + "<!-- compiled-source: internal/a/a.go#comment -->\n```go\n// only a note\n```\n" + exampleEnd, "binds a block that holds no code"},
		{"bound region of block comments", exampleBegin + "<!-- compiled-source: internal/a/a.go#block -->\n```go\n```\n" + exampleEnd, "binds a block that holds no code"},
		{"bound region with a comment and code", exampleBegin + "<!-- compiled-source: internal/a/a.go#mixed -->\n```go\n```\n" + exampleEnd, ""},
		{"hollow block beside a code block", exampleBegin + "<!-- compiled-source: internal/a/a.go#comment -->\n```go\n```\n\n" + bound + exampleEnd, ""},
		{"none with a text fence", exampleBegin + exampleNone + "\n```text\nany words at all\n```\n" + exampleEnd, "holds a fence that is not bound"},
		{"none with a sh fence", exampleBegin + "```sh\nmake x\n```\n\n" + exampleNone + exampleEnd, "holds a fence that is not bound"},
		{"only a text fence", exampleBegin + "```text\nx\n```\n" + exampleEnd, "holds a fence that is not bound"},
		{"unbound fence only", exampleBegin + "```go\nx := 1\n```\n" + exampleEnd, "Go block has no compiled source"},
		{"duplicate region", exampleBegin + bound + exampleEnd + exampleBegin + bound + exampleEnd, "duplicate worked-example region"},
		{"end without begin", exampleEnd, "ends without a matching begin marker"},
		{"never closed", exampleBegin + bound, "never closed"},
		{"other regions are not checked", "<!-- app-owned:begin this-app -->\n<!-- app-owned:end this-app -->\n", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := workedExampleFindings(t, test.text)
			if test.want == "" && got != "" || test.want != "" && !strings.Contains(got, test.want) {
				t.Fatalf("findings %q; want %q", got, test.want)
			}
			if test.want != "" && test.want != "Go block has no compiled source" && !strings.Contains(got, "[doc-worked-example]") && !strings.Contains(got, "[doc-binding]") {
				t.Fatalf("no rule in %q", got)
			}
		})
	}
}

func TestWorkedExampleRegionIsOnlyCheckedForApplications(t *testing.T) {
	document, err := parseDocument(FrameworkPolicy(), nil, "docs/guides/x.md", []byte(exampleBegin+exampleEnd), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckBindings([]Document{document}); err != nil {
		t.Fatal(err)
	}
}

func TestApplicationDocumentsBindAndRender(t *testing.T) {
	root := t.TempDir()
	writeApplicationFile(t, root, "internal/pages/page.go", "package pages\n\n// doc-example:begin page\nfunc Page() int { return 1 }\n// doc-example:end page\n")
	writeApplicationFile(t, root, "web/page.tsx", "// doc-example:begin view\nexport function View() { return <p>one</p>; }\n// doc-example:end view\n")
	writeApplicationFile(t, root, "internal/pages/page_test.go", "package pages\n\nfunc TestPage() {}\n")
	skill := func(name, body string) string {
		writeApplicationFile(t, root, ".claude/skills/"+name+"/SKILL.md", body)
		return ".claude/skills/" + name + "/SKILL.md"
	}
	stale := "# Pages\n\nProse stays.\n\n" + exampleBegin +
		"<!-- compiled-source: internal/pages/page.go#page -->\n```go\nold\n```\n\n" +
		"<!-- compiled-source: web/page.tsx#view -->\n```tsx\nold\n```\n" + exampleEnd + "\n```sh\nmake x\n```\n"
	model := skill("model", stale)
	testing := skill("testing", "<!-- compiled-source: internal/pages/page_test.go -->\n```go\nold\n```\n")
	other := skill("other", "<!-- compiled-source: internal/pages/page_test.go -->\n```go\nold\n```\n")
	names := []string{model, testing, other}

	documents, err := LoadDocuments(ApplicationPolicy(), root, names, nil)
	if err == nil || !strings.Contains(err.Error(), other+":2: [doc-marker]") || !strings.Contains(err.Error(), "only from the testing skill") {
		t.Fatalf("a test file bound by another skill: %v", err)
	}
	if len(documents) != 2 {
		t.Fatalf("documents = %d", len(documents))
	}
	if err := Check(documents); err == nil || !strings.Contains(err.Error(), "run go tool foundry docs render --dir .") {
		t.Fatalf("stale blocks: %v", err)
	}
	before := map[string][]byte{}
	for _, name := range []string{"internal/pages/page.go", "web/page.tsx", other} {
		before[name], _ = os.ReadFile(filepath.Join(root, name))
	}
	if err := Render(root, documents); err != nil {
		t.Fatal(err)
	}
	for name, want := range before {
		if got, _ := os.ReadFile(filepath.Join(root, name)); string(got) != string(want) {
			t.Fatalf("%s changed", name)
		}
	}
	got, _ := os.ReadFile(filepath.Join(root, model))
	const want = "# Pages\n\nProse stays.\n\n" + exampleBegin +
		"<!-- compiled-source: internal/pages/page.go#page -->\n```go\nfunc Page() int { return 1 }\n```\n\n" +
		"<!-- compiled-source: web/page.tsx#view -->\n```tsx\nexport function View() { return <p>one</p>; }\n```\n" + exampleEnd + "\n```sh\nmake x\n```\n"
	if string(got) != want {
		t.Fatalf("rendered %q", got)
	}
	documents, err = LoadDocuments(ApplicationPolicy(), root, []string{model, testing}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(CheckBindings(documents), Check(documents)); err != nil {
		t.Fatal(err)
	}
	if got := Bindings(documents, "go"); strings.Join(got, ",") != "internal/pages/page.go,internal/pages/page_test.go" {
		t.Fatalf("go bindings %v", got)
	}
	if got := Bindings(documents, "typescript"); strings.Join(got, ",") != "web/page.tsx" {
		t.Fatalf("typescript bindings %v", got)
	}
}

func TestHasCodeIgnoresBlanksAndComments(t *testing.T) {
	for text, want := range map[string]bool{
		"":                        false,
		"\n  \n":                  false,
		"// a\n//\n":              false,
		"/* a */\n":               false,
		"/* a\n * b\n */\n// c\n": false,
		"/* a */ /* b */\n":       false,
		"x := 1\n":                true,
		"// a\nx := 1\n":          true,
		"/* a */ x := 1\n":        true,
		"/* a\n b */ x := 1\n":    true,
		"\tfunc F() {}\n":         true,
		"/* a\n// b\nx := 1\n":    false,
		"/* a\n b */\nexport x\n": true,
	} {
		if got := hasCode(text); got != want {
			t.Errorf("hasCode(%q) = %v", text, got)
		}
	}
}

func TestRenderWritesNothingWhenATargetCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a read-only file is writable for root")
	}
	root := t.TempDir()
	writeApplicationFile(t, root, "internal/pages/page.go", "package pages\n\n// doc-example:begin page\nvar x = 1\n// doc-example:end page\n")
	stale := "<!-- compiled-source: internal/pages/page.go#page -->\n```go\nold\n```\n"
	writeApplicationFile(t, root, "AGENTS.md", stale)
	writeApplicationFile(t, root, "web/AGENTS.md", stale)
	names := []string{"AGENTS.md", "web/AGENTS.md"}
	documents, err := LoadDocuments(ApplicationPolicy(), root, names, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "web/AGENTS.md"), 0o444); err != nil {
		t.Fatal(err)
	}
	err = Render(root, documents)
	if err == nil || !strings.Contains(err.Error(), "web/AGENTS.md: [doc-file] document: cannot be opened for writing; make it writable") || strings.Contains(err.Error(), "restore read access") {
		t.Fatalf("a read-only target: %v", err)
	}
	for _, name := range names {
		if got, _ := os.ReadFile(filepath.Join(root, name)); string(got) != stale {
			t.Fatalf("%s changed although another target could not be written: %q", name, got)
		}
	}
	if err := os.Chmod(filepath.Join(root, "web/AGENTS.md"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Render(root, documents); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if got, _ := os.ReadFile(filepath.Join(root, name)); !strings.Contains(string(got), "```go\nvar x = 1\n```") {
			t.Fatalf("%s not rendered: %q", name, got)
		}
	}
}

// Audit 3 claim 4. Render's doc comment (document.go:164): "byte for byte
// outside the replaced block bodies". A prose edit saved between load and render
// must survive: Render may report a conflict, but must not truncate it away.
func TestRenderKeepsAProseEditSavedAfterTheDocumentWasLoaded(t *testing.T) {
	root := t.TempDir()
	writeApplicationFile(t, root, "internal/pages/page.go", "package pages\n\n// doc-example:begin page\nfunc Page() int { return 1 }\n// doc-example:end page\n")
	stale := "# Pages\n\nProse stays.\n\n<!-- compiled-source: internal/pages/page.go#page -->\n```go\nold\n```\n"
	writeApplicationFile(t, root, "AGENTS.md", stale)
	documents, err := LoadDocuments(ApplicationPolicy(), root, []string{"AGENTS.md"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(stale, "Prose stays.", "Prose edited by an editor meanwhile.", 1)
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Render(root, documents); !errors.Is(err, fault.Conflict) {
		t.Fatalf("expected a render conflict, got %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil || string(got) != edited {
		t.Fatalf("edited document changed: %q %v", got, err)
	}
	temps, err := filepath.Glob(filepath.Join(root, ".foundry-render-*"))
	if err != nil || len(temps) != 0 {
		t.Fatalf("conflicted render left staging files: %v %v", temps, err)
	}
}

func TestRenderReplacesDocumentWithoutRewritingOpenFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "AGENTS.md")
	const old, rendered = "old contents", "rendered contents"
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := Render(root, []Document{{Path: "AGENTS.md", Original: []byte(old), Rendered: []byte(rendered)}}); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(reader); err != nil || string(got) != old {
		t.Fatalf("the original inode was modified: %q %v", got, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != rendered {
		t.Fatalf("the new bytes were not published: %q %v", got, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("render did not retain the file permissions: %v %v", info, err)
	}
}
