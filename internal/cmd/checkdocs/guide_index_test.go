package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestGuideIndexListsEveryGuideOnce(t *testing.T) {
	const listed = "# Guides\n\n- [One](one.md) - first.\n- [Two](two.md#part) - second.\n"
	for _, test := range []struct{ name, index, want string }{
		{"complete", listed, ""},
		{"other links are not entries", listed + "\n- **Choice** ([one](one.md)) or [two](two.md).\n", ""},
		{"missing", "- [One](one.md) - first.\n", "docs/guides/two.md: [doc-link] guide: missing from the guide index"},
		{"twice", listed + "- [One again](one.md) - first.\n", "guide one.md: already listed on line 3"},
		{"absent", listed + "- [Three](three.md) - third.\n", "guide three.md: listed but does not exist"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, root, "docs/guides/one.md", "# One\n")
			writeTestFile(t, root, "docs/guides/two.md", "# Two\n")
			writeTestFile(t, root, "docs/guides/README.md", test.index)
			err := checkGuideIndex(root)
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("want %q, got %v", test.want, err)
			}
		})
	}
}

func TestGuideIndexIsRequired(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "docs/guides/one.md", "# One\n")
	if err := checkGuideIndex(root); err == nil || !strings.Contains(err.Error(), "guide index: cannot be read") {
		t.Fatalf("a missing index passed: %v", err)
	}
}

func TestRepositoryGuideIndexIsComplete(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkGuideIndex(root); err != nil {
		t.Fatal(err)
	}
}
