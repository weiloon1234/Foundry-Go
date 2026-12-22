// Package observability owns bounded operation observations and pluggable error
// reporting shared by framework kernels. It starts no independent HTTP server.
package observability

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/maintenance"
	"github.com/weiloon1234/Foundry-Go/tracing"
)

// Kind identifies an observed operation category.
type Kind string

const (
	// HTTP is a request served by the HTTP server, named "request". It is the one kind whose Result can carry a Status.
	HTTP Kind = "http"
	// OutboundHTTP is one call of a named HTTP client, including its retries.
	OutboundHTTP Kind = "outbound_http"
	// Job is one execution of a reserved job, named after the job.
	Job Kind = "job"
	// Schedule is the execution of one scheduled occurrence, named by its schedule ID.
	Schedule Kind = "schedule"
	// Socket is one WebSocket connection, named "connection", for its whole lifetime. An upgrade that a hub refuses at a
	// connection limit or during the handshake is recorded too, as Rejected.
	Socket Kind = "socket"
	// SocketMessage is one decoded client operation on a socket, named by its channel ID or "unknown".
	SocketMessage Kind = "socket_message"
	// CLI is one command invocation, named by the command with ':' replaced by '.'.
	CLI Kind = "cli"
	// Provider is the boot of one service provider, named by its ID.
	Provider Kind = "provider"
	// Kernel is the construction or the run of a kernel; construction is named with a ".construct" suffix.
	Kernel Kind = "kernel"
	// Resource is a managed task or the cleanup of an owned resource.
	Resource Kind = "resource"
)

// Name identifies a declared observed operation.
type Name string

// Operation pairs an observed operation kind with its declared name.
type Operation struct {
	// Kind must be one of the declared Kind constants.
	Kind Kind `json:"kind"`
	// Name is a fixed lowercase identifier of letters, digits, '.', '_' and '-' that starts with a letter or digit, at
	// most 128 bytes. It is a metric label, so never put URLs, IDs or payload values in it.
	Name Name `json:"name"`
}

// Validate checks the operation kind and bounded semantic name.
func (o Operation) Validate() error {
	switch o.Kind {
	case HTTP, OutboundHTTP, Job, Schedule, Socket, SocketMessage, CLI, Provider, Kernel, Resource:
	default:
		return safeerror.NewFault(fault.Invalid, "invalid observed operation kind")
	}
	if len(o.Name) > 128 || !identifier.Semantic(string(o.Name)) {
		return safeerror.NewFault(fault.Invalid, "observed operation requires a bounded declared name")
	}
	return nil
}

// Outcome identifies an observed operation result category.
type Outcome string

const (
	// Succeeded means the work returned no error; for an HTTP request, a status below 400.
	Succeeded Outcome = "succeeded"
	// Failed means an error of no more specific outcome, or an HTTP status of 500 or above. It is sent to reporters.
	Failed Outcome = "failed"
	// Rejected means the work was refused, for example with an HTTP 4xx status or a maintenance or draining error. It
	// is not a failure.
	Rejected Outcome = "rejected"
	// Cancelled means the work ended with context.Canceled. It is not a failure.
	Cancelled Outcome = "cancelled"
	// TimedOut means the work ended with context.DeadlineExceeded. It counts as a failure and is sent to reporters.
	TimedOut Outcome = "timed_out"
	// Panicked means a contained panic or Goexit. It counts as a failure and is sent to reporters.
	Panicked Outcome = "panicked"
)

// Result contains operational metadata only. Status is an optional HTTP status;
// zero Outcome derives success/rejection/failure from it. Never put error text,
// URLs, payloads or user identifiers into an operation's declared metric name.
type Result struct {
	// Outcome may be left empty to derive it from Status: Failed from 500, Rejected from 400, otherwise Succeeded.
	Outcome Outcome `json:"outcome"`
	// Status is the HTTP status, 100 to 599, or zero. A nonzero Status on another kind makes the result invalid, and
	// the span is then counted as dropped instead of recorded.
	Status int `json:"status,omitempty"`
}

// Normalized validates a result and derives an omitted outcome from status.
// Transport observers use the same classification as the shared recorder.
func (r Result) Normalized(kind Kind) (Result, error) { return r.normalize(kind) }

