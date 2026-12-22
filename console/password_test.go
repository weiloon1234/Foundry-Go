package console

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestReadPasswordBoundsOneLine(t *testing.T) {
	for _, input := range []string{"long-enough-password", "long-enough-password\n", "long-enough-password\r\n"} {
		if _, err := ReadPassword(t.Context(), strings.NewReader(input)); err != nil {
			t.Fatalf("%q: %v", input, err)
		}
	}
	for _, input := range []string{"first\nsecond", "long-enough-password\n\n", strings.Repeat("x", 1<<20)} {
		if _, err := ReadPassword(t.Context(), strings.NewReader(input)); err == nil {
			t.Fatal("unbounded or multi-line password accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadPassword(ctx, strings.NewReader("long-enough-password")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(buffer []byte) (int, error) { return f(buffer) }

// Closing a terminal or a blocking pipe leaves a read that already waits in it.
func TestReadPasswordStopsWaitingForABlockedReadWhenCancelled(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release) })
	in := readerFunc(func([]byte) (int, error) {
		close(entered)
		<-release
		return 0, io.EOF
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := ReadPassword(ctx, in)
		done <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not end the pending password read")
	}
}
