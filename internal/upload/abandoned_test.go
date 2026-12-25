//go:build darwin || linux

package upload

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/filelock"
)

const captureProcessDirectory = "FOUNDRY_UPLOAD_CAPTURE_TEST_DIRECTORY"

// TestCaptureProcess is the second process of the tests below: it stops in the
// middle of a capture until it is killed or its parent ends. It waits for its input,
// because Go ends a program whose goroutines can never run again.
func TestCaptureProcess(t *testing.T) {
	directory := os.Getenv(captureProcessDirectory)
	if directory == "" {
		return
	}
	batch := testBatch(t, t.Context(), func(c *Config) { c.TempDirectory = directory })
	source := io.MultiReader(strings.NewReader("incomplete"), readFunc(func([]byte) (int, error) {
		_, _ = os.Stdout.WriteString("capturing\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0, io.ErrUnexpectedEOF
	}))
	_, _ = batch.Capture(t.Context(), source, "video.mp4", "video/mp4")
}

func startCaptureProcess(t *testing.T, directory string) *exec.Cmd {
	t.Helper()
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCaptureProcess$")
	command.Env = append(os.Environ(), captureProcessDirectory+"="+directory, "TMPDIR="+t.TempDir())
	// The pipe stays open until Wait.
	if _, err := command.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != "capturing\n" {
		t.Fatal("capture process did not start", line, err)
	}
	return command
}

func capturesIn(t *testing.T, directory string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(directory, captureDirectoryPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// Two processes share one directory. The age of a capture must not matter while its
// process lives, and must not delay the cleanup once the process was killed.
func TestRemoveAbandonedFollowsTheOwningProcess(t *testing.T) {
	directory := t.TempDir()
	killed, living := startCaptureProcess(t, directory), startCaptureProcess(t, directory)
	later := time.Now().Add(30 * abandonedAfter)
	if err := RemoveAbandoned(directory, later); err != nil {
		t.Fatal(err)
	}
	if len(capturesIn(t, directory)) != 2 {
		t.Fatal("a capture of a living process was removed")
	}
	if err := killed.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = killed.Wait()
	if err := RemoveAbandoned(directory, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(capturesIn(t, directory)) != 1 {
		t.Fatal("the capture of a killed process remained, or the living one was removed")
	}
	_ = living.Process.Kill()
	_ = living.Wait()
	if err := RemoveAbandoned(directory, time.Now()); err != nil {
		t.Fatal(err)
	}
	if left := capturesIn(t, directory); len(left) != 0 {
		t.Fatal("captures of killed processes remained", left)
	}
}

func TestRemoveAbandonedKeepsAnOpenBatch(t *testing.T) {
	directory := t.TempDir()
	batch := testBatch(t, t.Context(), func(c *Config) { c.TempDirectory = directory })
	file := captureFile(t, batch, "complete")
	if err := RemoveAbandoned(directory, time.Now().Add(2*abandonedAfter)); err != nil {
		t.Fatal(err)
	}
	reader, err := file.Open(t.Context())
	if err != nil {
		t.Fatal("sweep removed a capture in use", err)
	}
	content, err := io.ReadAll(reader)
	if err != nil || string(content) != "complete" || reader.Close() != nil {
		t.Fatal("sweep changed a capture in use", string(content), err)
	}
	if err := batch.Close(); err != nil || !batch.CleanupComplete() {
		t.Fatal("batch did not clean its directory", err)
	}
	if left := capturesIn(t, directory); len(left) != 0 {
		t.Fatal("closed batch left its directory", left)
	}
}

// earlierCapture is a capture of a release without owner files, last written before age.
func earlierCapture(t *testing.T, directory, name string, age time.Duration, files ...string) string {
	t.Helper()
	capture := filepath.Join(directory, captureDirectoryPrefix+name)
	if err := os.Mkdir(capture, 0700); err != nil {
		t.Fatal(err)
	}
	changed := time.Now().Add(-age)
	for _, file := range append([]string{partPrefix + "first"}, files...) {
		if err := os.WriteFile(filepath.Join(capture, file), []byte("bytes"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(capture, file), changed, changed); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(capture, changed, changed); err != nil {
		t.Fatal(err)
	}
	return capture
}

func TestRemoveAbandonedWaitsForCapturesOfAnEarlierRelease(t *testing.T) {
	directory := t.TempDir()
	young := earlierCapture(t, directory, "young", abandonedAfter-time.Minute)
	// The directory is old, but one of its files is still being written.
	writing := earlierCapture(t, directory, "writing", 2*abandonedAfter)
	now := time.Now()
	if err := os.Chtimes(filepath.Join(writing, partPrefix+"first"), now, now); err != nil {
		t.Fatal(err)
	}
	old := earlierCapture(t, directory, "old", abandonedAfter+time.Minute)
	draft := earlierCapture(t, directory, "draft", abandonedAfter+time.Minute, ownerDraft)
	if err := RemoveAbandoned(directory, now); err != nil {
		t.Fatal(err)
	}
	for path, kept := range map[string]bool{young: true, writing: true, old: false, draft: false} {
		if _, err := os.Stat(path); (err == nil) != kept {
			t.Fatal("wrong decision about a capture without an owner", filepath.Base(path), err)
		}
	}
}

func TestRemoveAbandonedTouchesOnlyCaptures(t *testing.T) {
	directory := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	const old = 2 * abandonedAfter
	unknown := earlierCapture(t, directory, "unknown", old, "notes.txt")
	nested := earlierCapture(t, directory, "nested", old)
	linked := earlierCapture(t, directory, "linked", old)
	for path, create := range map[string]func(string) error{
		filepath.Join(nested, partPrefix+"directory"):          func(path string) error { return os.Mkdir(path, 0700) },
		filepath.Join(linked, partPrefix+"link"):               func(path string) error { return os.Symlink(outside, path) },
		filepath.Join(directory, "objects"):                    func(path string) error { return os.Mkdir(path, 0700) },
		filepath.Join(directory, captureDirectoryPrefix+"txt"): func(path string) error { return os.WriteFile(path, nil, 0600) },
	} {
		if err := create(path); err != nil {
			t.Fatal(err)
		}
	}
	err := RemoveAbandoned(directory, time.Now().Add(2*old))
	if !errors.Is(err, fault.Conflict) {
		t.Fatal("unknown content was not reported", err)
	}
	for _, path := range []string{
		filepath.Join(unknown, "notes.txt"), filepath.Join(unknown, partPrefix+"first"), filepath.Join(nested, partPrefix+"first"),
		filepath.Join(linked, partPrefix+"first"), filepath.Join(directory, "objects"), filepath.Join(directory, captureDirectoryPrefix+"txt"), outside,
	} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatal("sweep removed something that no batch created", filepath.Base(path), err)
		}
	}
	if err := RemoveAbandoned(filepath.Join(directory, "missing"), time.Now()); err == nil {
		t.Fatal("missing directory was not reported")
	}
}

// The operating system's temporary directory also holds captures of other users.
func TestRemoveAbandonedIgnoresCapturesOfAnotherUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may open every directory")
	}
	directory := t.TempDir()
	foreign := earlierCapture(t, directory, "foreign", 2*abandonedAfter)
	if err := os.Chmod(foreign, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(foreign, 0700) })
	if err := RemoveAbandoned(directory, time.Now()); err != nil {
		t.Fatal("capture of another user was reported", err)
	}
	if _, err := os.Lstat(foreign); err != nil {
		t.Fatal("capture of another user was removed", err)
	}
}

// Processes start and stop at any time, so sweeps meet new, closing and abandoned
// captures, and each other.
func TestRemoveAbandonedRunsBesideCapturesAndOtherSweeps(t *testing.T) {
	directory := t.TempDir()
	var workers, sweeps sync.WaitGroup
	stop := make(chan struct{})
	for range 3 {
		sweeps.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := RemoveAbandoned(directory, time.Now()); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for range 4 {
		workers.Go(func() {
			for range 50 {
				batch, err := New(t.Context(), Config{TempDirectory: directory, MaxBytes: 64, MaxFileBytes: 64, MaxFiles: 1, MaxReaders: 1})
				if err != nil {
					t.Error(err)
					return
				}
				file, err := batch.Capture(t.Context(), strings.NewReader("complete"), "file.txt", "text/plain")
				if err != nil {
					t.Error("sweep disturbed a capture", err)
					return
				}
				reader, err := file.Open(t.Context())
				if err != nil {
					t.Error("sweep removed a new capture", err)
					return
				}
				if content, err := io.ReadAll(reader); err != nil || string(content) != "complete" {
					t.Error("sweep changed a new capture", err)
				}
				if err := batch.Close(); err != nil {
					t.Error("sweep disturbed the end of a capture", err)
				}
			}
		})
	}
	workers.Wait()
	close(stop)
	sweeps.Wait()
	if left := capturesIn(t, directory); len(left) != 0 {
		t.Fatal("captures remained", left)
	}
}

func TestRemoveAbandonedFilesFollowsTheLock(t *testing.T) {
	directory := t.TempDir()
	create := func(name string) *os.File {
		t.Helper()
		file, err := os.OpenFile(filepath.Join(directory, name), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	held, free, other := create("report-held"), create("report-free"), create("other")
	if locked, err := filelock.Try(held); err != nil || !locked {
		t.Fatal("could not lock the file", err)
	}
	if _, err := free.WriteString("still readable"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(directory, "report-directory"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := RemoveAbandonedFiles(directory, "report-"); err != nil {
		t.Fatal(err)
	}
	for name, kept := range map[string]bool{"report-held": true, "report-free": false, "report-directory": true, filepath.Base(other.Name()): true} {
		if _, err := os.Stat(filepath.Join(directory, name)); (err == nil) != kept {
			t.Fatal("wrong decision about a file", name, err)
		}
	}
	if content, err := io.ReadAll(io.NewSectionReader(free, 0, 64)); err != nil || string(content) != "still readable" {
		t.Fatal("descriptor lost its content", err)
	}
}
