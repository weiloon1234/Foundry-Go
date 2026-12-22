package httpdeadline

import (
	"net"
	"sync"
)

// Listener holds at most a fixed number of accepted connections open and wraps
// each one as a Conn. Closing it ends a wait for a free slot.
type Listener struct {
	net.Listener
	slots  chan struct{}
	closed chan struct{}
	once   sync.Once
}

// NewListener bounds listener to limit open connections. limit is positive.
func NewListener(listener net.Listener, limit int) *Listener {
	return &Listener{Listener: listener, slots: make(chan struct{}, limit), closed: make(chan struct{})}
}

// Accept waits for a free slot and then for a connection. The connection frees
// its slot when it is first closed.
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case <-l.closed:
		// A closed listener needs no slot. Close any connection the underlying
		// listener still hands over until it reports its error.
		for {
			conn, err := l.Listener.Accept()
			if err != nil {
				return nil, err
			}
			_ = conn.Close()
		}
	case l.slots <- struct{}{}:
	}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &Conn{Conn: conn, release: sync.OnceFunc(func() { <-l.slots })}, nil
}

// Close closes the underlying listener and ends a wait for a slot.
func (l *Listener) Close() error {
	err := l.Listener.Close()
	l.once.Do(func() { close(l.closed) })
	return err
}
