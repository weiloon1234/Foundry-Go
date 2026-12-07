//go:build !race

package http_test

import (
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	h "github.com/weiloon1234/Foundry-Go/http"
)

type countedDetectorLog int

func (count *countedDetectorLog) Write(data []byte) (int, error) {
	(*count)++
	return len(data), nil
}

func TestStatementDetectorOrdinaryAllocations(t *testing.T) {
	for _, name := range []string{"empty", "violation"} {
		t.Run(name, func(t *testing.T) {
			detector, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 1, MaxShapes: 1})
			if err != nil {
				t.Fatal(err)
			}
			route := h.DefineRoute(h.RouteSpec{ID: "probe", Method: h.GET, Access: h.Public}, h.StaticPath("/probe"))
			router := newAuthRouter(t, h.HandleRaw(route, func(w stdhttp.ResponseWriter, r *stdhttp.Request, _ h.NoPath) {
				if name == "violation" {
					for range 2 {
						detector.Observe(r.Context(), database.QueryEvent{Statement: "select id from records"})
					}
				}
				w.WriteHeader(204)
			}))
			var log countedDetectorLog
			chain, err := h.ApplyMiddleware(router, h.StatementDetector(detector, slog.New(slog.NewTextHandler(&log, nil))))
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("GET", "/probe", nil)
			const requests = 1000
			allocs, bytes := requestAllocations(requests, func() {
				w := httptest.NewRecorder()
				chain.ServeHTTP(w, req)
				if w.Code != 204 {
					t.Fatalf("status %d", w.Code)
				}
			})
			wantLogs := 0
			if name == "violation" {
				wantLogs = requests + 1 // AllocsPerRun includes one warm-up request.
			}
			if int(log) != wantLogs {
				t.Fatalf("logger writes %d, want %d", log, wantLogs)
			}
			if name == "empty" {
				// Same probe with 5639ddfb's HTTP implementation.
				const mainAllocs, mainBytes = 15, 1248
				if allocs > mainAllocs {
					t.Fatalf("%.0f allocations, main budget is %d", allocs, mainAllocs)
				}
				checkRequestBytes(t, bytes, mainBytes)
			}
			t.Logf("%.0f allocations, %.1f bytes per request", allocs, bytes)
		})
	}
}
