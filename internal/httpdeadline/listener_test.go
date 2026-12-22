package httpdeadline

import (
	"bytes"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
)

func TestListenerHoldsOneSlotPerOpenConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pipe := httplisten.NewPipe()
		listener := NewListener(pipe, 1)
		accepted := make(chan net.Conn, 3)
		stopped := make(chan error, 1)
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					stopped <- err
					return
				}
				accepted <- conn
			}
		}()
		for range 3 {
			go func() {
				if client, err := pipe.DialContext(t.Context(), "tcp", ""); err == nil {
					_ = client.Close()
				}
			}()
		}
		synctest.Wait()
		if len(accepted) != 1 {
			t.Fatal("connection limit ignored", len(accepted))
		}
		first := <-accepted
		_ = first.Close()
		_ = first.Close()
		synctest.Wait()
		if len(accepted) != 1 {
			t.Fatal("a connection closed twice did not free exactly one slot", len(accepted))
		}
		second := <-accepted
		// The accept loop waits for the slot the second connection holds.
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-stopped; !errors.Is(err, net.ErrClosed) {
			t.Fatal("closing the listener did not end the wait for a slot", err)
		}
		_ = second.Close()
	})
}

type copyingConn struct {
	net.Conn
	written        bytes.Buffer
	copies, halves int
}

func (c *copyingConn) ReadFrom(source io.Reader) (int64, error) {
	c.copies++
	return c.written.ReadFrom(source)
}

func (c *copyingConn) CloseWrite() error { c.halves++; return nil }

type writingConn struct {
	net.Conn
	written bytes.Buffer
}

func (c *writingConn) Write(data []byte) (int, error) { return c.written.Write(data) }

func TestConnKeepsTheCopyAndHalfCloseOfItsConnection(t *testing.T) {
	native := &copyingConn{}
	conn := &Conn{Conn: native}
	if n, err := conn.ReadFrom(strings.NewReader("file")); err != nil || n != 4 || native.copies != 1 || native.written.String() != "file" {
		t.Fatal("native copy not used", n, err, native.copies)
	}
	if err := conn.CloseWrite(); err != nil || native.halves != 1 {
		t.Fatal("half close not forwarded", err, native.halves)
	}
	plain := &writingConn{}
	conn = &Conn{Conn: plain}
	if n, err := conn.ReadFrom(strings.NewReader("file")); err != nil || n != 4 || plain.written.String() != "file" {
		t.Fatal("copy without a native ReaderFrom lost bytes", n, err)
	}
	if err := conn.CloseWrite(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatal("unsupported half close reported success", err)
	}
}
