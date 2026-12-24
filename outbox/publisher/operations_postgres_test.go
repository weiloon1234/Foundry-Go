package publisher_test

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/outboxstore"
	"github.com/weiloon1234/Foundry-Go/internal/outboxtest"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/outbox"
	outboxcommand "github.com/weiloon1234/Foundry-Go/outbox/command"
	"github.com/weiloon1234/Foundry-Go/outbox/publisher"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

func appendPublication(t *testing.T, writer outboxtest.Writer, address outboxstore.Address) outboxstore.Message {
	t.Helper()
	var row outboxstore.Message
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		var err error
		row, err = outboxstore.Append(t.Context(), tx, address, `{}`, attribution.Origin{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return row
}

// flakyWriter fails its first transactions like an unavailable database.
type flakyWriter struct {
	outboxtest.Writer
	failures atomic.Int32
}

func (w *flakyWriter) Transaction(ctx context.Context, fn func(*database.Tx) error, options ...database.TxOptions) error {
	if w.failures.Add(-1) >= 0 {
		return errors.New("database unavailable")
	}
	return w.Writer.Transaction(ctx, fn, options...)
}

func TestPostgresPublisherRunSurvivesTransientTransactionFailures(t *testing.T) {
	writer := &flakyWriter{Writer: outboxtest.Open(t)}
	writer.failures.Store(3)
	address := outboxstore.Address{Kind: "survive", Destination: "run", Name: "notice", Version: 1}
	appendPublication(t, writer.Writer, address)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	config := publisher.DefaultConfig()
	config.PollInterval, config.MaxPollInterval = time.Millisecond, 4*time.Millisecond
	config.Clock = testkit.NewClock(time.Now().Add(time.Second))
	published := 0
	config.Observe = func(_ context.Context, result publisher.Result) error {
		if result.State == outbox.Published {
			cancel()
		}
		return nil
	}
	p, err := publisher.New(writer, config, publisher.Route{Kind: address.Kind, Destination: address.Destination, Publish: func(context.Context, publisher.Message) error {
		published++
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Run(ctx); err != nil {
		t.Fatal("transient failures stopped Run", err)
	}
	if published != 1 || writer.failures.Load() >= 0 {
		t.Fatal("publisher did not keep running through transaction failures", published)
	}
}

func TestPostgresPublisherBatchesAcrossRoutesAndBacksOffExponentially(t *testing.T) {
	writer := outboxtest.Open(t)
	first := outboxstore.Address{Kind: "batch", Destination: "first", Name: "notice", Version: 1}
	second := outboxstore.Address{Kind: "batch", Destination: "second", Name: "notice", Version: 1}
	var ids []model.ID[outboxstore.Message]
	for _, address := range []outboxstore.Address{first, second, first} {
		ids = append(ids, appendPublication(t, writer, address).ID)
	}
	base := time.Now().Add(time.Second).Truncate(time.Second)
	source := testkit.NewClock(base)
	config := publisher.DefaultConfig()
	config.Clock, config.Jitter, config.MaxInFlight = source, 0, 4
	failing := true
	publish := func(context.Context, publisher.Message) error {
		if failing {
			return errors.New("broker unavailable")
		}
		return nil
	}
	p, err := publisher.New(writer, config, publisher.Route{Kind: first.Kind, Destination: first.Destination, Publish: publish}, publisher.Route{Kind: second.Kind, Destination: second.Destination, Publish: publish})
	if err != nil {
		t.Fatal(err)
	}
	// Two failed attempts: the second waits twice RetryDelay.
	for attempt, delay := range []time.Duration{config.RetryDelay, 2 * config.RetryDelay} {
		results, err := p.PublishBatch(t.Context())
		if err != nil || len(results) != 3 {
			t.Fatal("one claim did not cover every route", len(results), err)
		}
		row := readPublication(t, writer, first, ids[0])
		if row.PublishState != outbox.Pending || row.PublishAttempts != uint32(attempt+1) || !row.PublishAfter.UTC().Equal(source.Now().Add(delay)) {
			t.Fatal("retry deadline is not exponential", attempt, row.PublishAfter.UTC(), source.Now().Add(delay))
		}
		source.Advance(delay)
	}
	failing = false
	results, err := p.PublishBatch(t.Context())
	if err != nil || len(results) != 3 {
		t.Fatal(len(results), err)
	}
	for _, result := range results {
		if !result.Committed || result.State != outbox.Published || result.Attempts != 3 {
			t.Fatalf("batch publication: %+v", result)
		}
	}
}

func TestPostgresPublisherRequeuesFailedAndPrunesPublished(t *testing.T) {
	writer := outboxtest.Open(t)
	job := outboxstore.Address{Kind: "job", Destination: "default", Name: "notice", Version: 1}
	event := outboxstore.Address{Kind: "event", Destination: "default", Name: "notice", Version: 1}
	failedJob := appendPublication(t, writer, job)
	failedEvent := appendPublication(t, writer, event)
	source := testkit.NewClock(time.Now().Add(time.Second))
	config := publisher.DefaultConfig()
	config.Clock, config.MaxAttempts = source, 1
	failing := true
	publish := func(context.Context, publisher.Message) error {
		if failing {
			return errors.New("broker unavailable")
		}
		return nil
	}
	p, err := publisher.New(writer, config, publisher.Route{Kind: job.Kind, Destination: job.Destination, Publish: publish}, publisher.Route{Kind: event.Kind, Destination: event.Destination, Publish: publish})
	if err != nil {
		t.Fatal(err)
	}
	if results, err := p.PublishBatch(t.Context()); err != nil || len(results) != 2 {
		t.Fatal(len(results), err)
	}
	stats, err := p.Stats(t.Context())
	if err != nil || stats != (publisher.Stats{Failed: 2}) {
		t.Fatalf("stats: %+v %v", stats, err)
	}
	failures, err := p.Failed(t.Context(), publisher.Selection{Kind: "job", Limit: 10})
	if err != nil || len(failures) != 1 || failures[0].ID != model.IDFromBytes[publisher.Publication](failedJob.ID.Bytes()) || failures[0].Reason != "attempt_limit" {
		t.Fatalf("failed listing: %+v %v", failures, err)
	}
	if all, err := p.Failed(t.Context(), publisher.Selection{}); err != nil || len(all) != 2 {
		t.Fatalf("failed listing without a limit: %+v %v", all, err)
	}
	if changed, err := p.Requeue(t.Context(), publisher.Selection{Kind: "job"}); err != nil || changed != 1 {
		t.Fatal("requeue by kind", changed, err)
	}
	if row := readPublication(t, writer, event, failedEvent.ID); row.PublishState != outbox.PublicationFailed {
		t.Fatal("requeue by kind changed another kind")
	}
	failing = false
	if results, err := p.PublishBatch(t.Context()); err != nil || len(results) != 1 || results[0].State != outbox.Published {
		t.Fatal("requeued row was not published", err)
	}
	if changed, err := p.Requeue(t.Context(), publisher.Selection{ID: model.IDFromBytes[publisher.Publication](failedEvent.ID.Bytes())}); err != nil || changed != 1 {
		t.Fatal("requeue by ID", changed, err)
	}
	if results, err := p.PublishBatch(t.Context()); err != nil || len(results) != 1 {
		t.Fatal(err)
	}
	// Published rows older than the cutoff are pruned in bounded batches.
	if deleted, err := p.Prune(t.Context(), time.Now().Add(-time.Hour), 10); err != nil || deleted != 0 {
		t.Fatal("prune removed recent rows", deleted, err)
	}
	if deleted, err := p.Prune(t.Context(), source.Now().Add(time.Hour), 1); err != nil || deleted != 1 {
		t.Fatal("prune batch", deleted, err)
	}
	if deleted, err := p.Prune(t.Context(), source.Now().Add(time.Hour), 10); err != nil || deleted != 1 {
		t.Fatal("prune remainder", deleted, err)
	}
	if stats, err := p.Stats(t.Context()); err != nil || stats != (publisher.Stats{}) {
		t.Fatalf("stats after prune: %+v %v", stats, err)
	}
}

// A publish that uses its whole deadline must not roll back its batch: the
// co-claimed successes stay published and the slow row's attempt is counted.
func TestPostgresPublisherSlowRouteDoesNotRollBackItsBatch(t *testing.T) {
	writer := outboxtest.Open(t)
	fast := outboxstore.Address{Kind: "slow", Destination: "fast", Name: "notice", Version: 1}
	slow := outboxstore.Address{Kind: "slow", Destination: "slow", Name: "notice", Version: 1}
	appendPublication(t, writer, fast)
	slowRow := appendPublication(t, writer, slow)
	appendPublication(t, writer, fast)
	source := testkit.NewClock(time.Now().Add(time.Second))
	config := publisher.DefaultConfig()
	config.Clock, config.Jitter, config.MaxInFlight, config.OperationTimeout = source, 0, 4, 200*time.Millisecond
	var fastCalls, slowCalls atomic.Int32
	p, err := publisher.New(writer, config,
		publisher.Route{Kind: fast.Kind, Destination: fast.Destination, Publish: func(context.Context, publisher.Message) error { fastCalls.Add(1); return nil }},
		publisher.Route{Kind: slow.Kind, Destination: slow.Destination, Publish: func(ctx context.Context, _ publisher.Message) error {
			slowCalls.Add(1)
			<-ctx.Done()
			return ctx.Err()
		}})
	if err != nil {
		t.Fatal(err)
	}
	results, err := p.PublishBatch(t.Context())
	if err != nil || len(results) != 3 {
		t.Fatal("slow publication rolled back its batch", len(results), err)
	}
	for _, result := range results {
		if !result.Committed {
			t.Fatal("batch outcome not committed")
		}
	}
	row := readPublication(t, writer, slow, slowRow.ID)
	if row.PublishState != outbox.Pending || row.PublishAttempts != 1 || row.PublishReason != "transient" {
		t.Fatal("timed-out attempt was not recorded", row.PublishState, row.PublishAttempts)
	}
	source.Advance(config.RetryDelay + time.Millisecond)
	if results, err := p.PublishBatch(t.Context()); err != nil || len(results) != 1 || results[0].Attempts != 2 {
		t.Fatal("only the slow row should be claimed again", len(results), err)
	}
	if fastCalls.Load() != 2 || slowCalls.Load() != 2 {
		t.Fatal("successful rows were republished", fastCalls.Load(), slowCalls.Load())
	}
}

// afterFirstWriteWriter runs hook once, after the first read-write transaction
// of the wrapped writer commits (the CLI's first requeue batch).
type afterFirstWriteWriter struct {
	outboxtest.Writer
	hook func()
	done atomic.Bool
}

func (w *afterFirstWriteWriter) Transaction(ctx context.Context, fn func(*database.Tx) error, options ...database.TxOptions) error {
	err := w.Writer.Transaction(ctx, fn, options...)
	if err == nil && len(options) == 0 && w.done.CompareAndSwap(false, true) {
		w.hook()
	}
	return err
}

// Guide (docs/guides/outbox.md): "Each row is requeued at most once per
// run". When the oldest failed row fails again between requeue batches,
// the command must still reach the other row that was failed when it started.
func TestOutboxRequeueCommandDoesNotRequeueARowThatFailsAgainInsteadOfAnotherFailedRow(t *testing.T) {
	raw := outboxtest.Open(t)
	address := outboxstore.Address{Kind: "job", Destination: "default", Name: "notice", Version: 1}
	older := appendPublication(t, raw, address)
	newer := appendPublication(t, raw, address)
	source := testkit.NewClock(time.Now().Add(time.Second))
	config := publisher.DefaultConfig()
	config.Clock, config.MaxAttempts = source, 1
	var publications atomic.Int32
	route := publisher.Route{Kind: address.Kind, Destination: address.Destination, Publish: func(context.Context, publisher.Message) error {
		publications.Add(1)
		return errors.New("broker unavailable")
	}}
	direct, err := publisher.New(raw, config, route)
	if err != nil {
		t.Fatal(err)
	}
	if results, err := direct.PublishBatch(t.Context()); err != nil || len(results) != 2 {
		t.Fatal("rows did not fail", len(results), err)
	}
	wrapped := &afterFirstWriteWriter{Writer: raw}
	var failedAgain publisher.MessageID
	wrapped.hook = func() {
		// Re-publication fails whichever identity the first batch requeued.
		result, err := direct.PublishOne(t.Context())
		if err != nil || result.State != outbox.PublicationFailed {
			t.Error("first row did not fail again", result, err)
		}
		failedAgain = result.ID
	}
	operated, err := publisher.New(wrapped, config, route)
	if err != nil {
		t.Fatal(err)
	}
	command, err := outboxcommand.Parse([]string{"outbox", "requeue", "--all", "--limit", "1"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Run(t.Context(), operated, io.Discard); err != nil {
		t.Fatal(err)
	}
	if failedAgain.IsZero() {
		t.Fatal("no row was republished between requeue batches")
	}
	for _, initial := range []outboxstore.Message{older, newer} {
		want := outbox.Pending
		if initial.ID.Bytes() == failedAgain.Bytes() {
			want = outbox.PublicationFailed
		}
		if row := readPublication(t, raw, address, initial.ID); row.PublishState != want {
			t.Fatalf("row %s has state %s after bulk requeue, want %s", initial.ID, row.PublishState, want)
		}
	}
}

// afterCommitFailingWriter registers a failing after-commit callback on every
// read-write transaction while armed, so the database reports a typed
// Committed outcome after a successful COMMIT.
type afterCommitFailingWriter struct {
	outboxtest.Writer
	armed atomic.Bool
}

func (w *afterCommitFailingWriter) Transaction(ctx context.Context, fn func(*database.Tx) error, options ...database.TxOptions) error {
	return w.Writer.Transaction(ctx, func(tx *database.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		if w.armed.Load() && len(options) == 0 {
			return tx.AfterCommit(func(context.Context) error { return errors.New("after-commit callback failed") })
		}
		return nil
	}, options...)
}

func requireCommittedOutcome(t *testing.T, err error) {
	t.Helper()
	var failure *database.Error
	if !errors.As(err, &failure) || failure.Outcome() != database.Committed {
		t.Fatalf("expected a typed Committed database error, got %v", err)
	}
}

// Guide (docs/guides/jobs.md): "Result.Committed is true even when transaction
// cleanup returns a typed committed error". A confirmed commit whose
// after-commit callback failed must still report Committed, observe the result and
// count the confirmed rows, alongside the typed error.
func TestPostgresPublisherReportsConfirmedCommitWhenAfterCommitFails(t *testing.T) {
	address := outboxstore.Address{Kind: "job", Destination: "default", Name: "notice", Version: 1}
	setup := func(t *testing.T, publish func(context.Context, publisher.Message) error, observe func(context.Context, publisher.Result) error) (*afterCommitFailingWriter, *publisher.Publisher, outboxstore.Message, *testkit.Clock) {
		t.Helper()
		writer := &afterCommitFailingWriter{Writer: outboxtest.Open(t)}
		row := appendPublication(t, writer.Writer, address)
		source := testkit.NewClock(time.Now().Add(time.Second))
		config := publisher.DefaultConfig()
		config.Clock, config.MaxAttempts, config.Observe = source, 1, observe
		p, err := publisher.New(writer, config, publisher.Route{Kind: address.Kind, Destination: address.Destination, Publish: publish})
		if err != nil {
			t.Fatal(err)
		}
		return writer, p, row, source
	}
	t.Run("publish", func(t *testing.T) {
		t.Parallel()
		var observed atomic.Int32
		writer, p, row, _ := setup(t, func(context.Context, publisher.Message) error { return nil },
			func(context.Context, publisher.Result) error { observed.Add(1); return nil })
		writer.armed.Store(true)
		result, err := p.PublishOne(t.Context())
		requireCommittedOutcome(t, err)
		writer.armed.Store(false)
		if stored := readPublication(t, writer.Writer, address, row.ID); stored.PublishState != outbox.Published {
			t.Fatal("the publication did not persist", stored.PublishState)
		}
		if !result.Committed || result.State != outbox.Published || observed.Load() != 1 {
			t.Fatalf("confirmed commit reported as unconfirmed: committed=%v state=%s observations=%d", result.Committed, result.State, observed.Load())
		}
	})
	t.Run("requeue", func(t *testing.T) {
		t.Parallel()
		writer, p, row, _ := setup(t, func(context.Context, publisher.Message) error { return errors.New("broker unavailable") }, nil)
		if _, err := p.PublishOne(t.Context()); err != nil {
			t.Fatal(err)
		}
		writer.armed.Store(true)
		changed, err := p.Requeue(t.Context(), publisher.Selection{Kind: "job"})
		requireCommittedOutcome(t, err)
		writer.armed.Store(false)
		if stored := readPublication(t, writer.Writer, address, row.ID); stored.PublishState != outbox.Pending {
			t.Fatal("the requeue did not persist", stored.PublishState)
		}
		if changed != 1 {
			t.Fatalf("confirmed requeue reported %d changed rows with its error, want 1", changed)
		}
	})
	t.Run("prune", func(t *testing.T) {
		t.Parallel()
		writer, p, _, source := setup(t, func(context.Context, publisher.Message) error { return nil }, nil)
		if _, err := p.PublishOne(t.Context()); err != nil {
			t.Fatal(err)
		}
		writer.armed.Store(true)
		deleted, err := p.Prune(t.Context(), source.Now().Add(time.Hour), 10)
		requireCommittedOutcome(t, err)
		writer.armed.Store(false)
		if stats, statsErr := p.Stats(t.Context()); statsErr != nil || stats.Published != 0 {
			t.Fatal("the prune did not persist", stats, statsErr)
		}
		if deleted != 1 {
			t.Fatalf("confirmed prune reported %d deleted rows with its error, want 1", deleted)
		}
	})
}

// One statement records the rows that were published at the same attempt. Rows
// that failed keep a deadline and a reason of their own.
func TestPostgresPublisherRecordsEveryRowOfAMixedBatch(t *testing.T) {
	writer := outboxtest.Open(t)
	works := outboxstore.Address{Kind: "mixed", Destination: "works", Name: "notice", Version: 1}
	fails := outboxstore.Address{Kind: "mixed", Destination: "fails", Name: "notice", Version: 1}
	// The database's time makes a row due, so every row of the test must be older than this.
	clock := testkit.NewClock(time.Now().Add(time.Minute).Truncate(time.Second))
	config := publisher.DefaultConfig()
	config.Clock, config.Jitter, config.MaxInFlight = clock, 0, 16
	unavailable := true
	publish := func(_ context.Context, message publisher.Message) error {
		if unavailable || message.Destination() == fails.Destination {
			return errors.New("broker unavailable")
		}
		return nil
	}
	p, err := publisher.New(writer, config, publisher.Route{Kind: works.Kind, Destination: works.Destination, Publish: publish}, publisher.Route{Kind: fails.Kind, Destination: fails.Destination, Publish: publish})
	if err != nil {
		t.Fatal(err)
	}
	type expected struct {
		address  outboxstore.Address
		id       model.ID[outboxstore.Message]
		attempts uint32
	}
	var rows []expected
	enqueue := func(attempts uint32) {
		for _, address := range []outboxstore.Address{works, fails, works, works, fails} {
			rows = append(rows, expected{address, appendPublication(t, writer, address).ID, attempts})
		}
	}
	enqueue(2)
	if results, err := p.PublishBatch(t.Context()); err != nil || len(results) != 5 {
		t.Fatal(len(results), err)
	}
	clock.Advance(config.RetryDelay)
	unavailable = false
	enqueue(1)
	results, err := p.PublishBatch(t.Context())
	if err != nil || len(results) != 10 {
		t.Fatal(len(results), err)
	}
	for _, want := range rows {
		row := readPublication(t, writer, want.address, want.id)
		publishedAt, published := row.PublishedAt.Get()
		if row.PublishAttempts != want.attempts || published != (want.address == works) {
			t.Fatal(want.address.Destination, row.PublishState, row.PublishAttempts, "want attempts", want.attempts)
		}
		if published && (row.PublishState != outbox.Published || row.PublishReason != "" || !publishedAt.UTC().Equal(clock.Now())) {
			t.Fatal(row.PublishState, row.PublishReason, publishedAt)
		}
		retry := config.RetryDelay * time.Duration(want.attempts)
		if !published && (row.PublishState != outbox.Pending || row.PublishReason != "transient" || !row.PublishAfter.UTC().Equal(clock.Now().Add(retry))) {
			t.Fatal(row.PublishState, row.PublishReason, row.PublishAfter)
		}
	}
}

// The statement for several rows does not hide that it missed one of them.
func TestPostgresPublisherNoticesARowThatItDidNotStore(t *testing.T) {
	writer := outboxtest.Open(t)
	address := outboxstore.Address{Kind: "missed", Destination: "works", Name: "notice", Version: 1}
	missed := address
	missed.Version = 2
	if err := writer.Transaction(t.Context(), func(tx *database.Tx) error {
		for _, statement := range []string{
			`CREATE FUNCTION miss() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.version = 2 THEN RETURN NULL; END IF; RETURN NEW; END $$`,
			`CREATE TRIGGER miss BEFORE UPDATE ON foundry_outbox FOR EACH ROW EXECUTE FUNCTION miss()`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	p, err := publisher.New(writer, publisher.DefaultConfig(), publisher.Route{Kind: address.Kind, Destination: address.Destination, Publish: func(context.Context, publisher.Message) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	first, second := appendPublication(t, writer, address), appendPublication(t, writer, missed)
	results, err := p.PublishBatch(t.Context())
	if !errors.Is(err, fault.Conflict) || len(results) != 2 || results[0].Committed || results[1].Committed {
		t.Fatal(results[0].Committed, results[1].Committed, err)
	}
	for _, row := range []outboxstore.Message{readPublication(t, writer, address, first.ID), readPublication(t, writer, missed, second.ID)} {
		if row.PublishState != outbox.Pending || row.PublishAttempts != 0 {
			t.Fatal(row.PublishState, row.PublishAttempts)
		}
	}
}
