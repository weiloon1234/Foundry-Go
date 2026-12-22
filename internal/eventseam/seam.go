// Package eventseam holds the module-internal seams of the event bus. It gates
// interception to framework test helpers (testkit/events): code outside this
// module cannot import it, so it cannot obtain a valid Token and silently
// suppress production listeners. It also tells application assembly about the
// queued listeners that events.RegisterSubscriber finds.
package eventseam

// ObservedSubscriber wraps a subscriber whose queued listeners application
// assembly must know about. D is events.Declaration, which this package cannot
// import.
type ObservedSubscriber[D any] struct {
	// Source is the application's subscriber.
	Source interface{ Declarations() ([]D, error) }
	// Queued is called when a declaration of Source has a queued listener.
	Queued func()
}

// Declarations returns the wrapped subscriber's declarations.
func (s ObservedSubscriber[D]) Declarations() ([]D, error) { return s.Source.Declarations() }

// Token authorizes one events.Bus.Intercept call. The zero Token is invalid.
type Token struct{ granted bool }

// Grant issues a valid token to framework test helpers.
func Grant() Token { return Token{granted: true} }

// Valid reports whether the token was issued by Grant.
func (t Token) Valid() bool { return t.granted }
