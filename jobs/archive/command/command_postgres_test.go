package command_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/archive"
	archivecommand "github.com/weiloon1234/Foundry-Go/jobs/archive/command"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

type report struct {
	Name string `json:"name"`
}

func TestFailedJobsRetryReportsTheQueuedJobWhenTheRetryIsNotRecorded(t *testing.T) {
	db := pgtest.Open(t)
	schema := pgtest.Namespace(t, db)
	// Every statement stays in this test's own schema.
	execute := func(statements ...string) {
		t.Helper()
		if err := db.Transaction(t.Context(), func(tx *database.Tx) error {
			if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+schema+`"`); err != nil {
				return err
			}
			for _, statement := range statements {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, definition := range archive.Migrations() {
		execute(definition.SQL...)
	}
	store, err := archive.New(db, schema, clock.System{})
	if err != nil {
		t.Fatal(err)
	}
	definition := jobs.Define[report]("reports.retry_command", 1, jobs.DefaultPolicy("reports"))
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
	connection, err := jobs.NewConnection(dispatcher, "reports")
	if err != nil {
		t.Fatal(err)
	}
	connections, err := jobs.NewConnections("default", jobs.NamedConnection{Name: "default", Value: connection})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := definition.Capture(t.Context(), report{Name: "weekly"}, jobs.Options[report]{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordFailure(t.Context(), jobs.FailedJob{Queue: "reports", Envelope: pending.Envelope(), Reason: jobs.HandlerFailed, Attempts: 1}); err != nil {
		t.Fatal(err)
	}
	page, err := store.List(t.Context(), archive.ListOptions{})
	if err != nil || len(page.Entries) != 1 {
		t.Fatal("failure was not archived", err)
	}
	run := func(args ...string) (string, error) {
		t.Helper()
		command, err := archivecommand.Parse(append([]string{"failed-jobs"}, args...), io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		err = command.Run(t.Context(), store, connections, &output)
		return output.String(), err
	}
	id := page.Entries[0].ID.String()

	execute(
		`CREATE FUNCTION reject_archive_update() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'archive update rejected'; END $$`,
		`CREATE TRIGGER reject_archive_update BEFORE UPDATE ON foundry_failed_jobs FOR EACH ROW EXECUTE FUNCTION reject_archive_update()`,
	)
	output, err := run("retry", "--id", id)
	if err == nil || !strings.Contains(output, "\tjob=") || !strings.Contains(output, "\tacceptance=unknown") {
		t.Fatalf("unrecorded retry = %q, %v, want the queued job and the error", output, err)
	}
	if stats, err := dispatcher.Stats(t.Context(), "reports"); err != nil || stats.Waiting != 1 {
		t.Fatal("reported job is not queued", stats.Waiting, err)
	}

	execute(`DROP TRIGGER reject_archive_update ON foundry_failed_jobs`)
	output, err = run("retry", "--id", id)
	if err != nil || !strings.Contains(output, "\tjob=") || strings.Contains(output, "acceptance") {
		t.Fatalf("recorded retry = %q, %v", output, err)
	}
	if output, err = run("list"); err != nil || !strings.Contains(output, "\tretried_at=") {
		t.Fatalf("listing omits the retry time: %q, %v", output, err)
	}
}
