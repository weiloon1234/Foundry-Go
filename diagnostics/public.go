package diagnostics

import (
	"context"
	stdhttp "net/http"
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/foundation"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
)

// Public probe bodies deliberately omit lifecycle, maintenance and dependency
// detail; the authenticated Route serves those reports.
var (
	liveBody      = []byte(`{"status":"up"}` + "\n")
	downBody      = []byte(`{"status":"down"}` + "\n")
	readyBody     = []byte(`{"status":"ready"}` + "\n")
	unreadyBody   = []byte(`{"status":"unavailable"}` + "\n")
	probeEndpoint = map[Endpoint]bool{Liveness: true, Readiness: true}
)

// DefaultReadinessCache is how long a public readiness route reuses one
// dependency check.
const DefaultReadinessCache = time.Second

// PublicProbeOption adjusts a public probe route.
type PublicProbeOption func(*publicProbeOptions) error
type publicProbeOptions struct{ cache time.Duration }

// ReadinessCache sets how long public readiness reuses one dependency check,
// from 100ms to one minute.
func ReadinessCache(ttl time.Duration) PublicProbeOption {
	return func(o *publicProbeOptions) error {
		if ttl < 100*time.Millisecond || ttl > time.Minute {
			return safeerror.NewFault(fault.Invalid, "public readiness cache must be from 100ms to one minute")
		}
		o.cache = ttl
		return nil
	}
}

// PublicProbe registers an unauthenticated GET route for load balancers and
// orchestrators. Liveness reports only whether the application is still live and
// performs no dependency checks. Readiness reads lifecycle and maintenance state
// live and answers dependencies from the result of one check reused for
// ReadinessCache (DefaultReadinessCache): a single request refreshes it while
// others receive the previous answer (or wait for the first one), so a flood of
// unauthenticated requests cannot multiply dependency I/O. Responses are 200 or
// 503 without detail. Public probes never use the diagnostics operation slots.
func PublicProbe(runtime *Runtime, id foundryhttp.RouteID, path string, endpoint Endpoint, options ...PublicProbeOption) foundryhttp.RouteRegistration {
	if runtime == nil || runtime.slots == nil {
		return foundryhttp.InvalidRouteRegistration(safeerror.NewFault(fault.Invalid, "public probe requires an initialized runtime"))
	}
	if !probeEndpoint[endpoint] {
		return foundryhttp.InvalidRouteRegistration(safeerror.NewFault(fault.Invalid, "public probes serve only liveness or readiness"))
	}
	settings := publicProbeOptions{cache: DefaultReadinessCache}
	for _, option := range options {
		if option == nil {
			return foundryhttp.InvalidRouteRegistration(safeerror.NewFault(fault.Invalid, "nil public probe option"))
		}
		if err := option(&settings); err != nil {
			return foundryhttp.InvalidRouteRegistration(err)
		}
	}
	cache := &readinessCache{runtime: runtime, ttl: settings.cache}
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: id, Method: foundryhttp.GET, Access: foundryhttp.Public}, foundryhttp.StaticPath(path))
	return foundryhttp.HandleRaw(route, func(writer stdhttp.ResponseWriter, request *stdhttp.Request, _ foundryhttp.NoPath) {
		header := writer.Header()
		header.Set("Cache-Control", "no-store")
		header.Set("X-Content-Type-Options", "nosniff")
		status, body := stdhttp.StatusOK, liveBody
		if endpoint == Liveness {
			if !runtime.Liveness().Live {
				status, body = stdhttp.StatusServiceUnavailable, downBody
			}
		} else {
			body = readyBody
			if !cache.ready(request.Context()) {
				status, body = stdhttp.StatusServiceUnavailable, unreadyBody
			}
		}
		header.Set("Content-Type", "application/json")
		writer.WriteHeader(status)
		if request.Method != stdhttp.MethodHead {
			_, _ = writer.Write(body)
		}
	})
}

// readinessCache shares one dependency check among public requests. While it
// refreshes, other requests reuse the previous answer or wait for the first one.
type readinessCache struct {
	runtime *Runtime
	ttl     time.Duration
	mu      sync.Mutex
	value   bool
	checked time.Time
	flight  chan struct{}
}

func (c *readinessCache) ready(ctx context.Context) bool {
	// A stop delay, shutdown or pause is reported at once, without I/O.
	if !c.serving() {
		return false
	}
	lifetime := c.runtime.readinessLifetime()
	return lifetime.Err() == nil && c.dependenciesReady(ctx, lifetime) && c.serving() && lifetime.Err() == nil
}

func (c *readinessCache) serving() bool {
	state, _, gate := c.runtime.source()
	return state == foundation.Running && gate.Mode() == maintenance.Serving
}

func (c *readinessCache) dependenciesReady(ctx, lifetime context.Context) bool {
	for waited := false; ; waited = true {
		c.mu.Lock()
		flight := c.flight
		if !c.checked.IsZero() && (time.Since(c.checked) < c.ttl || flight != nil && !waited) {
			value := c.value
			c.mu.Unlock()
			return value
		}
		if flight == nil {
			flight = make(chan struct{})
			c.flight = flight
			go c.refresh(lifetime, flight)
		}
		c.mu.Unlock()
		select {
		case <-flight:
			// A skipped refresh leaves the previous result expired. Check live
			// admission before starting or joining another refresh.
			if !c.serving() || ctx.Err() != nil || lifetime.Err() != nil {
				return false
			}
		case <-ctx.Done():
			return false
		case <-lifetime.Done():
			return false
		}
	}
}

func (c *readinessCache) refresh(ctx context.Context, flight chan struct{}) {
	// Refresh admission rechecks lifecycle and maintenance after scheduling.
	report, checked, err := c.runtime.checkReadiness(ctx)
	c.mu.Lock()
	if checked && ctx.Err() == nil {
		c.value, c.checked = err == nil && report.Dependencies.Ready, time.Now()
	}
	c.flight = nil
	close(flight)
	c.mu.Unlock()
}
