//go:build unix

package devserver

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
	"github.com/weiloon1234/Foundry-Go/fault"
)

func TestProcessGroupCleanup(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ending   string
		cancel   bool
		exitCode int
	}{
		{name: "successful leader exit", ending: "exit 0"},
		{name: "failed leader exit", ending: "exit 7", exitCode: 7},
		{name: "cancellation", ending: "wait", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			wait, err := startChild(ctx, t.TempDir(), "sh", []string{
				"-c", "sleep 30 & printf '%s\\n' \"$!\"; " + tc.ending,
			}, nil, cli.Streams{Out: writer, Err: writer})
			if err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			input := bufio.NewReader(reader)
			line, err := input.ReadString('\n')
			if err != nil {
				t.Fatalf("descendant did not start: %v", err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(line))
			if err != nil || pid <= 0 {
				t.Fatalf("invalid descendant PID %q", line)
			}
			// Always clean up the test-owned descendant, also when an assertion fails.
			defer syscall.Kill(pid, syscall.SIGKILL)
			if tc.cancel {
				cancel()
			}
			err = wait()
			if tc.cancel {
				if err == nil {
					t.Fatal("canceled child reported success")
				}
			} else if tc.exitCode == 0 {
				if err != nil {
					t.Fatalf("successful leader exit: %v", err)
				}
			} else {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != tc.exitCode {
					t.Fatalf("wait = %v, want exit code %d", err, tc.exitCode)
				}
			}
			if err := reader.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			// Unlike Cmd.StdoutPipe, this pipe cannot be closed by Wait to hide
			// a live descendant that still owns its write end.
			if _, err := io.ReadAll(input); err != nil {
				t.Fatalf("leader completion left a descendant holding the output pipe: %v", err)
			}
		})
	}
}

// A cancelled child must finish within the drain window and its process group
// must be reaped, even when the caller's stdin reader stays open and blocked.
func TestProcessGroupCleanupWithBlockedStdinReader(t *testing.T) {
	// The child ignores SIGTERM, so only the drain window ends it.
	previous := childWaitDelay
	childWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { childWaitDelay = previous })
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	stdin, stdinWriter := io.Pipe()
	defer stdinWriter.Close() // keeps the reader open and blocked until the test ends
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	wait, err := startChild(ctx, t.TempDir(), "sh", []string{
		"-c", "trap '' TERM; sleep 30 & printf '%s\\n' \"$!\"; wait",
	}, nil, cli.Streams{In: stdin, Out: writer, Err: writer})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	input := bufio.NewReader(reader)
	line, err := input.ReadString('\n')
	if err != nil {
		t.Fatalf("descendant did not start: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid descendant PID %q", line)
	}
	defer syscall.Kill(pid, syscall.SIGKILL)
	cancel()
	done := make(chan error, 1)
	go func() { done <- wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled child reported success")
		}
	case <-time.After(DefaultWaitDelay + 3*time.Second):
		stdinWriter.CloseWithError(io.ErrClosedPipe) // let the stuck wait finish
		<-done
		t.Fatal("cancelled child was still not reaped after the drain window with a blocked stdin reader")
	}
	if err := reader.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(input); err != nil {
		t.Fatalf("a descendant still holds the output pipe: %v", err)
	}
}

func TestChildDoesNotReceiveTheTerminal(t *testing.T) {
	// The null device is a character device, like a terminal.
	device, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	wait, err := startChild(ctx, t.TempDir(), "sh", []string{
		"-c", "if test -p /dev/stdin; then echo pipe; else echo other; fi; read line; echo ended",
	}, nil, cli.Streams{In: device, Out: writer, Err: writer})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := reader.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	output := bufio.NewReader(reader)
	line, err := output.ReadString('\n')
	if err != nil || line != "pipe\n" {
		t.Fatalf("child input = %q (%v), want a pipe", line, err)
	}
	// An input at its end would let the read return at once.
	if err := reader.SetReadDeadline(time.Now().Add(200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if line, err := output.ReadString('\n'); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("child input ended while the child ran: %q (%v)", line, err)
	}
	cancel()
	if err := wait(); err == nil {
		t.Fatal("canceled child reported success")
	}
}

// A reader such as head can exit first. SIGPIPE then must not end this process
// before its children, which run in their own process groups.
func TestRunStopsItsChildrenWhenTheOutputPipeCloses(t *testing.T) {
	const child = "FOUNDRY_TEST_DEVSERVER_ROOT"
	if root := os.Getenv(child); root != "" {
		// The helper is silent after its first line, like a ready Vite server, so
		// it does not notice the closed pipe itself.
		err := Run(context.Background(), Options{Root: root, PollInterval: 10 * time.Millisecond, Helpers: []Helper{{
			Name: "web", Executable: "sh", Args: []string{"-c", "echo pid $$; exec sleep 60"},
		}}}, cli.Streams{In: strings.NewReader(""), Out: os.Stdout, Err: os.Stderr})
		if !errors.Is(err, fault.Closed) {
			os.Exit(3)
		}
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), child+"="+root)
	output, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := 0
	for lines := bufio.NewScanner(output); pid == 0 && lines.Scan(); {
		if text, ok := strings.CutPrefix(lines.Text(), "[web] pid "); ok {
			pid, _ = strconv.Atoi(text)
		}
	}
	if pid <= 0 {
		t.Fatal("the helper did not report its process ID")
	}
	// Always clean up the test-owned helper group, also when the assertion fails.
	defer syscall.Kill(-pid, syscall.SIGKILL)
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	// Whether this file comes before or after the first look at the sources, the
	// loop reports a failed build after the pipe has closed.
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("Run did not end by itself with a closed fault: %v", err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the helper outlived Run: %v", err)
	}
}

func TestRunStopsWhenTheStatusPipeCloses(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err = Run(ctx, Options{Root: t.TempDir(), StatusWriter: writer}, cli.Streams{In: strings.NewReader(""), Out: io.Discard, Err: io.Discard})
	if !errors.Is(err, fault.Closed) {
		t.Fatalf("Run = %v, want a closed fault", err)
	}
}

func TestChildExitWritesItsIncompleteLine(t *testing.T) {
	var mu sync.Mutex
	var out bytes.Buffer
	writer := newPrefixWriter(&mu, &out, "[web] ")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for range 2 {
		wait, err := startChild(ctx, t.TempDir(), "sh", []string{"-c", "printf 'port already in use'"}, nil, cli.Streams{Out: writer, Err: writer})
		if err != nil {
			t.Fatal(err)
		}
		if err := wait(); err != nil {
			t.Fatal(err)
		}
	}
	if want := "[web] port already in use\n[web] port already in use\n"; out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}
