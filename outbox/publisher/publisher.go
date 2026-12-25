// Package publisher transfers shared outbox messages to durable authorities.
// One short transaction locks a batch of due rows with SKIP LOCKED across every
// route, publishes their stable identities with bounded concurrency, then records
// each outcome. A crash/unknown commit may publish again; destination
// deduplication retention must cover this recovery window.
package publisher

import (
	"context"
	"fmt"
	"log/slog"
	rand "math/rand/v2"

	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/admission"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errordiag"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/nilvalue"
	"github.com/weiloon1234/Foundry-Go/internal/outboxstore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/internal/sqloutcome"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/temporal"
)

// MessageID is the typed identifier of an outbox publication.
type MessageID = model.ID[Publication]

// Publication marks outbox publication identifiers.
type Publication struct{}

// Message is the explicit heterogeneous publication boundary. Feature adapters
// validate their own payload schema again. Default formatting omits private data.
type Message struct{ record outboxstore.Message }

// ID returns the publication identifier.
func (m Message) ID() MessageID { return model.IDFromBytes[Publication](m.record.ID.Bytes()) }

// Name returns the message name.
func (m Message) Name() string { return m.record.Name }

// Version returns the message version.
func (m Message) Version() uint32 { return m.record.Version }

// Destination returns the publication destination.
func (m Message) Destination() outbox.Destination { return m.record.Destination }

// PayloadJSON returns the stored payload's JSON text.
func (m Message) PayloadJSON() (string, error) { return m.record.Payload.Text() }

// Origin decodes the publication's attribution origin.
func (m Message) Origin() (attribution.Origin, error) { return m.record.Origin.Decode() }

// Format writes a fixed label without exposing publication data.
func (Message) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("outbox publication")) }

// Route must return nil only after durable acceptance, including an unchanged
// duplicate of this stable ID. It must honor cancellation and never log payloads.
// Failed attempts retain the row. No network operation is implicitly replayed.
type Route struct {
	// Kind is the producer family of the rows this route takes, "job" or "event".
	Kind string
	// Destination selects, with Kind, the rows this route takes. Two routes with the same pair are refused.
	Destination outbox.Destination
	// Publish delivers one message and is required. It can run concurrently, up to Config.MaxInFlight calls.
	// An error wrapping fault.Invalid fails the message for good, except the Redis job queue's own refusal;
	// that and other errors are retried until Config.MaxAttempts is spent.
	Publish func(context.Context, Message) error
}

// Config bounds publication. A failed attempt retries after RetryDelay doubled
// per attempt up to MaxRetryDelay (zero keeps a fixed RetryDelay), plus additive
// jitter in [0, max(Jitter, delay/5)] (zero Jitter disables it). The retry budget
// ends after MaxAttempts attempts: the defaults (1s doubling to 5 minutes, 1000
// attempts) keep retrying through roughly 83 hours of broker outage.
//
// These delays belong to one row. After a batch that failed as a whole, such as
// with an unavailable database, Run waits at most 5 seconds, or RetryDelay,
// PollInterval or MaxPollInterval when one of them is longer.
//
// MaxInFlight bounds both the rows claimed per transaction and concurrent
// publications. Idle polling starts at PollInterval and doubles up to
// MaxPollInterval (zero keeps a fixed interval). Logger receives redacted
// failure diagnostics; Module supplies the application logger when it is nil.
type Config struct {
	// MaxAttempts is the publication attempts per row before it becomes outbox.PublicationFailed;
	// 1 to 1,000,000, DefaultConfig uses 1000.
	MaxAttempts uint32
	// RetryDelay is the wait after the first failed attempt of a row, before jitter. It must be above zero
	// and at most 24 hours; DefaultConfig uses 1 second.
	RetryDelay time.Duration
	// MaxRetryDelay caps the doubling retry delay. Zero keeps RetryDelay fixed; otherwise it is from RetryDelay
	// to 24 hours. DefaultConfig uses 5 minutes.
	MaxRetryDelay time.Duration
	// Jitter adds a random extra retry wait of up to the larger of Jitter and a fifth of the delay.
	// Zero adds none; at most 1 hour. DefaultConfig uses 1 second.
	Jitter time.Duration
	// OperationTimeout is the time shared by the Route.Publish calls of one claimed batch. It must be above
	// zero and at most 1 hour; DefaultConfig uses 10 seconds.
	OperationTimeout time.Duration
	// PollInterval is Run's first wait after finding no due row, and its wait after a batch in which a publication
	// did not succeed. It must be above zero and at most 1 minute; DefaultConfig uses 100 milliseconds.
	PollInterval time.Duration
	// MaxPollInterval is the limit of the doubling idle wait. Zero keeps PollInterval; otherwise it is from
	// PollInterval to 1 minute. DefaultConfig uses 1 second.
	MaxPollInterval time.Duration
	// MaxInFlight is the rows claimed per transaction and the concurrent publications, 1 to 1024;
	// DefaultConfig uses 16.
	MaxInFlight int
	// Clock decides which rows are due and stamps publication and retry times. It is required;
	// DefaultConfig uses clock.System.
	Clock clock.Clock
	// Logger receives redacted publication and observer failures. When nil, Module uses the application logger
	// and a Publisher used directly logs nothing.
	Logger *slog.Logger
	// Observe receives actual delivery errors in process, after SQL commit. It
	// runs as an owned callback; its failure is logged and never stops Run. No
	// errors enter row payloads.
	Observe func(context.Context, Result) error
}

