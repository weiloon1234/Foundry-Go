package email

import (
	"context"
	"errors"
	"fmt"
	"github.com/weiloon1234/Foundry-Go/internal/emaildiag"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/contextlink"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/storage"
)

// Config configures default sender, capacity, size budgets, timeout, and message identifier
// domain.
type Config struct {
	// From supplies Mailer.Message; explicit NewMessage senders are never replaced.
	From Address
	// MaxActive is how many sends run at once, from 1 to 1024. A further send waits up to 5 seconds (less if
	// Timeout is shorter) and then fails as Transient with fault.Overloaded.
	MaxActive int
	// MaxMessageBytes bounds the encoded message, attachments included, from 1024 bytes to 32 MiB.
	MaxMessageBytes int
	// MaxAttachmentBytes bounds the raw bytes of each attachment, from 1 byte to MaxMessageBytes.
	MaxAttachmentBytes int
	// Timeout bounds one admitted Send, including attachment reads and submission. It must be positive and at
	// most 10 minutes.
	Timeout time.Duration
	// MessageIDDomain is the right-hand side of generated Message-ID headers.
	// Empty uses each message's sender domain.
	MessageIDDomain string
}

// DefaultConfig returns default mailer capacity, size limits, and timeout.
func DefaultConfig() Config {
	return Config{MaxActive: 64, MaxMessageBytes: 10 << 20, MaxAttachmentBytes: 5 << 20, Timeout: 30 * time.Second}
}

// Validate checks sender, message and attachment budgets, timeout, and message identifier domain.
func (c Config) Validate() error {
	if c.From != (Address{}) && c.From.Validate() != nil {
		return emaildiag.Failure(Construction)
	}
	if c.MaxActive < 1 || c.MaxActive > 1024 || c.MaxMessageBytes < 1024 || c.MaxMessageBytes > 32<<20 || c.MaxAttachmentBytes < 1 || c.MaxAttachmentBytes > c.MaxMessageBytes || c.Timeout <= 0 || c.Timeout > 10*time.Minute {
		return emaildiag.Failure(Construction)
	}
	if c.MessageIDDomain != "" && !messageIDDomain(c.MessageIDDomain) {
		return emaildiag.Failure(Construction)
	}
	return nil
}

