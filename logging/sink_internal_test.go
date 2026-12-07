package logging

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
)

type failingDestination struct{ calls int }

func (d *failingDestination) writeRecord([]byte, slog.Level) (int, error) {
	d.calls++
	return 0, &os.PathError{Op: "write", Path: "/private/secret-path", Err: syscall.ENOSPC}
}

type capturedNotices struct {
	mu    sync.Mutex
	data  bytes.Buffer
	ready chan struct{}
}

func newCapturedNotices() *capturedNotices {
	return &capturedNotices{ready: make(chan struct{}, 1)}
}

func (n *capturedNotices) Write(data []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	written, err := n.data.Write(data)
	select {
	case n.ready <- struct{}{}:
	default:
	}
	return written, err
}

func (n *capturedNotices) text(t *testing.T) string {
	t.Helper()
	select {
	case <-n.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("notice was not written")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.data.String()
}

// startedSink prepares a stream sink, then substitutes an owned test destination
// and capture writers before any record is admitted.
func startedSink(t *testing.T, config SinkConfig, target destination) (*Sink, *bytes.Buffer, *capturedNotices) {
	t.Helper()
	sink, err := PrepareSink(config)
	if err != nil {
		t.Fatal(err)
	}
	var fallback bytes.Buffer
	notices := newCapturedNotices()
	state := sink.state
	state.mu.Lock()
	state.target, state.fallback, state.events.notices = target, &fallback, notices
	state.events.startNotices()
	state.startAsync()
	state.mu.Unlock()
	t.Cleanup(func() { _ = sink.Close() })
	return sink, &fallback, notices
}

func TestFailedWritesAreCountedAndFallBackOnce(t *testing.T) {
	target := &failingDestination{}
	sink, fallback, notices := startedSink(t, SinkConfig{Driver: Stdout}, target)
	logger := sink.Logger()
	logger.Info("first-record")
	logger.Warn("second-record")
	if _, err := sink.Write(bytes.Repeat([]byte("x"), MaxFallbackBytes+1)); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal("destination failure was hidden", err)
	}
	stats := sink.Stats()
	if stats.Driver != Stdout || stats.Records != 0 || stats.Failures != 3 || stats.Fallbacks != 2 || stats.Dropped != 1 {
		t.Fatal("failure accounting is wrong", stats)
	}
	if !strings.Contains(fallback.String(), "first-record") || !strings.Contains(fallback.String(), "second-record") || strings.Contains(fallback.String(), "xxxx") {
		t.Fatal("bounded stderr fallback lost records", fallback.String())
	}
	if text := notices.text(t); strings.Count(text, "log destination write failed") != 1 || !strings.Contains(text, "no space left on device") || strings.Contains(text, "secret-path") {
		t.Fatal("notice was not a single safe diagnostic", text)
	}
}

func TestStderrSinkHasNoSelfFallback(t *testing.T) {
	sink, err := PrepareSink(SinkConfig{Driver: Stderr})
	if err != nil {
		t.Fatal(err)
	}
	if sink.state.fallback != nil {
		t.Fatal("stderr sink would duplicate failed records onto itself")
	}
}

// blockingDestination holds the async writer inside its first record.
type blockingDestination struct {
	mu      sync.Mutex
	entered chan struct{}
	release chan struct{}
	records []string
}

func (d *blockingDestination) writeRecord(data []byte, _ slog.Level) (int, error) {
	d.mu.Lock()
	first := len(d.records) == 0
	d.records = append(d.records, string(data))
	d.mu.Unlock()
	if first {
		close(d.entered)
		<-d.release
	}
	return len(data), nil
}

func TestAsyncSinkDropsNewestWhenFullAndDrainsOnClose(t *testing.T) {
	target := &blockingDestination{entered: make(chan struct{}), release: make(chan struct{})}
	sink, _, notices := startedSink(t, SinkConfig{Driver: Stdout, Async: AsyncConfig{Enabled: true, Queue: 1}}, target)
	record := func(text string) error { _, err := sink.Write([]byte(text)); return err }
	if err := record("one"); err != nil {
		t.Fatal(err)
	}
	<-target.entered
	if err := record("two"); err != nil {
		t.Fatal(err)
	}
	if err := record("three"); !errors.Is(err, fault.Overloaded) {
		t.Fatal("full queue blocked or accepted a record", err)
	}
	if stats := sink.Stats(); stats.Dropped != 1 || stats.Queued != 1 {
		t.Fatal("drop or backlog was not reported", stats)
	}
	close(target.release)
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(target.records, ",") != "one,two" {
		t.Fatal("close did not drain accepted records in order", target.records)
	}
	if stats := sink.Stats(); stats.Records != 2 || stats.Dropped != 1 || stats.Queued != 0 {
		t.Fatal("async accounting is wrong", stats)
	}
	if text := notices.text(t); strings.Count(text, "async log queue is full") != 1 {
		t.Fatal("drop notice missing", text)
	}
	if err := record("after"); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("closed async sink accepted a record", err)
	}
}