// DefaultConfig returns default publication retry, polling, concurrency, timeout, and clock
// settings.
func DefaultConfig() Config {
	return Config{MaxAttempts: 1000, RetryDelay: time.Second, MaxRetryDelay: 5 * time.Minute, Jitter: time.Second, OperationTimeout: 10 * time.Second, PollInterval: 100 * time.Millisecond, MaxPollInterval: time.Second, MaxInFlight: 16, Clock: clock.System{}}
}

// Validate checks retry, polling, concurrency, timeout, and clock configuration bounds.
func (c Config) Validate() error {
	if c.MaxAttempts == 0 || c.MaxAttempts > 1000000 || c.RetryDelay <= 0 || c.RetryDelay > 24*time.Hour || c.OperationTimeout <= 0 || c.OperationTimeout > time.Hour || c.PollInterval <= 0 || c.PollInterval > time.Minute || c.MaxInFlight < 1 || c.MaxInFlight > 1024 || nilvalue.Is(c.Clock) {
		return safeerror.NewFault(fault.Invalid, "invalid outbox publication bounds or clock")
	}
	if c.MaxRetryDelay < 0 || c.MaxRetryDelay > 24*time.Hour || c.MaxRetryDelay != 0 && c.MaxRetryDelay < c.RetryDelay || c.Jitter < 0 || c.Jitter > time.Hour || c.MaxPollInterval < 0 || c.MaxPollInterval > time.Minute || c.MaxPollInterval != 0 && c.MaxPollInterval < c.PollInterval {
		return safeerror.NewFault(fault.Invalid, "invalid outbox retry or polling bounds")
	}
	return nil
}

// retryDelay is the exponential, jittered wait after a failed attempt number.
func (c Config) retryDelay(attempts uint32) time.Duration {
	delay := c.RetryDelay
	ceiling := max(c.MaxRetryDelay, c.RetryDelay)
	for i := uint32(1); i < attempts && delay < ceiling; i++ {
		delay *= 2
	}
	delay = min(delay, ceiling)
	if c.Jitter > 0 {
		delay += rand.N(max(c.Jitter, delay/5) + 1)
	}
	return delay
}

// Result records one committed publication decision. Published means accepted
// by its delivery authority, not handler success. Failure is private in-process
// diagnostic data and is deliberately omitted by default formatting.
type Result struct {
	// Committed reports that the outcome was stored. When false, the message can be published again even if
	// the route accepted it.
	Committed bool
	// ID identifies the claimed message; it has the same bytes as the typed ID returned by its enqueue.
	ID MessageID
	// Found reports that a due row was claimed. PublishOne returns a zero Result when there is none.
	Found bool
	// State is the outcome decided for the row: published, pending a retry or failed. It can be empty when the
	// batch returned an error.
	State outbox.PublicationState
	// Attempts is the publication attempts counted for the row, including one made by this batch.
	Attempts uint32
	// Failure is the error Route.Publish returned, or its recovered panic. It is nil on success, and when the row
	// was failed without an attempt because its budget was already spent.
	Failure error
}

// Format writes a fixed label without exposing publication results.
func (Result) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("outbox publication result")) }

type routeKey struct {
	kind        string
	destination outbox.Destination
}

// Publisher coordinates routed outbox publication with bounded concurrency.
type Publisher struct {
	writer  database.Transactor
	config  Config
	routes  map[routeKey]Route
	claim   orm.Predicate[outboxstore.Message]
	slots   *admission.Semaphore
	running atomic.Bool
}

