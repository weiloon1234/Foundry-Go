package application

import (
	"github.com/weiloon1234/Foundry-Go/attachments"
	"github.com/weiloon1234/Foundry-Go/audit"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/datatable"
	"github.com/weiloon1234/Foundry-Go/events"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/health"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/notifications"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
	"github.com/weiloon1234/Foundry-Go/telemetry"
	"time"
)

// StoreSettings addresses one existing PostgreSQL authority. Runtime callbacks
// and application time are supplied by the owning application, not deployment files.
type StoreSettings struct {
	// Enabled turns on the feature that holds this block (extensions or notifications) and its migrations.
	Enabled bool
	// Database is the connection that holds the feature's tables; empty selects the default connection.
	Database database.ConnectionName
	// Schema is the PostgreSQL schema of those tables (default public); an empty or invalid name is refused.
	Schema string
	// MaxActive caps concurrent store operations, 1 to 1024 (default 64 for extensions, 128 for
	// notifications).
	MaxActive int
	// Timeout bounds one store operation: above zero, at most 10 minutes (default 1 minute).
	Timeout time.Duration
}

// DefaultExtensionSettings returns default extension store settings.
func DefaultExtensionSettings() StoreSettings {
	c := extensions.DefaultConfig()
	return StoreSettings{Schema: c.Schema, MaxActive: c.MaxActive, Timeout: c.Timeout}
}

// DefaultNotificationSettings returns default notification store settings.
func DefaultNotificationSettings() StoreSettings {
	c := notifications.DefaultConfig()
	return StoreSettings{Schema: c.Schema, MaxActive: c.MaxActive, Timeout: c.Timeout}
}

// EventsSettings configure the event bus. QueuedListeners delivers listeners
// declared with ListenQueued (or events.Listener.Queued) as jobs on
// ListenerConnection (empty selects the default job connection) and
// ListenerQueue (empty uses "default"); a worker must consume that queue.
type EventsSettings struct {
	// Enabled builds the bus behind Services.Events; Builder.Events declarations require it. Off by default.
	Enabled bool
	// Config limits concurrent dispatch work and the depth of nested dispatch; both must be positive
	// (defaults 256 and 32).
	Config events.Config
	// QueuedListeners registers the delivery job that application.ListenQueued listeners need.
	QueuedListeners bool
	// ListenerConnection is the job connection of the delivery jobs; empty selects the default job connection.
	// Build reads it only when QueuedListeners is on and refuses a name that is not configured.
	ListenerConnection jobs.ConnectionName
	// ListenerQueue receives delivery jobs under jobs.DefaultPolicy; empty uses "default". A worker with empty
	// worker.config.queues consumes only the connection's default queue.
	ListenerQueue jobs.Queue
}

// AuditSettings configures the audit recorder and its database schema.
type AuditSettings struct {
	// Enabled registers the recorder (Services.Audit), the bound scope (Services.AuditScope) and the audit
	// migrations.
	Enabled bool
	// Database is the connection that holds the history; empty selects the default connection.
	Database database.ConnectionName
	// Schema is the PostgreSQL schema of the history table (default public); an empty or invalid name is
	// refused.
	Schema string
	// Config sets the audit area, the retention in days (zero keeps everything) and the per-value byte limit.
	Config audit.Config
}

// TelemetrySettings selects persisted process telemetry. Disabled telemetry
// creates no collector, reporter, observer, polling task or runnable migration.
// Empty Database selects the default connection; empty Schema selects its
// primary schema, or public for an unscoped connection. Empty Kernels selects
// HTTP, worker and scheduler. Alert thresholds remain explicit in Config.
type TelemetrySettings struct {
	// Enabled turns on persisted telemetry. It requires observability to be enabled.
	Enabled bool
	// Database names the database connection that stores telemetry. Empty selects the default connection.
	Database database.ConnectionName
	// Schema is the schema that holds the telemetry tables. Empty selects the connection's primary schema,
	// or public when that has none.
	Schema string
	// Kernels lists the kernels whose processes run the telemetry engine; empty selects HTTP, worker and
	// scheduler. Each must be a known kernel kind, listed once.
	Kernels []foundation.KernelKind `config:",json"`
	// Collector configures the in-memory collector; it is validated at assembly.
	Collector telemetry.CollectorConfig
	// Config configures the engine's timing, retention, alerts and read limits; it is validated at
	// assembly.
	Config telemetry.Config
}

// AttachmentSettings configures the attachment feature.
type AttachmentSettings struct {
	// Enabled builds the manager behind Services.Attachments. It requires features.extensions and at least
	// one storage disk.
	Enabled bool
	// Config bounds the manager's concurrency, timeouts and cleanup delays; enabled http.uploads replaces its
	// MaxLargeActive.
	Config attachments.Config
}

