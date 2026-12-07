package http

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/weiloon1234/Foundry-Go/maintenance"
)

const strictUnavailableBody = `{"code":"temporarily_unavailable"}`

func admissionScope(t *testing.T) Scope {
	t.Helper()
	return DefineScope("/strict", "strict").WithErrorPolicy(serviceErrorPolicy(t, DefineError("temporarily_unavailable", 429, "Try later."))).WithNoStore()
}

func TestMaintenancePrefixExemptionRedirectsBeforeDispatch(t *testing.T) {
	gate, err := maintenance.New(maintenance.Policy{Exempt: []maintenance.Rule{{Path: "/health", Prefix: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := gate.Set(true); err != nil {
		t.Fatal(err)
	}
	route := DefineRoute(RouteSpec{ID: "admin", Method: GET, Access: Public}, StaticPath("/admin"))
	handled := false
	router, err := NewRouter(HandleRaw(route, func(stdhttp.ResponseWriter, *stdhttp.Request, NoPath) {
		handled = true
	}))
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandlerLifetime().wrap(router, nil, DefaultServerConfig())
	for _, test := range []struct {
		path     string
		status   int
		location string
	}{
		{"/health/../admin", stdhttp.StatusTemporaryRedirect, "/admin"},
		{"/admin", stdhttp.StatusServiceUnavailable, ""},
	} {
		req := httptest.NewRequestWithContext(maintenance.WithContext(t.Context(), gate), "GET", test.path, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != test.status || res.Header().Get("Location") != test.location || handled {
			t.Errorf("GET %s returned %d, location %q, handler ran %v", test.path, res.Code, res.Header().Get("Location"), handled)
		}
	}
}

// A native write is owned until it returns, even if its route has finished.
type heldHeaderWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release chan struct{}
}

func (w *heldHeaderWriter) WriteHeader(status int) {
	close(w.entered)
	<-w.release
	w.ResponseRecorder.WriteHeader(status)
}

func TestStrictKernelSealingAndCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router, err := NewRouter(policyProbe("probe", admissionScope(t)))
		if err != nil {
			t.Fatal(err)
		}
		owner := newHandlerLifetime()
		config := DefaultServerConfig()
		config.MaxConcurrentRequests = 1
		config.RequestTimeout = 100 * time.Millisecond
		handler := owner.wrap(router, nil, config)
		writer := &heldHeaderWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
		done := make(chan struct{})
		go func() {
			defer close(done)
			handler.ServeHTTP(writer, httptest.NewRequest("GET", "/strict/probe", nil))
		}()
		defer func() { close(writer.release); <-done }()
		<-writer.entered

		check := func(wantID bool, retry string) {
			t.Helper()
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest("GET", "/strict/probe", nil))
			if w.Code != 503 || w.Body.String() != strictUnavailableBody || w.Header().Get("Content-Type") != "application/json" ||
				(w.Header().Get(RequestIDHeader) != "") != wantID || w.Header().Get("Retry-After") != retry {
				t.Fatalf("503 rejection: %d %q %v", w.Code, w.Body.String(), w.Header())
			}
		}
		check(true, "1")
		owner.seal()
		check(false, "")
		select {
		case <-owner.done:
			t.Fatal("sealed lifetime released a pending native write")
		default:
		}
	})
}

