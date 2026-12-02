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
	Read() (In, error)
	Send(context.Context, Out) error
	SetDeadline(at time.Time, final Out, code CloseCode) error
	CloseWith(final Out, code CloseCode) error
	Close(code CloseCode, reason string) error
}

// CloseCode selects 1000, 1008 or a private-use value from 4000 through 4999.
type CloseCode uint16

const (
	NormalClosure   CloseCode = 1000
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
