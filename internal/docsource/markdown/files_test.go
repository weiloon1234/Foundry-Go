package markdown

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenRegularRefusesSecretInputsWithoutRegardToCase(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{".env", ".ENV.local", "config/.Env"} {
		filename := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte("SECRET=1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(root, name, 1024); err == nil || !strings.Contains(err.Error(), "names a secret input") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOpenRegularForWritingSaysItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a read-only file is writable for root")
	}
	root := t.TempDir()
	filename := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(filename, []byte("x\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	_, err := OpenRegular(root, "AGENTS.md", os.O_WRONLY)
	if err == nil || !strings.Contains(err.Error(), "cannot be opened for writing; make it writable") {
		t.Fatalf("%v", err)
	}
}

// A file replaced between inspection and open is a different file than the one
// that was inspected: the open is refused instead of reading the replacement.
func TestOpenRegularRefusesAFileReplacedAfterInspection(t *testing.T) {
	root := t.TempDir()
	filename := filepath.Join(root, "AGENTS.md")
	if err := os.WriteFile(filename, []byte("inspected\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other.md")
	if err := os.WriteFile(other, []byte("replacement\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	afterInspection = func() {
		if err := os.Rename(other, filename); err != nil {
			t.Error(err)
		}
	}
	defer func() { afterInspection = nil }()
	f, err := OpenRegular(root, "AGENTS.md", os.O_RDONLY)
	if err == nil || !strings.Contains(err.Error(), "changed while it was opened") {
		if f != nil {
			f.Close()
		}
		t.Fatalf("a replaced file was opened: %v", err)
	}
}

func TestReadPrefixReturnsTheBoundedPrefixOfALongerFile(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{"short.go": "abc", "exact.go": "abcd", "long.go": "abcdef"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name, data string
		whole      bool
	}{{"short.go", "abc", true}, {"exact.go", "abcd", true}, {"long.go", "abcd", false}} {
		data, whole, err := ReadPrefix(root, test.name, 4)
		if err != nil || string(data) != test.data || whole != test.whole {
			t.Errorf("%s: %q, %v, %v; want %q, %v", test.name, data, whole, err, test.data, test.whole)
		}
	}
	if _, _, err := ReadPrefix(root, "absent.go", 4); err == nil || !strings.Contains(err.Error(), "cannot be inspected") {
		t.Fatalf("missing file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadPrefix(root, ".env", 4); err == nil || !strings.Contains(err.Error(), "names a secret input") {
		t.Fatalf("secret input read: %v", err)
	}
}