func TestStrictKernelAdmissionBeforeReading(t *testing.T) {
	router, err := NewRouter(policyProbe("probe", admissionScope(t)))
	if err != nil {
		t.Fatal(err)
	}
	config := DefaultServerConfig()
	config.MaxBodyBytes = 32
	handler := newHandlerLifetime().wrap(router, nil, config)
	gate, err := maintenance.New(maintenance.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if err := gate.Apply(maintenance.State{Down: true, RetryAfter: 24 * time.Hour, Message: "Private maintenance detail"}); err != nil {
		t.Fatal(err)
	}
	serve := func(method string, length int64) *httptest.ResponseRecorder {
		t.Helper()
		reader := &uploadUnreadBody{}
		r := httptest.NewRequest(method, "/strict/probe", nil)
		r.Body, r.ContentLength = reader, length
		r.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r.WithContext(maintenance.WithContext(r.Context(), gate)))
		if reader.reads.Load() != 0 {
			t.Fatal("failure read the request body")
		}
		return w
	}
	for _, method := range []string{"GET", "HEAD"} {
		want := strictUnavailableBody
		if method == "HEAD" {
			want = ""
		}
		w := serve(method, 33)
		if w.Code != 503 || w.Body.String() != want || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Retry-After") != "86400" || w.Header().Get(RequestIDHeader) == "" {
			t.Fatalf("paused %s: %d %q %v", method, w.Code, w.Body.String(), w.Header())
		}
	}
	if err := gate.Apply(maintenance.State{}); err != nil {
		t.Fatal(err)
	}
	w := serve("GET", 33)
	if w.Code != 413 || w.Body.String() != `{"code":"bad_request"}` || w.Header().Get("Connection") != "close" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("body rejection: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	healthy := httptest.NewRecorder()
	handler.ServeHTTP(healthy, httptest.NewRequest("GET", "/strict/probe", nil))
	if healthy.Code != 204 {
		t.Fatal("healthy follow-up", healthy.Code)
	}
	gate.Drain()
	w = serve("GET", 33)
	if w.Code != 503 || w.Body.String() != strictUnavailableBody || w.Header().Get("Retry-After") != "" {
		t.Fatalf("draining: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
}

func TestStrictUploadSelectionAtEveryEntry(t *testing.T) {
	budget := DefaultEndpointLimits().Multipart.Bytes
	pool := claimedUploadTestPool(t, 1, budget)
	endpoint := admittedEndpoint(t, pool)
	handle := func(context.Context, multipartRequestInput) (NoContent, error) { return NoContent{}, nil }
	ordinary := endpoint.Handle(handle)
	strict := ConfigureEndpoint(endpoint, Within(admissionScope(t))).Handle(handle)
	wire, media := multipartWire(t, primaryUpload("bytes"))
	for _, mixed := range []bool{false, true} {
		registrations := []RouteRegistration{ordinary}
		if mixed {
			registrations = append(registrations, strict)
		}
		router, err := NewRouter(registrations...)
		if err != nil {
			t.Fatal(err)
		}
		wrapped, err := ApplyMiddleware(router)
		if err != nil {
			t.Fatal(err)
		}
		nested, err := ApplyMiddleware(wrapped)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range []stdhttp.Handler{router, nested, newHandlerLifetime().wrap(nested, nil, DefaultServerConfig())} {
			serve := func(path string, body bool) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest("POST", path, bytes.NewReader(wire))
				unread := &uploadUnreadBody{}
				if !body {
					r.Body = unread
				}
				r.Header.Set("Content-Type", media)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if !body && unread.reads.Load() != 0 {
					t.Fatal("read body on rejected or redirected request")
				}
				return w
			}
			func() {
				reserved, err := pool.pool.Reserve(t.Context(), budget)
				if err != nil {
					t.Fatal(err)
				}
				defer reserved.Release()
				for _, path := range []string{"/uploads", "/other/../uploads"} {
					w := serve(path, false)
					if w.Code != 503 || decodeFailure(t, w).Code != Unavailable || w.Header().Get("Retry-After") != "1" {
						t.Fatalf("ordinary saturation %s: %d %v", path, w.Code, w.Header())
					}
				}
				if mixed {
					w := serve("/strict/uploads", false)
					if w.Code != 503 || w.Body.String() != strictUnavailableBody || w.Header().Get("Content-Type") != "application/json" || w.Header().Get("Retry-After") != "1" || w.Header().Get("Connection") != "close" {
						t.Fatalf("strict saturation: %d %q %v", w.Code, w.Body.String(), w.Header())
					}
					w = serve("/strict/other/../uploads", false)
					if w.Code != 307 || w.Header().Get("Location") != "/strict/uploads" {
						t.Fatalf("redirect to saturated strict route: %d %v", w.Code, w.Header())
					}
				}
			}()
			w := serve("/other/../uploads", false)
			if w.Code != 307 || w.Header().Get("Location") != "/uploads" {
				t.Fatalf("ordinary redirect: %d %v", w.Code, w.Header())
			}
			if mixed {
				if w := serve("/strict/uploads", true); w.Code != 204 {
					t.Fatal("strict upload after release", w.Code, w.Body.String())
				}
			}
			if held, _ := pool.Usage(); held != 0 {
				t.Fatal("retained upload reservation", held)
			}
		}
	}
}

func TestStrictKernelRequestPreparationFailure(t *testing.T) {
	router, err := NewRouter(policyProbe("probe", admissionScope(t)))
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	at := time.Unix(-1, 0) // Outside the UUIDv7 timestamp range.
	handler := newHandlerLifetime().wrapWithPreparation(router, logger, DefaultServerConfig(), func(r *stdhttp.Request) (*stdhttp.Request, error) { return prepareRequestAt(r, at) })
	request := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", "/strict/probe", nil))
		return w
	}
	w := request()
	if w.Code != 500 || w.Body.String() != strictUnavailableBody || w.Header().Get("Content-Type") != "application/json" || w.Header().Get(RequestIDHeader) != "" {
		t.Fatal(w.Code, w.Body, w.Header())
	}
	if !strings.Contains(logs.String(), `"msg":"HTTP request failed"`) || !strings.Contains(logs.String(), `"error_code":"internal_error"`) || !strings.Contains(logs.String(), "HTTP request preparation failed") || !strings.Contains(logs.String(), "UUIDv7 time is outside") {
		t.Fatal("missing redacted preparation failure report", logs.String())
	}
	at = time.Unix(1, 0)
	w = request()
	if w.Code != 204 || w.Header().Get(RequestIDHeader) == "" {
		t.Fatal(w.Code, w.Header())
	}
	logs.Reset()
	cause := new(pathHostileError)
	handler = newHandlerLifetime().wrapWithPreparation(router, logger, DefaultServerConfig(), func(r *stdhttp.Request) (*stdhttp.Request, error) {
		return r, InternalError.WithCause(cause)
	})
	w = request()
	if w.Code != 500 || w.Body.String() != strictUnavailableBody || cause.calls.Load() != 0 ||
		!strings.Contains(logs.String(), "HTTP request preparation failed") {
		t.Fatalf("preparation status %d body %q, error method calls %d, diagnostic %s", w.Code, w.Body, cause.calls.Load(), &logs)
	}
}

