package application_test

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

func TestRealtimeConnectionIsTheOneThatRealtimeUses(t *testing.T) {
	s := settings()
	shared := infrastructure.DefaultRealtimeConnectionSettings()
	shared.Driver = infrastructure.RedisRealtime
	s.Services.Realtime.Connections = infrastructure.RealtimeConnections{"local": infrastructure.DefaultRealtimeConnectionSettings(), "shared": shared}
	for _, test := range []struct {
		selected, fallback websocket.ConnectionName
		driver             infrastructure.RealtimeDriver
	}{
		{"shared", "local", infrastructure.RedisRealtime},
		{"", "local", infrastructure.LocalRealtime},
		{"absent", "local", ""},
		{"", "", ""},
	} {
		s.Realtime.Connection, s.Services.Realtime.Default = test.selected, test.fallback
		connection, exists := s.RealtimeConnection()
		if exists != (test.driver != "") || connection.Driver != test.driver {
			t.Errorf("%q then %q: %q, %v", test.selected, test.fallback, connection.Driver, exists)
		}
	}
}
