package application_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	stdhttp "net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/database"
	dbcommand "github.com/weiloon1234/Foundry-Go/database/command"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/redis"
	"github.com/weiloon1234/Foundry-Go/secret"
)

// fakeServer answers each connection on a free port and closes it.
func fakeServer(t *testing.T, answer func(net.Conn)) uint16 {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			release := context.AfterFunc(t.Context(), func() { _ = connection.Close() })
			answer(connection)
			release()
			_ = connection.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	return uint16(listener.Addr().(*net.TCPAddr).Port)
}

// closedPort returns a port on which nothing listens.
func closedPort(t *testing.T) uint16 {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return uint16(listener.Addr().(*net.TCPAddr).Port)
}

// postgresPacket reads one start packet, which has no type byte.
func postgresPacket(connection net.Conn) error {
	_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
	var size uint32
	if err := binary.Read(connection, binary.BigEndian, &size); err != nil {
		return err
	}
	_, err := io.CopyN(io.Discard, connection, int64(size)-4)
	return err
}

func refusePostgres(state string) func(net.Conn) {
	return func(connection net.Conn) {
		if postgresPacket(connection) != nil {
			return
		}
		fields := "SFATAL\x00VFATAL\x00C" + state + "\x00M" + settingCanary + "\x00\x00"
		packet := binary.BigEndian.AppendUint32([]byte{'E'}, uint32(len(fields)+4))
		_, _ = connection.Write(append(packet, fields...))
	}
}

func TestFailedConnectionAtStartNamesTheSettingAndTheCause(t *testing.T) {
	certificate := httptest.NewUnstartedServer(stdhttp.NotFoundHandler())
	certificate.StartTLS()
	t.Cleanup(certificate.Close)
	const (
		databaseLine = "boot provider foundry.infrastructure.database.main: services.database.connections.main.primary: "
		redisLine    = "boot provider foundry.infrastructure.redis.delivery: services.redis.connections.delivery: "
	)
	databaseAt := func(port uint16, mode postgres.TLSMode) func(*application.Settings) {
		return func(s *application.Settings) {
			c := infrastructure.DefaultConnectionSettings()
			c.Primary.Host, c.Primary.Port, c.Primary.TLS = "127.0.0.1", port, mode
			c.Primary.Database, c.Primary.User, c.Primary.Password = settingCanary, settingCanary, secret.New(settingCanary)
			c.Primary.Pool.StartupTimeout = 0
			s.Services.Database.Default, s.Services.Database.Connections = "main", infrastructure.DatabaseConnections{"main": c}
		}
	}
	redisAt := func(port uint16, mode redis.TLSMode) func(*application.Settings) {
		return func(s *application.Settings) {
			c := infrastructure.DefaultRedisConnectionSettings()
			c.Host, c.Port, c.TLS, c.Password, c.StartupTimeout = "127.0.0.1", port, mode, secret.New(settingCanary), 0
			if mode == redis.VerifyTLS {
				c.ConnectTimeout = 100 * time.Millisecond
			}
			s.Services.Redis.Default, s.Services.Redis.Connections = "delivery", infrastructure.RedisConnections{"delivery": c}
		}
	}
	for _, test := range []struct {
		name   string
		change func(*application.Settings)
		code   error
		want   string
	}{
		{"stopped PostgreSQL", databaseAt(closedPort(t), postgres.DisableTLS), database.Unavailable,
			databaseLine + "connection refused; check host and port, and that the server is running"},
		{"wrong password", databaseAt(fakeServer(t, refusePostgres("28P01")), postgres.DisableTLS), database.Unavailable,
			databaseLine + "the server refused the login (SQLSTATE 28P01); check user and password"},
		{"missing database", databaseAt(fakeServer(t, refusePostgres("3D000")), postgres.DisableTLS), database.QueryFailed,
			databaseLine + "the database does not exist (SQLSTATE 3D000); check database, or create it"},
		{"PostgreSQL without TLS", databaseAt(fakeServer(t, func(c net.Conn) {
			if postgresPacket(c) == nil {
				_, _ = c.Write([]byte{'N'})
			}
		}), postgres.VerifyFull), database.QueryFailed,
			databaseLine + `the server does not offer TLS; turn TLS on in the server, or set tls to "disable" when the connection stays on this machine`},
		{"PostgreSQL with an unknown certificate", databaseAt(fakeServer(t, func(c net.Conn) {
			if postgresPacket(c) == nil {
				_, _ = c.Write([]byte{'S'})
				_ = tls.Server(c, certificate.TLS).Handshake()
			}
		}), postgres.VerifyFull), database.QueryFailed,
			databaseLine + "this machine does not trust the authority that signed the certificate of the server; install the certificate of that authority"},
		{"stopped Redis", redisAt(closedPort(t), redis.DisableTLS), fault.Internal,
			redisLine + "connection refused; check host and port, and that the server is running"},
		{"wrong Redis password", redisAt(fakeServer(t, func(c net.Conn) {
			_ = c.SetDeadline(time.Now().Add(5 * time.Second))
			for lines := bufio.NewScanner(c); lines.Scan(); {
				// Every command starts with the count of its parts.
				if text := lines.Text(); len(text) > 0 && text[0] == '*' {
					_, _ = io.WriteString(c, "-WRONGPASS "+settingCanary+"\r\n")
				}
			}
		}), redis.DisableTLS), fault.Internal,
			redisLine + "the server refused the login; check user and password"},
		// Redis takes the start of a TLS connection for an unfinished command and waits for the rest.
		{"Redis without TLS", redisAt(fakeServer(t, func(c net.Conn) { _, _ = io.Copy(io.Discard, c) }), redis.VerifyTLS), context.DeadlineExceeded,
			redisLine + "the server did not answer in time; check host, port and tls (a server without TLS can leave a TLS connection unanswered), and a firewall between the machines"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := settings()
			test.change(&s)
			app, err := application.New(s, quiet()).HTTP(plainRoutes).Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			// The shutdown reports the failed start again.
			defer func() { _ = app.Shutdown(t.Context()) }()
			err = app.Start(t.Context())
			if got := printed(t, err); got != test.want {
				t.Fatalf("got  %s\nwant %s", got, test.want)
			}
			if !errors.Is(err, test.code) {
				t.Fatalf("the error lost its code %v", test.code)
			}
		})
	}
}

// A database command opens its connection without the providers and must not say less.
func TestDatabaseCommandNamesTheConnectionThatFails(t *testing.T) {
	s := settings()
	c := infrastructure.DefaultConnectionSettings()
	c.Primary.Host, c.Primary.Port, c.Primary.TLS = "127.0.0.1", closedPort(t), postgres.DisableTLS
	c.Primary.Database, c.Primary.User = settingCanary, settingCanary
	c.Primary.Pool.StartupTimeout = 0
	s.Services.Database.Default, s.Services.Database.Connections = "main", infrastructure.DatabaseConnections{"main": c}
	app, err := application.New(s, quiet()).HTTP(plainRoutes).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(t, app) })
	invocation, err := dbcommand.Parse([]string{"migrate", "status"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	err = app.RunDatabaseCommand(t.Context(), invocation, application.DatabaseCommandResources{}, io.Discard)
	want := "services.database.connections.main.primary: connection refused; check host and port, and that the server is running"
	if got := printed(t, err); got != want || !errors.Is(err, database.Unavailable) {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
