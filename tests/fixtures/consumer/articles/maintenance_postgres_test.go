package articles_test

import (
	"context"
	"testing"
	"time"

	"foundry.test/consumer/articles"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/attachments"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/schedule"
)

// One setting replaces the job, the schedule and their registration that an
// application needs otherwise. Uploads that cannot be cleaned are reported by every
// run and delay no other one.
func TestConfiguredMaintenanceRemovesAbandonedUploads(t *testing.T) {
	f := startApplication(t, func(s *application.Settings) {
		s.Scheduler.Enabled = true
		s.Services.Coordination.Enabled = true
		s.Features.Maintenance.Enabled = true
		s.Features.Maintenance.Attachments = application.MaintenanceTaskSettings{Interval: 5 * time.Minute, Batch: 1, MaxBatches: 6}
	})
	runtime, err := f.services.ModelExtensions()
	if err != nil {
		t.Fatal(err)
	}
	logo := articles.ArticleSlots.From(runtime).Logo
	article := f.createArticle(t, "maintained")
	prepare := func() attachments.OperationID {
		t.Helper()
		prepared, err := logo.PrepareFile(t.Context(), article, memoryFile{name: "logo.png", data: pngImage(t, 40)})
		if err != nil {
			t.Fatal(err)
		}
		return prepared.Operation()
	}
	age := func(disk string, operation attachments.OperationID, hours int) {
		t.Helper()
		if err := f.store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE foundry_attachments SET disk=$1, updated_at=updated_at-make_interval(hours => $2) WHERE id=$3`, disk, hours, operation.String())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	state := func(operation attachments.OperationID) attachments.State {
		t.Helper()
		status, err := runtime.Attachments.Inspect(t.Context(), operation)
		if err != nil {
			t.Fatal(err)
		}
		return status.State
	}
	run := func() schedule.State {
		t.Helper()
		scheduler, err := f.services.Scheduler()
		if err != nil {
			t.Fatal(err)
		}
		record, _ := scheduler.RunNow(t.Context(), "foundry.maintenance.attachments")
		return record.State
	}
	var abandoned []attachments.OperationID
	for range 5 {
		operation := prepare()
		age(string(articles.Files.ID()), operation, 1)
		abandoned = append(abandoned, operation)
	}
	fresh := prepare()
	if got := run(); got != schedule.Succeeded {
		t.Fatal("attachment cleanup failed", got)
	}
	for _, operation := range abandoned {
		if got := state(operation); got != attachments.Cleaned {
			t.Fatal("abandoned upload remained after a backlog of several batches", got)
		}
	}
	if got := state(fresh); got != attachments.Stored {
		t.Fatal("an upload that may still be published was removed", got)
	}
	// The first batch reports a failing upload and cleans the one behind it. The rest
	// needs a second batch.
	age("removed", prepare(), 4)
	later := []attachments.OperationID{prepare(), prepare()}
	for i, operation := range later {
		age(string(articles.Files.ID()), operation, 3-i)
	}
	if got := run(); got != schedule.Failed {
		t.Fatal("an upload on an unknown disk was not reported", got)
	}
	for _, operation := range later {
		if got := state(operation); got != attachments.Cleaned {
			t.Fatal("one failing upload stopped the cleanup", got)
		}
	}
	// A batch of one examines four uploads at most. When all of them fail, the run
	// ends, and the next one goes on behind them.
	for range 4 {
		age("removed", prepare(), 5)
	}
	last := prepare()
	age(string(articles.Files.ID()), last, 1)
	for _, want := range []attachments.State{attachments.Stored, attachments.Cleaned} {
		if got := run(); got != schedule.Failed {
			t.Fatal("uploads on an unknown disk were not reported", got)
		}
		if got := state(last); got != want {
			t.Fatal("wrong end of a run in which a whole batch failed", got)
		}
	}
}
