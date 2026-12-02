//go:build !race

package http_test

import (
	"context"
	"net/http/httptest"
	"testing"

	h "github.com/weiloon1234/Foundry-Go/http"
)

// The main allocation budget measures an uninstrumented authenticated request.
// The same endpoint and privacy behavior are exercised under race in ticket_endpoint_test.go.
func TestTicketAuthenticatedRequestAllocations(t *testing.T) {
	binding, redeemer := ticketEndpointSetup(t)
	endpoint := h.TicketAuthenticated(authEndpoint(h.Guarded), binding, redeemer, binding.AnyActor())
	calls := 0
	router := newAuthRouter(t, endpoint.Handle(func(context.Context, authAccount, authInput) (h.NoContent, error) {
		calls++
		return h.NoContent{}, nil
	}))
	const runs = 100
	allocs, bytes := requestAllocations(runs, func() {
		req := httptest.NewRequest("GET", "/profile?ticket=test", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		res := w.Result()
		if res.StatusCode != 204 || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("ticket response lost its status or privacy headers")
		}
	})
	if calls != runs+1 {
		t.Fatalf("ticket handler ran %d times including warm-up", calls)
	}
	t.Logf("%.0f allocations, %.1f bytes per request", allocs, bytes)
	checkRequestBytes(t, bytes, 14423)
	if allocs > 141 {
		t.Fatalf("ticket request allocated %.0f times, main budget is 141", allocs)
	}
}
