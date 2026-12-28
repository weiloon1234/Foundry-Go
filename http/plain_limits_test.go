package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/websocket/plain"
)

func fleetLimits(terminal int) plain.Limits {
	limits := plain.DefaultLimits()
	limits.MaxMessageBytes, limits.MaxTerminalBytes = 1<<20, terminal
	limits.MaxQueuedBytes, limits.MaxTotalQueuedBytes = 8<<20, 256<<20
	limits.MaxConnections, limits.MaxConnectionsPerIP = 1024, 1024
	return limits
}

func plainEndpoint(id RouteID, path string, limits plain.Limits) RouteRegistration {
	desc := streamEventPayloadJSON()
	return HandlePlainWebSocket(DefineRoute(RouteSpec{ID: id, Access: Public, Method: GET}, StaticPath(path)), guestAdmission(), limits, desc, desc,
		StreamEventPayload{"invalid"}, func(ctx context.Context, _ NoQuery, _ plainTestSocket) error { <-ctx.Done(); return nil })
}

func TestServerWarnsWhenIdlePlainSocketsUseUpTheirBytes(t *testing.T) {
	type warning struct {
		Path     string `json:"path"`
		Maximum  int    `json:"max_connections"`
		Fit      int    `json:"connections_that_fit"`
		Reserved int    `json:"reserved_bytes_per_connection"`
		Together int    `json:"endpoints"`
	}
	shared, tight := fleetLimits(128<<10), plain.DefaultLimits()
	tight.MaxConnections = 1024
	for name, test := range map[string]struct {
		endpoints []plain.Limits
		want      []warning
	}{
		"defaults":           {[]plain.Limits{plain.DefaultLimits()}, nil},
		"small last message": {[]plain.Limits{fleetLimits(16 << 10)}, nil},
		"one endpoint":       {[]plain.Limits{fleetLimits(0)}, []warning{{"/socket0", 1024, 255, 1 << 20, 0}}},
		"listener budget":    {[]plain.Limits{shared, shared}, []warning{{Together: 2}}},
		// The warning of one endpoint must not hide that the others do not fit together either.
		"both": {[]plain.Limits{shared, tight, shared}, []warning{{"/socket1", 1024, 511, 64 << 10, 0}, {Together: 3}}},
	} {
		t.Run(name, func(t *testing.T) {
			var routes []RouteRegistration
			for i, limits := range test.endpoints {
				number := string(rune('0' + i))
				routes = append(routes, plainEndpoint(RouteID("socket.number"+number), "/socket"+number, limits))
			}
			router, err := NewRouter(routes...)
			if err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			server, err := Prepare(router, DefaultServerConfig(), slog.New(slog.NewJSONHandler(&log, nil)))
			if err != nil {
				t.Fatal(err)
			}
			_, stop := runPreparedPipeServer(t, t.Context(), server)
			stop()
			<-server.Done()
			var got []warning
			for line := range strings.Lines(log.String()) {
				var entry struct {
					Message string `json:"msg"`
					warning
				}
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(entry.Message, "MaxTerminalBytes") {
					got = append(got, entry.warning)
				}
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("warnings %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestPlainWebSocketRefusesARejectionFrameLargerThanMaxTerminalBytes(t *testing.T) {
	limits := plain.DefaultLimits()
	limits.MaxTerminalBytes = 4
	if _, err := NewRouter(plainEndpoint("socket.small", "/small", limits)); !errors.Is(err, fault.Invalid) || !strings.Contains(err.Error(), "rejection frame") {
		t.Fatal("rejection frame", err)
	}
}