// messageIDDomain accepts a dot-atom domain for the Message-ID right-hand side.
func messageIDDomain(domain string) bool {
	if len(domain) > 253 || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") || strings.Contains(domain, "..") {
		return false
	}
	for _, c := range domain {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// Stage identifies a mailer observation stage.
type Stage string

const (
	// Prepared is reported after the message is validated and its attachments are read, before submission. An
	// observer error stops the send with Construction.
	Prepared Stage = "prepared"
	// Finished is reported when an admitted Send ends, whether it succeeded or not. An observer error sets
	// Result.ObserverFailed and keeps the outcome.
	Finished Stage = "finished"
)

// Notice deliberately excludes addresses, subject, body, attachment names,
// message IDs and keys. Finished observers cannot undo provider acceptance.
type Notice struct {
	Stage             Stage
	Recipients, Bytes int
	Accepted          bool
	Failure           Kind
	Duration          time.Duration
}

// Observer handles mailer stage notices.
type Observer func(context.Context, Notice) error

// Diagnostics reports active sends, closing state, and send and observer counters.
type Diagnostics struct {
	Active                                    int
	Closing                                   bool
	Calls, Accepted, Failed, ObserverFailures uint64
}

// Mailer coordinates email submission with capacity limits and lifecycle tracking.
type Mailer struct {
	driver      Driver
	storage     *storage.Registry
	config      Config
	observer    Observer
	ctx         context.Context
	cancel      context.CancelFunc
	slots       *admission.Semaphore
	mu          sync.Mutex
	diagnostics Diagnostics
	waiting     int
	done        chan struct{}
}
type sendFrame struct {
	mailer *Mailer
	parent *sendFrame
	active atomic.Bool
}
type sendKey struct{}

// New borrows the transport and storage registry. It performs no I/O.
func New(driver Driver, disks *storage.Registry, config Config, observer Observer) (*Mailer, error) {
	if config.Validate() != nil || driver == nil {
		return nil, emaildiag.Failure(Construction)
	}
	v := reflect.ValueOf(driver)
	switch v.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan:
		if v.IsNil() {
			return nil, emaildiag.Failure(Construction)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Mailer{driver: driver, storage: disks, config: config, observer: observer, ctx: ctx, cancel: cancel, slots: admission.New(config.MaxActive), done: make(chan struct{})}, nil
}

// begin admits one send. A burst beyond MaxActive waits briefly for a slot and
// then fails with fault.Overloaded joined with Transient, so job handlers retry
// and HTTP callers receive a retryable 503. Waiters keep Done open until they
// give up or finish, and Close releases them promptly.
func (m *Mailer) begin(ctx context.Context) (context.Context, func(), error) {
	if m == nil || m.done == nil || ctx == nil {
		return nil, nil, emaildiag.Failure(Construction)
	}
	if ctx.Err() != nil {
		return nil, nil, emaildiag.Failure(Transient)
	}
	m.mu.Lock()
	if m.diagnostics.Closing {
		m.mu.Unlock()
		return nil, nil, emaildiag.Failure(Transient)
	}
	m.waiting++
	m.mu.Unlock()
	nested := false
	for frame, _ := ctx.Value(sendKey{}).(*sendFrame); frame != nil; frame = frame.parent {
		nested = nested || frame.mailer == m && frame.active.Load()
	}
	wait := admission.Wait(m.config.Timeout)
	if nested {
		wait = 0
	}
	err := m.slots.Acquire(ctx, wait, m.ctx.Done())
	m.mu.Lock()
	m.waiting--
	if err != nil || m.diagnostics.Closing {
		if err == nil {
			m.slots.Release()
		}
		if m.diagnostics.Closing && m.diagnostics.Active == 0 && m.waiting == 0 {
			close(m.done)
		}
		m.mu.Unlock()
		if err == nil || errors.Is(err, fault.Closed) {
			return nil, nil, emaildiag.Failure(Transient)
		}
		return nil, nil, safeerror.Join("operation failed", emaildiag.Failure(Transient), err)
	}
	m.diagnostics.Active++
	m.diagnostics.Calls++
	m.mu.Unlock()
	ctx, unlink := contextlink.Link(ctx, m.ctx)
	ctx, cancel := context.WithTimeout(ctx, m.config.Timeout)
	parent, _ := ctx.Value(sendKey{}).(*sendFrame)
	frame := &sendFrame{mailer: m, parent: parent}
	frame.active.Store(true)
	ctx = context.WithValue(ctx, sendKey{}, frame)
	return ctx, func() {
		frame.active.Store(false)
		cancel()
		unlink()
		m.slots.Release()
		m.mu.Lock()
		defer m.mu.Unlock()
		m.diagnostics.Active--
		if m.diagnostics.Closing && m.diagnostics.Active == 0 && m.waiting == 0 {
			close(m.done)
		}
	}, nil
}

// Send waits for actual completion even when an extension ignores cancellation.
// A non-nil error never claims known acceptance; an accepted result remains
// accepted if a Finished observer fails or the context expires afterward.
func (m *Mailer) Send(ctx context.Context, message Message, options SendOptions) (result Result, err error) {
	ctx, release, err := m.begin(ctx)
	if err != nil {
		return Result{}, err
	}
	defer release()
	started := time.Now()
	notice := Notice{Recipients: message.RecipientCount()}
	defer func() {
		notice.Stage = Finished
		notice.Accepted = result.Accepted
		notice.Failure = Classification(err)
		notice.Duration = time.Since(started)
		if !m.observe(ctx, notice) {
			result.ObserverFailed = true
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if result.Accepted {
			m.diagnostics.Accepted++
		} else {
			m.diagnostics.Failed++
		}
		if result.ObserverFailed {
			m.diagnostics.ObserverFailures++
		}
	}()
	var outbound Outbound
	failed := callback.Isolated("prepare email", func() error { var e error; outbound, e = m.prepare(ctx, message, options); return e })
	if failed != nil {
		kind := Classification(failed)
		if kind == Ambiguous {
			kind = Construction
		}
		return Result{}, emaildiag.Failure(kind)
	}
	notice.Stage = Prepared
	notice.Bytes = outbound.Size()
	if !m.observe(ctx, notice) {
		return Result{ObserverFailed: true}, emaildiag.Failure(Construction)
	}
	if ctx.Err() != nil {
		return Result{}, emaildiag.Failure(Transient)
	}
	var receipt Receipt
	var sendErr error
	failed = callback.Isolated("submit email", func() error { receipt, sendErr = m.driver.Send(ctx, outbound); return nil })
	if failed != nil {
		return Result{}, emaildiag.Failure(Ambiguous)
	}
	if sendErr != nil {
		return Result{}, emaildiag.Failure(Classification(sendErr))
	}
	if receipt.Validate() != nil {
		return Result{}, emaildiag.Failure(Ambiguous)
	}
	return Result{Receipt: receipt, Accepted: true}, nil
}
func (m *Mailer) observe(ctx context.Context, n Notice) bool {
	if m.observer == nil {
		return true
	}
	return callback.Isolated("observe email", func() error { return m.observer(ctx, n) }) == nil
}
func (m *Mailer) prepare(ctx context.Context, message Message, options SendOptions) (Outbound, error) {
	if message.Validate() != nil || options.IdempotencyKey.Validate() != nil || len(message.text)+len(message.html) > m.config.MaxMessageBytes {
		return Outbound{}, emaildiag.Failure(Construction)
	}
	if ctx.Err() != nil {
		return Outbound{}, emaildiag.Failure(Transient)
	}
	attachments := make([]ResolvedAttachment, 0, len(message.attachments))
	remaining := m.config.MaxMessageBytes
	for _, reference := range message.attachments {
		if m.storage == nil {
			return Outbound{}, emaildiag.Failure(Construction)
		}
		disk, err := m.storage.Disk(reference.Disk)
		if err != nil {
			return Outbound{}, emaildiag.Failure(Construction)
		}
		attachment, err := loadAttachment(ctx, disk, reference, min(m.config.MaxAttachmentBytes, remaining))
		if err != nil {
			return Outbound{}, err
		}
		remaining -= len(attachment.data)
		attachments = append(attachments, attachment)
	}
	for _, item := range message.data {
		if len(item.data) > min(m.config.MaxAttachmentBytes, remaining) {
			return Outbound{}, emaildiag.Failure(Construction)
		}
		remaining -= len(item.data)
		attachments = append(attachments, ResolvedAttachment{reference: item.metadata, data: item.data})
	}
	if structured, ok := m.driver.(StructuredDriver); ok && structured.StructuredSubmission() {
		// Provider APIs submit native fields; skip MIME rendering but keep the
		// same budget, estimating base64 expansion of attachments.
		size := len(message.text) + len(message.html)
		for _, attachment := range attachments {
			size += (len(attachment.data) + 2) / 3 * 4
		}
		if size > m.config.MaxMessageBytes {
			return Outbound{}, emaildiag.Failure(Construction)
		}
		return Outbound{message: message, attachments: attachments, size: max(size, 1), structured: true, key: options.IdempotencyKey}, nil
	}
	id, err := messageID(message, options.IdempotencyKey, m.config.MessageIDDomain)
	if err != nil {
		return Outbound{}, err
	}
	wire, err := buildMIME(message, attachments, m.config.MaxMessageBytes, id)
	if err != nil {
		return Outbound{}, emaildiag.Failure(Construction)
	}
	return Outbound{message: message, attachments: attachments, mime: wire, size: len(wire), key: options.IdempotencyKey}, nil
}
func loadAttachment(ctx context.Context, disk *storage.Disk, reference Attachment, limit int) (result ResolvedAttachment, err error) {
	body, info, err := disk.Open(ctx, reference.Key, storage.ReadOptions{Version: reference.Version, IfMatch: reference.IfMatch})
	if body != nil {
		defer func() {
			if closeErr := body.Close(); closeErr != nil && err == nil {
				result = ResolvedAttachment{}
				err = emaildiag.Failure(Transient)
			}
		}()
	}
	if err != nil {
		return result, attachmentFailure(err)
	}
	if body == nil || info.Length < 0 || info.Length > int64(limit) {
		return result, emaildiag.Failure(Construction)
	}
	data, err := io.ReadAll(io.LimitReader(body, int64(limit)+1))
	if err != nil {
		return result, attachmentFailure(err)
	}
	if len(data) > limit || int64(len(data)) != info.Length {
		return result, emaildiag.Failure(Construction)
	}
	if ctx.Err() != nil {
		return result, emaildiag.Failure(Transient)
	}
	return ResolvedAttachment{reference: reference, data: data}, nil
}

// Called inside the owned preparation callback; custom error methods cannot
// escape its panic/Goexit boundary or release capacity before they return.
func attachmentFailure(err error) error {
	result := Transient
	complete := errorgraph.Walk(err, func(current error) bool {
		for _, code := range []storage.Code{storage.NotFound, storage.Forbidden, storage.Unsupported, storage.PreconditionFailed, storage.Invalid, storage.IntegrityFailed, storage.LimitExceeded} {
			if errorgraph.Matches(current, code) {
				result = Construction
				return false
			}
		}
		return true
	})
	if !complete {
		return emaildiag.Failure(Construction)
	}
	return emaildiag.Failure(result)
}

// Snapshot returns a synchronized diagnostic snapshot; a nil mailer reports closing.
func (m *Mailer) Snapshot() Diagnostics {
	if m == nil {
		return Diagnostics{Closing: true}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.diagnostics
}

// Done returns the mailer's completion channel; a nil or uninitialized mailer returns a closed
// channel.
func (m *Mailer) Done() <-chan struct{} {
	if m == nil || m.done == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return m.done
}

// Close cancels admission and active I/O. Its context bounds only this caller's
// wait; Done remains open until every callback really exits. Borrowed resources
// are not closed. Calling Close from an active send context returns fault.Cycle.
func (m *Mailer) Close(ctx context.Context) error {
	if m == nil || m.done == nil || ctx == nil {
		return emaildiag.Failure(Construction)
	}
	for frame, _ := ctx.Value(sendKey{}).(*sendFrame); frame != nil; frame = frame.parent {
		if frame.mailer == m && frame.active.Load() {
			return safeerror.NewFault(fault.Cycle, "email callback cannot wait for itself")
		}
	}
	m.mu.Lock()
	if !m.diagnostics.Closing {
		m.diagnostics.Closing = true
		m.cancel()
		if m.diagnostics.Active == 0 && m.waiting == 0 {
			close(m.done)
		}
	}
	m.mu.Unlock()
	select {
	case <-m.done:
		return nil
	default:
	}
	select {
	case <-m.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Format writes a fixed label without exposing mailer data.
func (*Mailer) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("email mailer")) }

// LogValue returns a fixed log label without exposing mailer data.
func (*Mailer) LogValue() slog.Value { return slog.StringValue("email mailer") }

// Message starts an immutable message using this mailer's configured sender.
// An unconfigured sender produces a message rejected by Send's normal validation.
func (m *Mailer) Message(subject string, to ...Address) Message {
	if m == nil {
		return NewMessage(Address{}, subject, to...)
	}
	return NewMessage(m.config.From, subject, to...)
}
