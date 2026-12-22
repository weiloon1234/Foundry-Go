// Package testcall carries an endpoint's own descriptors to the typed test
// client. The http package fills a plan; testkit/http sends it. Code outside the
// framework cannot name these types.
package testcall

import (
	"context"
	stdhttp "net/http"
)

// Seal restricts plan construction requests to the framework.
type Seal struct{ issued bool }

// NewSeal returns the framework's seal.
func NewSeal() Seal { return Seal{issued: true} }

// Valid reports whether NewSeal issued this seal.
func (s Seal) Valid() bool { return s.issued }

// Request is one encoded endpoint call.
type Request struct {
	Method, Location string
	Headers          stdhttp.Header
	// Body is nil for an endpoint without a request body.
	Body []byte
}

// Plan encodes input and decodes success responses with one endpoint's descriptors.
type Plan[P, Q, B, R any] struct {
	Encode func(context.Context, P, Q, B) (Request, error)
	// Statuses lists the declared success statuses, primary first.
	Statuses []int
	// Decode decodes a success body received with one of Statuses.
	Decode func(ctx context.Context, status int, body []byte) (R, error)
	// Undecodable says why Decode is nil: only a failure can be checked.
	Undecodable string
}
