package diagnostics_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/diagnostics"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/health"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/maintenance"
)

func TestPublicProbesExposeOnlyStatusAndUseApplicationGate(t *testing.T) {
	failing := false
	probes, err := health.NewRegistry(health.DefaultConfig(), health.Probe{ID: "database", Check: func(context.Context) error {
		if failing {
			return errors.New("private dependency credential")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer probes.Close(context.Background())
	gate := &maintenance.Gate{}
	// Observability is not configured: the application gate still drives readiness.
	app, err := foundation.NewBuilder(foundation.WithMaintenance(gate)).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	runtime, err := diagnostics.New(app, probes, diagnostics.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	router, err := foundryhttp.NewRouter(
		diagnostics.PublicProbe(runtime, "probes.live", "/up", diagnostics.Liveness),
		diagnostics.PublicProbe(runtime, "probes.ready", "/ready", diagnostics.Readiness, diagnostics.ReadinessCache(100*time.Millisecond)),
	)
	if err != nil {
		t.Fatal(err)
	}
	serve := func(method, path string) (int, string) {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("probe response may be cached")
		}
		return response.Code, response.Body.String()
	}
	if status, body := serve("GET", "/ready"); status != 503 || body != `{"status":"unavailable"}`+"\n" {
		t.Fatal("prepared app reported ready", status, body)
	}
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ path, body string }{{"/up", `{"status":"up"}`}, {"/ready", `{"status":"ready"}`}} {
		if status, body := serve("GET", test.path); status != 200 || body != test.body+"\n" {
			t.Fatal("running app probe failed", test, status, body)
		}
		if status, body := serve("HEAD", test.path); status != 200 || body != "" {
			t.Fatal("HEAD probe wrote a body", test.path, status)
		}
	}
	failing = true
	time.Sleep(150 * time.Millisecond) // The cached answer expires.
	if status, body := serve("GET", "/ready"); status != 503 || strings.Contains(body, "credential") || strings.Contains(body, "database") {
		t.Fatal("public readiness leaked dependency detail", status, body)
	}
	failing = false
	if err := gate.Set(true); err != nil {
		t.Fatal(err)
	}
	if status, _ := serve("GET", "/ready"); status != 503 || runtime.Snapshot().Observations.Mode != maintenance.Paused {
		t.Fatal("paused application gate did not fail readiness")
	}
	if status, _ := serve("GET", "/up"); status != 200 {
		t.Fatal("maintenance changed liveness")
	}
	if _, err := foundryhttp.NewRouter(diagnostics.PublicProbe(runtime, "probes.status", "/status", diagnostics.Status)); err == nil {
		t.Fatal("public probe exposed an authenticated endpoint")
	}
	if err := app.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if status, body := serve("GET", "/up"); status != 503 || body != `{"status":"down"}`+"\n" {
		t.Fatal("stopped app reported live", status, body)
	}
}

// A flood of public readiness requests shares one dependency check; lifecycle
// and maintenance changes are still reported at once.
func TestPublicReadinessSharesOneCachedCheck(t *testing.T) {
	var checks atomic.Int32
	probes, err := health.NewRegistry(health.DefaultConfig(), health.Probe{ID: "storage", Check: func(ctx context.Context) error {
		checks.Add(1)
		select {
		case <-time.After(50 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer probes.Close(context.Background())
	gate := &maintenance.Gate{}
	app, err := foundation.NewBuilder(foundation.WithMaintenance(gate)).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	config := diagnostics.DefaultConfig()
	runtime, err := diagnostics.New(app, probes, config)
	if err != nil {
		t.Fatal(err)
	}
	router, err := foundryhttp.NewRouter(diagnostics.PublicProbe(runtime, "probes.ready", "/ready", diagnostics.Readiness, diagnostics.ReadinessCache(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	var requests sync.WaitGroup
	var ready atomic.Int32
	for range 64 {
		requests.Go(func() {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest("GET", "/ready", nil))
			if response.Code == 200 {
				ready.Add(1)
			}
		})
	}
	requests.Wait()
	if checks.Load() != 1 || ready.Load() != 64 {
		t.Fatal("public readiness did not share one check", checks.Load(), ready.Load())
	}
	if err := gate.Set(true); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", "/ready", nil))
	if response.Code != 503 || checks.Load() != 1 {
		t.Fatal("a pause was not reported at once without dependency I/O", response.Code, checks.Load())
	}
	if _, err := foundryhttp.NewRouter(diagnostics.PublicProbe(runtime, "probes.bad", "/bad", diagnostics.Readiness, diagnostics.ReadinessCache(time.Hour))); err == nil {
		t.Fatal("an unbounded readiness cache was accepted")
	}
}

// docs/guides/production-diagnostics.md: "It reads lifecycle and maintenance state
// live and caches only the dependency result from one check". A pause that overlaps a
// healthy dependency check must not be cached as a dependency failure after the resume.
func TestPublicReadinessPauseDuringCheckIsNotCachedAfterResume(t *testing.T) {
	var checks atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	probes, err := health.NewRegistry(health.DefaultConfig(), health.Probe{ID: "storage", Check: func(ctx context.Context) error {
		if checks.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer probes.Close(context.Background())
	gate := &maintenance.Gate{}
	app, err := foundation.NewBuilder(foundation.WithMaintenance(gate)).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	runtime, err := diagnostics.New(app, probes, diagnostics.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	router, err := foundryhttp.NewRouter(diagnostics.PublicProbe(runtime, "probes.ready", "/ready", diagnostics.Readiness, diagnostics.ReadinessCache(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan int, 1)
	go func() {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", "/ready", nil))
		first <- response.Code
	}()
	<-started
	if err := gate.Set(true); err != nil {
		t.Fatal(err)
	}
	close(release)
	if code := <-first; code != 503 {
		t.Fatal("a request during a pause was ready", code)
	}
	if err := gate.Set(false); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest("GET", "/ready", nil))
	if response.Code != 200 {
		t.Fatal("a pause that overlapped a healthy check kept readiness at 503 after resume", response.Code, checks.Load())
	}
	if checks.Load() != 1 {
		t.Fatal("resuming discarded a healthy dependency result", checks.Load())
	}
}

// PublicProbe: public readiness reuses one dependency check for its TTL, "so a
// flood of unauthenticated requests cannot multiply dependency I/O". A request that
// cancels while the probe runs must not let the next request start another check
// within that TTL.
func TestPublicReadinessCancelledFirstRequestStillSharesTheCheckWithinTTL(t *testing.T) {
	var checks atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	probes, err := health.NewRegistry(health.DefaultConfig(), health.Probe{ID: "storage", Check: func(ctx context.Context) error {
		if checks.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer probes.Close(context.Background())
	app, err := foundation.NewBuilder().Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	runtime, err := diagnostics.New(app, probes, diagnostics.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	router, err := foundryhttp.NewRouter(diagnostics.PublicProbe(runtime, "probes.ready", "/ready", diagnostics.Readiness, diagnostics.ReadinessCache(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ready", nil).WithContext(ctx))
	}()
	<-started
	cancel()
	<-done
	close(release)
	for range 2 {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest("GET", "/ready", nil))
		if got := checks.Load(); got != 1 || response.Code != 200 {
			t.Fatal("readiness did not reuse the successful check after request cancellation", got, response.Code)
		}
	}
}

func TestPublicReadinessCancelsProbeWhenShutdownBegins(t *testing.T) {
	probes := foundation.NewKey[*health.Registry]("readiness")
	status := foundation.NewKey[*diagnostics.Runtime]("diagnostics")
	started := make(chan struct{})
	app, err := foundation.NewBuilder(foundation.WithShutdownTimeout(250*time.Millisecond)).Register(
		health.Module("readiness", probes, health.DefaultConfig(), nil, func(foundation.Resolver) ([]health.Probe, error) {
			return []health.Probe{{ID: "storage", Check: func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}}}, nil
		}),
		diagnostics.Module("diagnostics", status, probes, diagnostics.DefaultConfig(), []foundation.ProviderID{"readiness"}),
	).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown(context.Background())
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	runtime, err := foundation.Resolve(app.Services(), status)
	if err != nil {
		t.Fatal(err)
	}
	router, err := foundryhttp.NewRouter(diagnostics.PublicProbe(runtime, "probes.ready", "/ready", diagnostics.Readiness))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/ready", nil))
	}()
	<-started
	if err := app.Shutdown(t.Context()); err != nil {
		t.Fatal("shared readiness probe exhausted the shutdown budget", err)
	}
	<-done
}
