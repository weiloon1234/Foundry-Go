package attachments

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/storage"
)

// journaledUpload stores one unpublished file and moves its journal row to state,
// disk and age, as an earlier release, another process or an interruption left it.
func journaledUpload(t *testing.T, f attachmentFixture, state State, disk storage.DiskID, age time.Duration) OperationID {
	t.Helper()
	prepared, err := testSingle.Prepare(t.Context(), f.manager, member(t, 1), uploadText("bytes"))
	if err != nil {
		t.Fatal(err)
	}
	executeSQL(t, f, `UPDATE foundry_attachments SET state=$1, disk=$2, updated_at=now()-$3::interval WHERE id=$4`, string(state), string(disk), age.String(), prepared.Operation().String())
	return prepared.Operation()
}

func executeSQL(t *testing.T, f attachmentFixture, statement string, values ...any) {
	t.Helper()
	if err := f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		_, err := tx.Exec(ctx, statement, values...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func storedObject(t *testing.T, f attachmentFixture, key string) bool {
	t.Helper()
	parsed, err := storage.ParseKey(key)
	if err != nil {
		t.Fatal(err)
	}
	present, err := f.disk.Exists(t.Context(), parsed)
	if err != nil {
		t.Fatal(err)
	}
	return present
}

// Rows that fail in every run keep their place at the front of the journal. They
// must cost no other row its cleanup, in one process and in a fresh one.
func TestPostgresSweepPassesRowsThatAlwaysFail(t *testing.T) {
	f := openAttachments(t)
	var broken []OperationID
	for _, age := range []time.Duration{9 * time.Hour, 8 * time.Hour, 7 * time.Hour} {
		broken = append(broken, journaledUpload(t, f, CleanupPending, "removed", age))
	}
	corrupt := journaledUpload(t, f, Writing, testDisk.ID(), 6*time.Hour)
	executeSQL(t, f, `UPDATE foundry_attachments SET width=1 WHERE id=$1`, corrupt.String())
	broken = append(broken, corrupt)
	before := make([]store.File, len(broken))
	for i, id := range broken {
		before[i] = journal(t, f, id)
	}
	retired := journaledUpload(t, f, CleanupPending, testDisk.ID(), 5*time.Hour)
	abandoned := journaledUpload(t, f, Stored, testDisk.ID(), 4*time.Hour)
	later := journaledUpload(t, f, CleanupPending, testDisk.ID(), 3*time.Hour)

	results, err := f.manager.ReconcilePending(t.Context(), 2)
	if !errors.Is(err, fault.Missing) || !errors.Is(err, fault.Invalid) {
		t.Fatal("sweep hid the failure of a row", err)
	}
	if len(results) != len(broken)+2 {
		t.Fatal("sweep did not report every examined row", len(results))
	}
	for _, id := range []OperationID{retired, abandoned} {
		if row := journal(t, f, id); row.State != string(Cleaned) || storedObject(t, f, row.ObjectKey) {
			t.Fatal("a row behind failing rows was not cleaned", row.State)
		}
	}
	if row := journal(t, f, later); row.State != string(CleanupPending) {
		t.Fatal("sweep settled more rows than its limit", row.State)
	}
	if _, err := f.manager.ReconcilePending(t.Context(), 2); err != nil {
		t.Fatal("sweep did not continue behind the rows it had examined", err)
	}
	if row := journal(t, f, later); row.State != string(Cleaned) {
		t.Fatal("next sweep missed the next row", row.State)
	}
	for i, id := range broken {
		if row := journal(t, f, id); row.State != before[i].State || !row.UpdatedAt.UTC().Equal(before[i].UpdatedAt.UTC()) || !storedObject(t, f, row.ObjectKey) {
			t.Fatal("a failing row lost its state, age or object", row.State)
		}
	}
}

// One call examines a bounded number of rows. More failing rows than that must
// neither hide the rows behind them nor be forgotten.
func TestPostgresSweepContinuesBehindItsLastRow(t *testing.T) {
	f := openAttachments(t)
	for i := range 2*sweepReads + 1 {
		journaledUpload(t, f, CleanupPending, "removed", time.Duration(48-i)*time.Hour)
	}
	retired := journaledUpload(t, f, CleanupPending, testDisk.ID(), time.Hour)
	for call, want := range []int{sweepReads, sweepReads, 2} {
		results, err := f.manager.ReconcilePending(t.Context(), 1)
		if len(results) != want || !errors.Is(err, fault.Missing) {
			t.Fatal("sweep examined other rows than expected", call, len(results), err)
		}
	}
	if row := journal(t, f, retired); row.State != string(Cleaned) {
		t.Fatal("failing rows hid a row in every sweep", row.State)
	}
	// The disk is registered again: the next round reaches the oldest rows first.
	executeSQL(t, f, `UPDATE foundry_attachments SET disk=$1`, string(testDisk.ID()))
	for range 2*sweepReads + 1 {
		if _, err := f.manager.ReconcilePending(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
	}
	// An empty rest of the journal starts at the front within the same call.
	oldest := journaledUpload(t, f, CleanupPending, testDisk.ID(), 72*time.Hour)
	if _, err := f.manager.ReconcilePending(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if row := journal(t, f, oldest); row.State != string(Cleaned) {
		t.Fatal("sweep did not return to the front", row.State)
	}
	if results, err := f.manager.ReconcilePending(t.Context(), 1); err != nil || len(results) != 0 {
		t.Fatal("rows remained after every sweep", len(results), err)
	}
}

// Files that only wait for CleanupGrace take no part in a sweep: they neither
// delay an abandoned upload nor lose their object early.
func TestPostgresSweepLeavesWaitingFilesAlone(t *testing.T) {
	f := openAttachments(t)
	const grace = 72 * time.Hour
	now := time.Now().UTC()
	var waiting []OperationID
	for range 3 {
		waiting = append(waiting, journaledUpload(t, f, CleanupPending, testDisk.ID(), 2*time.Hour))
	}
	abandoned := journaledUpload(t, f, Stored, testDisk.ID(), time.Hour)
	manager := cleanupManagerAt(t, f, now, grace, testSingle.Registration())
	results, err := manager.ReconcilePending(t.Context(), 1)
	if err != nil || len(results) != 1 || results[0].Operation != abandoned || results[0].State != CleanupPending {
		t.Fatal("waiting files delayed an abandoned upload", results, err)
	}
	early := cleanupManagerAt(t, f, now.Add(grace-2*time.Hour-time.Minute), grace, testSingle.Registration())
	if results, err := early.ReconcilePending(t.Context(), 10); err != nil || len(results) != 0 {
		t.Fatal("a waiting file was examined", results, err)
	}
	for _, id := range append(waiting, abandoned) {
		if row := journal(t, f, id); row.State != string(CleanupPending) || row.Attempts != 0 || !storedObject(t, f, row.ObjectKey) {
			t.Fatal("a file was removed before its grace", row.State)
		}
	}
	mature := cleanupManagerAt(t, f, now.Add(grace+time.Minute), grace, testSingle.Registration())
	if results, err := mature.ReconcilePending(t.Context(), 10); err != nil || len(results) != 4 {
		t.Fatal("mature files were not cleaned", results, err)
	}
	for _, id := range append(waiting, abandoned) {
		if row := journal(t, f, id); row.State != string(Cleaned) || storedObject(t, f, row.ObjectKey) {
			t.Fatal("a mature file remained", row.State)
		}
	}
}

// statBackend runs onStat before the first inspection of an object.
type statBackend struct {
	storage.Backend
	inspected atomic.Bool
	onStat    func()
}

func (b *statBackend) Stat(ctx context.Context, key storage.ObjectKey, options storage.ReadOptions) (storage.ObjectInfo, error) {
	if b.onStat != nil && b.inspected.CompareAndSwap(false, true) {
		b.onStat()
	}
	return b.Backend.Stat(ctx, key, options)
}

// Two sweeps can run at once, for example an own job beside the maintenance task. A
// row that the other one has settled, or settles now, is no failure of this one.
func TestPostgresSweepsAtOnce(t *testing.T) {
	backend := &statBackend{}
	f := openAttachmentsOn(t, nil, func(inner storage.Backend) storage.Backend {
		backend.Backend = inner
		return backend
	})
	first := journaledUpload(t, f, Writing, testDisk.ID(), 6*time.Hour)
	settled := journaledUpload(t, f, Writing, testDisk.ID(), 5*time.Hour)
	running := journaledUpload(t, f, Uncertain, testDisk.ID(), 4*time.Hour)
	other := cleanupManagerAt(t, f, time.Now().UTC(), 0, testSingle.Registration())
	backend.onStat = func() {
		executeSQL(t, f, `UPDATE foundry_attachments SET updated_at=now() WHERE id=$1`, running.String())
		if results, err := other.ReconcilePending(t.Context(), 10); err != nil || len(results) != 1 || results[0].Operation != settled {
			t.Error("the other sweep did not settle its row", results, err)
		}
	}
	results, err := f.manager.ReconcilePending(t.Context(), 10)
	if err != nil || len(results) != 3 {
		t.Fatal("a row of the other sweep was a failure", results, err)
	}
	for i, want := range []ReconcileResult{{Operation: first, State: Cleaned}, {Operation: settled, State: Cleaned}, {Operation: running, State: Uncertain}} {
		row := journal(t, f, want.Operation)
		if results[i].Operation != want.Operation || results[i].State != want.State || row.State != string(want.State) || storedObject(t, f, row.ObjectKey) != (want.State == Uncertain) {
			t.Error("sweep reported another state than the journal", i, results[i], row.State)
		}
	}
}

// The rows of an upload that this process still writes look like those of an ended
// writer once they are old enough. A sweep during each write must leave them alone.
func TestPostgresSweepSkipsActiveWriters(t *testing.T) {
	f := openAttachments(t, testPhotos.Registration())
	writes := 0
	f.backend.setPut(func(ctx context.Context, key storage.ObjectKey, source io.Reader, options storage.PutOptions) (storage.ObjectInfo, error) {
		writes++
		if err := ageAttachmentIntents(t.Context(), f); err != nil {
			t.Error(err)
		}
		if results, err := f.manager.ReconcilePending(t.Context(), 10); err != nil || len(results) != 0 {
			t.Error("sweep examined an upload that is still being written", results, err)
		}
		return f.backend.Backend.Put(ctx, key, source, options)
	})
	result, err := testPhotos.Add(t.Context(), f.manager, member(t, 1), pngUpload(t, 16, 8))
	if err != nil || result.Publication != Published || result.PendingVariants {
		t.Fatal("sweep disturbed a running upload", err)
	}
	rows := variantRows(t, f, result.Operation)
	for _, row := range rows {
		if row.State != string(VariantReady) || !storedObject(t, f, row.ObjectKey) {
			t.Fatal("sweep settled a variant that was still being written", row.Name, row.State)
		}
	}
	if writes != 3 || len(rows) != 2 {
		t.Fatal("upload did not write its original and both variants", writes, len(rows))
	}
}

// An original whose variants still wait for their grace stays in cleanup without a
// failure. It takes no place of the row behind it.
func TestPostgresSweepPassesAnOriginalThatWaitsForItsVariants(t *testing.T) {
	f := openAttachments(t, testPhotos.Registration())
	const grace = 72 * time.Hour
	result, err := testPhotos.Add(t.Context(), f.manager, member(t, 1), pngUpload(t, 16, 8))
	if err != nil {
		t.Fatal(err)
	}
	executeSQL(t, f, `UPDATE foundry_attachments SET state='cleanup', updated_at=now()-interval '80 hours' WHERE id=$1`, result.Operation.String())
	abandoned := journaledUpload(t, f, Stored, testDisk.ID(), 2*time.Hour)
	manager := cleanupManagerAt(t, f, time.Now().UTC(), grace, testSingle.Registration(), testPhotos.Registration())
	results, err := manager.ReconcilePending(t.Context(), 1)
	if err != nil || len(results) != 2 || results[0].Operation != result.Operation || results[1].Operation != abandoned || results[1].State != CleanupPending {
		t.Fatal("a waiting original took the place of an abandoned upload", results, err)
	}
	for _, id := range []OperationID{result.Operation, abandoned} {
		if row := journal(t, f, id); row.State != string(CleanupPending) || !storedObject(t, f, row.ObjectKey) {
			t.Fatal("a file was removed before its grace", row.State)
		}
	}
}

// A process can end between the commit that retires a file and the cleanup after
// it. The variants then still say ready. The sweep that finds them starts their
// grace, and the original waits for them, so that nothing is removed early.
func TestPostgresSweepGivesInterruptedVariantsTheirFullGrace(t *testing.T) {
	f := openAttachments(t, testPhotos.Registration())
	const grace = 72 * time.Hour
	result, err := testPhotos.Add(t.Context(), f.manager, member(t, 1), pngUpload(t, 16, 8))
	if err != nil {
		t.Fatal(err)
	}
	retiredAt := time.Now().UTC().Add(time.Hour)
	executeSQL(t, f, `UPDATE foundry_attachments SET state='cleanup', updated_at=$1 WHERE id=$2`, retiredAt, result.Operation.String())
	kept := func(variants VariantState) {
		t.Helper()
		if row := journal(t, f, result.Operation); row.State != string(CleanupPending) || !storedObject(t, f, row.ObjectKey) {
			t.Fatal("original was removed before its variants", row.State)
		}
		for _, row := range variantRows(t, f, result.Operation) {
			if row.State != string(variants) || !storedObject(t, f, row.ObjectKey) {
				t.Fatal("variant was removed before its grace", row.State)
			}
		}
	}
	sweep := func(at time.Time) {
		t.Helper()
		if _, err := cleanupManagerAt(t, f, at, grace, testPhotos.Registration()).ReconcilePending(t.Context(), 10); err != nil {
			t.Fatal(err)
		}
	}
	found := retiredAt.Add(grace)
	sweep(found.Add(-time.Second))
	kept(VariantReady)
	sweep(found)
	kept(VariantCleanup)
	sweep(found.Add(grace - time.Second))
	kept(VariantCleanup)
	sweep(found.Add(grace))
	assertVariantsCleaned(t, f, f.disk, result.Operation)
	if row := journal(t, f, result.Operation); row.State != string(Cleaned) || storedObject(t, f, row.ObjectKey) {
		t.Fatal("original remained after its variants", row.State)
	}
}

func TestPostgresSweepPassesVariantsThatAlwaysFail(t *testing.T) {
	f := openAttachments(t, testPhotos.Registration())
	const grace = time.Hour
	now := time.Now().UTC()
	manager := cleanupManagerAt(t, f, now, grace, testPhotos.Registration())
	if _, err := testPhotos.Add(t.Context(), manager, member(t, 1), pngUpload(t, 16, 8)); err != nil {
		t.Fatal(err)
	}
	// Two rounds retire four variants, and their grace keeps them in cleanup.
	for range 2 {
		if _, err := testPhotos.RegenerateVariants(t.Context(), manager, RegenerationOptions{Limit: 1}); err != nil {
			t.Fatal(err)
		}
	}
	executeSQL(t, f, `UPDATE foundry_attachment_variants SET disk='removed', updated_at=updated_at-interval '2 hours'
		WHERE id IN (SELECT id FROM foundry_attachment_variants WHERE state='cleanup' ORDER BY id LIMIT 3)`)
	pending := func(disk string) (count int) {
		t.Helper()
		if err := f.Store.Read(t.Context(), func(ctx context.Context, tx *database.Tx) error {
			return database.ScanOne(ctx, tx, `SELECT count(*) FROM foundry_attachment_variants WHERE state='cleanup' AND disk=$1`, []any{disk}, &count)
		}); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if pending("removed") != 3 || pending(string(testDisk.ID())) != 1 {
		t.Fatal("variant fixture is incomplete")
	}
	waiting := cleanupManagerAt(t, f, now.Add(grace-time.Second), grace, testPhotos.Registration())
	if _, err := waiting.ReconcilePending(t.Context(), 1); err == nil {
		t.Fatal("sweep hid a failing variant")
	}
	if pending(string(testDisk.ID())) != 1 {
		t.Fatal("variant removed before its grace")
	}
	mature := cleanupManagerAt(t, f, now.Add(grace), grace, testPhotos.Registration())
	if _, err := mature.ReconcilePending(t.Context(), 1); err == nil {
		t.Fatal("sweep hid a failing variant")
	}
	if pending(string(testDisk.ID())) != 0 || pending("removed") != 3 {
		t.Fatal("failing variants hid the variant behind them")
	}
}

// A tombstoned object that storage refuses to delete must not hold its page of the
// object sweep for good.
func TestPostgresObjectSweepPassesAPageThatAlwaysFails(t *testing.T) {
	f, backend := openR2Attachments(t)
	var keys []storage.ObjectKey
	for i := range 3 {
		file := addText(t, f, testSingle, member(t, int64(i+1)), "late")
		row := journal(t, f, file.Operation)
		key, err := storage.ParseKey(row.ObjectKey)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	// The files were cleaned, and a slow provider wrote their objects afterwards.
	executeSQL(t, f, `UPDATE foundry_attachments SET state='cleaned'`)
	backend.age(keys...)
	first := keys[0]
	for _, key := range keys[1:] {
		if key.String() < first.String() {
			first = key
		}
	}
	f.backend.setDelete(func(ctx context.Context, key storage.ObjectKey, options storage.DeleteOptions) error {
		if key == first {
			return storage.Failure(storage.Unavailable, storage.DeleteOperation, storage.Unchanged, nil)
		}
		return f.backend.Backend.Delete(ctx, key, options)
	})
	manager := peerAttachments(t, f, testSingle.Registration())
	failures := 0
	for range 5 {
		if _, err := manager.ReconcilePending(t.Context(), 1); err != nil {
			failures++
		}
	}
	for _, key := range keys {
		if storedObject(t, f, key.String()) != (key == first) {
			t.Fatal("one refused object kept its whole pass from the others")
		}
	}
	if failures != 3 {
		t.Fatal("sweep did not try the page twice and again in the next pass", failures)
	}
	f.backend.setDelete(nil)
	for range 3 {
		if _, err := manager.ReconcilePending(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
	}
	assertObjectAbsent(t, f.disk, first)
}
