package archive_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/archive"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

type Export struct {
	Report string `json:"report"`
}

func openArchive(t *testing.T) *archive.Store {
	t.Helper()
	store, _, _ := archiveFixture(t)
	return store
}

// archiveFixture also returns the pool and the test's own schema, for tests that
// prepare objects of that schema.
func archiveFixture(t *testing.T) (*archive.Store, *database.DB, string) {
	t.Helper()
	db := pgtest.Open(t)
	schema := pgtest.Namespace(t, db)
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		for _, definition := range archive.Migrations() {
			for _, statement := range definition.SQL {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store, err := archive.New(db, schema, clock.System{})
	if err != nil {
		t.Fatal(err)
	}
	return store, db, schema
}

func TestArchiveRecordsTerminalFailuresAndRedispatchesThem(t *testing.T) {
	store := openArchive(t)
	var fail atomic.Bool
	fail.Store(true)
	var runs atomic.Int32
	policy := jobs.DefaultPolicy("reports")
	policy.Attempts = 1
	definition := jobs.Define[Export]("reports.export", 1, policy)
	declaration, err := definition.Declare(func(_ context.Context, e Export) error {
		runs.Add(1)
		if fail.Load() {
			return jobs.Permanent(errors.New("private failure"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	namespace := keyspace.Namespace{Application: "archive", Environment: "test"}
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(namespace))
	if err != nil {
		t.Fatal(err)
	}
	config := jobs.DefaultWorkerConfig(namespace, "reports")
	config.PollInterval = time.Millisecond
	worker, err := jobs.NewWorker(backend, registry, config, jobs.WithFailureSink(store))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- worker.Run(context.Background()) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = worker.Stop(ctx)
		<-done
	})
	receipt, err := definition.Dispatch(t.Context(), dispatcher, Export{Report: "monthly"}, jobs.Options[Export]{})
	if err != nil {
		t.Fatal(err)
	}
	var page archive.Page
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if page, err = store.List(t.Context(), archive.ListOptions{Name: "reports.export"}); err != nil {
			t.Fatal(err)
		}
		if len(page.Entries) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(page.Entries) != 1 {
		t.Fatal("terminal failure was not archived")
	}
	entry := page.Entries[0]
	if entry.Execution.String() != receipt.ID.String() || entry.Reason != jobs.HandlerFailed || entry.Attempts != 1 || entry.Exceptions != 1 || entry.Queue != "reports" {
		t.Fatalf("archived entry: %+v", entry)
	}
	fail.Store(false)
	execution, err := store.Retry(t.Context(), dispatcher, entry.ID)
	if err != nil || execution.String() == receipt.ID.String() {
		t.Fatal("archived failure was not re-dispatched as a new job", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && runs.Load() < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	if runs.Load() != 2 {
		t.Fatal("re-dispatched job did not run")
	}
	if page, err := store.List(t.Context(), archive.ListOptions{}); err != nil || page.Entries[0].RetriedAt.IsZero() {
		t.Fatal("retry was not recorded", err)
	}
	if deleted, err := store.Prune(t.Context(), time.Now().Add(-time.Hour), 10); err != nil || deleted != 0 {
		t.Fatal("prune removed a recent entry", deleted, err)
	}
	if deleted, err := store.Prune(t.Context(), time.Now().Add(time.Hour), 10); err != nil || deleted != 1 {
		t.Fatal("prune", deleted, err)
	}
	// Recording the same failure cycle twice keeps one entry.
	failed := jobs.FailedJob{Queue: "reports", Envelope: mustEnvelope(t, definition), Reason: jobs.HandlerFailed, Attempts: 1}
	for range 2 {
		if err := store.RecordFailure(t.Context(), failed); err != nil {
			t.Fatal(err)
		}
	}
	if page, err := store.List(t.Context(), archive.ListOptions{}); err != nil || len(page.Entries) != 1 {
		t.Fatal("duplicate failure record", err)
	}
}

// Guide (docs/guides/jobs-operations.md:314): the archive keeps "one entry per
// execution and cycle". Queue backends accept one explicit ID in two queues as two
// separate jobs, so two distinct failed executions must both stay archived (and
// replayable) rather than the second being dropped by the (execution, retries) key.
func TestArchiveKeepsDistinctExecutionsThatReuseAnIDAcrossQueues(t *testing.T) {
	store := openArchive(t)
	definition := jobs.Define[Export]("reports.shared", 1, jobs.DefaultPolicy("reports"))
	declaration, err := definition.Declare(nil)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "archive", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	shared, err := jobs.NewID[Export]()
	if err != nil {
		t.Fatal(err)
	}
	for _, queue := range []jobs.Queue{"queue-a", "queue-b"} {
		// Precondition: the queue accepts the reused ID as a separate job.
		receipt, err := definition.Dispatch(t.Context(), dispatcher, Export{Report: string(queue)}, jobs.Options[Export]{ID: shared, Queue: queue})
		if err != nil || !receipt.Inserted {
			t.Fatalf("queue %s did not accept the reused ID as its own job: %+v %v", queue, receipt, err)
		}
		pending, err := definition.Capture(t.Context(), Export{Report: string(queue)}, jobs.Options[Export]{ID: shared, Queue: queue})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RecordFailure(t.Context(), jobs.FailedJob{Queue: queue, Envelope: pending.Envelope(), Reason: jobs.HandlerFailed, Attempts: 1}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := store.List(t.Context(), archive.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 2 {
		t.Fatalf("archive kept %d entries for two failed executions that reused one ID in different queues, want 2", len(page.Entries))
	}
}

func TestArchiveQueueUniquenessMigrationPreservesExistingRows(t *testing.T) {
	const dropDefault = `ALTER TABLE foundry_failed_jobs DROP CONSTRAINT foundry_failed_jobs_execution_retries_key`
	for _, tc := range []struct {
		name   string
		before string
		legacy []string
	}{
		{"suffixed", `CREATE TABLE foundry_failed_jobs_execution_retries_key (occupied boolean)`, nil},
		{"two_constraints", "", []string{`ALTER TABLE foundry_failed_jobs ADD CONSTRAINT reverse_legacy_key UNIQUE (retries, execution) INCLUDE (name)`}},
		{"standalone_index", "", []string{dropDefault, `CREATE UNIQUE INDEX legacy_failure_key ON foundry_failed_jobs (retries, execution) INCLUDE (name)`}},
		{"no_legacy_uniqueness", "", []string{dropDefault}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testArchiveQueueUniquenessMigration(t, tc.before, tc.legacy)
		})
	}
}

func testArchiveQueueUniquenessMigration(t *testing.T, before string, legacy []string) {
	t.Helper()
	db := pgtest.Open(t)
	schema := pgtest.Namespace(t, db)
	definition := jobs.Define[Export]("reports.migrated", 1, jobs.DefaultPolicy("reports"))
	pending, err := definition.Capture(t.Context(), Export{Report: "weekly"}, jobs.Options[Export]{})
	if err != nil {
		t.Fatal(err)
	}
	envelope := pending.Envelope()
	encoded, err := envelope.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	const archivedID = "019bc000-0000-7000-8000-000000000001"
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		ctx := t.Context()
		if _, err := tx.Exec(ctx, `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		if before != "" {
			if _, err := tx.Exec(ctx, before); err != nil {
				return err
			}
		}
		for _, migration := range archive.Migrations() {
			for _, statement := range migration.SQL {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return err
				}
			}
			if migration.Key.ID == archive.StoreEnvelopes {
				for _, statement := range legacy {
					if _, err := tx.Exec(ctx, statement); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(ctx, `INSERT INTO foundry_failed_jobs
(id, execution, queue, name, version, envelope, reason, attempts, exceptions, retries, failed_at)
VALUES ($1, $2, 'reports', 'reports.migrated', 1, $3, 'handler_failed', 1, 0, 0, CURRENT_TIMESTAMP)`, archivedID, envelope.ID().String(), string(encoded)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store, err := archive.New(db, schema, clock.System{})
	if err != nil {
		t.Fatal(err)
	}
	failure := jobs.FailedJob{Queue: "reports", Envelope: envelope, Reason: jobs.HandlerFailed, Attempts: 1}
	if err := store.RecordFailure(t.Context(), failure); err != nil {
		t.Fatal(err)
	}
	page, err := store.List(t.Context(), archive.ListOptions{})
	if err != nil || len(page.Entries) != 1 || page.Entries[0].ID.String() != archivedID {
		t.Fatalf("migration did not preserve the old archive entry and its deduplication: %+v, %v", page.Entries, err)
	}
	other, err := definition.Capture(t.Context(), Export{Report: "same execution in another queue"}, jobs.Options[Export]{
		ID: pending.ID(), Queue: "other",
	})
	if err != nil {
		t.Fatal(err)
	}
	failure.Queue, failure.Envelope = "other", other.Envelope()
	if err := store.RecordFailure(t.Context(), failure); err != nil {
		t.Fatal("legacy uniqueness blocked another queue", err)
	}
	page, err = store.List(t.Context(), archive.ListOptions{})
	if err != nil || len(page.Entries) != 2 {
		t.Fatalf("archive did not retain both queues: %+v, %v", page.Entries, err)
	}
}

func mustEnvelope(t *testing.T, definition jobs.Definition[Export]) jobs.Envelope {
	t.Helper()
	pending, err := definition.Capture(t.Context(), Export{Report: "weekly"}, jobs.Options[Export]{})
	if err != nil {
		t.Fatal(err)
	}
	return pending.Envelope()
}

// Scaled is dense JSON: PostgreSQL jsonb re-renders it with a space after
// every separator, so a payload near the bound would outgrow it.
type Scaled struct {
	Values []int  `json:"values"`
	Pad    string `json:"pad"`
}

func TestArchivePagesByPositionAndKeepsOriginalEnvelopeBytes(t *testing.T) {
	store := openArchive(t)
	policy := jobs.DefaultPolicy("reports")
	export := jobs.Define[Export]("reports.page", 1, policy)
	scaled := jobs.Define[Scaled]("reports.scaled", 1, policy)
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	// Two entries share one instant; paging must list each exactly once.
	for _, at := range []time.Duration{0, time.Second, time.Second, 2 * time.Second} {
		failed := jobs.FailedJob{Queue: "reports", Envelope: mustCapture(t, export, Export{Report: "page"}), Reason: jobs.HandlerFailed, Attempts: 1, FailedAt: base.Add(at)}
		if err := store.RecordFailure(t.Context(), failed); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[archive.ID]bool{}
	var previous time.Time
	options := archive.ListOptions{Name: "reports.page", Limit: 1}
	for pages := 0; ; pages++ {
		if pages > 4 {
			t.Fatal("listing did not terminate")
		}
		page, err := store.List(t.Context(), options)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range page.Entries {
			if seen[entry.ID] || !previous.IsZero() && entry.FailedAt.After(previous) {
				t.Fatal("entry repeated or out of order", entry.ID)
			}
			seen[entry.ID], previous = true, entry.FailedAt
		}
		if page.Next.IsZero() {
			break
		}
		// The cursor survives a text round trip, as the command prints it.
		options.After, err = archive.ParseCursor(page.Next.String())
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 4 {
		t.Fatal("paging skipped entries sharing an instant", len(seen))
	}
	// Pruning the last listed entry does not restart the listing.
	page, err := store.List(t.Context(), archive.ListOptions{Name: "reports.page", Limit: 2})
	if err != nil || len(page.Entries) != 2 || page.Next.IsZero() {
		t.Fatal("first page", err)
	}
	if deleted, err := store.Prune(t.Context(), base.Add(1500*time.Millisecond), 10); err != nil || deleted != 3 {
		t.Fatal("prune", deleted, err)
	}
	if rest, err := store.List(t.Context(), archive.ListOptions{Name: "reports.page", Limit: 2, After: page.Next}); err != nil || len(rest.Entries) != 0 {
		t.Fatal("continuing after a pruned entry restarted the listing", len(rest.Entries), err)
	}
	if _, err := store.List(t.Context(), archive.ListOptions{Limit: 2, After: page.Next}); err == nil {
		t.Fatal("cursor accepted by a listing with a different filter")
	}
	if _, err := archive.ParseCursor("not-a-cursor"); err == nil {
		t.Fatal("malformed cursor accepted")
	}
	// The stored envelope is the original bytes: jsonb's rendering of this
	// near-limit payload would exceed jobs.MaxPayloadBytes on retry.
	values := make([]int, 9000)
	payload := Scaled{Values: values, Pad: strings.Repeat("x", jobs.MaxPayloadBytes-2*len(values)-256)}
	failed := jobs.FailedJob{Queue: "reports", Envelope: mustCapture(t, scaled, payload), Reason: jobs.HandlerFailed, Attempts: 1}
	if err := store.RecordFailure(t.Context(), failed); err != nil {
		t.Fatal("envelope within the transport bound rejected", err)
	}
	listed, err := store.List(t.Context(), archive.ListOptions{Name: "reports.scaled"})
	if err != nil || len(listed.Entries) != 1 {
		t.Fatal("scaled failure not archived", err)
	}
	declaration, err := scaled.Declare(func(context.Context, Scaled) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := memory.New(memory.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(keyspace.Namespace{Application: "archive", Environment: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Retry(t.Context(), dispatcher, listed.Entries[0].ID); err != nil {
		t.Fatal("archived envelope did not round-trip for retry", err)
	}
}

func mustCapture[P any](t *testing.T, definition jobs.Definition[P], payload P) jobs.Envelope {
	t.Helper()
	pending, err := definition.Capture(t.Context(), payload, jobs.Options[P]{})
	if err != nil {
		t.Fatal(err)
	}
	return pending.Envelope()
}

// A deferred constraint trigger rejects the delete when the transaction commits,
// after Prune's DELETE already reported removed rows. The transaction is rolled
// back, so Prune must report no deleted entries with the error.
func TestArchivePruneReportsNothingWhenTheDeleteIsRolledBack(t *testing.T) {
	store, db, schema := archiveFixture(t)
	definition := jobs.Define[Export]("reports.rolled_back", 1, jobs.DefaultPolicy("reports"))
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	const entries = 3
	for index := range entries {
		failed := jobs.FailedJob{Queue: "reports", Envelope: mustCapture(t, definition, Export{Report: "rolled-back"}), Reason: jobs.HandlerFailed, Attempts: 1, FailedAt: base.Add(time.Duration(index) * time.Second)}
		if err := store.RecordFailure(t.Context(), failed); err != nil {
			t.Fatal(err)
		}
	}
	// Objects of this test's own schema only; the schema is removed after a passing test.
	if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
			return err
		}
		for _, statement := range []string{
			`CREATE FUNCTION reject_archive_prune() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'archive prune rejected at commit' USING ERRCODE = '23505'; END $$`,
			`CREATE CONSTRAINT TRIGGER reject_archive_prune AFTER DELETE ON foundry_failed_jobs DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_archive_prune()`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Nothing is old enough, so nothing is deleted and the trigger never fires.
	if deleted, err := store.Prune(t.Context(), base.Add(-time.Hour), 10); err != nil || deleted != 0 {
		t.Fatalf("prune before every entry = %d, %v, want 0, nil", deleted, err)
	}
	deleted, err := store.Prune(t.Context(), time.Now().Add(time.Hour), 10)
	var failure *database.Error
	if err == nil || !errors.As(err, &failure) || failure.Outcome() != database.RolledBack {
		t.Fatalf("Prune error = %v, want the rolled-back commit rejection", err)
	}
	if deleted != 0 {
		t.Errorf("Prune reported %d deleted entries with a rolled-back transaction, want 0", deleted)
	}
	if page, err := store.List(t.Context(), archive.ListOptions{Name: "reports.rolled_back"}); err != nil || len(page.Entries) != entries {
		t.Fatalf("entries after the rolled-back prune = %d, want %d (err %v)", len(page.Entries), entries, err)
	}
}
