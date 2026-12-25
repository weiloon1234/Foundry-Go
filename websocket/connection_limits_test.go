package websocket_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	transport "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/attribution"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

// fromAddress stands for a trusted proxy: the header names the client address.
func fromAddress(t *testing.T) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin, err := (attribution.Origin{}).WithRequest(attribution.Request{IP: netip.MustParseAddr(r.Header.Get("X-Test-Address"))})
			if err != nil {
				t.Error(err)
				return
			}
			ctx, err := attribution.WithContext(r.Context(), origin)
			if err != nil {
				t.Error(err)
				return
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// upgrade returns the status of one upgrade and keeps an accepted connection open.
func (f serverFixture) upgrade(t *testing.T, address string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	socket, response, err := transport.Dial(ctx, "ws"+strings.TrimPrefix(f.server.URL, "http")+"/ws", &transport.DialOptions{Subprotocols: []string{ws.Subprotocol}, HTTPHeader: http.Header{"Origin": {f.server.URL}, "X-Test-Address": {address}}})
	if socket != nil {
		t.Cleanup(func() { socket.CloseNow() })
	}
	if response == nil {
		t.Fatal(err)
	}
	if err != nil {
		response.Body.Close()
	}
	return response.StatusCode
}

// A subscriber usually owns a whole /64 and could fill the hub with one address after the other.
func TestIPLimitCountsAnIPv6SubscriberOnce(t *testing.T) {
	config := ws.DefaultConfig()
	config.MaxConnectionsPerIP = 1
	f := serveWith(t, registry(t, ws.Register(publicChannel())), nil, config, fromAddress(t))
	for _, step := range []struct {
		address string
		status  int
	}{
		{"2001:db8:1:2::1", http.StatusSwitchingProtocols},
		{"2001:db8:1:2:ffff::2", http.StatusServiceUnavailable},
		{"2001:db8:1:3::1", http.StatusSwitchingProtocols},
		{"203.0.113.5", http.StatusSwitchingProtocols},
		{"::ffff:203.0.113.5", http.StatusServiceUnavailable},
		{"203.0.113.6", http.StatusSwitchingProtocols},
	} {
		if status := f.upgrade(t, step.address); status != step.status {
			t.Errorf("an upgrade from %s got %d, want %d", step.address, status, step.status)
		}
	}
}

// The browser cannot see why an upgrade failed, so the hub must say which limit it was.
func TestReachedConnectionLimitsAreCountedAndLogged(t *testing.T) {
	var logs bytes.Buffer
	config := ws.DefaultConfig()
	config.MaxConnections, config.MaxConnectionsPerIP = 2, 1
	f := serveWith(t, registry(t, ws.Register(publicChannel())), nil, config, fromAddress(t), ws.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	for _, address := range []string{"203.0.113.5", "203.0.113.5", "203.0.113.5", "203.0.113.6", "203.0.113.7"} {
		f.upgrade(t, address)
	}
	snapshot := f.hub.Snapshot()
	if snapshot.RefusedByIPLimit != 2 || snapshot.RefusedByConnectionLimit != 1 || snapshot.RefusedBySubjectLimit != 0 || snapshot.Rejected != 3 {
		t.Errorf("refusals %d by address, %d by connections, %d by subject, %d rejected", snapshot.RefusedByIPLimit, snapshot.RefusedByConnectionLimit, snapshot.RefusedBySubjectLimit, snapshot.Rejected)
	}
	text := logs.String()
	if strings.Count(text, "WebSocket connection limit reached") != 2 || strings.Count(text, "limit=max_connections_per_ip value=1 refused=1") != 1 || strings.Count(text, "limit=max_connections value=2 refused=1") != 1 || strings.Contains(text, "203.0.113") {
		t.Errorf("records about the limits:\n%s", text)
	}
}
