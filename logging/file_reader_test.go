package logging

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
)

func openReader(t *testing.T, path string) *FileReader {
	t.Helper()
	reader, err := OpenFileReader(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	return reader
}

func TestFileReaderReadsAnotherProcessWithoutDisturbingIt(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "default-worker.jsonl")
	reader := openReader(t, path)
	if files, err := reader.Files(ctx); err != nil || files == nil || len(files) != 0 {
		t.Fatal("a process that has not started has log files", files, err)
	}
	// The sink is the other process: it holds the rotation lock for the whole test.
	sink, err := PrepareSink(SinkConfig{Driver: File, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	write := func(text string) {
		t.Helper()
		if _, err := sink.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	write("first\nsecond\n")
	files, err := reader.Files(ctx)
	if err != nil || len(files) != 1 || !files[0].Active || files[0].Name != "default-worker.jsonl" || files[0].Bytes != 13 {
		t.Fatal(files, err)
	}
	active := files[0].ID
	write("third\n")
	// Another request, possibly in another process, continues with the ID and position of the first one.
	chunk, err := openReader(t, path).ReadFile(ctx, FileRead{ID: active, Offset: 6, Limit: 7})
	if err != nil || string(chunk.Data) != "second\n" || chunk.Next != 13 || !chunk.More {
		t.Fatal(string(chunk.Data), chunk.Next, chunk.More, err)
	}
	if tail, err := reader.ReadFile(ctx, FileRead{ID: active, Offset: -1, Limit: 6}); err != nil || string(tail.Data) != "third\n" || tail.More {
		t.Fatal(string(tail.Data), err)
	}

	owned, err := sink.Files(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.RotateFile(ctx, owned[0].ID); err != nil {
		t.Fatal(err)
	}
	write("fourth\n")
	files, err = reader.Files(ctx)
	if err != nil || len(files) != 2 || !files[0].Active || files[1].Active || !strings.HasPrefix(files[1].Name, "default-worker.jsonl.foundry-") {
		t.Fatal(files, err)
	}
	// A page that listed the file before the rotation still reads it to its end.
	if chunk, err := openReader(t, path).ReadFile(ctx, FileRead{ID: active, Offset: 13, Limit: 100}); err != nil || string(chunk.Data) != "third\n" || chunk.More || chunk.File != files[1] {
		t.Fatal("a position in the rotated file was lost or read from the new one", string(chunk.Data), chunk.File, err)
	}
	for i, want := range []string{"fourth\n", "first\nsecond\nthird\n"} {
		if chunk, err := reader.ReadFile(ctx, FileRead{ID: files[i].ID, Limit: 100}); err != nil || string(chunk.Data) != want || chunk.File != files[i] {
			t.Fatal(string(chunk.Data), err)
		}
	}

	if owned, err = sink.Files(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sink.ClearFile(ctx, owned[0].ID); err != nil {
		t.Fatal(err)
	}
	write("fifth\n")
	if _, err := reader.ReadFile(ctx, FileRead{ID: files[0].ID, Limit: 100}); !errors.Is(err, fault.Conflict) {
		t.Fatal("a cleared file is still readable", err)
	}
}

func TestFileReaderListsOnlyTheFilesOfItsLog(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "worker.jsonl")
	archive := "worker.jsonl.foundry-20261225T010203.000000000Z-" + strings.Repeat("a", 32) + ".log"
	for _, name := range []string{"worker.jsonl", archive, "worker.jsonl.foundry-rotation.lock", "worker.jsonl.foundry-notes.log", "scheduler.jsonl"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := openReader(t, path).Files(t.Context())
	if err != nil || len(files) != 2 || files[0].Name != "worker.jsonl" || files[1].Name != archive {
		t.Fatal(files, err)
	}
	if files[0].ID == files[1].ID {
		t.Fatal("two files share an ID")
	}
	// A link could lead to a file that is not a log.
	link := filepath.Join(directory, "linked.jsonl")
	if err := os.Symlink("scheduler.jsonl", link); err != nil {
		t.Fatal(err)
	}
	if files, err := openReader(t, link).Files(t.Context()); !errors.Is(err, fault.Invalid) {
		t.Fatal("a link was read", files, err)
	}
}

func TestFileReaderRefusals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.jsonl")
	if err := os.WriteFile(path, []byte("record\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "worker.jsonl", "/tmp/\x00", filepath.Join(filepath.Dir(path), "missing", "worker.jsonl")} {
		if _, err := OpenFileReader(invalid); !errors.Is(err, fault.Invalid) {
			t.Fatalf("path %q: %v", invalid, err)
		}
	}
	reader := openReader(t, path)
	files, err := reader.Files(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		request FileRead
		code    fault.Code
	}{
		{FileRead{ID: files[0].ID}, fault.Invalid},
		{FileRead{ID: files[0].ID, Limit: MaxFileReadBytes + 1}, fault.Invalid},
		{FileRead{ID: files[0].ID, Offset: -2, Limit: 1}, fault.Invalid},
		{FileRead{ID: "worker.jsonl", Limit: 1}, fault.Invalid},
		{FileRead{ID: files[0].ID, Offset: 8, Limit: 1}, fault.Conflict},
		{FileRead{ID: FileID(strings.Repeat("0", 64)), Limit: 1}, fault.Conflict},
	} {
		if _, err := reader.ReadFile(t.Context(), test.request); !errors.Is(err, test.code) {
			t.Fatalf("%+v: %v, want %s", test.request, err, test.code)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := reader.Files(canceled); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Files(t.Context()); err == nil {
		t.Fatal("a closed reader lists files")
	}
	var unopened *FileReader
	if _, err := unopened.Files(t.Context()); !errors.Is(err, fault.Invalid) || unopened.Close() != nil {
		t.Fatal(err)
	}
}
