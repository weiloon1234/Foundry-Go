package http

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"strings"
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

type heldPreparationLog struct {
	slog.Handler
	entered chan struct{}
	release chan struct{}
}

func (h *heldPreparationLog) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *heldPreparationLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *heldPreparationLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "HTTP request failed" {
		h.entered <- struct{}{}
		<-h.release
	}
	return nil
}

func TestStrictPreparationReportingCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router, err := NewRouter(policyProbe("probe", admissionScope(t)))
		if err != nil {
			t.Fatal(err)
		}
		logs := &heldPreparationLog{Handler: slog.DiscardHandler, entered: make(chan struct{}, 2), release: make(chan struct{})}
		cfg := DefaultServerConfig()
		cfg.MaxConcurrentRequests = 1
		owner := newHandlerLifetime()
		failed := owner.wrapWithPreparation(router, slog.New(logs), cfg, func(r *stdhttp.Request) (*stdhttp.Request, error) {
			return prepareRequestAt(r, time.Unix(-1, 0))
		})
		pipe, _ := runPipeServer(t, t.Context(), failed)
		defer close(logs.release)
		readFailure := func() {
			t.Helper()
			res := openWire(t, pipe).request(t, "GET", "/strict/probe", "")
			body, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != 500 || string(body) != strictUnavailableBody {
				t.Fatalf("preparation failure: %d %q %v", res.StatusCode, body, err)
			}
		}
		readFailure()
		<-logs.entered
		readFailure()
		synctest.Wait()
		select {
		case <-logs.entered:
			t.Fatal("two preparation failures entered the logger at capacity one")
		default:
		}
		logs.release <- struct{}{}
		<-logs.entered
		owner.seal()
		select {
		case <-owner.done:
			t.Fatal("shutdown released a held diagnostic")
		default:
		}
		logs.release <- struct{}{}
		<-owner.done
	})
}