// ReportSettings configures the datatable report feature and its database connection.
type ReportSettings struct {
	// Enabled builds the datatable manager behind Services.Reports.
	Enabled bool
	// Database is the connection report queries run on; empty selects the default connection.
	Database database.ConnectionName
	// Config bounds pages and exports. An empty TimeZone takes the application's time zone.
	Config datatable.Config
}

// HealthSettings select readiness probes. ConfiguredConnections probes every
// database and Redis connection, plus the realtime hub when realtime is enabled.
// ConfiguredStorage stats a probe key on every disk; ConfiguredMail checks that
// every mailer still admits submissions (no transport round trip).
type HealthSettings struct {
	// Enabled builds the readiness registry behind Services.Health; declared readiness probes require it.
	Enabled bool
	// Config bounds the number of probes, their concurrency and their deadlines.
	Config health.Config
	// ConfiguredConnections is on by default. Its probe IDs are database.<name>.primary, redis.<name>,
	// database.<name>.read (only with a read pool) and realtime (only with realtime.enabled).
	ConfiguredConnections bool
	// ConfiguredStorage adds one storage.<disk> probe for each disk; off by default.
	ConfiguredStorage bool
	// ConfiguredMail adds one mail.<name> probe for each mailer; off by default.
	ConfiguredMail bool
}

// LocaleSettings configures supported locales and their default identifier.
type LocaleSettings struct {
	// Enabled builds the catalog behind Services.Locales and adds http.Locale to the HTTP middleware unless
	// it is there.
	Enabled bool
	// Default is the catalog's fallback locale (default "en"); it must be listed in Locales.
	Default i18n.LocaleID
	// Locales lists the supported locales, 1 to 64 without repeats (default "en").
	Locales []i18n.LocaleID `config:",json"`
}

// OutboxSettings configures the shared publisher. Kernels selects which running
// kernels also run the publisher; empty runs it under every kernel. Prefer the
// worker and/or scheduler kernels so CLI commands and HTTP replicas do not poll.
type OutboxSettings struct {
	// Enabled registers the outbox publisher and its migrations; the publisher fields are validated only when it is true.
	Enabled bool
	// Database is the database connection that holds the outbox table.
	Database database.ConnectionName
	// Schema is the schema of the outbox table within Database; the default is public.
	Schema string
	// Jobs maps a job connection (the key, which must be configured under services.jobs.connections) to the outbox destination (the value) that carries that connection's jobs. At most 128 entries; each destination must be a semantic name.
	Jobs map[jobs.ConnectionName]outbox.Destination `config:",json"`
	// Events maps each declared EventOutbox destination (the key) to the durable job
	// connection (the value) that delivers it; the reverse direction of Jobs. Empty connection selects the
	// default job connection. Every connection used here, explicit or default, must be a Redis job connection. Each destination needs an
	// EventOutbox declaration and each declaration needs an entry here; at most 128 entries.
	// Each connection uses its default queue and jobs.DefaultPolicy for the framework event delivery job.
	Events map[outbox.Destination]jobs.ConnectionName `config:",json"`
	// Kernels lists kernel kinds, such as foundation.Worker, each at most once; empty publishes under every
	// kernel. With a list, a process running only unlisted kernels enqueues but never publishes.
	Kernels []foundation.KernelKind `config:",json"`
	// MaxAttempts is the number of publication attempts per row before the publisher gives up on it; from 1 to 1,000,000, default 1000.
	MaxAttempts uint32
	// RetryDelay is the wait after a row's first failed attempt, doubling with each further one: above zero,
	// at most 24 hours (default 1 second).
	RetryDelay time.Duration
	// OperationTimeout is the time shared by the publications of one claimed batch: above zero, at most 1
	// hour (default 10 seconds).
	OperationTimeout time.Duration
	// PollInterval is the pause after no row was due or a publication failed: above zero, at most 1 minute
	// (default 100 milliseconds).
	PollInterval time.Duration
	// MaxRetryDelay caps the doubling retry delay: zero keeps RetryDelay, else RetryDelay to 24 hours
	// (default 5 minutes).
	MaxRetryDelay time.Duration
	// Jitter adds a random wait of up to the larger of this and a fifth of the retry delay; zero adds none,
	// at most 1 hour (default 1 second).
	Jitter time.Duration
	// MaxPollInterval caps the doubling pause of an idle publisher: zero keeps PollInterval, else
	// PollInterval to 1 minute (default 1 second).
	MaxPollInterval time.Duration
	// MaxInFlight bounds both the rows claimed per transaction and the concurrent publications; from 1 to 1024, default 16.
	MaxInFlight int
}