// New borrows a transaction authority that commits each callback as an outer
// transaction. Passing a scoped *database.Tx is rejected. Wrappers must preserve
// that ownership contract (for example selecting an isolated schema per call).
// Construction performs no I/O or migrations. Routes freeze before publication.
func New(writer database.Transactor, config Config, routes ...Route) (*Publisher, error) {
	if nilvalue.Is(writer) {
		return nil, safeerror.NewFault(fault.Invalid, "outbox publisher requires a transaction authority")
	}
	if _, nested := writer.(*database.Tx); nested {
		return nil, safeerror.NewFault(fault.Invalid, "outbox publisher cannot borrow a business transaction")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if len(routes) == 0 || len(routes) > 128 {
		return nil, safeerror.NewFault(fault.Invalid, "outbox publisher requires 1 to 128 routes")
	}
	fields := outboxstore.Messages
	index := make(map[routeKey]Route, len(routes))
	claims := make([]orm.Predicate[outboxstore.Message], 0, len(routes))
	for _, route := range routes {
		if !identifier.Semantic(route.Kind) || route.Publish == nil {
			return nil, safeerror.NewFault(fault.Invalid, "invalid outbox publication route")
		}
		if err := route.Destination.Validate(); err != nil {
			return nil, err
		}
		key := routeKey{route.Kind, route.Destination}
		if _, seen := index[key]; seen {
			return nil, safeerror.NewFault(fault.Duplicate, "outbox publication route already registered")
		}
		index[key] = route
		claims = append(claims, orm.And(orm.Eq(fields.Kind, route.Kind), orm.Eq(fields.Destination, route.Destination)))
	}
	return &Publisher{writer: writer, config: config, routes: index, claim: orm.Or(claims...), slots: admission.New(config.MaxInFlight)}, nil
}

// PublishOne publishes at most one due row across all routes.
func (p *Publisher) PublishOne(ctx context.Context) (Result, error) {
	if err := p.check(ctx); err != nil {
		return Result{}, err
	}
	results, err := p.publish(ctx, 1, p.config.Logger)
	if len(results) == 0 {
		return Result{}, err
	}
	return results[0], err
}

// PublishBatch claims up to MaxInFlight due rows across all routes in one
// transaction and publishes them concurrently. Publication order within a batch
// is not preserved. Every callback is retained until actual exit. SQL
// cancellation or connection loss can release row locks before that exit;
// destination deduplication must therefore also cover overlapping publications.
func (p *Publisher) PublishBatch(ctx context.Context) ([]Result, error) {
	if err := p.check(ctx); err != nil {
		return nil, err
	}
	return p.publish(ctx, p.config.MaxInFlight, p.config.Logger)
}

func (p *Publisher) check(ctx context.Context) error {
	if p == nil || p.slots == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "outbox publisher requires initialization and context")
	}
	return nil
}

