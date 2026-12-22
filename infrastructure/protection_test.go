package infrastructure_test

import (
	"context"
	"crypto/rand"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/auth/lockout"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/ratelimit"
	"github.com/weiloon1234/Foundry-Go/testkit"
	redistest "github.com/weiloon1234/Foundry-Go/testkit/redis"
)

var protectedRequests = ratelimit.Define("protected-requests", keyspace.StringKeys[string](), ratelimit.PerMinute(2))

// A day-long window cannot turn over between two applications in one test.
var protectedDaily = ratelimit.Define("protected-daily", keyspace.StringKeys[string](), ratelimit.Limit{Requests: 2, Window: 24 * time.Hour})

var protectedFactors = lockout.Define("protected-factors", keyspace.StringKeys[string](), lockout.Policy{MaxFailures: 2, Window: time.Minute, LockFor: time.Minute})

func memoryProtectionSettings() infrastructure.Settings {
	s := infrastructure.DefaultSettings()
	s.RateLimits = infrastructure.ProtectionSettings{Driver: infrastructure.MemoryProtection, Capacity: 8}
	s.Lockouts = infrastructure.ProtectionSettings{Driver: infrastructure.MemoryProtection, Capacity: 8}
	return s
}

func protectionStores(t *testing.T, app *foundation.App) (ratelimit.Limiter[string], lockout.Throttle[string]) {
	t.Helper()
	s := services(t, app)
	limits, err := s.RateLimits()
	if err != nil {
		t.Fatal(err)
	}
	failures, err := s.Lockouts()
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := protectedRequests.Bind(limits)
	if err != nil {
		t.Fatal(err)
	}
	throttle, err := protectedFactors.Bind(failures)
	if err != nil {
		t.Fatal(err)
	}
	return limiter, throttle
}

func wrongFactor(context.Context) (bool, error) { return false, nil }

func TestMemoryProtectionUsesApplicationClockAndClosesAfterItsUsers(t *testing.T) {
	source := testkit.NewClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	plan, err := infrastructure.Configure(memoryProtectionSettings(), infrastructure.WithClock(source))
	if err != nil {
		t.Fatal(err)
	}
	var flushed bool
	domain := foundation.Module{Name: "domain", Requires: []foundation.ProviderID{infrastructure.Provider}, OnBoot: func(_ context.Context, r *foundation.Runtime) error {
		s, err := foundation.Resolve(r.Services(), infrastructure.ServicesKey)
		if err != nil {
			return err
		}
		limits, err := s.RateLimits()
		if err != nil {
			return err
		}
		limiter, err := protectedRequests.Bind(limits)
		if err != nil {
			return err
		}
		return r.OnShutdown("flush", func(ctx context.Context) error {
			flushed = true
			_, err := limiter.Take(ctx, "shutdown", 1)
			return err
		})
	}}
	app := built(t, plan, domain)
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	limiter, throttle := protectionStores(t, app)
	for range 2 {
		if decision, err := limiter.Take(t.Context(), "member", 1); err != nil || !decision.Allowed {
			t.Fatal(decision, err)
		}
	}
	if decision, err := limiter.Take(t.Context(), "member", 1); err != nil || decision.Allowed {
		t.Fatal(decision, err)
	}
	if ok, err := throttle.Run(t.Context(), "member", wrongFactor); ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := throttle.Run(t.Context(), "member", wrongFactor); ok || !errors.Is(err, lockout.Locked) {
		t.Fatal(ok, err)
	}
	// Only the application clock moves: both authorities must follow it.
	source.Advance(3 * time.Minute)
	if decision, err := limiter.Take(t.Context(), "member", 1); err != nil || !decision.Allowed {
		t.Fatal(decision, err)
	}
	if ok, err := throttle.Run(t.Context(), "member", func(context.Context) (bool, error) { return true, nil }); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := app.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !flushed {
		t.Fatal("dependent cleanup did not run")
	}
	if _, err := limiter.Take(context.Background(), "member", 1); !errors.Is(err, fault.Closed) {
		t.Fatal("rate limit authority stayed open", err)
	}
	if _, err := throttle.Run(context.Background(), "member", wrongFactor); !errors.Is(err, fault.Closed) {
		t.Fatal("lockout authority stayed open", err)
	}
}