type preparationLog struct {
	slog.Handler
	failed func()
}

func (h *preparationLog) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *preparationLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *preparationLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "HTTP request failed" {
		h.failed()
	}
	return nil
}

func failingPreparationHandler(t *testing.T, strict bool, logger *slog.Logger, cfg ServerConfig) stdhttp.Handler {
	t.Helper()
	scope := DefineScope("", "")
	if strict {
		scope = scope.WithErrorPolicy(serviceErrorPolicy(t, DefineError("temporarily_unavailable", 429, "Try later.")))
	}
	router, err := NewRouter(policyProbe("probe", scope))
	if err != nil {
		t.Fatal(err)
	}
	return newHandlerLifetime().wrapWithPreparation(router, logger, cfg, func(r *stdhttp.Request) (*stdhttp.Request, error) {
		return prepareRequestAt(r, time.Unix(-1, 0))
	})
}

func TestPreparationLoggerReentersFailingRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, strict := range []bool{false, true} {
			var failed stdhttp.Handler
			reports := 0
			request := func() {
				w := httptest.NewRecorder()
				failed.ServeHTTP(w, httptest.NewRequest("GET", "/probe", nil))
				if w.Code != 500 || strict && w.Body.String() != strictUnavailableBody || !strict && decodeFailure(t, w).Code != InternalError {
					t.Errorf("strict=%v: %d %q", strict, w.Code, w.Body)
				}
			}
			logger := slog.New(&preparationLog{Handler: slog.DiscardHandler, failed: func() {
				reports++
				if reports == 1 {
					request()
				}
			}})
			cfg := DefaultServerConfig()
			cfg.MaxConcurrentRequests = 1
			failed = failingPreparationHandler(t, strict, logger, cfg)
			request()
			if reports != 2 {
				t.Fatalf("strict=%v reports=%d", strict, reports)
			}
		}
	})
}

func TestPreparationLoggerShutdown(t *testing.T) {
	for _, strict := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			unhold := sync.OnceFunc(func() { close(release) })
			defer unhold()
			logger := slog.New(&preparationLog{Handler: slog.DiscardHandler, failed: func() {
				close(entered)
				<-release
			}})
			cfg := DefaultServerConfig()
			cfg.MaxConcurrentRequests = 1
			cfg.ShutdownTimeout = time.Second
			failed := failingPreparationHandler(t, strict, logger, cfg)
			server, err := Prepare(failed, cfg, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			pipe, stop := runPreparedPipeServer(t, t.Context(), server)
			peer := openWire(t, pipe)
			if _, err := io.WriteString(peer.Conn, "GET /probe HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			// net.Pipe writes synchronously. Consume the strict flush before
			// joining the logger, as an HTTP client on a separate connection would.
			if strict {
				res, err := stdhttp.ReadResponse(peer.Reader, &stdhttp.Request{Method: "GET"})
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || res.StatusCode != 500 || string(body) != strictUnavailableBody {
					t.Fatalf("preparation failure: %d %q %v", res.StatusCode, body, err)
				}
			}
			<-entered
			stop()
			time.Sleep(2 * cfg.ShutdownTimeout)
			select {
			case <-server.Done():
				t.Fatalf("strict=%v shutdown abandoned its running logger", strict)
			default:
			}
			unhold()
			<-server.Done()
		})
	}
}
