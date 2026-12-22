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
	TimeZone    temporal.ZoneName
	Services    infrastructure.Settings
	HTTP        HTTPSettings
	Worker      WorkerSettings
	Scheduler   SchedulerSettings
	Realtime    RealtimeServerSettings
	Features    FeatureSettings
	Image       ImageSettings
	Log         LogSettings
	Maintenance MaintenanceSettings
	// Encryption is the application key ring (active key plus retained
	// previous keys) used for MFA factors and encrypted cookies.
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
	Uploads           http.UploadSettings
	StatementDetector StatementDetectorSettings
	// FailureText adds error text to local request failure logs; off by default.
	FailureText     FailureTextSettings
	Enabled         bool
	Server          http.ServerConfig
	SecurityHeaders bool
	// CSPAllowlist supplies opt-in hosts for http.ApplyCSPAllowlist. It does not
	// install a policy; applications retain their explicit CSP middleware.
	CSPAllowlist http.CSPAllowlist
	Probes       ProbeSettings
}

// ImageSettings configures the image processing engine.
type ImageSettings struct {
	Enabled bool
	Config  imaging.Config
}

// DefaultSettings returns the default application configuration.
func DefaultSettings() Settings {
	server := http.DefaultServerConfig()
	server.AccessLog = true
	return Settings{TimeZone: temporal.UTC, Services: infrastructure.DefaultSettings(), Worker: DefaultWorkerSettings(), Scheduler: DefaultSchedulerSettings(), Realtime: DefaultRealtimeServerSettings(), Features: DefaultFeatureSettings(), HTTP: HTTPSettings{StatementDetector: StatementDetectorSettings{Limits: database.DefaultStatementDetectorConfig()}, Enabled: true, Server: server, SecurityHeaders: true, Probes: DefaultProbeSettings()}, Image: ImageSettings{Config: imaging.DefaultConfig()}, Log: DefaultLogSettings(), Maintenance: DefaultMaintenanceSettings(), ShutdownTimeout: foundation.DefaultShutdownTimeout}
}
