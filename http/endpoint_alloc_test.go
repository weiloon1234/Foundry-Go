//go:build !race

package http_test

import (
	"context"
	"net/http/httptest"
	"testing"

	h "github.com/weiloon1234/Foundry-Go/http"
)

func TestOrdinaryTypedEndpointAllocations(t *testing.T) {
	for _, tc := range []struct {
		name           string
		failure        error
		status, budget int
	}{
		{"empty", nil, 204, 20},
		{"bad_request", h.BadRequest, 400, 46},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := h.DefineRoute(h.RouteSpec{ID: "probe", Method: h.GET, Access: h.Public}, h.StaticPath("/probe"))
			ep := h.DefineEndpoint(route, h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
			calls := 0
			router, err := h.NewRouter(ep.Handle(func(context.Context, h.Input[h.NoPath, h.NoQuery, h.NoBody]) (h.NoContent, error) {
				calls++
				return h.NoContent{}, tc.failure
			}))
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("GET", "/probe", nil)
			var body string
			const runs = 1000
			allocs := testing.AllocsPerRun(runs, func() {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				body = w.Body.String()
				if w.Code != tc.status {
					t.Fatalf("status = %d", w.Code)
				}
			})
			want := ""
			if tc.status == 400 {
				want = `{"status":400,"error_code":"bad_request","message":"Invalid request"}` + "\n"
			}
			if body != want {
				t.Fatalf("body = %q", body)
			}
			if calls != runs+1 {
				t.Fatalf("handler calls = %d", calls)
			}
			t.Logf("%.0f allocations per request", allocs)
			if allocs > float64(tc.budget) {
				t.Fatalf("%.0f allocations, main budget is %d", allocs, tc.budget)
			}
		})
	}
}
