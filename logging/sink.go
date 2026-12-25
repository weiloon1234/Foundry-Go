package logging

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// SinkDriver selects a logging sink implementation.
type SinkDriver string

const (
	// Stderr writes to the process standard error. A record that fails to write there has no fallback.
	Stderr SinkDriver = "stderr"
	// Stdout writes to the process standard output; a failed record is rewritten to stderr within MaxFallbackBytes.
	Stdout SinkDriver = "stdout"
	// File appends records to the file at SinkConfig.Path, which must be absolute. Rotation applies unless
	// SinkConfig.Rotation.Disabled is set.
	File SinkDriver = "file"
	// Syslog writes each encoded record to a local or remote syslog daemon with a
	// severity derived from the record level. It is unavailable on Windows/Plan 9.
	Syslog SinkDriver = "syslog"
)

// SinkFormat selects how a sink encodes each record. Both formats apply the same
// levels, attributes, correlation, redaction and bounds.
type SinkFormat string

const (
	// JSONFormat writes one JSON object per record. The empty format means JSONFormat.
	JSONFormat SinkFormat = "json"
	// TextFormat writes one key=value line per record with slog's text handler,
	// for reading a local terminal.
	TextFormat SinkFormat = "text"
)

// MaxFallbackBytes bounds one record rewritten to stderr after its configured
// destination failed. Larger records are counted as dropped instead.
const MaxFallbackBytes = 256 << 10

// SinkConfig selects an application-owned log destination. File sinks append
// with automatic rotation/retention unless Rotation.Disabled is explicit.
type SinkConfig struct {
	// Driver selects the destination. Stderr is the default of DefaultSinkConfig; the zero value is
	// refused as an unsupported sink.
	Driver SinkDriver
	// Path is the absolute log file path of the File driver; its directory must exist. Other drivers refuse it.
	Path string
	// Level is the lowest level written, from slog.LevelDebug to slog.LevelError; the zero value is slog.LevelInfo.
	Level slog.Level
	// AddSource adds the source function, file and line of the logging call to each record.
	AddSource bool
	// Rotation sets rollover and retention for the File driver; zero limits use the defaults. Other drivers refuse it.
	Rotation RotationConfig
	// TimeZone controls timestamps and daily rotation; empty means UTC for direct
	// sinks and inherits the application timezone during configured assembly.
	TimeZone temporal.ZoneName
	// Async optionally moves destination writes to one owned bounded writer.
	Async AsyncConfig
	// Syslog selects the daemon used by the syslog driver.
	Syslog SyslogConfig
	// Format is "json" or "text"; empty means "json".
	Format SinkFormat
}

// AsyncConfig enables one owned writer per sink. Records are copied into a
// bounded queue; a full queue drops the newest record and counts it rather than
// blocking the logging caller. Close drains every accepted record. Zero limits
// select 1,024 records and 4 MiB of pending record bytes.
type AsyncConfig struct {
	// Enabled turns on the queued writer, so a logging call does not wait for the destination. When false, Queue and
	// MaxBytes must be zero.
	Enabled bool
	// Queue is the most records waiting to be written: 1 to 65,536, zero for 1,024.
	Queue int
	// MaxBytes is the most record bytes waiting to be written: 1 KiB to 256 MiB, zero for 4 MiB. A single record above
	// it is always dropped.
	MaxBytes int64
}

func (c AsyncConfig) resolved() AsyncConfig {
	if c.Queue == 0 {
		c.Queue = 1024
	}
	if c.MaxBytes == 0 {
		c.MaxBytes = 4 << 20
	}
	return c
}

// Validate checks asynchronous queue limits and rejects options on a disabled queue.
func (c AsyncConfig) Validate() error {
	if !c.Enabled {
		if c != (AsyncConfig{}) {
			return safeerror.NewFault(fault.Invalid, "async logging options require async to be enabled")
		}
		return nil
	}
	c = c.resolved()
	if c.Queue < 1 || c.Queue > 65536 || c.MaxBytes < 1024 || c.MaxBytes > 256<<20 {
		return safeerror.NewFault(fault.Invalid, "async logging queue limits must be bounded and positive")
	}
	return nil
}

// DefaultSinkConfig returns default settings for a stderr sink.
func DefaultSinkConfig() SinkConfig { return SinkConfig{Driver: Stderr} }

// Validate checks driver-specific options, log level, time zone, and asynchronous settings.
func (c SinkConfig) Validate() error {
	if _, err := c.location(); err != nil {
		return err
	}
	if c.Level < slog.LevelDebug || c.Level > slog.LevelError {
		return safeerror.NewFault(fault.Invalid, "invalid logging level")
	}
	if err := c.Async.Validate(); err != nil {
		return err
	}
	if !c.Format.valid() {
		return safeerror.NewFault(fault.Invalid, `log sink.format must be "json" or "text"`)
	}
	if c.Driver != Syslog && c.Syslog != (SyslogConfig{}) {
		return safeerror.NewFault(fault.Invalid, "syslog options require the syslog driver")
	}
	switch c.Driver {
	case Stderr, Stdout:
		if c.Path != "" || c.Rotation != (RotationConfig{}) {
			return safeerror.NewFault(fault.Invalid, "stream logging cannot select file options")
		}
	case File:
		if err := validateFilePath(c.Path); err != nil {
			return err
		}
		return c.Rotation.Validate()
	case Syslog:
		if c.Path != "" || c.Rotation != (RotationConfig{}) {
			return safeerror.NewFault(fault.Invalid, "syslog logging cannot select file options")
		}
		if !syslogSupported {
			return safeerror.NewFault(fault.Invalid, "syslog logging is unsupported on this platform")
		}
		return c.Syslog.Validate()
	default:
		return safeerror.NewFault(fault.Invalid, "unsupported logging sink")
	}
	return nil
}

