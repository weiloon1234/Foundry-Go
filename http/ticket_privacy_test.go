package http

import (
	"net/http/httptest"
	"testing"
)

func TestTicketPrivacyWriterAllocations(t *testing.T) {
	allocs := testing.AllocsPerRun(100, func() {
		w := httptest.NewRecorder()
		protected := ticketPrivacyResponse(w)
		protected.WriteHeader(204)
		res := w.Result()
		if res.StatusCode != 204 || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("ticket writer lost its status or privacy headers")
		}
	})
	t.Logf("%.0f allocations per run", allocs)
	if allocs > 24 {
		t.Fatalf("ticket privacy writer allocated %.0f times, main budget is 24", allocs)
	}
}