func (r Result) normalize(kind Kind) (Result, error) {
	if r.Status != 0 && (kind != HTTP || r.Status < 100 || r.Status > 599) {
		return Result{}, safeerror.NewFault(fault.Invalid, "invalid observation status")
	}
	if r.Outcome == "" {
		r.Outcome = Succeeded
		if r.Status >= 500 {
			r.Outcome = Failed
		} else if r.Status >= 400 {
			r.Outcome = Rejected
		}
	}
	switch r.Outcome {
	case Succeeded, Failed, Rejected, Cancelled, TimedOut, Panicked:
		return r, nil
	default:
		return Result{}, safeerror.NewFault(fault.Invalid, "invalid observation outcome")
	}
}

// Entry is a bounded, payload-free operation record. Correlation IDs belong in
// recent observations and reports, never metric labels. Vendor tracestate is
// deliberately absent; raw request paths, IPs, identities and error chains are
// not retained by the recorder.
type Entry struct {
	// Operation is the kind and declared name of the observed work.
	Operation Operation `json:"operation"`
	// Result is how the work ended, with Outcome always filled in.
	Result Result `json:"result"`
	// Started is the UTC time the span started.
	Started time.Time `json:"started"`
	// Duration is the elapsed time from the start to the end of the span; JSON carries it in nanoseconds.
	Duration time.Duration `json:"duration_ns"`
	// TraceID identifies the trace that this span belongs to; spans of one operation chain share it.
	TraceID tracing.TraceID `json:"trace_id"`
	// SpanID identifies this span within its trace.
	SpanID tracing.SpanID `json:"span_id"`
	// ParentID is the span ID of the trace context the span started under; it is zero for a root span.
	ParentID tracing.SpanID `json:"parent_id"`
	// RequestID is the request attribution of the starting context; it is empty when the context carries none.
	RequestID attribution.RequestID `json:"request_id,omitempty"`
	// Route is the declared route of a matched HTTP request; it is zero for other operations and unmatched requests.
	Route attribution.Route `json:"route,omitzero"`
}

// ErrorReport describes one failed operation. Diagnostic is a redacted summary
// (type names, framework fault notes and attributes, contained-panic frames);
// it never contains error text, payloads or credentials.
type ErrorReport struct {
	// Entry is the record of the operation, whose outcome is Failed, TimedOut or Panicked.
	Entry Entry `json:"entry"`
	// Diagnostic is the summary given to Span.EndWithDiagnostic or EndWithRoute; it is zero when the span ended without
	// one.
	Diagnostic fault.Diagnostic `json:"diagnostic,omitzero"`
}

// Reporter receives owned metadata in a bounded worker. It must honor context
// cancellation and return only after its work ends. Recorder shutdown retains
// ownership of callbacks that ignore the deadline. Panics/Goexit are isolated.
type Reporter func(context.Context, ErrorReport) error

// TraceExporter receives sampled completed spans without payloads or vendor
// state. Exporters use their own bounded queue so trace traffic cannot evict
// error reports. Each callback must own its I/O until it returns.
type TraceExporter func(context.Context, Entry) error

// TraceBatchExporter receives up to Config.TraceBatchSize sampled spans that
// were already queued together, in queue order. A trace worker never waits to
// fill a batch, so light traffic exports promptly in small batches. The slice
// is owned by the callback. One failed call counts one export failure.
type TraceBatchExporter func(context.Context, []Entry) error

// DefaultTraceBatchSize bounds one TraceBatchExporter call when unset.
const DefaultTraceBatchSize = 64

