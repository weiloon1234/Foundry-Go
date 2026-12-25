package regularfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReasonOfARefusedFileHasNoPath(t *testing.T) {
	folder := t.TempDir()
	locked := filepath.Join(folder, "locked")
	if err := os.WriteFile(locked, nil, 0o000); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(folder, "absent"): "the file does not exist",
		folder:                          "expected a regular file",
		locked:                          "the process may not read the file",
	} {
		if path == locked && os.Geteuid() == 0 {
			continue // root reads every file
		}
		file, err := Open(path)
		if err == nil {
			_ = file.Close()
			t.Fatal("the file was opened", path)
		}
		if got := Reason(err); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	if got := Reason(errors.New(folder)); got != "the file cannot be read" {
		t.Fatalf("got %q", got)
	}
}
