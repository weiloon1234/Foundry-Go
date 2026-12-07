package http_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	stdhttp "net/http"
	"reflect"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database"
	h "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
)

type detectorFaultLogger struct {
	slog.Handler
	phase   string
	fail    func() error
	entries atomic.Int32
}

func (l *detectorFaultLogger) Enabled(context.Context, slog.Level) bool {
	if l.phase == "enabled" {
		l.entries.Add(1)
		_ = l.fail()
	}
	return true
}

func (l *detectorFaultLogger) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "repeated database statement shape" {
		return fmt.Errorf("unexpected diagnostic %q", record.Message)
	}
	l.entries.Add(1)
	return l.fail()
}

type DetectorReplayResponse struct {
	OK bool `json:"ok"`
}

type DetectorReplayFailure struct {
	Code h.ErrorCode `json:"code"`
}

func detectorDTO[T any](t *testing.T) contract.JSON[T] {
	t.Helper()
	typ := reflect.TypeFor[T]()
	schema, err := contractmeta.Struct(typ, []reflect.Type{typ}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return contract.DefineJSON[T](schema)
}

func detectorStrictScope(t *testing.T) h.Scope {
	t.Helper()
	var mappings []h.FailureMapping
	for _, def := range h.ErrorDefinitions() {
		mappings = append(mappings, h.MapFailures(def.Code, def.Code))
	}
	for _, code := range []idempotency.Code{idempotency.BadKey, idempotency.Mismatch, idempotency.InProgress, idempotency.Capacity, idempotency.Unavailable} {
		source := h.IdempotencySource(code)
		mappings = append(mappings, h.MapFailures(source, source))
	}
	return h.DefineScope("", "").WithErrorPolicy(h.DefineErrorPolicy(h.DefineErrorShape(detectorDTO[DetectorReplayFailure](t)), mappings...))
}

func TestStatementDetectorPreservesReplayOnLoggerFailure(t *testing.T) {
	for _, shape := range []string{"shared", "strict"} {
		for _, placement := range []string{"direct", "nested", "route_local"} {
			for _, mode := range []struct {
				name, phase string
				fail        func() error
			}{
				{"healthy", "handle", func() error { return nil }},
				{"enabled_panic", "enabled", func() error { panic("logger") }},
				{"enabled_goexit", "enabled", func() error { runtime.Goexit(); return nil }},
				{"handle_panic", "handle", func() error { panic("logger") }},
				{"handle_goexit", "handle", func() error { runtime.Goexit(); return nil }},
				{"handle_error", "handle", func() error { return errors.New("logger") }},
			} {
				t.Run(shape+"/"+placement+"/"+mode.name, func(t *testing.T) {
					logger := &detectorFaultLogger{Handler: slog.DiscardHandler, phase: mode.phase, fail: mode.fail}
					checkStatementDetectorReplay(t, shape == "strict", placement, logger)
				})
			}
		}
	}
}

func checkStatementDetectorReplay(t *testing.T, strict bool, placement string, logger *detectorFaultLogger) {
	t.Helper()
	detector, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 1, MaxShapes: 1})
	if err != nil {
		t.Fatal(err)
	}
	middleware := h.StatementDetector(detector, slog.New(logger))
	var options []h.EndpointOption
	if strict {
		options = append(options, h.Within(detectorStrictScope(t)))
	}
	if placement == "route_local" {
		options = append(options, h.Use(middleware))
	}
	var report atomic.Bool
	var calls atomic.Int32
	register := func(id h.RouteID, path string) h.RouteRegistration {
		store := openReplayTestStore(t)
		ep := h.DefineEndpoint(refreshRoute(id, path), h.EmptyQuery(), h.EmptyBody(), h.JSONResponse(201, detectorDTO[DetectorReplayResponse](t)), options...)
		op := h.Idempotent(ep, store, idempotency.Definition{ID: idempotency.OperationID(id), Version: 1})
		op = h.IdempotentHeaders(op, func(context.Context, DetectorReplayResponse) ([]h.ResponseHeader, error) {
			return []h.ResponseHeader{{Name: "Location", Value: "/stored"}, {Name: "Content-Language", Value: "en"}, {Name: "ETag", Value: `"stored"`}}, nil
		})
		return op.Handle(func(ctx context.Context, _ authInput) (idempotency.Scope, error) {
			if report.Load() {
				observeDetectorViolation(ctx, detector)
			}
			return idempotency.NewScope("jobs", "work")
		}, func(context.Context, *database.Tx, authInput) (DetectorReplayResponse, error) {
			calls.Add(1)
			return DetectorReplayResponse{OK: true}, nil
		})
	}
	router, err := h.NewRouter(register("replay", "/replay"), register("fresh", "/fresh"))
	if err != nil {
		t.Fatal(err)
	}
	var chain stdhttp.Handler = router
	if placement == "nested" {
		for range 3 {
			chain, err = h.ApplyMiddleware(chain, h.SecurityHeaders(h.DefaultSecurityHeadersConfig()))
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if placement != "route_local" {
		chain, err = h.ApplyMiddleware(chain, middleware)
		if err != nil {
			t.Fatal(err)
		}
	}
	request := detectorWireRequests(t, chain)
	wantHeaders := stdhttp.Header{
		"Location":         {"/stored"},
		"Content-Language": {"en"},
		"Content-Type":     {"application/json"},
		"Etag":             {`"stored"`},
	}
	check := func(path, key string, wantCalls, wantEntries int32) {
		t.Helper()
		response, body := request(path, key)
		if response.StatusCode != 201 || body != `{"ok":true}` {
			t.Fatalf("%s: status %d, body %q", path, response.StatusCode, body)
		}
		for name, want := range wantHeaders {
			if got := response.Header.Values(name); !slices.Equal(got, want) {
				t.Fatalf("%s: %s values %q, want %q", path, name, got, want)
			}
		}
		if calls.Load() != wantCalls || logger.entries.Load() != wantEntries {
			t.Fatalf("%s: %d business executions, %d logger calls, want %d and %d", path, calls.Load(), logger.entries.Load(), wantCalls, wantEntries)
		}
	}
	check("/replay", "stored-request-key", 1, 0)
	report.Store(true)
	check("/replay", "stored-request-key", 1, 1)
	check("/fresh", "fresh-request-key", 2, 2)
	report.Store(false)
	check("/fresh", "fresh-request-key", 2, 2)
}

func TestStatementDetectorPreservesShapedErrorOnLoggerFailure(t *testing.T) {
	detector, err := database.NewStatementDetector(database.StatementDetectorConfig{Threshold: 1, MaxShapes: 1})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := h.DefineEndpoint(refreshRoute("reject", "/reject"), h.EmptyQuery(), h.EmptyBody(), h.EmptyResponse(204), h.Within(detectorStrictScope(t)))
	router := newAuthRouter(t, endpoint.Handle(func(ctx context.Context, _ authInput) (h.NoContent, error) {
		observeDetectorViolation(ctx, detector)
		return h.NoContent{}, h.BadRequest
	}))
	logger := &detectorFaultLogger{Handler: slog.DiscardHandler, phase: "handle", fail: func() error { panic("logger") }}
	chain, err := h.ApplyMiddleware(router, h.StatementDetector(detector, slog.New(logger)))
	if err != nil {
		t.Fatal(err)
	}
	request := detectorWireRequests(t, chain)
	response, body := request("/reject", "reject-request-key")
	if response.StatusCode != 400 || body != `{"code":"bad_request"}` || !slices.Equal(response.Header.Values("Content-Type"), []string{"application/json"}) || logger.entries.Load() != 1 {
		t.Fatalf("status %d, headers %v, body %q, logger calls %d", response.StatusCode, response.Header, body, logger.entries.Load())
	}
}

func observeDetectorViolation(ctx context.Context, detector *database.StatementDetector) {
	for range 2 {
		detector.Observe(ctx, database.QueryEvent{Statement: "select id from receipts"})
	}
}

func detectorWireRequests(t *testing.T, chain stdhttp.Handler) func(string, string) (*stdhttp.Response, string) {
	t.Helper()
	const timeout = time.Minute
	pipe := httplisten.NewPipe()
	config := h.DefaultServerConfig()
	config.ReadHeaderTimeout, config.ReadTimeout, config.WriteTimeout, config.RequestTimeout = timeout, timeout, timeout, timeout
	server, err := h.Prepare(chain, config, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(httplisten.WithListener(t.Context(), pipe))
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != context.Canceled {
			t.Error(err)
		}
	})
	if _, err := server.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := pipe.DialContext(ctx, "tcp", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	reader := bufio.NewReader(conn)
	return func(path, key string) (*stdhttp.Response, string) {
		t.Helper()
		if err := conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: worker.test\r\nIdempotency-Key: %s\r\n\r\n", path, key); err != nil {
			t.Fatal(err)
		}
		if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			t.Fatal(err)
		}
		response, err := stdhttp.ReadResponse(reader, &stdhttp.Request{Method: "POST"})
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if cookies := response.Header.Values("Set-Cookie"); len(cookies) != 0 {
			t.Fatalf("%s: unexpected Set-Cookie values %q", path, cookies)
		}
		return response, string(body)
	}
}
