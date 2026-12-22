package application

import (
	"log/slog"
	"slices"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/observability"
)

// ObservabilitySettings configures application metrics, error reporting, and trace collection.
type ObservabilitySettings struct {
	// Enabled builds the recorder behind Services.Observability, and the limits here are checked only then. A
	// recorder passed with WithObservability replaces it; ErrorLog and telemetry are then refused.
	Enabled bool
	// Maintenance starts this process with admission paused, even when Enabled is false; a state stored in
	// maintenance.store replaces it at the first successful read. Build refuses it beside WithObservability.
	Maintenance bool
	// MaxSeries caps distinct metric series, 1 to 4096 (default 512); observations of further series are
	// counted as dropped.
	MaxSeries int
	// MaxRecent is how many finished operations are kept for inspection, 0 to 4096 (default 128).
	MaxRecent int
	// MaxActive caps unfinished spans, 1 to 1048576 (default 65536); further spans are refused and counted as
	// dropped.
	MaxActive int
	// ErrorQueue holds error reports waiting for reporters, 1 to 4096 (default 128); a full queue drops the
	// report.
	ErrorQueue int
	// ReporterConcurrency is the number of report workers, 1 to 16 (default 2).
	ReporterConcurrency int
	// ReporterTimeout is the context deadline of one reporter call: above zero, at most 1 minute (default 3
	// seconds).
	ReporterTimeout time.Duration
	// SampleTraces turns local trace sampling on (default true); false samples no trace, whatever
	// TraceSampleRatio says.
	SampleTraces bool
	// TraceSampleRatio selects the sampled fraction of traces; zero means 1.
	TraceSampleRatio float64
	// TraceQueue holds spans waiting for trace exporters, 1 to 4096 (default 512). application.New declares
	// no exporter, so the Trace limits are checked but unused.
	TraceQueue int
	// TraceConcurrency is the number of export workers, 1 to 16 (default 2); it needs a trace exporter to
	// matter.
	TraceConcurrency int
	// TraceBatchSize caps the spans of one batch exporter call, up to 512 (zero selects 64); it needs a batch
	// exporter to matter.
	TraceBatchSize int
	// TraceTimeout is the context deadline of one exporter call: above zero, at most 1 minute (default 3
	// seconds).
	TraceTimeout time.Duration
	// ErrorLog configures the built-in reporter that logs failed operations; off by default.
	ErrorLog ErrorLogSettings
}

// ErrorLogSettings enables the built-in structured-log error reporter on the
// default logger. Window suppresses duplicate fingerprints (zero logs every
// report); DontReport filters skip matching fault codes or HTTP statuses.
type ErrorLogSettings struct {
	// Enabled logs failed operations to the default logger. It requires observability.enabled.
	Enabled bool
	// Window is how long repeats of one failure are suppressed, at most 24 hours (default 1 minute); zero logs
	// every report.
	Window time.Duration
	// MaxFingerprints caps the distinct failures remembered for suppression, 1 to 4096 (default 256); the
	// least recently logged is forgotten.
	MaxFingerprints int
	// DontReportFaults lists up to 64 fault codes; a report carrying any of them is not logged.
	DontReportFaults []fault.Code `config:",json"`
	// DontReportStatuses lists up to 64 HTTP statuses, each from 100 to 599, that are not logged.
	DontReportStatuses []int `config:",json"`
}

// DefaultErrorLogSettings returns default error log deduplication settings.
func DefaultErrorLogSettings() ErrorLogSettings {
	c := observability.DefaultLogReporterConfig()
	return ErrorLogSettings{Window: c.Window, MaxFingerprints: c.MaxFingerprints}
}

// DefaultObservabilitySettings returns default observability limits, trace settings, and error
// logging settings.
func DefaultObservabilitySettings() ObservabilitySettings {
	c := observability.DefaultConfig()
	return ObservabilitySettings{MaxSeries: c.MaxSeries, MaxRecent: c.MaxRecent, MaxActive: c.MaxActive, ErrorQueue: c.ErrorQueue, ReporterConcurrency: c.ReporterConcurrency, ReporterTimeout: c.ReporterTimeout, SampleTraces: c.SampleTraces, TraceSampleRatio: c.TraceSampleRatio, TraceQueue: c.TraceQueue, TraceConcurrency: c.TraceConcurrency, TraceBatchSize: c.TraceBatchSize, TraceTimeout: c.TraceTimeout, ErrorLog: DefaultErrorLogSettings()}
}
func (s ObservabilitySettings) runtime() observability.Config {
	return observability.Config{MaxSeries: s.MaxSeries, MaxRecent: s.MaxRecent, MaxActive: s.MaxActive, ErrorQueue: s.ErrorQueue, ReporterConcurrency: s.ReporterConcurrency, ReporterTimeout: s.ReporterTimeout, SampleTraces: s.SampleTraces, TraceSampleRatio: s.TraceSampleRatio, TraceQueue: s.TraceQueue, TraceConcurrency: s.TraceConcurrency, TraceBatchSize: s.TraceBatchSize, TraceTimeout: s.TraceTimeout}
}
func (s ErrorLogSettings) reporter(logger *slog.Logger) (observability.Reporter, error) {
	c := observability.DefaultLogReporterConfig()
	c.Window, c.MaxFingerprints = s.Window, s.MaxFingerprints
	c.DontReportFaults, c.DontReportStatuses = s.DontReportFaults, s.DontReportStatuses
	return observability.LogReporter(logger, c)
}

// prepareObservation shares the application's maintenance gate with a
// configured recorder. Maintenance itself does not require observability.
func prepareObservation(s ObservabilitySettings, options options, logger *slog.Logger, gate *maintenance.Gate) (*observability.Recorder, error) {
	if options.recorder != nil {
		if len(options.reporters) > 0 || s.ErrorLog.Enabled {
			return nil, safeerror.NewFault(fault.Invalid, "supplied observability cannot also declare reporters/exporters")
		}
		if s.Maintenance {
			return nil, safeerror.NewFault(fault.Invalid, "supplied recorder owns its maintenance policy")
		}
		return options.recorder, nil
	}
	if !s.Enabled {
		if len(options.reporters) > 0 || s.ErrorLog.Enabled {
			return nil, safeerror.NewFault(fault.Invalid, "observation declarations require observability enabled")
		}
		return nil, nil
	}
	c := s.runtime()
	c.Maintenance = gate
	reporters := options.reporters
	if s.ErrorLog.Enabled {
		reporter, err := s.ErrorLog.reporter(logger)
		if err != nil {
			return nil, err
		}
		reporters = append(slices.Clone(reporters), reporter)
	}
	return observability.New(c, reporters...)
}
