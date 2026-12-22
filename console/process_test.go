package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/cli"
)

func TestConsoleProcessHelper(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--console-child" {
		return
	}
	switch os.Args[len(os.Args)-1] {
	case "exit7":
		os.Exit(7)
	case "wait":
		fmt.Fprintln(os.Stdout, "ready")
		for {
			time.Sleep(time.Hour)
		}
	default:
		os.Exit(9)
	}
}

func childArgs(mode string) []string {
	return []string{"-test.run=^TestConsoleProcessHelper$", "--", "--console-child", mode}
}

type readyWriter struct {
	once  sync.Once
	ready chan struct{}
}

func (w *readyWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.ready) })
	return len(p), nil
}

func TestChildExitCodesAndSpawnFailure(t *testing.T) {
	streams := cli.Streams{In: strings.NewReader(""), Out: io.Discard, Err: io.Discard}
	err := runChild(t.Context(), t.TempDir(), os.Args[0], childArgs("exit7"), streams)
	if Report(io.Discard, err) != 7 {
		t.Fatal("child status lost", err)
	}
	if Report(failingWriter{}, err) != cli.Failure {
		t.Fatal("failed diagnostics retained a misleading status")
	}
	err = runChild(t.Context(), t.TempDir(), "/nonexistent/console-tool", nil, streams)
	if cli.Status(err) != cli.Failure {
		t.Fatal("spawn failure misclassified", err)
	}
}

func TestChildCancellationWaitsForExit(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writer := &readyWriter{ready: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- runChild(ctx, t.TempDir(), os.Args[0], childArgs("wait"), cli.Streams{In: strings.NewReader(""), Out: writer, Err: io.Discard})
	}()
	select {
	case <-writer.ready:
	case err := <-done:
		t.Fatal("child exited before readiness", err)
	case <-time.After(5 * time.Second):
		t.Fatal("child did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || Report(io.Discard, err) != cli.Interrupted {
			t.Fatal("child cancellation misclassified", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled child was not reaped")
	}
}
