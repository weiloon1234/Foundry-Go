package oracle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoricalCursorFixtureIsHandwrittenOnly(t *testing.T) {
	directory := "../fixtures/goway/oldmodels"
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if entry.Name() != "cursor_identity.go" || entry.IsDir() {
			t.Fatalf("historical identity fixture expanded: %s", entry.Name())
		}
	}
	data, err := os.ReadFile(filepath.Join(directory, "cursor_identity.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"Code generated", "foundry:model", "foundry:projection", "/database/query"} {
		if strings.Contains(string(data), forbidden) {
			t.Fatalf("historical identity fixture depends on retired generation: %s", forbidden)
		}
	}
}