// DefaultOutboxSettings returns default outbox publisher settings in the public schema.
func DefaultOutboxSettings() OutboxSettings {
	c := publisher.DefaultConfig()
	return OutboxSettings{Schema: "public", MaxAttempts: c.MaxAttempts, RetryDelay: c.RetryDelay, OperationTimeout: c.OperationTimeout, PollInterval: c.PollInterval, MaxRetryDelay: c.MaxRetryDelay, Jitter: c.Jitter, MaxPollInterval: c.MaxPollInterval, MaxInFlight: c.MaxInFlight}
}
func (s OutboxSettings) runtime(source clock.Clock) publisher.Config {
	return publisher.Config{MaxAttempts: s.MaxAttempts, RetryDelay: s.RetryDelay, MaxRetryDelay: s.MaxRetryDelay, Jitter: s.Jitter, OperationTimeout: s.OperationTimeout, PollInterval: s.PollInterval, MaxPollInterval: s.MaxPollInterval, MaxInFlight: s.MaxInFlight, Clock: source}
}

// ExtensionCleanupSettings makes the cleanup of models with extension slots
// deleted through a database connection other than the extension store's
// crash-durable (features.extension_cleanup).
type ExtensionCleanupSettings struct {
	// Jobs names the job connection that runs the cleanup job. The deletion
	// enqueues it in its own transaction through the outbox, so it needs a
	// destination in features.outbox.jobs and a worker consuming the
	// connection's default queue. Empty keeps process-local after-commit cleanup.
	Jobs jobs.ConnectionName
}

// FeatureSettings groups configuration for application features.
type FeatureSettings struct {
	// Idempotency configures the store behind idempotent operations; off by default.
	Idempotency IdempotencySettings
	// Auth configures the authorization registry, the session, token and MFA stores and the guard defaults.
	Auth AuthSettings
	// Events configures the event bus and queued listeners; off by default.
	Events EventsSettings
	// Outbox configures the transactional outbox publisher; off by default.
	Outbox OutboxSettings
	// Audit configures audit history; off by default.
	Audit AuditSettings
	// Locales configures the locale catalog; off by default.
	Locales LocaleSettings
	// Extensions configures the store behind application settings, model metadata, translations and
	// attachments; off by default.
	Extensions StoreSettings
	// ExtensionCleanup chooses how extension data is cleaned up after a delete on another database
	// connection.
	ExtensionCleanup ExtensionCleanupSettings
	// Notifications configures the notification manager and its store; off by default.
	Notifications StoreSettings
	// Attachments configures model file attachments; off by default.
	Attachments AttachmentSettings
	// Reports configures datatable reports; off by default.
	Reports ReportSettings
	// Health configures the readiness registry and its built-in probes; off by default.
	Health HealthSettings
	// Observability configures metrics, traces and error reporting; off by default.
	Observability ObservabilitySettings
	// Telemetry configures persisted process telemetry; off by default, and its limits have no defaults.
	Telemetry TelemetrySettings
	// Maintenance schedules framework housekeeping (features.maintenance).
	Maintenance MaintenanceScheduleSettings
	// WebhookCapture configures prefixes declared with Builder.CaptureWebhooks.
	WebhookCapture WebhookCaptureSettings
	// OutboundCapture configures capture of every httpclient.Module call.
	OutboundCapture OutboundCaptureSettings
}

// DefaultFeatureSettings returns default settings for application features.
func DefaultFeatureSettings() FeatureSettings {
	return FeatureSettings{Idempotency: DefaultIdempotencySettings(), Auth: DefaultAuthSettings(), Events: EventsSettings{Config: events.DefaultConfig()}, Outbox: DefaultOutboxSettings(), Audit: AuditSettings{Schema: "public", Config: audit.DefaultConfig()}, Locales: LocaleSettings{Default: "en", Locales: []i18n.LocaleID{"en"}}, Extensions: DefaultExtensionSettings(), Notifications: DefaultNotificationSettings(), Attachments: AttachmentSettings{Config: attachments.DefaultConfig()}, Reports: ReportSettings{Config: datatable.DefaultConfig()}, Health: HealthSettings{Config: health.DefaultConfig(), ConfiguredConnections: true}, Observability: DefaultObservabilitySettings(), Maintenance: DefaultMaintenanceScheduleSettings(), WebhookCapture: DefaultWebhookCaptureSettings(), OutboundCapture: DefaultOutboundCaptureSettings()}
}
