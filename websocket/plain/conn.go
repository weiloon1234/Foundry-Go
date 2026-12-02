// Package plain provides typed connections for application-owned WebSocket protocols.
package plain

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Conn owns one upgraded connection. The handler and its collaborators can send
// concurrently and call Close, CloseWith and SetDeadline from any goroutine.
// Only one Read may be active. Send commits to the local queue.
type Conn[In, Out any] interface {
	// Read decodes the next inbound message. A second concurrent read returns fault.Overloaded.
	Read() (In, error)
	// Send encodes and queues one message. It returns fault.Overloaded when capacity is exhausted.
	Send(context.Context, Out) error
	// SetDeadline sets the absolute expiry, final message and close code. A zero time is invalid.
	// Extending preserves the installed deadline until the new final is ready.
	SetDeadline(at time.Time, final Out, code CloseCode) error
	// CloseWith requests a flush of queued messages followed by the final message and close code.
	// If final encoding fails, it discards queued messages and attempts close 1011.
	CloseWith(final Out, code CloseCode) error
	// Close discards queued messages and requests closure with the given code.
	// The reason must be valid UTF-8 and at most 123 bytes. It may be empty.
	Close(code CloseCode, reason string) error
}

// CloseCode selects 1000, 1008 or a private-use value from 4000 through 4999.
// Application close and deadline calls reject zero and other codes with fault.Invalid.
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
