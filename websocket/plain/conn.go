// Package plain provides typed connections for application-owned WebSocket protocols.
package plain

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Conn owns one upgraded connection. The handler and its collaborators can call
// Send, Close, CloseWith and ExpireAfter from any goroutine. Only one Read may be
// active and one Send encodes at a time. Send commits to the local queue. After the
// connection ended, Read, Send, CloseWith and ExpireAfter return fault.Closed with a
// [ClosedError] that names the cause.
type Conn[In, Out any] interface {
	// Read decodes the next inbound message. A second concurrent read returns fault.Overloaded.
	// A message the descriptor refuses closes the connection with the rejection frame and status
	// 1007, or with 1011 on an internal codec failure, and Read returns the decode error.
	// After the peer closes with a close frame, Read still returns the messages that arrived
	// whole before it, until the installed expiry or the server's shutdown, and then
	// fault.Closed with a [ClosedError] that names the cause. The handler context is already
	// cancelled, so work for those messages needs its own context. Returning from the handler,
	// Close and CloseWith discard them.
	Read() (In, error)
	// Send encodes and queues one message. It returns fault.Overloaded when capacity is exhausted
	// or another Send is encoding. With [Limits.SendBackpressure] it waits for its turn and for the capacity
	// of its connection instead, until the context or the connection ends.
	Send(context.Context, Out) error
	// ExpireAfter sets the final message and close code for expiry, measured from the call.
	// Extending preserves the installed cutoff until the new final is ready. A first or shorter
	// cutoff that cannot reserve capacity or encode its final closes the connection (1008 or 1011)
	// and returns the error.
	ExpireAfter(after time.Duration, final Out, code CloseCode) error
	// CloseWith requests a flush of queued messages followed by the final message and close code.
	// If final encoding fails, it discards queued messages and attempts close 1011.
	CloseWith(final Out, code CloseCode) error
	// Close discards queued messages and requests closure with the given code.
	// The reason must be valid UTF-8 and at most 123 bytes. It may be empty.
	Close(code CloseCode, reason string) error
}

// CloseCode selects 1000, 1008 or a private-use value from 4000 through 4999.
// Application close and expiry calls reject zero and other codes with fault.Invalid.
type CloseCode uint16

const (
	// NormalClosure is WebSocket status 1000 for normal completion. A handler
	// returning nil requests this status if the connection is still open.
	NormalClosure CloseCode = 1000
	// PolicyViolation is WebSocket status 1008 for an application policy refusal.
	// The framework also uses it for inbound message rate and assembly time violations.
	PolicyViolation CloseCode = 1008
)

func (c CloseCode) private() bool { return c >= 4000 && c <= 4999 }

// Validate reports whether an application can send this close status.
func (c CloseCode) Validate() error {
	if c != NormalClosure && c != PolicyViolation && !c.private() {
		return safeerror.NewFault(fault.Invalid, "invalid plain WebSocket application close code")
	}
	return nil
}
