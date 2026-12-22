// Package eventseam holds the module-internal seams of the event bus. It gates
// interception to framework test helpers (testkit/events): code outside this
// module cannot import it, so it cannot obtain a valid Token and silently
// suppress production listeners. It also carries application assembly's refusal
// of queued listeners to events.RegisterSubscriber.
package eventseam

// InlineSubscriber wraps a subscriber of an application that delivers no queued
// listeners. events.RegisterSubscriber answers a queued listener of it with
// Refusal. D is events.Declaration, which this package cannot import.
type InlineSubscriber[D any] struct {
	// Source is the application's subscriber.
	Source interface{ Declarations() ([]D, error) }
	// Refusal is the error for a queued listener.
	Refusal error
}

// Declarations returns the wrapped subscriber's declarations.
func (s InlineSubscriber[D]) Declarations() ([]D, error) { return s.Source.Declarations() }

// Token authorizes one events.Bus.Intercept call. The zero Token is invalid.
type Token struct{ granted bool }

// Grant issues a valid token to framework test helpers.
func Grant() Token { return Token{granted: true} }

// Valid reports whether the token was issued by Grant.
func (t Token) Valid() bool { return t.granted }