// docs/guides/logging.md "Asynchronous sinks": the queue counts pending records,
// and "Pre-barrier cancellation makes no change". A canceled file control must
// not leave its barrier occupying the only queue slot.
func TestCanceledFileControlDoesNotConsumeQueueCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		target := &blockingDestination{entered: make(chan struct{}), release: make(chan struct{})}
		sink, err := PrepareSink(SinkConfig{Driver: File, Path: filepath.Join(t.TempDir(), "app.jsonl"), Async: AsyncConfig{Enabled: true, Queue: 1}})
		if err != nil {
			t.Fatal(err)
		}
		var fallback bytes.Buffer
		notices := newCapturedNotices()
		state := sink.state
		state.mu.Lock()
		if err := state.open(); err != nil {
			state.mu.Unlock()
			t.Fatal(err)
		}
		state.target, state.fallback, state.events.notices = target, &fallback, notices
		state.events.startNotices()
		state.startAsync()
		state.mu.Unlock()
		released := false
		release := func() {
			if !released {
				released = true
				close(target.release)
			}
		}
		t.Cleanup(func() { release(); _ = sink.Close() })

		if _, err := sink.Write([]byte("one")); err != nil {
			t.Fatal(err)
		}
		<-target.entered
		ctx, cancel := context.WithCancel(t.Context())
		controlled := make(chan error, 1)
		go func() { _, err := sink.Files(ctx); controlled <- err }()
		synctest.Wait() // Files is waiting for the blocked writer.
		cancel()
		if err := <-controlled; !errors.Is(err, context.Canceled) {
			t.Fatal("canceled file control did not report cancellation", err)
		}
		if _, err := sink.Write([]byte("two")); err != nil {
			t.Fatal("a canceled file control consumed the queue slot of a real record", err)
		}
		release()
		if err := sink.Close(); err != nil {
			t.Fatal(err)
		}
		if stats := sink.Stats(); stats.Dropped != 0 || strings.Join(target.records, ",") != "one,two" {
			t.Fatal("record was dropped or lost", stats, target.records)
		}
	})
}

func TestAsyncConfigValidation(t *testing.T) {
	for _, config := range []AsyncConfig{{Queue: 4}, {Enabled: true, Queue: -1}, {Enabled: true, Queue: 65537}, {Enabled: true, MaxBytes: 10}} {
		if err := config.Validate(); err == nil {
			t.Fatal("invalid async configuration accepted", config)
		}
	}
	if err := (AsyncConfig{Enabled: true}).Validate(); err != nil {
		t.Fatal(err)
	}
	stack := ChannelSettings{Sink: SinkConfig{Driver: Stack, Async: AsyncConfig{Enabled: true}}, Stack: []ChannelName{"a"}}
	if err := stack.Validate(); err == nil {
		t.Fatal("stack accepted leaf-owned async options")
	}
	if err := (SinkConfig{Driver: Stdout, Syslog: SyslogConfig{Tag: "app"}}).Validate(); err == nil {
		t.Fatal("stream accepted syslog options")
	}
}

// gatedWriter holds its first write until released, like a stalled stderr reader.
type gatedWriter struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (w *gatedWriter) Write(data []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(data), nil
}

