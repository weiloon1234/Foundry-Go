package postgres_test

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/postgres"
	"github.com/weiloon1234/Foundry-Go/internal/connectfailure"
)

// The driver says that a server has no TLS only as text, so a new driver version could
// lose the cause without a compile error.
func TestStartNamesAServerWithoutTLS(t *testing.T) {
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
			_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
			var request [2]uint32
			if binary.Read(connection, binary.BigEndian, &request) == nil {
				_, _ = io.WriteString(connection, "N")
			}
			_ = connection.Close()
		}
	}()
	defer func() { _ = listener.Close(); <-done }()

	config := postgres.DefaultConfig()
	config.Host, config.Port = "127.0.0.1", uint16(listener.Addr().(*net.TCPAddr).Port)
	config.Database, config.User = "app", "app"
	config.Pool.StartupTimeout = 0
	_, err = postgres.Open(t.Context(), config)
	var refusal *connectfailure.NoTLS
	if !errors.As(err, &refusal) || !errors.Is(err, database.QueryFailed) || err.Error() != "database start primary: query_failed" {
		t.Fatalf("the refusal lost its cause, its code or its operation: %v", err)
	}
}