// Config configures recorder budgets, sampling, exporters, and the maintenance gate.
type Config struct {
	// MaxSeries is the most metric series (operation, outcome and status), 1 to 4,096. Observations of further series
	// still count in the totals and raise DroppedSeries.
	MaxSeries int
	// MaxRecent is the most completed entries kept for Snapshot.Recent, 0 to 4,096; zero keeps none.
	MaxRecent int
	// MaxActive is the most unfinished spans, 1 to 1,048,576. While that many are open, Start fails with
	// fault.Conflict.
	MaxActive int
	// ErrorQueue is the most error reports waiting for a worker, 1 to 4,096. A full queue drops the report.
	ErrorQueue int
	// ReporterConcurrency is the number of report workers, 1 to 16. Above 1, reporters must be safe for concurrent use.
	ReporterConcurrency int
	// ReporterTimeout is the context deadline of each reporter call: above zero, at most one minute.
	ReporterTimeout time.Duration
	// SampleTraces enables local trace sampling. TraceSampleRatio then selects
	// the sampled fraction of traces, deterministically by trace ID; zero
	// selects 1 (every trace). Disable sampling with SampleTraces=false.
	SampleTraces bool
	// TraceSampleRatio is the sampled fraction of traces, from 0 to 1; 0 means every trace. A value outside that range
	// is refused, and SampleTraces=false overrides it.
	TraceSampleRatio float64
	// TraceExporters each receive every sampled span, one per call. Nil entries are refused, and both exporter slices
	// together hold at most 16.
	TraceExporters []TraceExporter
	// TraceBatchExporters each receive every sampled span, in batches of at most TraceBatchSize. Nil entries are
	// refused.
	TraceBatchExporters []TraceBatchExporter
	// TraceBatchSize bounds one batch exporter call; zero selects 64.
	TraceBatchSize int
	// TraceQueue is the most sampled spans waiting for export, 1 to 4,096. A full queue drops the span.
	TraceQueue int
	// TraceConcurrency is the number of export workers, 1 to 16. Above 1, exporters must be safe for concurrent use.
	TraceConcurrency int
	// TraceTimeout is the context deadline of each exporter call: above zero, at most one minute.
	TraceTimeout time.Duration
	// Maintenance is the admission gate the recorder reports and drains when it closes; nil gives it a gate of its own.
	Maintenance *maintenance.Gate
}

// DefaultConfig returns default metric, error reporting, and trace collection budgets.
func DefaultConfig() Config {
	return Config{MaxSeries: 512, MaxRecent: 128, MaxActive: 65536, ErrorQueue: 128, ReporterConcurrency: 2, ReporterTimeout: 3 * time.Second, SampleTraces: true, TraceSampleRatio: 1, TraceBatchSize: DefaultTraceBatchSize, TraceQueue: 512, TraceConcurrency: 2, TraceTimeout: 3 * time.Second}
}

// Validate checks observability budgets, sampling ratio, and exporter declarations.
func (c Config) Validate() error {
	if c.MaxSeries < 1 || c.MaxSeries > 4096 || c.MaxRecent < 0 || c.MaxRecent > 4096 || c.MaxActive < 1 || c.MaxActive > 1<<20 || c.ErrorQueue < 1 || c.ErrorQueue > 4096 || c.ReporterConcurrency < 1 || c.ReporterConcurrency > 16 || c.ReporterTimeout <= 0 || c.ReporterTimeout > time.Minute {
		return safeerror.NewFault(fault.Invalid, "invalid observability resource bounds")
	}
	if c.TraceQueue < 1 || c.TraceQueue > 4096 || c.TraceConcurrency < 1 || c.TraceConcurrency > 16 || c.TraceTimeout <= 0 || c.TraceTimeout > time.Minute || len(c.TraceExporters)+len(c.TraceBatchExporters) > 16 || c.TraceBatchSize < 0 || c.TraceBatchSize > 512 {
		return safeerror.NewFault(fault.Invalid, "invalid trace export resource bounds")
	}
	if !(c.TraceSampleRatio >= 0 && c.TraceSampleRatio <= 1) {
		return safeerror.NewFault(fault.Invalid, "trace sampling ratio must be between 0 and 1")
	}
	for _, exporter := range c.TraceExporters {
		if exporter == nil {
			return safeerror.NewFault(fault.Invalid, "trace exporter cannot be nil")
		}
	}
	for _, exporter := range c.TraceBatchExporters {
		if exporter == nil {
			return safeerror.NewFault(fault.Invalid, "trace batch exporter cannot be nil")
		}
	}
	return nil
}

// sampler resolves the local sampling policy. Zero ratio selects every trace.
func (c Config) sampler() tracing.Sampler {
	ratio := c.TraceSampleRatio
	if !c.SampleTraces {
		ratio = 0
	} else if ratio == 0 {
		ratio = 1
	}
	sampler, _ := tracing.RatioSampler(ratio)
	return sampler
}

func (c Config) batchSize() int {
	if c.TraceBatchSize == 0 {
		return DefaultTraceBatchSize
	}
	return c.TraceBatchSize
}
