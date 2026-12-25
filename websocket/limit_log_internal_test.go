package websocket

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestLimitRecordRepeatsOnceAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		hub := &Hub{}
		hub.logger.Store(slog.New(slog.NewTextHandler(&logs, nil)))
		var limit limitRefusals
		for range 121 { // One refusal a second, for two minutes.
			hub.limitReached(&limit, "max_connections", 1)
			time.Sleep(time.Second)
		}
		if records := strings.Count(logs.String(), "WebSocket connection limit reached"); records != 3 || limit.count.Load() != 121 || !strings.Contains(logs.String(), "refused=61") {
			t.Fatalf("%d records for %d refusals\n%s", records, limit.count.Load(), logs.String())
		}
	})
}
