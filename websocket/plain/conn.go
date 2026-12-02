// Package plain provides typed connections for application-owned WebSocket protocols.
package plain

import (
	"context"
	"time"
)

// Conn owns one upgraded connection. The handler and its collaborators can send
// concurrently. Only one Read may be active. Send commits to the local queue.
type Conn[In, Out any] interface {
	Read() (In, error)
	Send(context.Context, Out) error
	MarkAuthenticated() error
	SetDeadline(at time.Time, final Out) error
	CloseWith(final Out, code CloseCode) error
	Close(code CloseCode, reason string) error
}

// CloseCode selects a transport close status available to the application.
type CloseCode uint16

const (
	NormalClosure   CloseCode = 1000
	PolicyViolation CloseCode = 1008
)