func TestMemoryProtectionIsOwnedByEachApplication(t *testing.T) {
	plan, err := infrastructure.Configure(memoryProtectionSettings())
	if err != nil {
		t.Fatal(err)
	}
	started := func() ratelimit.Limiter[string] {
		app := built(t, plan)
		if err := app.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		limiter, _ := protectionStores(t, app)
		return limiter
	}
	first, second := started(), started()
	if decision, err := first.Take(t.Context(), "member", 2); err != nil || !decision.Allowed {
		t.Fatal(decision, err)
	}
	if decision, err := second.Take(t.Context(), "member", 2); err != nil || !decision.Allowed {
		t.Fatal("applications share a memory authority", decision, err)
	}
}

func TestDisabledProtectionNamesTheSettingsKey(t *testing.T) {
	fields := infrastructure.SettingsConfigKeys()
	for _, driver := range []infrastructure.ProtectionDriver{"", infrastructure.NoProtection} {
		s := infrastructure.DefaultSettings()
		s.RateLimits.Driver, s.Lockouts.Driver = driver, driver
		plan, err := infrastructure.Configure(s)
		if err != nil {
			t.Fatal(err)
		}
		resolved := services(t, built(t, plan))
		if _, err := resolved.RateLimits(); !errors.Is(err, fault.Missing) || !strings.Contains(err.Error(), fields.RateLimits.Driver.Name()) {
			t.Fatal(err)
		}
		if _, err := resolved.Lockouts(); !errors.Is(err, fault.Missing) || !strings.Contains(err.Error(), fields.Lockouts.Driver.Name()) {
			t.Fatal(err)
		}
	}
	var absent *infrastructure.Services
	if _, err := absent.RateLimits(); !errors.Is(err, fault.Missing) {
		t.Fatal(err)
	}
	if _, err := absent.Lockouts(); !errors.Is(err, fault.Missing) {
		t.Fatal(err)
	}
}

func TestProtectionSettingsRefuseBeforeIO(t *testing.T) {
	fields := infrastructure.SettingsConfigKeys()
	blocks := []struct {
		key                          string
		driver, connection, capacity string
		set                          func(*infrastructure.Settings, infrastructure.ProtectionSettings)
	}{
		{"rate_limits", fields.RateLimits.Driver.Name(), fields.RateLimits.Connection.Name(), fields.RateLimits.Capacity.Name(), func(s *infrastructure.Settings, v infrastructure.ProtectionSettings) { s.RateLimits = v }},
		{"lockouts", fields.Lockouts.Driver.Name(), fields.Lockouts.Connection.Name(), fields.Lockouts.Capacity.Name(), func(s *infrastructure.Settings, v infrastructure.ProtectionSettings) { s.Lockouts = v }},
	}
	for _, block := range blocks {
		for name, test := range map[string]struct {
			settings infrastructure.ProtectionSettings
			key      string
		}{
			"unknown driver":             {infrastructure.ProtectionSettings{Driver: "file"}, block.driver},
			"memory without capacity":    {infrastructure.ProtectionSettings{Driver: infrastructure.MemoryProtection}, block.capacity},
			"negative capacity":          {infrastructure.ProtectionSettings{Driver: infrastructure.MemoryProtection, Capacity: -1}, block.capacity},
			"connection with memory":     {infrastructure.ProtectionSettings{Driver: infrastructure.MemoryProtection, Capacity: 1, Connection: "default"}, block.connection},
			"unknown connection":         {infrastructure.ProtectionSettings{Driver: infrastructure.RedisProtection, Connection: "absent"}, block.connection},
			"unconfigured default Redis": {infrastructure.ProtectionSettings{Driver: infrastructure.RedisProtection}, block.connection},
		} {
			t.Run(block.key+"/"+name, func(t *testing.T) {
				s := infrastructure.DefaultSettings()
				if name != "unconfigured default Redis" {
					s.Redis.Connections = infrastructure.RedisConnections{"default": offlineRedis()}
				}
				block.set(&s, test.settings)
				if _, err := infrastructure.Configure(s); err == nil || !strings.Contains(err.Error(), test.key) {
					t.Fatal(err)
				}
			})
		}
	}
}

// A deployment switches a memory default to Redis by the driver alone.
func TestRedisProtectionIgnoresTheMemoryCapacity(t *testing.T) {
	s := infrastructure.DefaultSettings()
	s.Redis.Connections = infrastructure.RedisConnections{"default": offlineRedis()}
	s.RateLimits = infrastructure.ProtectionSettings{Driver: infrastructure.RedisProtection, Capacity: 8}
	s.Lockouts = s.RateLimits
	if _, err := infrastructure.Configure(s); err != nil {
		t.Fatal(err)
	}
}

