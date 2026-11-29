package docsource

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/internal/docsource/markdown"
)

func TestApplicationUnboundRegionFinding(t *testing.T) {
	const source = "package pages\n\n// doc-example:begin page\nfunc Page() {}\n// doc-example:end page\n"
	for _, document := range []string{"AGENTS.md", ".claude/skills/pages/SKILL.md"} {
		for _, region := range []string{"", "#page"} {
			t.Run(document+region, func(t *testing.T) {
				root := t.TempDir()
				writeApplicationFile(t, root, "internal/pages/page.go", source)
				writeApplicationFile(t, root, document, "<!-- compiled-source: internal/pages/page.go"+region+" -->\n```go\n```\n")
				_, err := LoadDocuments(ApplicationPolicy(), root, []string{document}, nil)
				if region != "" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				findings, other := diagnostic.Findings(err)
				if len(findings) != 1 || len(other) != 0 {
					t.Fatalf("findings = %v, other = %v", findings, other)
				}
				want := "internal/pages/page.go:3: [doc-example-unbound] page: source region has no document binding; bind it from a document with `<!-- compiled-source: internal/pages/page.go#page -->` above a fenced block, or remove the two marker lines. Foundry guide: developer-tooling-and-testing#recipe-application-documents"
				if findings[0].String() != want {
					t.Fatalf("finding = %s", findings[0].String())
				}
			})
		}
	}
}

func TestApplicationFindsRegionsWithoutAnyDocumentBinding(t *testing.T) {
	root := t.TempDir()
	writeApplicationFile(t, root, "internal/a.go", "package a\n// doc-example:begin unused\nvar A = 1\n// doc-example:end unused\n")
	_, err := LoadDocuments(ApplicationPolicy(), root, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "internal/a.go:2: [doc-example-unbound]") {
		t.Fatal(err)
	}
	if _, err := LoadDocuments(FrameworkPolicy(), root, nil, nil); err != nil {
		t.Fatalf("framework policy changed: %v", err)
	}
}

func TestUnboundRegionScanUsesApplicationSourcePolicy(t *testing.T) {
	root := t.TempDir()
	marker := "// doc-example:begin unused\n"
	for _, name := range []string{
		"outside.go", "internal/node_modules/a.go", "web/dist/a.ts", "web/build/a.ts", "web/generated/a.ts",
		"internal/vendor/a.go", "internal/testdata/a.go", "internal/deploy/a.go", "internal/config/a.go", "internal/.cache/a.go",
		"internal/a_foundry.gen.go", "web/types.d.ts", "client/generated/a.ts", "examples/nested/a.go",
	} {
		writeApplicationFile(t, root, name, marker)
	}
	writeApplicationFile(t, root, "examples/nested/go.mod", "module example.test/nested\n")
	if err := os.Symlink(filepath.Join(root, "outside.go"), filepath.Join(root, "internal", "link.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDocuments(ApplicationPolicy(), root, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cmd/app/a.go", "examples/a.go", "web/a.ts", "web/a.tsx", "client/tests/a.ts", "internal/a_test.go"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeApplicationFile(t, root, name, "// doc-example:begin unused\nvar value = 1\n// doc-example:end unused\n")
			_, err := LoadDocuments(ApplicationPolicy(), root, nil, nil)
			if err == nil || !strings.Contains(err.Error(), name+":1: [doc-example-unbound]") {
				t.Fatal(err)
			}
		})
	}
}

func TestUnboundRegionScanKeepsMalformedRegionDiagnosis(t *testing.T) {
	for _, test := range []struct{ source, want string }{
		{"// doc-example:begin one\nvar A = 1\n", "a.go:1: [doc-region] unclosed region one"},
		{"// doc-example:begin one\nvar A = 1\n// doc-example:end one\n// doc-example:begin one\nvar B = 2\n// doc-example:end one\n", "a.go:4: [doc-region] duplicate region one"},
	} {
		root := t.TempDir()
		writeApplicationFile(t, root, "internal/a.go", test.source)
		_, err := LoadDocuments(ApplicationPolicy(), root, nil, nil)
		if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "doc-example-unbound") {
			t.Fatal(err)
		}
	}
}

