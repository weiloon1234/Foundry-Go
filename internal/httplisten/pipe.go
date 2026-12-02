package httplisten

import (
	"context"
	"net"
	"sync"
)

// NewPipe creates an instance-scoped listener with deterministic TCP addresses.
func NewPipe() *Pipe { return &Pipe{make(chan net.Conn), make(chan struct{}), sync.Once{}} }

type Pipe struct {
	incoming chan net.Conn
	closed   chan struct{}
	once     sync.Once
}

func serverAddr() *net.TCPAddr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080} }
func (l *Pipe) Addr() net.Addr { return serverAddr() }
func (l *Pipe) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *Pipe) Accept() (net.Conn, error) {
	select {
	case c := <-l.incoming:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

type pipeConn struct {
	net.Conn
	local, remote net.Addr
}

func (c pipeConn) LocalAddr() net.Addr  { return c.local }
func (c pipeConn) RemoteAddr() net.Addr { return c.remote }
func (l *Pipe) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	remote := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 12345}
	select {
	case l.incoming <- pipeConn{server, serverAddr(), remote}:
		return pipeConn{client, remote, serverAddr()}, nil
	case <-ctx.Done():
	case <-l.closed:
	}
	_ = client.Close()
	_ = server.Close()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, net.ErrClosed
}
