package application_test

import (
	"context"
	"io"
	stdhttp "net/http"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/idempotency"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/internal/contractmeta"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
	"github.com/weiloon1234/Foundry-Go/ratelimit/memory"
	"github.com/weiloon1234/Foundry-Go/testkit"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

type EdgeFailure struct {
	Code http.ErrorCode `json:"code"`
}

func TestConfiguredStrictProxyAdmissionAndLimit(t *testing.T) {
	for _, sticky := range []bool{false, true} {
		name := "memory"
		if sticky {
			name = "sticky"
		}
		t.Run(name, func(t *testing.T) {
			s := settings()
			if sticky {
				primary := infrastructure.PostgreSQLSettingsFromConfig(pgtest.Config(t))
				db := infrastructure.DefaultConnectionSettings()
				db.ReadEnabled, db.StickyReadWindow, db.Primary, db.Read = true, time.Second, primary, primary
				s.Services.Database.Connections = infrastructure.DatabaseConnections{"default": db}
			}
			s.Maintenance.Allow = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
			proxy := http.TrustedProxy(http.TrustedProxyConfig{Proxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, Headers: []http.ProxyHeader{http.XForwardedForHeader()}})
			backend, err := memory.New(16, testkit.NewClock(time.Unix(1600000000, 0)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = backend.Close() })
			store, err := ratelimit.NewStore(backend, ratelimit.DefaultConfig(keyspace.Namespace{Application: "edge", Environment: "test"}))
			if err != nil {
				t.Fatal(err)
			}
			limiter, err := ratelimit.Define("probes", keyspace.TextKeys[netip.Addr](), ratelimit.PerHour(1)).Bind(store)
			if err != nil {
				t.Fatal(err)
			}
			typ := reflect.TypeFor[EdgeFailure]()
			schema, err := contractmeta.Struct(typ, []reflect.Type{typ}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var sources []http.FailureSource
			for _, definition := range http.ErrorDefinitions() {
				sources = append(sources, definition.Code)
			}
			for _, code := range []idempotency.Code{idempotency.BadKey, idempotency.Capacity, idempotency.Unavailable, idempotency.Mismatch, idempotency.InProgress} {
				sources = append(sources, http.IdempotencySource(code))
			}
			policy := http.DefineErrorPolicy(http.DefineErrorShape(contract.DefineJSON[EdgeFailure](schema)), http.MapFailures(http.Unavailable, sources[0], sources[1:]...))
			routes := func(application.Services) ([]http.RouteRegistration, error) {
				route := http.DefineRoute(http.RouteSpec{ID: "probe", Method: http.GET, Access: http.Public}, http.StaticPath("/probe"))
				e := http.DefineEndpoint(route, http.EmptyQuery(), http.EmptyBody(), http.EmptyResponse(204), http.Within(http.DefineScope("/api", "api").WithErrorPolicy(policy).WithNoStore()), http.Use(http.RateLimitByIP(limiter)))
				return []http.RouteRegistration{e.Handle(func(ctx context.Context, _ http.Input[http.NoPath, http.NoQuery, http.NoBody]) (http.NoContent, error) {
					if scoped := database.StickyReads(ctx) == ctx; scoped != sticky {
						t.Error("sticky read scope", scoped)
					}
					if !s.Maintenance.Allow[0].Contains(http.ClientIP(ctx)) {
						t.Error("dispatch lost forwarded IP", http.ClientIP(ctx))
					}
					return http.NoContent{}, nil
				})}, nil
			}
			app, err := application.New(s, quiet()).Use(proxy).HTTP(routes).Build(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stop(t, app) })
			router, err := foundation.Resolve(app.Services(), application.RouterKey)
			if err != nil || len(router.Endpoints()) != 1 {
				t.Fatal("configured router", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- app.Run(ctx, foundation.HTTP) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			ready, release := context.WithTimeout(t.Context(), 5*time.Second)
			defer release()
			address, err := app.HTTPReady(ready)
			if err != nil {
				t.Fatal(err)
			}
			if err := app.Maintenance().Set(true); err != nil {
				t.Fatal(err)
			}
			client := &stdhttp.Client{Timeout: 3 * time.Second}
			for _, probe := range []struct {
				ip     string
				status int
				body   string
			}{
				{"198.51.100.1", 503, `{"code":"unavailable"}`},
				{"192.0.2.1", 204, ""},
				{"192.0.2.1", 429, `{"code":"unavailable"}`},
				{"192.0.2.2", 204, ""},
			} {
				req, err := stdhttp.NewRequestWithContext(t.Context(), "GET", "http://"+address+"/api/probe", nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("X-Forwarded-For", probe.ip)
				req.Header.Set("Accept", "text/html")
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(res.Body)
				_ = res.Body.Close()
				if err != nil || res.StatusCode != probe.status || string(data) != probe.body || res.Header.Get("Cache-Control") != "no-store" || res.StatusCode >= 400 && res.Header.Get("Content-Type") != "application/json" {
					t.Fatalf("%s: status %d, headers %v, body %q, read %v", probe.ip, res.StatusCode, res.Header, data, err)
				}
			}
		})
	}
}
