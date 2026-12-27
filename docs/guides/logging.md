# Configured logging

Application logging is structured through Go's `slog`. The default is JSON on
stderr at INFO level. Select a file destination to get automatic rotation and
retention without a separate rotation service.

<a id="agent-entry"></a>
## Agent entry

- [Inspect and maintain owned log files](#recipe-log-file-controls)
- [Read the log files of another process](#recipe-other-process-logs)

## Record format

Each sink selects its encoding with `format`: `json` (the default, also when
empty) writes one JSON object per record; `text` writes one `key=value` line with
`slog`'s text handler, for reading a local terminal. Levels, attributes,
correlation and context fields, credential redaction and size bounds are the same.
Values that are not scalars are encoded as in the JSON format, so a text record
never shows a field the JSON record would omit.

```toml
[log.channels.default.sink]
format = 'text'
```

Set it on each leaf; stack and custom channels refuse it. Any other value fails
startup naming `log.channels.<name>.sink.format`.

To read the SQL a local application sends, see the
[development statement log](database-runtime.md#development-statement-log).

## File defaults

| Policy | Default |
| --- | --- |
| Size rollover | Before a write would exceed 20 MiB |
| Daily rollover | First write to a nonempty file on a later day in the sink timezone (default UTC) |
| Retention age | 14 days from archive creation |
| Retention count | 14 archives, plus the active file |
| New file permissions | `0600` |

Both retention limits apply, so a busy application may retain fewer than 14 days.
Existing active files are appended, never truncated. Their modification date is
used for daily rollover after restart. A record is never split across files; a
record larger than the configured size limit is rejected. Existing oversized
files roll over on the next accepted write.

Cleanup runs at startup, after each rollover, and after the first write once an
hour has passed since the last cleanup. Startup cleanup is synchronous; later
cleanups run in one worker owned by the sink, so record writes never scan the
directory. A cleanup requested while another is still pending replaces it with
the later time, so it removes everything expired by then. An idle/stopped
application does not run a cleanup timer. Archives use
the active basename followed by
`.foundry-<UTC timestamp>-<random suffix>.log`. Only regular files matching that
exact archive format for that basename are eligible for cleanup. Other files,
directories and symlinks are left alone. Age is measured from the archive name,
independent of later changes to its filesystem timestamp.

## Configuration

With configuration rooted at `application.Settings`:

```toml
time_zone = 'Asia/Kuala_Lumpur'

[log.channels.default.sink]
driver = 'file'
path = '/srv/example/logs/application.jsonl'
level = 'INFO'
# Optional per-channel override: time_zone = 'UTC'

# Optional: omitted/zero limits use the defaults above.
[log.channels.default.sink.rotation]
max_bytes = 20971520
max_files = 14
max_age = '336h'
```

Log timestamps and daily rollover inherit the [application timezone](application-timezone.md).
An explicit sink `time_zone` overrides both. Archive filenames stay UTC and
retention age remains an elapsed duration. Stacks inherit their leaf policies;
select timezone overrides on the individual sinks.

The same policy is `logging.RotationConfig` in Go. `DefaultRotationConfig()` returns
the explicit defaults. Generated `ChannelSettingsConfigKeys().Sink.Rotation`
provides typed overrides. Named channels load the same element schema from TOML
or the ordinary environment collection input; see [named configuration](named-services.md).
Each file leaf in a [logging stack](supporting-services.md#logging-and-ownership)
owns its policy. Streams/stacks reject file-only options.

Limits accept 1 byte–1 GiB, 1–1,000 archives and 1 second–365 days. Zero selects
the default, not unlimited retention. `rotation.disabled = true` explicitly
restores externally managed append-only behavior. A borrowed logger supplied
through `application.WithLogger` retains its owner's logging policy.

## Ownership and operations

Paths must be absolute and parents must already exist. Use an operator-controlled
local log directory with at most 10,000 entries. Built-in file rotation uses the
existing macOS/Linux file-lock support; network filesystems are unsupported.
Build performs no filesystem I/O. Startup owns a stable
`<filename>.foundry-rotation.lock` until shutdown closes the file. A second
rotation owner of that path fails startup; multiple instances should use separate
files or stdout/stderr collection. Do not delete the lock file or modify active
files/archives externally while the sink is running. Disable built-in rotation
when choosing an external rotation arrangement.

Writes and rollover are serialized per file leaf; cleanup runs beside them in the
sink's worker and stops before the file and lock close.

## Failure handling

- A failed cleanup (for example an unreadable directory or more than 10,000
  entries) is counted and retried after 1 minute, doubling up to 1 hour. Records
  keep being written. A cleanup failure at startup does not prevent startup.
- A failed rollover keeps appending to the current file, which may then exceed
  `max_bytes`, and retries with the same backoff. Only an active file that is
  missing and cannot be reopened makes a write fail.
- A destination write failure (disk full, closed descriptor, syslog error) is
  counted. File, stdout and syslog sinks rewrite that record to stderr when it is
  at most `logging.MaxFallbackBytes` (256 KiB), so container log collection still
  receives it; larger records are counted as dropped. Stderr sinks have no
  fallback. A record can therefore appear partially in the file and fully on
  stderr. Oversized records rejected by rotation follow the same fallback.
- The first failure of each kind per sink queues one fixed-text JSON notice for
  stderr with the sink driver, a redacted `diagnostic` (Go error types and
  framework fault notes) and the OS `errno` text. It never contains error
  messages, paths from errors, or record payloads.

Notices are best effort. Each sink sends them to stderr independently of record
delivery and file control. A full notice queue or stalled stderr can lose
notices. `Close` waits up to 100 ms for notice delivery, or until the application
shutdown deadline if it comes sooner.

The sink and handler still return the destination error; an asynchronous sink
returns only the queue admission error. Go's `slog.Logger` methods discard
handler errors, so read failure counts instead: `Sink.Stats()` returns
`logging.SinkStats` (`Driver`, `Records`, `Failures`, `Fallbacks`, `Dropped`,
`Queued`, `RotationFailures`, `PruneFailures`) and `ChannelSet.Stats()` returns
one `logging.ChannelStats` per owned leaf channel in name order. Stacks report
through their leaves and a borrowed default logger is not reported; a custom
handler channel reports records and failures (counted as dropped). Configured
applications with observability enabled export these counters as
`foundry_log_*{channel}` metrics (see [observability](observability.md)). A stack
offers every record to every enabled child even when one child fails.
This is application logging, not an audit ledger.

## Asynchronous sinks

Any file, stream or syslog sink can move destination writes to one owned writer:

```toml
[log.channels.default.sink.async]
enabled = true
queue = 1024          # pending records; zero selects 1,024 (maximum 65,536)
max_bytes = 4194304   # pending record bytes; zero selects 4 MiB (1 KiB-256 MiB)
```

Records are copied into the bounded queue. When either bound is full the newest
record is dropped and counted in `Dropped`. The handler returns `fault.Overloaded`
without waiting for the one-time stderr notice. A single record larger
than `max_bytes` is always dropped. The sink's writer delivers records in order.
`Close` drains accepted records.
Async options must be absent unless `enabled` is true,
and stacks cannot select them; configure each leaf.

## Syslog

On macOS/Linux (not Windows or Plan 9) `driver = 'syslog'` writes each record
(JSON, or text with `format = 'text'`) to syslog using Go's `log/syslog`. Record
levels map to `debug`, `info`, `warning` and `err` severities:

```toml
[log.channels.syslog.sink]
driver = 'syslog'
level = 'INFO'

[log.channels.syslog.sink.syslog]
network = 'udp'           # udp/tcp host:port, unix/unixgram absolute path,
address = '127.0.0.1:514' # or both empty for the local daemon
tag = 'orders-api'        # optional: letters, digits, '.', '_', '-' (max 48)
facility = 'local0'       # user (default), daemon or local0-local7
```

TCP and Unix socket startup fails if the daemon is unreachable. UDP is
connectionless, so startup can succeed with no receiver listening. `log/syslog`
reconnects once after a failed write. Later failures follow the fallback rules
above. File path and rotation options are rejected for syslog sinks.

## Custom handlers

These recipes need no application model; the transport and helper types they use are declared or described on this page.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `attribution`, `logging`.

The application has no custom-handler option. To keep channel level filtering and delivery counters, use
`logging.WithHandler` in direct `logging.PrepareChannels` assembly. Declare the
channel and its minimum level, and pass `nil` for the borrowed default logger:

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_logging.go#vendor-log-channel -->
```go
func prepareVendorChannels(handler slog.Handler) (*logging.ChannelSet, error) {
	settings := map[logging.ChannelName]logging.ChannelSettings{
		"vendor": {Sink: logging.SinkConfig{Driver: logging.Custom, Level: slog.LevelWarn}},
	}
	return logging.PrepareChannels("vendor", settings, nil,
		logging.WithHandler("vendor", handler))
}
```

The channel-set owner calls `Start` before use, obtains the logger through
`Channels().Default()`, reads delivery counters through `Stats()`, and calls
`Close` after all borrowers drain. The WARN minimum filters INFO even when the
handler accepts INFO. Direct `WithHandler` can also add an undeclared channel,
but that channel defaults to INFO; declare it to retain a configured level.

`application.WithLogger(slog.New(handler))` instead borrows that logger as the
application default. It bypasses the selected channel's wrapper, so the
configured minimum level does not apply and that channel has no delivery
counters in the application's channel set. An INFO-accepting handler emits INFO
even when the selected channel is configured at WARN. `WithLogger` does not add
a channel declaration. A borrowed logger for an undeclared default channel fails
preparation with `default log channel is not configured` until that channel is
declared.
Borrowing a logger also leaves its lifecycle with its owner.

A custom channel accepts only `level`, which is applied before the handler's own
`Enabled`. Binding a handler to a non-custom channel, a custom channel without a
handler, a nil handler or the same name twice fails during preparation. Custom channels can
be stack children. The handler is borrowed and never closed by the application,
and it receives records unchanged: wrap it with `logging.Correlate` to add the
correlation and context groups. Framework redaction applies only to the
framework's own JSON and text encoders, so a custom handler owns its own
redaction.

Default/named loggers are `services.Logger` and `services.Logs.Channel(name)`.
Use `InfoContext`/`ErrorContext` to retain request/trace correlation. Common
credential fields are redacted, including after rotation; arbitrary nested
objects still require explicit safe logging contracts. See
[observability](observability.md) for correlation and exporters.

## Request-scoped context fields

`logging.WithAttrs(ctx, attrs...)` returns a child context whose fields are added
to every record logged with it, under the reserved `context` group, next to the
`correlation` group (`request_id`, `trace_id`, `span_id`). The framework's JSON
and text loggers and `logging.Correlate` handlers add both groups; an unwrapped
custom or borrowed handler adds neither:

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_logging.go#tenant-log-identity -->
```go
type tenantLogIdentity struct{ ID string }
```

Inputs: `ctx context.Context`, `logger *slog.Logger`, `tenant tenantLogIdentity`.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_logging.go#logging-2 -->
```go
ctx = logging.WithAttrs(ctx, slog.String("tenant", string(tenant.ID)), slog.String("route", "orders.show"))
logger.InfoContext(ctx, "order loaded") // {"msg":"order loaded","context":{"tenant":"t1","route":"orders.show"}}
```

A later field replaces an earlier one with the same key. At most
`logging.MaxContextFields` (32) fields and one level of groups (16 members each)
are kept; keys are at most 64 bytes and strings are truncated to 1 KiB. Only
strings, integers, floats, booleans, durations and times are kept; `LogValuer`
values are resolved first, credential-like keys are redacted, and other values
(structs, maps, errors, models) are ignored so they cannot leak into every
record. `logging.AttrsFromContext(ctx)` returns an owned copy.

### Carrying correlation into jobs

Context values do not cross a queue. Snapshot them when dispatching and restore
them in the handler:

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_logging.go#invoice-log-identity -->
```go
// InvoiceID is the application invoice key carried by its job payload.
type InvoiceID string
```

Inputs: `ctx context.Context`, `logger *slog.Logger`, `id InvoiceID`.

<!-- compiled-source: tests/fixtures/consumer/tooling/guide_logging.go#logging-3 -->
```go
type SendInvoice struct {
	InvoiceID InvoiceID             `json:"invoice_id"`
	Request   attribution.RequestID `json:"request_id,omitempty"`
	Log       logging.ContextFields `json:"log,omitzero"`
}

payload := SendInvoice{InvoiceID: id, Request: attribution.FromContext(ctx).Request().ID, Log: logging.FieldsFromContext(ctx)}

// In the job handler:
ctx = payload.Log.Context(ctx)
logger.InfoContext(ctx, "sending invoice", slog.String("origin_request_id", string(payload.Request)))
```

`logging.ContextFields` is a bounded JSON object; decoding reapplies every limit
and redaction rule. If canonicalization exceeds the byte limit, decoding returns
`fault.Invalid`. Durations and times travel as text. Trace context has its own
explicit propagation form: `tracing.Context` marshals as `traceparent` JSON and
`tracing.WithContext` restores it. Only put correlation identifiers and safe
scalar labels in these fields, never credentials or personal data.

<a id="recipe-log-file-controls"></a>
## Authorized log file controls

Resolve `Services.LogFiles` at composition, then borrow an existing owner with
`FileSink(channel)`. Only rotating file leaves support this capability; stacks,
streams, custom/borrowed loggers and nonrotating files are unavailable. The
framework grants no HTTP authority: applications must authorize every read and
maintenance action, apply their confirmation policy before destructive actions,
and persist separate audit intent and outcome records. A `FileID` belongs to the
owner that listed it, so an operation that reaches another process, or the same
application after a restart, fails with a conflict. To read the file of another
process, use a [file reader](#recipe-other-process-logs).

<!-- compiled-source: tests/fixtures/consumer/developeroperations/operations.go#inspect-log-files -->
```go
func Inspect(ctx context.Context, services application.Services, channel logging.ChannelName) ([]logging.FileInfo, error) {
	owner, err := services.LogFiles.FileSink(channel)
	if err != nil {
		return nil, err
	}
	return owner.Files(ctx)
}
```

`TailLog` reads one chunk of a log file through its owning sink:

<!-- compiled-source: tests/fixtures/consumer/developeroperations/log_files.go#log-file-controls -->
```go
func TailLog(ctx context.Context, owner *logging.Sink, id logging.FileID) (logging.FileChunk, error) {
	return owner.ReadFile(ctx, logging.FileRead{ID: id, Offset: -1, Limit: 65536})
}

func RotateLog(ctx context.Context, owner *logging.Sink, id logging.FileID) error {
	return owner.RotateFile(ctx, id)
}

func ClearLog(ctx context.Context, owner *logging.Sink, id logging.FileID) error {
	return owner.ClearFile(ctx, id)
}

func DeleteLogArchive(ctx context.Context, owner *logging.Sink, id logging.FileID) error {
	return owner.DeleteArchive(ctx, id)
}
```

`Files(ctx)` returns basenames and opaque generation IDs. `ReadFile(ctx,
logging.FileRead{ID: id, Offset: -1, Limit: 65536})` tails at most the requested
bytes (maximum 1 MiB); ordinary nonnegative offsets continue a range. Chunks may
split lines, so render text safely and buffer only bounded incomplete records.
`RotateFile`, `ClearFile` and `DeleteArchive` require a listed ID. Clear truncates
the active descriptor and invalidates its generation; it never unlinks its name.
Only a closed archive can be deleted. IDs expire when the process restarts.

A page that reads the active file while it is rotated loses no record: `ReadFile`
still accepts the old ID and offset and reads the archive that the file became.
`chunk.File` then names that archive. Without `chunk.More` this file is complete:
list the files and go on with the next newer one at offset 0. `RotateFile`,
`ClearFile` and `DeleteArchive` refuse the old ID with `fault.Conflict`.

Controls stop admission and drain accepted async records before operating.
Pre-barrier cancellation makes no change and leaves the record queue available.
Once native I/O starts its actual outcome must be reconciled; a caller deadline
is not proof of rollback. Retention
can remove a listed archive before it is read. Absolute paths, arbitrary names,
symlinks and rotation locks are never accepted as control inputs. The owning
process alone controls its files; do not build a second writer or use external
unlink/copytruncate against a live sink.

<a id="recipe-other-process-logs"></a>
### Read the log files of another process

An operator page runs in the HTTP process, and the worker writes its own file.
`logging.OpenFileReader(path)` reads that file and its archives. It takes no lock
and has no function that rotates, clears or deletes, so it cannot disturb the
owner. `path` is the owner's `Sink.Path`:

<!-- compiled-source: tests/fixtures/consumer/developeroperations/log_files.go#other-process-log -->
```go
// TailProcessLog reads the end of the file that another process writes, such as
// /var/log/shop/default-worker.jsonl. The chunk is empty before its first start.
func TailProcessLog(ctx context.Context, path string) (logging.FileChunk, error) {
	reader, err := logging.OpenFileReader(path)
	if err != nil {
		return logging.FileChunk{}, err
	}
	defer reader.Close()
	files, err := reader.Files(ctx)
	if err != nil || len(files) == 0 {
		return logging.FileChunk{}, err
	}
	return reader.ReadFile(ctx, logging.FileRead{ID: files[0].ID, Offset: -1, Limit: 65536})
}
```

`Files` lists the active file first, then the archives from new to old. Unlike the
IDs of a `Sink`, these IDs are the same in every process and after a restart, so a
page can keep one between requests. After a rotation the old ID of the active file
still reads that file, which is an archive now. After a clear it fails with
`fault.Conflict`: list the files again. The process needs
read permission on the directory and the files. Never build `path` from request
input: let the application choose it from the processes that it knows.