func (p *Publisher) publish(ctx context.Context, limit int, logger *slog.Logger) ([]Result, error) {
	if err := p.check(ctx); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Claim only as many rows as publication slots are held, so concurrent
	// callers never lock rows they cannot publish.
	if err := p.slots.Acquire(ctx, admission.Wait(p.config.OperationTimeout), nil); err != nil {
		return nil, err
	}
	held := 1
	for held < limit && p.slots.TryAcquire() {
		held++
	}
	defer func() {
		for range held {
			p.slots.Release()
		}
	}()
	// The transaction outlives the publication budget by a bookkeeping margin,
	// so a publish that uses its whole deadline still records every claimed
	// row's outcome (including its own counted, timed-out attempt) instead of
	// rolling back the batch and republishing its successful rows. Caller
	// cancellation still rolls the whole batch back.
	margin := p.bookkeeping()
	transaction, cancel := context.WithTimeout(ctx, p.config.OperationTimeout+margin)
	defer cancel()
	// SQL instants have microsecond precision. Rounding eligibility down must
	// never select a row before its persisted publication deadline.
	now, err := temporal.NewDateTime(p.config.Clock.Now().Truncate(time.Microsecond))
	if err != nil {
		return nil, err
	}
	fields := outboxstore.Messages
	var results []Result
	err = p.writer.Transaction(transaction, func(tx *database.Tx) error {
		rows, err := orm.AllLocked(transaction, tx, orm.Lock(outboxstore.Messages.Query().Where(p.claim, orm.Eq(fields.PublishState, outbox.Pending), orm.Lte(fields.PublishAfter, now)).OrderBy(orm.Asc(fields.CreatedAt), orm.Asc(fields.ID))).SkipLocked().Limit(held))
		if err != nil {
			return err
		}
		results = make([]Result, len(rows))
		// Publications share one budget ending a margin before the transaction
		// deadline, leaving time for the outcome updates and commit.
		deadline := time.Now().Add(p.config.OperationTimeout)
		if limit, ok := transaction.Deadline(); ok && deadline.After(limit.Add(-margin)) {
			deadline = limit.Add(-margin)
		}
		publishing, stop := context.WithDeadline(transaction, deadline)
		defer stop()
		var group sync.WaitGroup
		for i, row := range rows {
			results[i] = Result{ID: model.IDFromBytes[Publication](row.ID.Bytes()), Found: true, Attempts: row.PublishAttempts}
			route, ok := p.routes[routeKey{row.Kind, row.Destination}]
			if !ok || row.PublishAttempts >= p.config.MaxAttempts {
				continue
			}
			results[i].Attempts++
			group.Go(func() {
				results[i].Failure = callback.Isolated("publish outbox message", func() error { return route.Publish(publishing, Message{record: row}) })
			})
		}
		group.Wait()
		return p.record(transaction, tx, rows, results)
	})
	if !sqloutcome.ConfirmedOuterCommit(err) {
		return results, err
	}
	for i := range results {
		results[i].Committed = true
	}
	if p.config.Observe != nil {
		for _, result := range results {
			if err := callback.Isolated("observe outbox publication", func() error { return p.config.Observe(ctx, result) }); err != nil {
				p.log(context.WithoutCancel(ctx), logger, slog.LevelWarn, "outbox publication observer failed", err)
			}
		}
	}
	return results, err
}

// record stores the outcome of every claimed row. Rows of a batch that were
// published at the same attempt have the same progress, which one statement
// records for all of them. Any other row has a deadline or a reason of its own.
func (p *Publisher) record(ctx context.Context, tx *database.Tx, rows []outboxstore.Message, results []Result) error {
	messages := outboxstore.Messages
	published := make(map[uint32][]model.ID[outboxstore.Message])
	progress := make(map[uint32][]orm.Assignment[outboxstore.Message])
	for i, row := range rows {
		draft, err := p.outcome(&results[i], row.PublishAttempts == results[i].Attempts)
		if err != nil {
			return err
		}
		if attempts := results[i].Attempts; results[i].State == outbox.Published && len(rows) > 1 {
			published[attempts], progress[attempts] = append(published[attempts], row.ID), draft
			continue
		}
		if _, err := orm.Update(ctx, tx, messages.Table.Query(), messages.Table.Key(), row.ID, draft...); err != nil {
			return err
		}
	}
	for attempts, ids := range published {
		query := orm.WithoutModelHooks(messages.Query().Where(orm.In(messages.ID, ids...)))
		updated, err := orm.UpdateAll(ctx, tx, query, progress[attempts]...)
		if err != nil {
			return err
		}
		if updated != int64(len(ids)) {
			return safeerror.NewFault(fault.Conflict, "claimed outbox rows changed during publication")
		}
	}
	return nil
}

// bookkeeping is the time the batch transaction keeps after the publication
// budget to record outcomes and commit.
func (p *Publisher) bookkeeping() time.Duration {
	return min(max(p.config.OperationTimeout/4, time.Second), 30*time.Second)
}

// outcome classifies one attempt and derives its progress update. skipped means
// the row's budget was already exhausted (for example after lowering it).
func (p *Publisher) outcome(result *Result, skipped bool) ([]orm.Assignment[outboxstore.Message], error) {
	finishedAt := p.config.Clock.Now()
	permanent := false
	switch {
	case skipped:
		result.State = outbox.PublicationFailed
	case result.Failure == nil:
		result.State = outbox.Published
	default:
		permanent = permanentFailure(result.Failure)
		if permanent || result.Attempts >= p.config.MaxAttempts {
			result.State = outbox.PublicationFailed
		} else {
			result.State = outbox.Pending
		}
	}
	fields := outboxstore.Messages
	draft := []orm.Assignment[outboxstore.Message]{orm.Set(fields.PublishState, result.State), orm.Set(fields.PublishAttempts, result.Attempts)}
	switch result.State {
	case outbox.Published:
		finished, err := temporal.NewDateTime(finishedAt.Truncate(time.Microsecond))
		if err != nil {
			return draft, err
		}
		return append(draft, orm.Set(fields.PublishedAt, finished), orm.Set(fields.PublishReason, "")), nil
	case outbox.Pending:
		// Add the delay to the original sample, then round the deadline up.
		// Truncating either operand could publish a retry early.
		deadline := finishedAt.Add(p.config.retryDelay(result.Attempts))
		if remainder := deadline.Nanosecond() % int(time.Microsecond); remainder != 0 {
			deadline = deadline.Add(time.Microsecond - time.Duration(remainder))
		}
		next, err := temporal.NewDateTime(deadline)
		if err != nil {
			return draft, err
		}
		return append(draft, orm.Set(fields.PublishAfter, next), orm.Set(fields.PublishReason, "transient")), nil
	}
	reason := "attempt_limit"
	if permanent {
		reason = "permanent"
	}
	return append(draft, orm.Set(fields.PublishReason, reason)), nil
}

