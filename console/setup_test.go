package console

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setupApplication() Application[testSettings] {
	app := testApplication()
	app.Setup = Setup{
		Directories: []string{"storage", "storage/logs"},
		Files:       []SetupFile{{Example: ".env.example", Local: ".env"}, {Example: "config/app.example.toml", Local: "config/app.toml"}},
	}
	return app
}

func TestSetupPreservesExistingFiles(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{".env.example": "NAME=example\n", "config/app.example.toml": "# example\n"})
	c := newTestConsole(t, root, setupApplication())
	out, _, err := execute(t, c, "setup")
	if err != nil {
		t.Fatal(err)
	}
	var result setupResult
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.Created) != 4 {
		t.Fatal("setup did not report its mutations", result.Created, err)
	}
	for _, local := range []string{".env", "config/app.toml"} {
		path := filepath.Join(root, local)
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("incorrect permissions for", local, err)
		}
		if err := os.WriteFile(path, []byte("private-canary = true\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	out, _, err = execute(t, c, "setup")
	if err != nil || strings.Contains(out, "private-canary") {
		t.Fatal("repeated setup failed or exposed values", err)
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.Created) != 0 || len(result.Existing) != 4 {
		t.Fatal("setup was not repeatable", err)
	}
	for _, local := range []string{".env", "config/app.toml"} {
		actual, err := os.ReadFile(filepath.Join(root, local))
		if err != nil || !bytes.Equal(actual, []byte("private-canary = true\n")) {
			t.Fatal("setup overwrote existing", local, err)
		}
	}
}

func TestSetupRejectsSymlinksAndReportsPartialWork(t *testing.T) {
	root := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "storage")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := execute(t, newTestConsole(t, root, setupApplication()), "setup"); err == nil {
		t.Fatal("setup followed a storage symlink")
	}
	root = t.TempDir()
	writeFiles(t, root, map[string]string{".env.example": "NAME=example\n"})
	out, _, err := execute(t, newTestConsole(t, root, setupApplication()), "setup")
	if err == nil {
		t.Fatal("missing example accepted")
	}
	var result setupResult
	if err := json.Unmarshal([]byte(out), &result); err != nil || len(result.Created) != 3 || result.Created[2] != ".env" {
		t.Fatal("partial mutation report missing", result.Created, err)
	}
	if _, err := os.Stat(filepath.Join(root, "config", "app.toml")); !os.IsNotExist(err) {
		t.Fatal("created a file without its example")
	}
}
