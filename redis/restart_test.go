package redis

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	driver "github.com/redis/go-redis/v9"
	foundry "github.com/weiloon1234/Foundry-Go"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
)

// cuttingProxy ends TLS before a plain transport server and can end every connection at once,
// as a restarted server does.
type cuttingProxy struct {
	mu       sync.Mutex
	accepted []net.Conn
}

func (p *cuttingProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.accepted {
		conn.Close()
	}
}

func (p *cuttingProxy) opened() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.accepted)
}

// tlsProxy returns the proxy and the configuration that reaches target through it.
func tlsProxy(t *testing.T, target Config) (*cuttingProxy, Config) {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	server.StartTLS()
	server.Close()
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: server.TLS.Certificates})
	if err != nil {
		t.Fatal(err)
	}
	p := &cuttingProxy{}
	var work sync.WaitGroup
	work.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			backend, err := net.Dial("tcp", net.JoinHostPort(target.Host, fmt.Sprint(target.Port)))
			if err != nil {
				conn.Close()
				continue
			}
			p.mu.Lock()
			p.accepted = append(p.accepted, conn)
			p.mu.Unlock()
			work.Go(func() { io.Copy(backend, conn); backend.Close() })
			work.Go(func() { io.Copy(conn, backend); conn.Close() })
		}
	})
	t.Cleanup(func() { listener.Close(); p.cut(); work.Wait() })
	config := target
	config.Port = uint16(listener.Addr().(*net.TCPAddr).Port)
	config.TLS = VerifyTLS
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	config.TLSConfig = &tls.Config{RootCAs: roots, ServerName: "example.com"}
	return p, config
}

func echo(ctx context.Context, client *Client, text string) error {
	_, err := execute(ctx, client, func(ctx context.Context, raw *driver.Client) (any, error) { return raw.Echo(ctx, text).Result() })
	return err
}

// The pool looks at an idle connection before it uses it. Behind TLS it saw only the wrapper, took every
// connection that a restart had ended for a live one, and lost one command on each of them.
func TestIdleTLSConnectionsAreReplacedAfterARestart(t *testing.T) {
	const connections = 8
	var mu sync.Mutex
	received := map[string]int{}
	var together sync.WaitGroup
	together.Add(connections)
	target := transportServer(t, func(conn net.Conn, args []string, done <-chan struct{}) {
		if len(args) == 1 {
			io.WriteString(conn, "+PONG\r\n")
			return
		}
		mu.Lock()
		received[args[1]]++
		mu.Unlock()
		switch {
		case strings.HasPrefix(args[1], "together"):
			// Commands that run at the same time need a connection each.
			together.Done()
			together.Wait()
		case args[1] == "unanswered":
			return
		}
		fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(args[1]), args[1])
	})
	proxy, config := tlsProxy(t, target)
	config.MaxConnections = connections
	client := preparedTransport(t, config)
	if err := client.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	var work sync.WaitGroup
	for i := range connections {
		work.Go(func() {
			if err := echo(t.Context(), client, fmt.Sprint("together", i)); err != nil {
				t.Error(err)
			}
		})
	}
	work.Wait()
	for i := range connections {
		if err := echo(t.Context(), client, fmt.Sprint("before", i)); err != nil {
			t.Fatal(err)
		}
	}
	if opened := proxy.opened(); opened != connections || client.Stats().Idle != connections {
		t.Fatalf("%d connections opened, %d idle; a live idle connection was not reused", opened, client.Stats().Idle)
	}
	// The end of the last connection has arrived when this one reads it.
	last, err := tls.Dial("tcp", net.JoinHostPort(config.Host, fmt.Sprint(config.Port)), config.TLSConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer last.Close()
	proxy.cut()
	if _, err := last.Read(make([]byte, 1)); err == nil {
		t.Fatal("the proxy kept a connection")
	}
	for i := range 2 * connections {
		if err := echo(t.Context(), client, fmt.Sprint("after", i)); err != nil {
			t.Errorf("command %d after the restart failed: %v", i, err)
		}
	}
	// A command that was already sent is never sent again.
	lost := make(chan error, 1)
	go func() { lost <- echo(t.Context(), client, "unanswered") }()
	for sent := false; !sent; time.Sleep(time.Millisecond) {
		mu.Lock()
		sent = received["unanswered"] == 1
		mu.Unlock()
		if len(lost) > 0 {
			break
		}
	}
	proxy.cut()
	if err := <-lost; !errors.Is(err, fault.Internal) || !strings.Contains(err.Error(), "Redis closed the connection") {
		t.Errorf("the command that the restart cut off returned %v", err)
	}
	if err := echo(t.Context(), client, "again"); err != nil {
		t.Error(err)
	}
	mu.Lock()
	defer mu.Unlock()
	for text, count := range received {
		if count != 1 {
			t.Errorf("%s was sent %d times", text, count)
		}
	}
	if want := 4*connections + 2; len(received) != want {
		t.Errorf("the server received %d of %d commands", len(received), want)
	}
}

