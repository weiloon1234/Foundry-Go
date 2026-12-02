package clientcontracts

import (
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

func TestBoundedDirectRouter(t *testing.T) {
	router, err := foundryhttp.NewRouter(queueRegistration(foundryhttp.DefineScope("/api", "api")))
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := foundryhttp.ApplyMiddleware(router)
	if err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat("a", 32<<10)
	for _, handler := range []stdhttp.Handler{router, wrapped} {
		for _, change := range []func(*stdhttp.Request){
			func(r *stdhttp.Request) { r.Method = large },
			func(r *stdhttp.Request) { r.Host = large },
			func(r *stdhttp.Request) { r.URL.Host = large },
			func(r *stdhttp.Request) { r.URL.Path = large },
			func(r *stdhttp.Request) { r.URL.RawPath = large },
			func(r *stdhttp.Request) { r.URL.RawQuery = large },
			func(r *stdhttp.Request) { r.RequestURI = large },
			func(r *stdhttp.Request) { r.Header[large] = nil },
			func(r *stdhttp.Request) { r.Header["X-Values"] = make([]string, 32<<10) },
			func(r *stdhttp.Request) { r.URL.RawQuery, r.Header["X-Value"] = large[:1<<14], []string{large[:1<<14]} },
		} {
			r := httptest.NewRequest("GET", "/api/queues/probe", nil)
			change(r)
			w := httptest.NewRecorder()
			serveDirect(handler, w, r)
			if w.Code != 431 || w.Body.Len() != 0 {
				t.Fatalf("ingress limit: %d %q", w.Code, w.Body.String())
			}
		}
		w := httptest.NewRecorder()
		serveDirect(handler, w, httptest.NewRequest("GET", "/api/queues/probe", nil))
		if w.Code != 409 || w.Body.String() != `{"reason":"queue_busy"}` {
			t.Fatal("bounded dispatch", w.Code, w.Body.String())
		}
	}
}
