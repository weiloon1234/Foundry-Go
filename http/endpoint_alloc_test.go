//go:build !race

package http_test

import (
	"context"
	stdhttp "net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	h "github.com/weiloon1234/Foundry-Go/http"
)

func TestOrdinaryTypedEndpointAllocations(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		failure               error
		status, budget, bytes int
	}{
		{"empty", nil, 204, 20, 1960},
		{"bad_request", h.BadRequest, 400, 46, 3712},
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
			allocs, bytes := requestAllocations(runs, func() {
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
			t.Logf("%.0f allocations, %.1f bytes per request", allocs, bytes)
			checkRequestBytes(t, bytes, tc.bytes)
			if allocs > float64(tc.budget) {
				t.Fatalf("%.0f allocations, main budget is %d", allocs, tc.budget)
			}
		})
	}
}

// Measure bytes between the warmed request and the last measured request,
// inside AllocsPerRun's single-P interval, with the same work for both metrics.
func requestAllocations(runs int, request func()) (allocs, bytes float64) {
	var before, after runtime.MemStats
	i := 0
	allocs = testing.AllocsPerRun(runs, func() {
		request()
		switch i {
		case 0:
			runtime.ReadMemStats(&before)
		case runs:
			runtime.ReadMemStats(&after)
		}
		i++
	})
	return allocs, float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

// The darwin/arm64 reference is Go 1.27.4 at 42d1f22b. Apply the footprint
// tests' 15% headroom to sampled bytes. Counts and the prepared result size
// have independent hard ceilings.
func checkRequestBytes(t *testing.T, measured float64, baseline int) {
	t.Helper()
	if measured > float64((baseline*115+99)/100) {
		t.Fatalf("%.1f bytes per request exceeds the main baseline %d plus 15%% tolerance", measured, baseline)
	}
}

func TestOrdinaryMiddlewareDispatchAllocations(t *testing.T) {
	route := h.DefineRoute(h.RouteSpec{ID: "wrapped", Method: h.GET, Access: h.Public}, h.StaticPath("/wrapped"))
	ep := h.DefineEndpoint(route, h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204))
	calls := 0
	router, err := h.NewRouter(ep.Handle(func(context.Context, h.Input[h.NoPath, h.NoQuery, h.NoBody]) (h.NoContent, error) {
		calls++
		return h.NoContent{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/wrapped", nil)
	var handler stdhttp.Handler = router
	const runs = 1000
	var direct float64
	for depth := range 5 {
		allocs, bytes := requestAllocations(runs, func() {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != 204 || w.Body.Len() != 0 {
				t.Fatalf("depth %d: %d %q", depth, w.Code, w.Body)
			}
		})
		if depth == 0 {
			direct = allocs
		}
		if calls != (runs+1)*(depth+1) || allocs != direct {
			t.Fatalf("depth %d calls %d allocations %.0f, bare router %.0f", depth, calls, allocs, direct)
		}
		t.Logf("depth %d: %.0f allocations, %.1f bytes/request", depth, allocs, bytes)
		handler, err = h.ApplyMiddleware(handler)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestOrdinaryResponseWrapperAllocations(t *testing.T) {
	for _, tc := range []struct {
		name          string
		middleware    h.Middleware
		allocs, bytes int
	}{
		{"compression", h.Compression(h.DefaultCompressionConfig()), 22, 2256},
		{"etag", h.ETags(h.DefaultETagConfig()), 14, 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			route := h.DefineRoute(h.RouteSpec{ID: "probe", Method: h.GET, Access: h.Public}, h.StaticPath("/probe"))
			router, err := h.NewRouter(h.HandleRaw(route, func(w stdhttp.ResponseWriter, _ *stdhttp.Request, _ h.NoPath) { calls++; w.WriteHeader(204) }))
			if err != nil {
				t.Fatal(err)
			}
			handler, err := h.ApplyMiddleware(router, tc.middleware)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("GET", "/probe", nil)
			const runs = 5000
			allocs, bytes := requestAllocations(runs, func() {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if w.Code != 204 || w.Body.Len() != 0 {
					t.Fatalf("response %d %q", w.Code, w.Body)
				}
			})
			if calls != runs+1 || allocs > float64(tc.allocs) {
				t.Fatalf("%d calls, %.0f allocations", calls, allocs)
			}
			t.Logf("%.0f allocations, %.1f bytes per request", allocs, bytes)
			checkRequestBytes(t, bytes, tc.bytes)
		})
	}
}