func validateFilePath(path string) error {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return safeerror.NewFault(fault.Invalid, "log file requires an absolute path")
	}
	return nil
}

func (f SinkFormat) valid() bool { return f == "" || f == JSONFormat || f == TextFormat }

func (c SinkConfig) location() (*time.Location, error) {
	zone := c.TimeZone
	if zone == "" {
		zone = temporal.UTC
	}
	return zone.Location()
}

// SinkStats is an owned snapshot of one destination's delivery counters.
// Records counts records the destination accepted. Failures counts rejected
// destination writes; each such record was either rewritten to stderr
// (Fallbacks) or lost (Dropped). Dropped also counts records refused by a full
// async queue. Queued is the current async backlog. Rotation and retention
// failures never drop a record; they are counted separately.
type SinkStats struct {
	Driver           SinkDriver `json:"driver"`
	Records          uint64     `json:"records"`
	Failures         uint64     `json:"failures"`
	Fallbacks        uint64     `json:"fallbacks"`
	Dropped          uint64     `json:"dropped"`
	Queued           int        `json:"queued"`
	RotationFailures uint64     `json:"rotation_failures"`
	PruneFailures    uint64     `json:"prune_failures"`
}

// Sink is a prepared writer; it acquires its destination only in Start. Copying
// the handle retains one owner. It never closes process stdout/stderr.
type Sink struct{ state *sinkState }
type sinkState struct {
	mu       sync.Mutex
	config   SinkConfig
	target   destination
	file     io.Closer
	closed   bool
	location *time.Location
	events   *sinkEvents
	// fallback receives a failed record once. Stderr sinks have no fallback.
	fallback io.Writer
	// Async state: queue is owned by Write/Close under mu and consumed by one
	// writer goroutine that never takes mu.
	queue       chan asyncRecord
	queuedBytes atomic.Int64
	drainMu     sync.Mutex
	drainDone   chan struct{} // one file control waiting for accepted writes
	writerDone  chan struct{}
	closeDone   chan struct{}
}

type asyncRecord struct {
	data  []byte
	level slog.Level
}

// destination writes one complete record. Severity-aware destinations use the
// record level; byte streams ignore it.
type destination interface {
	writeRecord([]byte, slog.Level) (int, error)
}
type streamDestination struct{ writer io.Writer }

func (d streamDestination) writeRecord(data []byte, _ slog.Level) (int, error) {
	return d.writer.Write(data)
}

// PrepareSink validates configuration and prepares sink state without opening its target.
func PrepareSink(c SinkConfig) (*Sink, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	location, err := c.location()
	if err != nil {
		return nil, err
	}
	state := &sinkState{config: c, location: location, events: newSinkEvents(c.Driver, os.Stderr), closeDone: make(chan struct{})}
	if c.Driver != Stderr {
		state.fallback = os.Stderr
	}
	return &Sink{state: state}, nil
}

// Logger returns a correlated logger for the sink, or nil for an uninitialized sink.
func (s *Sink) Logger() *slog.Logger {
	if s == nil || s.state == nil {
		return nil
	}
	options := Options{Level: s.state.config.Level, AddSource: s.state.config.AddSource, Location: s.state.location}
	if s.state.config.Driver == Syslog {
		return slog.New(Correlate(newSeverityHandler(s, options, s.state.config.Format)))
	}
	return slog.New(Correlate(newHandler(s, options, s.state.config.Format)))
}

// Start opens the sink and starts asynchronous processing when configured. A closed sink cannot
// restart.
func (s *Sink) Start(ctx context.Context) error {
	if s == nil || s.state == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "logging sink requires an owner and context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state := s.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed {
		return safeerror.NewFault(fault.Closed, "logging sink is closed")
	}
	if state.target != nil {
		return nil
	}
	if err := state.open(); err != nil {
		return err
	}
	state.events.startNotices()
	state.startAsync()
	return nil
}

// startAsync starts the owned writer for an opened async sink. The caller
// holds mu.
func (state *sinkState) startAsync() {
	if !state.config.Async.Enabled {
		return
	}
	async := state.config.Async.resolved()
	state.queue = make(chan asyncRecord, async.Queue)
	state.writerDone = make(chan struct{})
	go state.runAsync(state.target, state.queue)
}

