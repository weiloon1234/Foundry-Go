// Package ownedstream retains a borrowed stream until reads and close actually
// return. It is used by both sides of one outbound HTTP transport attempt.
package ownedstream

import (
	"context"
	"io"
	"reflect"
	"sync"
	"sync/atomic"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/httpcapture"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/workscope"
)

type Body struct {
	source   io.ReadCloser
	reader   io.Reader
	ctx      context.Context
	maximum  int64
	expected int64
	readMu   sync.Mutex
	read     int64
	failure  error
	exceeded bool
	// native marks a source that runs no code of an application. The lane runs the
	// reads of every other source, one after another under readMu.
	native bool
	lane   callback.Lane
	// tap observes returned bytes under readMu; nil when not captured.
	tap      *httpcapture.Tap
	closing  atomic.Bool
	once     sync.Once
	closed   chan struct{}
	closeErr error
	watchMu  sync.Mutex
	watch    func() bool
}

// New owns source until Close. tap, when not nil, observes every returned
// byte and how the stream ended; it never changes what a reader receives.
func New(ctx context.Context, source io.ReadCloser, maximum, expected int64, tap *httpcapture.Tap) (*Body, error) {
	return own(ctx, source, maximum, expected, tap, false)
}

// NewNative is New for a source that runs no code of an application, such as the
// response body of the framework's own transport. Nothing in it can call
// runtime.Goexit, so that a read needs no goroutine of its own.
func NewNative(ctx context.Context, source io.ReadCloser, maximum, expected int64, tap *httpcapture.Tap) (*Body, error) {
	return own(ctx, source, maximum, expected, tap, true)
}

func own(ctx context.Context, source io.ReadCloser, maximum, expected int64, tap *httpcapture.Tap, native bool) (*Body, error) {
	if ctx == nil || Nil(source) || maximum < 0 || expected < -1 {
		return nil, safeerror.NewFault(fault.Invalid, "invalid owned stream")
	}
	if expected >= 0 {
		maximum = min(maximum, expected)
	}
	b := &Body{source: source, reader: workscope.Reader(ctx, source), ctx: ctx, maximum: maximum, expected: expected, closed: make(chan struct{}), tap: tap, native: native}
	b.watchMu.Lock()
	b.watch = context.AfterFunc(ctx, func() { _ = b.Close() })
	b.watchMu.Unlock()
	return b, nil
}

func Nil(v any) bool {
	if v == nil {
		return true
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return r.IsNil()
	}
	return false
}

func (b *Body) Read(p []byte) (int, error) {
	if b == nil {
		return 0, safeerror.NewFault(fault.Invalid, "invalid owned stream")
	}
	b.readMu.Lock()
	defer b.readMu.Unlock()
	if b.closing.Load() {
		return 0, safeerror.NewFault(fault.Closed, "stream is closed")
	}
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if b.failure != nil {
		return 0, b.failure
	}
	if len(p) == 0 {
		return 0, nil
	}
	allowed := int(min(int64(len(p)), b.maximum-b.read+1))
	n, readErr, err := b.readSource(p[:allowed])
	if err != nil {
		b.failure = safeerror.WrapFailure(fault.Internal, "stream read failed", err)
		b.tap.End(httpcapture.TapFailed)
		return 0, b.failure
	}
	if n < 0 || n > allowed || int64(n) > b.maximum-b.read {
		b.failure = safeerror.NewFault(fault.Invalid, "stream exceeded its byte bound")
		b.exceeded = true
		b.tap.End(httpcapture.TapBound)
		return 0, b.failure
	}
	b.read += int64(n)
	b.tap.Observe(p[:n])
	if err := b.ctx.Err(); err != nil {
		b.failure = err
		b.tap.End(httpcapture.TapFailed)
		return n, err
	}
	// Close interrupts a pending read through the source, so a read that ends in
	// an error or short of the expected length while the stream is closing is the
	// closure itself, not a stream failure.
	if b.closing.Load() && readErr != nil && (readErr != io.EOF || b.expected >= 0 && b.read != b.expected) {
		return n, safeerror.NewFault(fault.Closed, "stream is closed")
	}
	if readErr == io.EOF && b.expected >= 0 && b.read != b.expected {
		readErr = io.ErrUnexpectedEOF
	}
	if readErr != nil && readErr != io.EOF {
		b.failure = safeerror.WrapFailure(fault.Internal, "stream read failed", readErr)
		b.tap.End(httpcapture.TapFailed)
		return n, b.failure
	}
	if readErr == io.EOF {
		b.tap.End(httpcapture.TapEOF)
	}
	return n, readErr
}

func (b *Body) readSource(p []byte) (n int, readErr, err error) {
	if b.native {
		return b.readNative(p)
	}
	err = b.lane.Isolated("stream read", func() error { n, readErr = b.reader.Read(p); return nil })
	return n, readErr, err
}

// readNative is a function of its own, so that its variables stay on the stack.
func (b *Body) readNative(p []byte) (n int, readErr, err error) {
	err = callback.Invoke("stream read", func() error { n, readErr = b.reader.Read(p); return nil })
	return n, readErr, err
}

// Close interrupts a read using the underlying io.ReadCloser contract, then
// waits for that read's actual exit. It never holds readMu while closing source.
func (b *Body) Close() error {
	if b == nil {
		return nil
	}
	b.once.Do(func() {
		b.closing.Store(true)
		b.watchMu.Lock()
		if b.watch != nil {
			b.watch()
		}
		b.watchMu.Unlock()
		contain := callback.Isolated
		if b.native {
			contain = callback.Invoke
		}
		if err := contain("stream close", b.source.Close); err != nil {
			b.closeErr = safeerror.WrapFailure(fault.Internal, "stream close failed", err)
		}
		b.readMu.Lock()
		b.lane.Close()
		b.readMu.Unlock()
		close(b.closed)
	})
	<-b.closed
	return b.closeErr
}

// Err includes a swallowed read failure after a custom transport/callback
// returns. A normal EOF is not a failure.
func (b *Body) Err() error {
	if b == nil {
		return nil
	}
	b.readMu.Lock()
	defer b.readMu.Unlock()
	return b.failure
}

// Exceeded reports whether the source returned more than the byte bound.
func (b *Body) Exceeded() bool {
	if b == nil {
		return false
	}
	b.readMu.Lock()
	defer b.readMu.Unlock()
	return b.exceeded
}

// BytesRead counts bytes returned to readers.
func (b *Body) BytesRead() int64 {
	if b == nil {
		return 0
	}
	b.readMu.Lock()
	defer b.readMu.Unlock()
	return b.read
}
