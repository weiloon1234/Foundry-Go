package logging

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
)

type noticeKind int

const (
	noticeWrite noticeKind = iota
	noticeDropped
	noticeRotation
	noticePrune
	noticeKinds
)

const noticeDrainTimeout = 100 * time.Millisecond

var noticeMessages = [noticeKinds]string{
	noticeWrite:    "log destination write failed; failed records fall back to stderr when bounded",
	noticeDropped:  "async log queue is full; newest records are dropped and counted",
	noticeRotation: "log rotation failed; records continue in the current file and rotation is retried with backoff",
	noticePrune:    "log retention cleanup failed; records are still written and cleanup is retried with backoff",
}

// sinkEvents owns one sink's counters and one-time degradation notices. Its
// recording and snapshot methods are nil-safe: rotation tests omit accounting and
// a sink leaf has no custom counters.
type sinkEvents struct {
	driver                                SinkDriver
	notices                               io.Writer
	records, failures, fallbacks, dropped atomic.Uint64
	rotationFailures, pruneFailures       atomic.Uint64
	noticed                               [noticeKinds]atomic.Bool
	pending                               chan sinkNotice
	done, abandon                         chan struct{}
}

type sinkNotice struct {
	kind noticeKind
	err  error
}

func newSinkEvents(driver SinkDriver, notices io.Writer) *sinkEvents {
	e := &sinkEvents{driver: driver, notices: notices}
	if notices != nil {
		e.pending = make(chan sinkNotice, noticeKinds)
	}
	return e
}

func (e *sinkEvents) snapshot() SinkStats {
	if e == nil {
		return SinkStats{}
	}
	return SinkStats{Driver: e.driver, Records: e.records.Load(), Failures: e.failures.Load(), Fallbacks: e.fallbacks.Load(), Dropped: e.dropped.Load(), RotationFailures: e.rotationFailures.Load(), PruneFailures: e.pruneFailures.Load()}
}

func (e *sinkEvents) rotationFailed(err error) {
	if e != nil {
		e.rotationFailures.Add(1)
		e.notice(noticeRotation, err)
	}
}

func (e *sinkEvents) pruneFailed(err error) {
	if e != nil {
		e.pruneFailures.Add(1)
		e.notice(noticePrune, err)
	}
}

// notice records at most one notice per kind without waiting for stderr.
func (e *sinkEvents) notice(kind noticeKind, err error) {
	if e == nil || e.pending == nil || e.noticed[kind].Swap(true) {
		return
	}
	select {
	case e.pending <- sinkNotice{kind: kind, err: err}:
	default:
	}
}

// Start one worker before any writes can use the sink.
func (e *sinkEvents) startNotices() {
	e.done, e.abandon = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(e.done)
		for notice := range e.pending {
			select {
			case <-e.abandon:
				return
			default:
				e.writeNotice(notice)
			}
		}
	}()
}

// The sink seals notice producers before closing the queue.
func (e *sinkEvents) closeNotices(ctx context.Context) {
	close(e.pending)
	if e.done == nil {
		return
	}
	select {
	case <-e.done:
	case <-ctx.Done():
		close(e.abandon)
	}
}

func (e *sinkEvents) writeNotice(notice sinkNotice) {
	attrs := []slog.Attr{slog.String("sink", string(e.driver))}
	if err := notice.err; err != nil {
		attrs = append(attrs, slog.Any("diagnostic", errordiag.Describe(err)))
		var errno syscall.Errno
		if callback.ErrorAs(err, &errno) {
			attrs = append(attrs, slog.String("errno", errno.Error()))
		}
	}
	record := slog.NewRecord(time.Now(), slog.LevelError, "Foundry "+noticeMessages[notice.kind], 0)
	record.AddAttrs(attrs...)
	_ = newHandler(e.notices, Options{}, JSONFormat).Handle(context.Background(), record)
}

// retryDelay is the bounded exponential backoff shared by rotation and
// retention retries: one minute, doubling up to one hour.
func retryDelay(failures int) time.Duration {
	delay := time.Minute
	for i := 1; i < failures && delay < time.Hour; i++ {
		delay *= 2
	}
	return min(delay, time.Hour)
}