// open acquires the configured destination. The caller holds mu.
func (state *sinkState) open() error {
	switch state.config.Driver {
	case Stderr:
		state.target = streamDestination{os.Stderr}
	case Stdout:
		state.target = streamDestination{os.Stdout}
	case Syslog:
		connection, err := openSyslog(state.config.Syslog)
		if err != nil {
			return err
		}
		state.target, state.file = connection, connection
	case File:
		if !state.config.Rotation.Disabled {
			file, err := openRotatingFile(state.config.Path, state.config.Rotation, time.Now(), state.location, state.events)
			if err != nil {
				return err
			}
			state.target, state.file = streamDestination{file}, file
			return nil
		}
		if info, err := os.Lstat(state.config.Path); err == nil {
			if !info.Mode().IsRegular() {
				return safeerror.NewFault(fault.Invalid, "log destination must be a regular file")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return safeerror.WrapFault(fault.Invalid, "cannot inspect log destination", err)
		}
		file, err := os.OpenFile(state.config.Path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return safeerror.WrapFault(fault.Invalid, "cannot open log destination", err)
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return safeerror.Join("operation failed", safeerror.NewFault(fault.Invalid, "invalid opened log destination"), err, file.Close())
		}
		state.target = streamDestination{file}
		state.file = file
	}
	return nil
}

// Write accepts one complete record at INFO severity. Handlers created by Logger
// deliver one whole record per call; direct callers must also supply whole records.
func (s *Sink) Write(data []byte) (int, error) { return s.writeRecord(data, slog.LevelInfo) }

func (s *Sink) writeRecord(data []byte, level slog.Level) (int, error) {
	if s == nil || s.state == nil {
		return 0, io.ErrClosedPipe
	}
	state := s.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed || state.target == nil {
		return 0, io.ErrClosedPipe
	}
	if len(data) == 0 {
		return 0, nil
	}
	if state.queue == nil {
		return state.deliver(state.target, data, level)
	}
	// Writers send under mu, so a length check makes the send non-blocking.
	async := state.config.Async.resolved()
	if len(state.queue) == cap(state.queue) || int64(len(data)) > async.MaxBytes-state.queuedBytes.Load() {
		state.events.dropped.Add(1)
		state.events.notice(noticeDropped, nil)
		return 0, safeerror.NewFault(fault.Overloaded, "log queue is full; record dropped")
	}
	state.queuedBytes.Add(int64(len(data)))
	state.queue <- asyncRecord{data: slices.Clone(data), level: level}
	return len(data), nil
}

// deliver writes one record and applies the bounded stderr fallback. It never
// takes mu, so the async writer can use it while Write callers keep admitting.
func (state *sinkState) deliver(target destination, data []byte, level slog.Level) (int, error) {
	n, err := target.writeRecord(data, level)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		state.events.records.Add(1)
		return n, nil
	}
	state.events.failures.Add(1)
	state.events.notice(noticeWrite, err)
	if state.fallback != nil && len(data) <= MaxFallbackBytes {
		if written, fallbackErr := state.fallback.Write(data); fallbackErr == nil && written == len(data) {
			state.events.fallbacks.Add(1)
			return n, err
		}
	}
	state.events.dropped.Add(1)
	return n, err
}

func (state *sinkState) runAsync(target destination, queue <-chan asyncRecord) {
	defer close(state.writerDone)
	for record := range queue {
		_, _ = state.deliver(target, record.data, record.level)
		if state.queuedBytes.Add(-int64(len(record.data))) == 0 {
			state.drainMu.Lock()
			// Admission may have resumed since the byte count reached zero.
			if state.drainDone != nil && state.queuedBytes.Load() == 0 {
				close(state.drainDone)
			}
			state.drainMu.Unlock()
		}
	}
}

// Stats returns the sink's delivery counters. It is safe during concurrent
// writes and after Close; a prepared, never-started sink reports zeros.
func (s *Sink) Stats() SinkStats {
	if s == nil || s.state == nil {
		return SinkStats{}
	}
	state := s.state
	stats := state.events.snapshot()
	state.mu.Lock()
	if state.queue != nil {
		stats.Queued = len(state.queue)
	}
	state.mu.Unlock()
	return stats
}

// Close drains accepted async records, stops owned cleanup work and releases
// the destination. Stream sinks never close process stdout/stderr.
func (s *Sink) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), noticeDrainTimeout)
	defer cancel()
	return s.close(ctx)
}

func (s *Sink) close(noticeCtx context.Context) error {
	if s == nil || s.state == nil {
		return nil
	}
	state := s.state
	state.mu.Lock()
	if state.closed {
		state.mu.Unlock()
		<-state.closeDone
		return nil
	}
	state.closed = true
	state.target = nil
	if state.queue != nil {
		close(state.queue)
		state.queue = nil
	}
	state.mu.Unlock()
	defer close(state.closeDone)
	if state.writerDone != nil {
		<-state.writerDone
	}
	err := state.closeDestination()
	state.events.closeNotices(noticeCtx)
	return err
}

func (state *sinkState) closeDestination() error {
	if state.file != nil {
		if err := state.file.Close(); err != nil {
			return safeerror.WrapFault(fault.Internal, "cannot close log destination", err)
		}
	}
	return nil
}