// docs/guides/logging.md: "logging never blocks the caller". The first
// full-queue notice goes to stderr; a stalled stderr reader must not hold the
// caller (or the sink lock) while the record is being dropped.
func TestAsyncSinkFullQueueNoticeNeverBlocksTheCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		target := &blockingDestination{entered: make(chan struct{}), release: make(chan struct{})}
		sink, _, _ := startedSink(t, SinkConfig{Driver: Stdout, Async: AsyncConfig{Enabled: true, Queue: 1}}, target)
		notices := &gatedWriter{entered: make(chan struct{}), release: make(chan struct{})}
		sink.state.mu.Lock()
		sink.state.events.notices = notices
		sink.state.mu.Unlock()
		record := func(text string) error { _, err := sink.Write([]byte(text)); return err }
		if err := record("one"); err != nil {
			t.Fatal(err)
		}
		<-target.entered
		if err := record("two"); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { result <- record("three") }()
		synctest.Wait()
		returned := false
		select {
		case err := <-result:
			returned = true
			if !errors.Is(err, fault.Overloaded) {
				t.Error("full queue accepted a record", err)
			}
		default:
			t.Error("a dropped record blocked its caller on the stalled stderr notice")
		}
		close(notices.release)
		close(target.release)
		if !returned {
			<-result
		}
	})
}

func TestAsyncSinkCloseFlushesNoticeWithNoAcceptedRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink, _, _ := startedSink(t, SinkConfig{Driver: Stdout, Async: AsyncConfig{Enabled: true, MaxBytes: 1024}}, streamDestination{io.Discard})
		notices := &gatedWriter{entered: make(chan struct{}), release: make(chan struct{})}
		sink.state.events.notices = notices
		var release sync.Once
		defer release.Do(func() { close(notices.release) })
		if _, err := sink.Write(make([]byte, 1025)); !errors.Is(err, fault.Overloaded) {
			t.Fatal("oversized async record was not dropped", err)
		}
		closed := make(chan error, 1)
		go func() { closed <- sink.Close() }()
		synctest.Wait()
		select {
		case <-notices.entered:
		default:
			t.Error("the owned writer did not flush the notice")
		}
		returned := false
		select {
		case err := <-closed:
			returned = true
			t.Error("close returned while the notice was still being written", err)
		default:
		}
		release.Do(func() { close(notices.release) })
		if !returned {
			if err := <-closed; err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestStalledNoticeDoesNotBlockFileSink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.jsonl")
	sink, err := PrepareSink(SinkConfig{Driver: File, Path: path, Async: AsyncConfig{Enabled: true, MaxBytes: 1024}})
	if err != nil {
		t.Fatal(err)
	}
	notice := &gatedWriter{entered: make(chan struct{}), release: make(chan struct{})}
	sink.state.events.notices = notice
	t.Cleanup(func() { close(notice.release); _ = sink.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := sink.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := sink.Write(make([]byte, 1025)); !errors.Is(err, fault.Overloaded) {
		t.Fatal("oversized record was not dropped", err)
	}
	select {
	case <-notice.entered:
	case <-ctx.Done():
		t.Fatal("drop notice did not start")
	}
	listed := make(chan error, 1)
	go func() { _, err := sink.Files(ctx); listed <- err }()
	written := make(chan error, 1)
	go func() { _, err := sink.Write([]byte("record\n")); written <- err }()
	for _, result := range []<-chan error{listed, written} {
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("stalled notice blocked file control or record admission")
		}
	}
	closed := make(chan error, 1)
	go func() { closed <- sink.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("stalled notice blocked close")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "record\n" {
		t.Fatal("stalled notice blocked record delivery", string(got), err)
	}
}

func TestSyncSinkCloseWaitsForInFlightNoticeOnlyUntilDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink, _, _ := startedSink(t, SinkConfig{Driver: Stdout}, &failingDestination{})
		notice := &gatedWriter{entered: make(chan struct{}), release: make(chan struct{})}
		sink.state.events.notices = notice
		defer close(notice.release)
		written := make(chan error, 1)
		go func() { _, err := sink.Write(make([]byte, MaxFallbackBytes+1)); written <- err }()
		synctest.Wait()
		select {
		case err := <-written:
			if !errors.Is(err, syscall.ENOSPC) {
				t.Fatal(err)
			}
		default:
			t.Fatal("synchronous write waited for its notice")
		}
		<-notice.entered
		closed := make(chan error, 1)
		go func() { closed <- sink.Close() }()
		synctest.Wait()
		select {
		case err := <-closed:
			t.Fatal("close did not wait for the in-flight notice", err)
		default:
		}
		time.Sleep(noticeDrainTimeout)
		synctest.Wait()
		select {
		case err := <-closed:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("close exceeded the notice drain deadline")
		}
	})
}
