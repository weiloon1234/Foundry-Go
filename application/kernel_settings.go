package application

import (
	"cmp"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	"github.com/weiloon1234/Foundry-Go/internal/namedservice"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqlname"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/schedule"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

// WorkerSettings configures the worker connection, runtime, and archive.
type WorkerSettings struct {
	// Enabled registers the job worker, which consumes when the process runs foundation.Worker.
	Enabled bool
	// Connection is the job connection of this worker and of the failed-job archive; empty selects
	// services.jobs.default.
	Connection jobs.ConnectionName
	// Config tunes the worker: a zero Namespace takes the connection's (another one is refused), empty Queues
	// its default queue. DrainTimeout plus OperationTimeout must fit in ShutdownTimeout minus StopDelay.
	Config jobs.WorkerConfig
	// Archive keeps terminally failed jobs in PostgreSQL; off by default.
	Archive JobArchiveSettings
	// StatementDetector warns about repeated statements in one job attempt; off by default.
	StatementDetector StatementDetectorSettings
}

// JobArchiveSettings enable the durable failed-job archive (jobs/archive):
// the worker writes each confirmed terminal failure to Database/Schema, which
// must have archive.Migrations applied.
type JobArchiveSettings struct {
	// Enabled registers the store behind Services.JobArchive, its migrations and the failure sink of
	// worker.connection.
	Enabled bool
	// Database is the connection of the archive table; empty selects the default connection.
	Database database.ConnectionName
	// Schema is the PostgreSQL schema of the archive table; empty selects public.
	Schema string
}

// prepareJobArchive selects the archive's default database and schema and
// checks them before any resource is acquired, so registration and
// App.Migrations agree on one target.
func prepareJobArchive(s Settings) (JobArchiveSettings, error) {
	a := s.Worker.Archive
	if a.Database == "" {
		a.Database = s.Services.Database.Default
	}
	if a.Schema == "" {
		a.Schema = "public"
	}
	if !a.Enabled {
		return a, nil
	}
	if _, ok := s.Services.Database.Connections[a.Database]; !ok {
		return a, namedservice.Unknown("worker.archive.database", a.Database, "services.database.connections")
	}
	if !sqlname.Valid(a.Schema) {
		return a, safeerror.NewFault(fault.Invalid, "job archive requires a valid PostgreSQL schema")
	}
	return a, nil
}

// DefaultWorkerSettings returns default worker settings with an archive in the public schema.
func DefaultWorkerSettings() WorkerSettings {
	return WorkerSettings{Config: jobs.DefaultWorkerConfig(keyspace.Namespace{}), Archive: JobArchiveSettings{Schema: "public"}, StatementDetector: StatementDetectorSettings{Limits: database.DefaultStatementDetectorConfig()}}
}

// SchedulerSettings configures scheduler concurrency, timing, and retained history.
type SchedulerSettings struct {
	// Enabled registers the scheduler, which runs under foundation.Scheduler. It requires
	// services.coordination, and Builder.Schedules declarations require it.
	Enabled bool
	// Group names the leader election: replicas that share the coordination store and Group elect one leader
	// (default "default").
	Group schedule.Group
	// Concurrency is how many scheduled runs execute at once in this process, 1 to 4096 (default 16).
	Concurrency int
	// MaxHistory is how many run records the scheduler keeps in memory, 1 to 65536 (default 1024).
	MaxHistory int
	// MaxPerTick is the most runs one tick starts or skips, 1 to 4096 (default 256).
	MaxPerTick int
	// PollInterval is how often the leader looks for due runs: above zero, at most 1 minute (default 100
	// milliseconds).
	PollInterval time.Duration
	// LeadershipTTL is the leadership lease duration, renewed while held: 10 milliseconds to 24 hours
	// (default 30 seconds).
	LeadershipTTL time.Duration
	// Grace is how late a schedule without catch-up may still start before the run is skipped, 0 to 24 hours
	// (default 1 second).
	Grace time.Duration
	// CapacityWait is how long a due run waits for a free slot before it is skipped, 0 to 1 hour (default 5
	// seconds).
	CapacityWait time.Duration
	// DrainTimeout is how long shutdown lets running tasks finish before canceling them, 0 to 1 hour (default
	// 5 seconds). It must be shorter than ShutdownTimeout minus StopDelay. A catch-up run still waiting for
	// its overlap lease is canceled when the drain starts.
	DrainTimeout time.Duration
	// StatementDetector warns about repeated statements in one scheduled run; off by default.
	StatementDetector StatementDetectorSettings
}

// DefaultSchedulerSettings returns scheduler defaults for the default group.
func DefaultSchedulerSettings() SchedulerSettings {
	c := schedule.DefaultConfig("default")
	return SchedulerSettings{Group: c.Group, Concurrency: c.Concurrency, MaxHistory: c.MaxHistory, MaxPerTick: c.MaxPerTick, PollInterval: c.PollInterval, LeadershipTTL: c.LeadershipTTL, Grace: c.Grace, CapacityWait: c.CapacityWait, DrainTimeout: c.DrainTimeout, StatementDetector: StatementDetectorSettings{Limits: database.DefaultStatementDetectorConfig()}}
}
func (s SchedulerSettings) runtime(source clock.Clock) schedule.Config {
	return schedule.Config{Group: s.Group, Clock: source, Concurrency: s.Concurrency, MaxHistory: s.MaxHistory, MaxPerTick: s.MaxPerTick, PollInterval: s.PollInterval, LeadershipTTL: s.LeadershipTTL, Grace: s.Grace, CapacityWait: s.CapacityWait, DrainTimeout: s.DrainTimeout}
}

// RealtimeServerSettings configures the realtime hub, listener, and publisher mode.
type RealtimeServerSettings struct {
	// Enabled runs the hub in this process from the Builder.Realtime declarations. Without Shared it has its
	// own listener under foundation.WebSocket.
	Enabled bool
	// Shared serves upgrades at Path on the application HTTP listener instead
	// of a dedicated listener and WebSocket kernel; running foundation.HTTP then
	// serves both. HTTP request/connection limits must accommodate sockets.
	Shared bool
	// Publisher constructs a managed cross-process publisher for processes
	// that run no hub, such as workers. It requires a cluster connection and
	// the same channel declarations as the socket servers.
	Publisher bool
	// Connection names the realtime connection of the hub or publisher; empty selects
	// services.realtime.default.
	Connection websocket.ConnectionName
	// Config holds the hub's limits and timeouts, also used by a publisher; Build validates it when either is
	// enabled.
	Config websocket.Config
	// HTTP configures the dedicated listener; Shared and Publisher ignore it. Its default address equals
	// HTTP.Server's, so change one when a process serves both.
	HTTP http.ServerConfig
	// Path is the upgrade route, a canonical static path (default "/ws").
	Path string
}

// RealtimeConnection returns the settings of the connection that the hub or the
// publisher of this process uses: the one that realtime.connection names, or
// services.realtime.default when that is empty. It reports false when no
// connection has the name; Build fails then if either is enabled.
// Example: connection, ok := settings.RealtimeConnection().
func (s Settings) RealtimeConnection() (infrastructure.RealtimeConnectionSettings, bool) {
	connection, exists := s.Services.Realtime.Connections[s.realtimeConnectionName()]
	return connection, exists
}

func (s Settings) realtimeConnectionName() websocket.ConnectionName {
	return cmp.Or(s.Realtime.Connection, s.Services.Realtime.Default)
}

// DefaultRealtimeServerSettings returns default realtime hub and HTTP listener settings.
func DefaultRealtimeServerSettings() RealtimeServerSettings {
	server := websocket.DefaultServerConfig()
	return RealtimeServerSettings{Config: websocket.DefaultConfig(), HTTP: server.HTTP, Path: server.Path}
}