// Run publishes until ctx ends. Transient SQL, transaction and publication
// failures are logged with redacted diagnostics and retried with jittered
// exponential backoff; Run returns only on cancellation or invalid use.
func (p *Publisher) Run(ctx context.Context) error {
	if err := p.check(ctx); err != nil {
		return err
	}
	return p.run(ctx, p.config.Logger)
}

func (p *Publisher) run(ctx context.Context, logger *slog.Logger) error {
	if err := p.check(ctx); err != nil {
		return err
	}
	if !p.running.CompareAndSwap(false, true) {
		return safeerror.NewFault(fault.Conflict, "outbox publisher is already running")
	}
	defer p.running.Store(false)
	idle, failures := p.config.PollInterval, 0
	for ctx.Err() == nil {
		results, err := p.publish(ctx, p.config.MaxInFlight, logger)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			failures++
			p.log(ctx, logger, slog.LevelError, "outbox publication batch failed", err)
			if !pause(ctx, p.failureDelay(failures)) {
				return nil
			}
			continue
		}
		failures = 0
		published := 0
		for _, result := range results {
			switch {
			case result.State == outbox.Published:
				published++
			case result.Failure != nil && result.State == outbox.Pending:
				p.log(ctx, logger, slog.LevelWarn, "outbox publication attempt failed", result.Failure, slog.String("message_id", result.ID.String()), slog.Uint64("attempts", uint64(result.Attempts)), slog.String("state", string(result.State)))
			case result.State == outbox.PublicationFailed:
				p.log(ctx, logger, slog.LevelError, "outbox publication failed permanently", result.Failure, slog.String("message_id", result.ID.String()), slog.Uint64("attempts", uint64(result.Attempts)), slog.String("state", string(result.State)))
			}
		}
		switch {
		case len(results) == 0:
			if !pause(ctx, idle) {
				return nil
			}
			if p.config.MaxPollInterval > p.config.PollInterval {
				idle = min(idle*2, p.config.MaxPollInterval)
			}
		case published < len(results):
			// Failed rows now carry future deadlines; pause briefly so a broker
			// outage does not turn remaining due rows into a hot loop.
			idle = p.config.PollInterval
			if !pause(ctx, p.config.PollInterval) {
				return nil
			}
		default:
			idle = p.config.PollInterval
		}
	}
	return nil
}

// maxFailureDelay bounds the wait after a failed batch, because nothing wakes the
// publisher when the database is back. An idle publisher asks it even more often.
const maxFailureDelay = 5 * time.Second

// failureDelay backs off after whole-batch failures (for example an unavailable
// database), selecting from the upper half of a delay that doubles from
// PollInterval up to maxFailureDelay. A longer RetryDelay, PollInterval or
// MaxPollInterval and a shorter MaxRetryDelay of the configuration replace that bound.
func (p *Publisher) failureDelay(failures int) time.Duration {
	ceiling := max(min(p.config.MaxRetryDelay, maxFailureDelay), p.config.RetryDelay, p.config.PollInterval, p.config.MaxPollInterval)
	delay := p.config.PollInterval
	for i := 1; i < failures && delay < ceiling; i++ {
		delay *= 2
	}
	delay = min(delay, ceiling)
	half := delay / 2
	return half + rand.N(delay-half+1)
}

func (p *Publisher) log(ctx context.Context, logger *slog.Logger, level slog.Level, message string, err error, attrs ...slog.Attr) {
	if logger == nil {
		return
	}
	attrs = append(slices.Clone(attrs), slog.Any("diagnostic", errordiag.Describe(err)))
	_ = callback.Isolated("log outbox publication", func() error {
		logger.LogAttrs(ctx, level, message, attrs...)
		return nil
	})
}

func pause(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