// The reply of a server can name users, keys and values. Only the fixed text for its code may appear.
func TestFailuresNameTheirCauseWithoutTheReply(t *testing.T) {
	const private = "private-key-of-user"
	for reply, text := range map[string]string{
		"OOM command not allowed when used memory > 'maxmemory'. " + private: "Redis has no free memory (maxmemory)",
		"MISCONF Redis is configured to save RDB snapshots " + private:       "Redis refuses writes because it cannot save to disk",
		"NOPERM User " + private + " has no permissions":                     "the Redis user lacks a permission",
		"ERR ACL failure in script: User " + private + " has no permissions": "the Redis user lacks a permission",
		"NOAUTH Authentication required. " + private:                         "Redis requires credentials",
		"WRONGPASS invalid username-password pair " + private:                "Redis refused the credentials",
		"READONLY You can't write against a read only replica. " + private:   "Redis is read-only",
		"LOADING Redis is loading the dataset in memory " + private:          "Redis is still loading its data",
		"ERR AUTH <password> called without any password " + private:         "Redis has no password for the user",
		"ERR DB index is out of range " + private:                            "Redis has no database with this number",
		"ERR max number of clients reached " + private:                       "Redis has no free client slot",
		"ERR unknown command " + private:                                     "Redis operation failed",
		"ERR OOM " + private:                                                 "Redis operation failed",
	} {
		config := transportServer(t, func(conn net.Conn, args []string, _ <-chan struct{}) {
			if len(args) == 1 {
				io.WriteString(conn, "+PONG\r\n")
				return
			}
			fmt.Fprintf(conn, "-%s\r\n", reply)
		})
		client := preparedTransport(t, config)
		if err := client.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		err := echo(t.Context(), client, "text")
		if !errors.Is(err, fault.Internal) || err.Error() != "internal: "+text {
			t.Errorf("reply %q gave %v", reply, err)
		}
		var native driver.Error
		if !errors.As(err, &native) || native.Error() != reply {
			t.Errorf("the reply %q is no longer available to an explicit inspection", reply)
		}
	}
}

func unusedAddress(t *testing.T) Config {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	config := explicitConfig()
	config.Port = uint16(listener.Addr().(*net.TCPAddr).Port)
	listener.Close()
	return config
}

func TestStartWaitsForAServerThatIsAway(t *testing.T) {
	for _, reason := range []string{"loading", "closing"} {
		t.Run(reason, func(t *testing.T) {
			var attempts atomic.Int32
			config := transportServer(t, func(conn net.Conn, _ []string, _ <-chan struct{}) {
				switch {
				case attempts.Add(1) > 2:
					io.WriteString(conn, "+PONG\r\n")
				case reason == "loading":
					io.WriteString(conn, "-LOADING private\r\n")
				default:
					conn.Close()
				}
			})
			var logs bytes.Buffer
			key := foundation.NewKey[*Client]("test.redis")
			app, err := foundry.New(foundation.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))).Register(Module("test.redis", key, config)).Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer app.Shutdown(context.Background())
			if err := app.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			text := logs.String()
			if attempts.Load() != 3 || strings.Count(text, "Redis startup retry") != 2 || strings.Count(text, "Redis startup ready") != 1 || strings.Contains(text, "private") {
				t.Fatalf("%d attempts logged\n%s", attempts.Load(), text)
			}
		})
	}
}

func TestStartGivesUp(t *testing.T) {
	refused := func(reply string) func(*testing.T) Config {
		return func(t *testing.T) Config {
			return transportServer(t, func(conn net.Conn, _ []string, _ <-chan struct{}) { fmt.Fprintf(conn, "-%s\r\n", reply) })
		}
	}
	for name, test := range map[string]struct {
		config func(*testing.T) Config
		budget time.Duration
		text   string
		waits  bool
	}{
		"unreachable, no budget": {unusedAddress, 0, "Redis is not reachable", false},
		"unreachable":            {unusedAddress, 250 * time.Millisecond, "Redis is not reachable", true},
		"credentials":            {refused("WRONGPASS private"), time.Minute, "Redis refused the credentials", false},
		"permission":             {refused("NOPERM private"), time.Minute, "the Redis user lacks a permission", false},
		"certificate": {func(t *testing.T) Config {
			_, config := tlsProxy(t, transportServer(t, func(net.Conn, []string, <-chan struct{}) {}))
			config.TLSConfig.RootCAs = x509.NewCertPool()
			return config
		}, time.Minute, "the certificate of the Redis server was not accepted", false},
	} {
		t.Run(name, func(t *testing.T) {
			config := test.config(t)
			config.StartupTimeout = test.budget
			client := preparedTransport(t, config)
			var logs bytes.Buffer
			client.logger = slog.New(slog.NewTextHandler(&logs, nil))
			err := client.Start(t.Context())
			if !errors.Is(err, fault.Internal) || err.Error() != "internal: "+test.text {
				t.Errorf("start returned %v", err)
			}
			if waited := strings.Contains(logs.String(), "Redis startup retry"); waited != test.waits {
				t.Errorf("waited %t\n%s", waited, logs.String())
			}
		})
	}
}

// A shutdown must not wait until a start has used up its time.
func TestCloseEndsAWaitingStart(t *testing.T) {
	config := unusedAddress(t)
	config.StartupTimeout = time.Hour
	client := preparedTransport(t, config)
	waiting := make(chan struct{})
	var once sync.Once
	client.logger = slog.New(slog.NewTextHandler(writerFunc(func(data []byte) (int, error) {
		once.Do(func() { close(waiting) })
		return len(data), nil
	}), nil))
	started := make(chan error, 1)
	go func() { started <- client.Start(context.Background()) }()
	select {
	case <-waiting:
	case err := <-started:
		t.Fatal("the start did not wait", err)
	}
	if err := client.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-started; !errors.Is(err, fault.Closed) {
		t.Fatal(err)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(data []byte) (int, error) { return f(data) }
