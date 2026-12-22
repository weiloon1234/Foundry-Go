package diagnostics

import (
	"encoding/json"
	stdhttp "net/http"

	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/observability"
)

// Endpoint identifies a diagnostics endpoint.
type Endpoint string

const (
	// Liveness answers 200 until the application is stopped and 503 afterwards. It runs no dependency checks and
	// does not read the maintenance mode. Route and PublicProbe serve it.
	Liveness Endpoint = "liveness"
	// Readiness answers 200 only while the application is running, is not in maintenance and every probe succeeds,
	// and 503 otherwise. Route returns the full ReadinessReport; PublicProbe returns only a status word.
	Readiness Endpoint = "readiness"
	// Status returns the lifecycle state and the recorder's observation snapshot as JSON, with status 200.
	// Only Route serves it.
	Status Endpoint = "status"
	// Metrics returns the recorder's metrics in the Prometheus text format. Only Route serves it.
	Metrics Endpoint = "metrics"
	// Profile serves runtime/pprof profiles. It additionally requires Config.Profiling. Query parameters: name
	// (heap by default, goroutine, allocs, block, mutex, threadcreate, cpu or trace), seconds (for cpu and trace,
	// see MaxProfileSeconds) and debug=1 (text form of a named profile).
	Profile Endpoint = "profile"
)

// Route requires a concrete authenticated GET route. Configure its permissions
// and scopes with normal auth APIs before binding. No implicit public route,
// credential bypass, configuration dump or listener is created. The profiler is
// available only through an explicitly bound Profile route with Profiling set.
func Route[M any](runtime *Runtime, route foundryhttp.AuthenticatedRoute[foundryhttp.NoPath, M], endpoint Endpoint) foundryhttp.RouteRegistration {
	if runtime == nil || runtime.slots == nil {
		return foundryhttp.InvalidRouteRegistration(safeerror.NewFault(fault.Invalid, "diagnostics requires an initialized runtime"))
	}
	if endpoint != Liveness && endpoint != Readiness && endpoint != Status && endpoint != Metrics && endpoint != Profile {
		return foundryhttp.InvalidRouteRegistration(safeerror.NewFault(fault.Invalid, "unknown diagnostics endpoint"))
	}
	if endpoint == Profile && !runtime.profiling {
		return foundryhttp.InvalidRouteRegistration(safeerror.NewFault(fault.Invalid, "diagnostics profiling is not enabled"))
	}
	description, err := foundryhttp.InspectAuthenticatedRoute(route)
	if err != nil {
		return foundryhttp.InvalidRouteRegistration(err)
	}
	if description.Method != foundryhttp.GET {
		return foundryhttp.InvalidRouteRegistration(safeerror.NewFault(fault.Invalid, "diagnostics requires a GET route"))
	}
	return foundryhttp.HandleAuthenticatedRaw(route, func(writer stdhttp.ResponseWriter, request *stdhttp.Request, _ M, _ foundryhttp.NoPath) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		select {
		case runtime.slots <- struct{}{}:
			defer func() { <-runtime.slots }()
		default:
			_ = foundryhttp.WriteError(writer, request, foundryhttp.Unavailable)
			return
		}
		if endpoint == Profile {
			runtime.serveProfile(writer, request)
			return
		}
		if endpoint == Metrics {
			writer.Header().Set("Content-Type", observability.PrometheusContentType)
			writer.WriteHeader(stdhttp.StatusOK)
			if request.Method != stdhttp.MethodHead {
				_, recorder, _ := runtime.source()
				_ = recorder.WritePrometheus(writer)
			}
			return
		}
		status := stdhttp.StatusOK
		var payload any
		switch endpoint {
		case Liveness:
			report := runtime.Liveness()
			payload = report
			if !report.Live {
				status = stdhttp.StatusServiceUnavailable
			}
		case Readiness:
			report, _ := runtime.Readiness(request.Context())
			payload = report
			if !report.Ready {
				status = stdhttp.StatusServiceUnavailable
			}
		case Status:
			payload = runtime.Snapshot()
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(status)
		if request.Method != stdhttp.MethodHead {
			_ = json.NewEncoder(writer).Encode(payload)
		}
	})
}
