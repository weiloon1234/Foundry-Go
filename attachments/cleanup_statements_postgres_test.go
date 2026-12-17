package attachments

import (
	"context"
	"strconv"
	"testing"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

func cleanupQueue(t *testing.T, f attachmentFixture) Queue {
	t.Helper()
	job := DefineReconcileJob("attachments.reconcile", jobs.DefaultPolicy("attachments"))
	declaration, err := job.Declare(f.manager)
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
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(testkit.Namespace(t)))
	if err != nil {
		t.Fatal(err)
	}
	producer, err := jobs.PrepareOutboxIn("attachments", dispatcher, f.DB, f.Schema)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := job.ToOutbox(producer)
	if err != nil {
		t.Fatal(err)
	}
	return queue
}

// Retiring an owner's or a collection's files costs the same statements however
// many files there are, and records one cleanup job for each.
func TestPostgresAttachmentRetirementStatementsDoNotGrowWithFiles(t *testing.T) {
	stored := Define(extensiontest.Members, "gallery", Policy{Disk: testDisk, Cardinality: Multiple, MaxFiles: 12, Accepted: []storage.MediaType{"text/plain"}})
	f := openAttachmentsWith(t, append(Migrations(), outbox.Migrations()...), nil, nil, stored.Registration())
	queue := cleanupQueue(t, f)
	collection := stored.WithReconciliation(queue)
	counts := make(map[string][]int64)
	files := 0
	for i, size := range []int{2, 12} {
		for j, name := range []string{"owner", "clear"} {
			id := int64(i*2 + j + 1)
			owner := member(t, id)
			for n := range size {
				addText(t, f, stored, owner, name+strconv.Itoa(n))
			}
			files += size
			ctx, scope := f.Detector.Begin(t.Context())
			err := f.Store.Write(ctx, func(ctx context.Context, tx *database.Tx) error {
				before := f.Queries.Load()
				defer func() { counts[name] = append(counts[name], f.Queries.Load()-before) }()
				if name == "clear" {
					_, err := collection.ClearIn(ctx, tx, f.manager, owner)
					return err
				}
				if _, err := tx.Exec(ctx, `DELETE FROM extension_members WHERE id=$1`, id); err != nil {
					return err
				}
				return Cleanup(ctx, tx, f.manager, extensiontest.Members, owner, lifecycle.Delete, &queue)
			})
			if err != nil {
				t.Fatal(name, size, err)
			}
			if report := scope.Report(); len(report.Violations) != 0 || report.Overflow {
				t.Fatalf("%s of %d files repeats statements: %+v", name, size, report)
			}
		}
	}
	for name, count := range counts {
		if count[0] == 0 || count[0] != count[1] {
			t.Errorf("%s statements grew with files: %v", name, count)
		}
	}
	var cleaned, queued int
	if err := f.Store.Read(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		return database.ScanOne(ctx, tx, `SELECT (SELECT count(*) FROM foundry_attachments WHERE state='cleaned'), (SELECT count(DISTINCT payload::text) FROM foundry_outbox)`, nil, &cleaned, &queued)
	}); err != nil {
		t.Fatal(err)
	}
	if cleaned != files || queued != files {
		t.Fatalf("files=%d cleaned=%d jobs=%d", files, cleaned, queued)
	}
}