func TestFileWithoutMarkerNeverFailsTheScan(t *testing.T) {
	root := t.TempDir()
	// None of these files holds the marker text, so none is parsed or bound.
	writeApplicationFile(t, root, "internal/huge.go", strings.Repeat(" ", markdown.MaxSourceBytes+1))
	writeApplicationFile(t, root, "web/legacy.ts", "// @ts-nocheck\nexport const legacy = 1;\n")
	writeApplicationFile(t, root, "web/legacy.tsx", "// @ts-nocheck\nexport const Legacy = () => <p>doc-example</p>;\n")
	writeApplicationFile(t, root, "internal/binary.go", "\x00\x01\xff not Go at all // doc-example\n")
	writeApplicationFile(t, root, "internal/real.go", "package real\n\n// doc-example:begin used\nvar Used = 1\n// doc-example:end used\n")
	writeApplicationFile(t, root, "AGENTS.md", "<!-- compiled-source: internal/real.go#used -->\n```go\nvar Used = 1\n```\n")
	if _, err := LoadDocuments(ApplicationPolicy(), root, []string{"AGENTS.md"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestFileWithMarkerKeepsItsExistingDiagnosis(t *testing.T) {
	for name, test := range map[string]struct{ file, source, want string }{
		"oversized":          {"internal/a.go", "// doc-example:begin one\n" + strings.Repeat(" ", markdown.MaxSourceBytes), "[doc-limit] input: over 8388608 bytes"},
		"ts-nocheck":         {"web/a.ts", "// @ts-nocheck\n// doc-example:begin one\nvar a = 1;\n// doc-example:end one\n", "contains @ts-nocheck"},
		"marker in a string": {"internal/a.go", "package a\n\nvar text = \"// doc-example:begin one\"\n", "a.go:3: [doc-region] region marker must be an actual line comment"},
		"not alone":          {"internal/a.go", "package a\n\nvar a = 1 // doc-example:begin one\n", "a.go:3: [doc-region] region marker must use a standalone"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeApplicationFile(t, root, test.file, test.source)
			_, err := LoadDocuments(ApplicationPolicy(), root, nil, nil)
			if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "doc-example-unbound") {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestUnboundRegionScanCountsOnlyBindableSourceFiles(t *testing.T) {
	root := t.TempDir()
	for i := range maxScannedSources {
		writeApplicationFile(t, root, fmt.Sprintf("internal/source/f%04d.go", i), "package source\n")
		writeApplicationFile(t, root, fmt.Sprintf("web/public/asset%04d.png", i), "x")
	}
	if _, err := LoadDocuments(ApplicationPolicy(), root, nil, nil); err != nil {
		t.Fatalf("%d source files and as many assets: %v", maxScannedSources, err)
	}
	writeApplicationFile(t, root, "web/extra.ts", "export const extra = 1;\n")
	_, err := LoadDocuments(ApplicationPolicy(), root, nil, nil)
	want := fmt.Sprintf("[doc-limit] source scan: more than %d bindable source files", maxScannedSources)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestUnboundRegionScanBoundsRunBytes(t *testing.T) {
	root := t.TempDir()
	// An unmarked file is not retained in the run budget.
	writeApplicationFile(t, root, "internal/plain.go", "package plain\nvar Plain = 1\n")
	if err := checkUnboundRegions(ApplicationPolicy(), root, nil, nil, markdown.MaxRunBytes); err != nil {
		t.Fatalf("unmarked file exceeded run bytes: %v", err)
	}
	writeApplicationFile(t, root, "internal/a.go", "package a\n// doc-example:begin one\nvar A = 1\n// doc-example:end one\n")
	err := checkUnboundRegions(ApplicationPolicy(), root, nil, nil, markdown.MaxRunBytes)
	if err == nil || !strings.Contains(err.Error(), "[doc-limit] inputs: over") {
		t.Fatal(err)
	}
}

func TestExcludedDirectoriesAreNeitherBoundNorScanned(t *testing.T) {
	for _, test := range []struct{ file, holds string }{
		{"internal/node_modules/a.go", "dependencies"}, {"internal/vendor/a.go", "vendored code"},
		{"web/dist/a.ts", "build output"}, {"web/build/a.ts", "build output"},
		{"internal/generated/a.go", "generated output"}, {"internal/testdata/a.go", "test data"},
		{"internal/deploy/a.go", "deployment files"}, {"internal/config/a.go", "configuration"},
		{"internal/.cache/a.go", "tool state"}, {"web/.next/a.ts", "tool state"},
		{"internal/Vendor/a.go", "vendored code"},
	} {
		t.Run(test.file, func(t *testing.T) {
			root := t.TempDir()
			writeApplicationFile(t, root, test.file, "// doc-example:begin one\nvar a = 1\n// doc-example:end one\n")
			writeApplicationFile(t, root, "AGENTS.md", "<!-- compiled-source: "+test.file+"#one -->\n```go\n```\n")
			_, err := LoadDocuments(ApplicationPolicy(), root, []string{"AGENTS.md"}, nil)
			want := "[doc-marker] source \"" + test.file + "\" is not bindable: files under " + strings.ToLower(filepath.Base(filepath.Dir(test.file))) + " hold " + test.holds + ", not handwritten application code"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("binding refusal = %v, want %q", err, want)
			}
			// The scan skips the same directory, so the unbound marker is not reported.
			writeApplicationFile(t, root, "AGENTS.md", "No binding here.\n")
			if _, err := LoadDocuments(ApplicationPolicy(), root, []string{"AGENTS.md"}, nil); err != nil {
				t.Fatalf("scan entered an excluded directory: %v", err)
			}
		})
	}
}
