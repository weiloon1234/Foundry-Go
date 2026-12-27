package redis

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	driver "github.com/redis/go-redis/v9"
	"github.com/weiloon1234/Foundry-Go/fault"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

// fakeServer speaks just enough RESP over in-memory pipes to run the real
// go-redis pool against a transaction, and tracks every connection it hands out:
// whether the client closed it (the pool removed it) and whether it is inside MULTI.
type fakeServer struct {
	mu      sync.Mutex
	conns   []*fakeConnection
	replies map[string]string // raw RESP replies by lower-case command name
	stall   map[string]bool   // commands that are never answered
	onMulti func()
}

type fakeConnection struct {
	commands []string
	multi    bool
	closed   atomic.Bool
}

type trackedConn struct {
	net.Conn
	owner *fakeConnection
}

func (c *trackedConn) Close() error {
	c.owner.closed.Store(true)
	return c.Conn.Close()
}

func (s *fakeServer) DialHook(driver.DialHook) driver.DialHook {
	return func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		connection := &fakeConnection{}
		s.mu.Lock()
		s.conns = append(s.conns, connection)
		s.mu.Unlock()
		go s.serve(server, connection)
		return &trackedConn{Conn: client, owner: connection}, nil
	}
}
func (s *fakeServer) ProcessHook(next driver.ProcessHook) driver.ProcessHook { return next }
func (s *fakeServer) ProcessPipelineHook(next driver.ProcessPipelineHook) driver.ProcessPipelineHook {
	return next
}

func (s *fakeServer) serve(conn net.Conn, connection *fakeConnection) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for {
		name, err := readFakeCommand(reader)
		if err != nil {
			return
		}
		s.mu.Lock()
		connection.commands = append(connection.commands, name)
		reply, custom := s.replies[name]
		stalled := s.stall[name]
		s.mu.Unlock()
		if stalled {
			continue
		}
		if !custom {
			reply = defaultReply(name, connection.multi)
		}
		switch {
		case name == "multi" && strings.HasPrefix(reply, "+"):
			connection.multi = true
			if s.onMulti != nil {
				s.onMulti()
			}
		case (name == "exec" || name == "discard") && !strings.HasPrefix(reply, "-"):
			connection.multi = false
		}
		if _, err := io.WriteString(conn, reply); err != nil {
			return
		}
	}
}

func readFakeCommand(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	count, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil {
		return "", err
	}
	name := ""
	for i := 0; i < count; i++ {
		header, err := reader.ReadString('\n')
		if err != nil {
			return "", err
		}
		size, err := strconv.Atoi(strings.TrimSpace(header[1:]))
		if err != nil {
			return "", err
		}
		payload := make([]byte, size+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return "", err
		}
		if i == 0 {
			name = strings.ToLower(string(payload[:size]))
		}
	}
	return name, nil
}

func defaultReply(name string, multi bool) string {
	if multi && name != "exec" && name != "discard" {
		return "+QUEUED\r\n"
	}
	switch name {
	case "multi", "discard":
		return "+OK\r\n"
	case "evalsha":
		return "-NOSCRIPT No matching script. Please use EVAL.\r\n"
	case "exec":
		return fmt.Sprintf("*2\r\n:1\r\n*2\r\n:0\r\n$%d\r\n%s\r\n", len(scriptedPublishReply), scriptedPublishReply)
	case "ping":
		return "+PONG\r\n"
	}
	return "-ERR unexpected command " + name + "\r\n"
}

func (s *fakeServer) connections() []*fakeConnection {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.conns)
}

func (s *fakeServer) commandsOf(connection *fakeConnection) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(connection.commands), func(name string) bool { return name == "hello" })
}

func fakeBackend(t *testing.T, server *fakeServer, operationTimeout time.Duration) (*WebSocketBackend, *Client) {
	t.Helper()
	config := DefaultConfig()
	config.Host, config.TLS = "localhost", DisableTLS
	if operationTimeout > 0 {
		config.OperationTimeout = operationTimeout
	}
	client, err := Prepare(config)
	if err != nil {
		t.Fatal(err)
	}
	client.raw = driver.NewClient(driverOptions(config))
	driverOf(client).AddHook(server)
	client.ready.Store(true)
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	backend, err := NewWebSocketBackend(client)
	if err != nil {
		t.Fatal(err)
	}
	return backend, client
}

func TestAConnectionLeftInsideMultiIsNeverHandedToAnotherCaller(t *testing.T) {
	tests := []struct {
		name       string
		replies    map[string]string
		stall      map[string]bool
		timeout    time.Duration
		commands   []string
		definite   bool
		wantClosed bool
	}{
		{"DEL refused and DISCARD answered with an error reply", map[string]string{"del": "-NOPERM no permissions to run the 'del' command\r\n", "discard": "-NOPERM no permissions to run the 'discard' command\r\n"}, nil, 0, []string{"multi", "del", "discard"}, true, true},
		{"EVAL refused and DISCARD answered with an error reply", map[string]string{"eval": "-BUSY Redis is busy running a script.\r\n", "discard": "-BUSY Redis is busy running a script.\r\n"}, nil, 0, []string{"multi", "del", "eval", "discard"}, true, true},
		{"DEL refused and DISCARD answered OK", map[string]string{"del": "-NOPERM no permissions to run the 'del' command\r\n"}, nil, 0, []string{"multi", "del", "discard"}, true, false},
		{"the deadline passes after MULTI", nil, map[string]bool{"del": true}, 100 * time.Millisecond, []string{"multi", "del"}, false, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := &fakeServer{replies: test.replies, stall: test.stall}
			backend, client := fakeBackend(t, server, test.timeout)
			key := programKey(t, true)
			_, err := backend.WebSocketPublish(t.Context(), key, publishRequest(t, key, ordersScope))
			if err == nil || ws.NotPublished(err) != test.definite || (test.definite && !errors.Is(err, fault.Conflict)) {
				t.Fatalf("result class: definite=%v, got %v", test.definite, err)
			}
			conns := server.connections()
			if len(conns) != 1 {
				t.Fatalf("%d connections opened", len(conns))
			}
			if commands := server.commandsOf(conns[0]); !slices.Equal(commands[1:], test.commands) {
				t.Fatalf("sent %v, want %v", commands[1:], test.commands)
			}
			if conns[0].closed.Load() != test.wantClosed {
				t.Fatalf("connection closed=%v, want %v", conns[0].closed.Load(), test.wantClosed)
			}
			reply, err := driverOf(client).Ping(t.Context()).Result()
			if err != nil || reply != "PONG" {
				t.Fatalf("the next caller got %q, %v", reply, err)
			}
			if reused := len(server.connections()) == 1; reused == test.wantClosed {
				t.Fatalf("the next caller reused the connection: %v, want %v", reused, !test.wantClosed)
			}
		})
	}
}

func TestACancelledContextAfterMultiStillEndsTheTransaction(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	server := &fakeServer{onMulti: cancel}
	backend, client := fakeBackend(t, server, 0)
	key := programKey(t, true)
	if _, err := backend.WebSocketPublish(ctx, key, publishRequest(t, key, ordersScope)); err != nil {
		t.Fatal(err)
	}
	conns := server.connections()
	if commands := server.commandsOf(conns[0]); !slices.Equal(commands[1:], []string{"multi", "del", "eval", "exec"}) {
		t.Fatalf("sent %v", commands)
	}
	if reply, err := driverOf(client).Ping(t.Context()).Result(); err != nil || reply != "PONG" {
		t.Fatalf("the next caller got %q, %v", reply, err)
	}
}
