// Package application assembles configured Foundry services, domain declarations
// and runtime kernels without consumer-written infrastructure factories. Feature
// packages do not import it.
package application

import (
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/imaging"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/temporal"

	"time"
)

// Settings contains deployment values. Routes, models and callbacks stay Go declarations.
//
//foundry:config
type Settings struct {
	// TimeZone is the application time zone behind Services.Time, Services.Calendar and log timestamps; empty
	// means UTC.
	TimeZone temporal.ZoneName
	// Services declares the namespace and the infrastructure connections: databases, Redis, storage, caches,
	// mail, jobs and more.
	Services infrastructure.Settings
	// HTTP configures the HTTP kernel, enabled by default.
	HTTP HTTPSettings
	// Worker configures the job worker and the failed-job archive.
	Worker WorkerSettings
	// Scheduler configures the scheduler kernel.
	Scheduler SchedulerSettings
	// Realtime configures the WebSocket hub or the standalone publisher.
	Realtime RealtimeServerSettings
	// Features switches on authentication, events, the outbox, audit and the other framework features.
	Features FeatureSettings
	// Image configures the engine behind Services.Image.
	Image ImageSettings
	// Log declares the logging channels and statement logging.
	Log LogSettings
	// Maintenance configures the shared pause state and what stays reachable while paused.
	Maintenance MaintenanceSettings
	// Encryption is the application key ring (active key plus retained
	// previous keys) used for MFA factors, encrypted model fields and encrypted
	// cookies, including maintenance bypass cookies.
	Encryption EncryptionSettings
	// ShutdownTimeout is the whole shutdown budget: StopDelay, kernel drain
	// (such as the HTTP shutdown grace) and every cleanup share it.
	ShutdownTimeout time.Duration
	// StopDelay is a lame-duck period after a shutdown request: readiness
	// fails while listeners keep serving, then admission closes and kernels
	// drain. Zero disables it. It must leave room for kernel drain.
	StopDelay time.Duration
	// StartupTimeout bounds provider boot; zero leaves it unbounded.
	StartupTimeout time.Duration
}

// HTTPSettings configures the HTTP server, security headers, probes, statement
// detector and local failure text.
type HTTPSettings struct {
	// Uploads holds large upload values. When enabled, Build applies its attachment sublimit and local
	// staging limits; the application's routes take the rest.
	Uploads http.UploadSettings
	// StatementDetector warns about repeated statements within one request; off by default.
	StatementDetector StatementDetectorSettings
	// FailureText adds error text to the local failure logs of requests, jobs and scheduled runs; off by default.
	FailureText FailureTextSettings
	// Enabled builds the router and server (default true). When false, routes, fallbacks, SPAs, middleware,
	// observers and webhook captures fail Build.
	Enabled bool
	// Server configures the listener, timeouts and limits; it defaults to 127.0.0.1:8080 with the access log
	// on.
	Server http.ServerConfig
	// SecurityHeaders applies http.DefaultSecurityHeadersConfig outside the application's middleware (default
	// true).
	SecurityHeaders bool
	// CSPAllowlist supplies opt-in hosts for http.ApplyCSPAllowlist. It does not
	// install a policy; applications retain their explicit CSP middleware.
	CSPAllowlist http.CSPAllowlist
	// Probes mounts public liveness and readiness routes; both are off by default.
	Probes ProbeSettings
}

// ImageSettings configures the image processing engine.
type ImageSettings struct {
	// Enabled builds the engine; without it Services.Image fails with fault.Missing.
	Enabled bool
	// Config sets the codec backend, input limits, concurrency and timeout of the engine.
	Config imaging.Config
}

// DefaultSettings returns the default application configuration.
func DefaultSettings() Settings {
	server := http.DefaultServerConfig()
	server.AccessLog = true
	return Settings{TimeZone: temporal.UTC, Services: infrastructure.DefaultSettings(), Worker: DefaultWorkerSettings(), Scheduler: DefaultSchedulerSettings(), Realtime: DefaultRealtimeServerSettings(), Features: DefaultFeatureSettings(), HTTP: HTTPSettings{StatementDetector: StatementDetectorSettings{Limits: database.DefaultStatementDetectorConfig()}, Enabled: true, Server: server, SecurityHeaders: true, Probes: DefaultProbeSettings()}, Image: ImageSettings{Config: imaging.DefaultConfig()}, Log: DefaultLogSettings(), Maintenance: DefaultMaintenanceSettings(), ShutdownTimeout: foundation.DefaultShutdownTimeout}
}