func offlineRedis() infrastructure.RedisConnectionSettings {
	c := infrastructure.DefaultRedisConnectionSettings()
	c.Host = "redis.invalid"
	return c
}

var (
	applicationLimits   = foundation.NewKey[*ratelimit.Store]("app.limits")
	applicationFailures = foundation.NewKey[*lockout.Store]("app.failures")
)

// Moving from declared application stores to the settings blocks must keep the
// same physical keys, so live counters and lockouts survive.
func TestConfiguredRedisProtectionKeepsDeclaredStoreKeys(t *testing.T) {
	for _, connection := range []string{"default", "protection"} {
		s := infrastructure.DefaultSettings()
		s.Redis.Connections = infrastructure.RedisConnections{"default": offlineRedis(), "protection": offlineRedis()}
		selected := s.Redis.Default
		if connection == "protection" {
			selected = "protection"
		}
		declared, err := infrastructure.Configure(s, infrastructure.WithRedisStores(
			infrastructure.RedisRateLimitStore(applicationLimits, selected, ratelimit.DefaultConfig(keyspace.Namespace{})),
			infrastructure.RedisLockoutStore(applicationFailures, selected, lockout.DefaultConfig(keyspace.Namespace{})),
		))
		if err != nil {
			t.Fatal(err)
		}
		block := infrastructure.ProtectionSettings{Driver: infrastructure.RedisProtection}
		if connection == "protection" {
			block.Connection = "protection"
		}
		s.RateLimits, s.Lockouts = block, block
		configured, err := infrastructure.Configure(s)
		if err != nil {
			t.Fatal(err)
		}
		inventory := configured.RedisKeys()
		if len(inventory) != 1 || len(inventory[0].Keys) != 2 || !reflect.DeepEqual(inventory, declared.RedisKeys()) {
			t.Fatal(connection, inventory, declared.RedisKeys())
		}
	}
	plan, err := infrastructure.Configure(memoryProtectionSettings())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.RedisKeys()) != 0 {
		t.Fatal("memory protection appeared in the Redis inventory")
	}
}

// Counters written through declared stores are read by the configured ones.
func TestConfiguredRedisProtectionContinuesDeclaredStoreState(t *testing.T) {
	s := infrastructure.DefaultSettings()
	s.Namespace.Application = "protect-" + rand.Text()
	s.Redis.Connections = infrastructure.RedisConnections{"default": infrastructure.RedisSettingsFromConfig(redistest.Config(t))}
	declared, err := infrastructure.Configure(s, infrastructure.WithRedisStores(
		infrastructure.RedisRateLimitStore(applicationLimits, "", ratelimit.DefaultConfig(keyspace.Namespace{})),
		infrastructure.RedisLockoutStore(applicationFailures, "", lockout.DefaultConfig(keyspace.Namespace{})),
	))
	if err != nil {
		t.Fatal(err)
	}
	redistest.Cleanup(t, declared.RedisKeys())
	before := built(t, declared)
	if err := before.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	limits, err := foundation.Resolve(before.Services(), applicationLimits)
	if err != nil {
		t.Fatal(err)
	}
	failures, err := foundation.Resolve(before.Services(), applicationFailures)
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := protectedDaily.Bind(limits)
	if err != nil {
		t.Fatal(err)
	}
	throttle, err := protectedFactors.Bind(failures)
	if err != nil {
		t.Fatal(err)
	}
	if decision, err := limiter.Take(t.Context(), "member", 2); err != nil || !decision.Allowed {
		t.Fatal(decision, err)
	}
	for range 2 {
		_, _ = throttle.Run(t.Context(), "member", wrongFactor)
	}

	block := infrastructure.ProtectionSettings{Driver: infrastructure.RedisProtection}
	s.RateLimits, s.Lockouts = block, block
	configured, err := infrastructure.Configure(s)
	if err != nil {
		t.Fatal(err)
	}
	after := built(t, configured)
	if err := after.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, configuredThrottle := protectionStores(t, after)
	configuredLimits, err := services(t, after).RateLimits()
	if err != nil {
		t.Fatal(err)
	}
	configuredDaily, err := protectedDaily.Bind(configuredLimits)
	if err != nil {
		t.Fatal(err)
	}
	if decision, err := configuredDaily.Peek(t.Context(), "member", 1); err != nil || decision.Allowed {
		t.Fatal(decision, err)
	}
	if ok, err := configuredThrottle.Run(t.Context(), "member", func(context.Context) (bool, error) { return true, nil }); ok || !errors.Is(err, lockout.Locked) {
		t.Fatal(ok, err)
	}
}
