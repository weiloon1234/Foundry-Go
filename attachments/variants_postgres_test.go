package attachments

import orm "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/database/lifecycle"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/imaging"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/jobs"
	"github.com/weiloon1234/Foundry-Go/jobs/inline"
	"github.com/weiloon1234/Foundry-Go/jobs/memory"
	"github.com/weiloon1234/Foundry-Go/outbox"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/testkit"
)

var (
	testThumbnail = DefineVariant("thumbnail", imaging.NewPlan().Fit(4, 4, false).Format(imaging.WebP))
	testPreview   = DefineVariant("preview", imaging.NewPlan().Fit(8, 8, false).Format(imaging.JPEG))
	testPhotos    = Define(extensiontest.Members, "photos", Policy{Disk: testDisk, Cardinality: Single, Accepted: []storage.MediaType{"image/png"}, Variants: []Variant{testThumbnail, testPreview}})
)

func pngUpload(t *testing.T, width, height int) Upload {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 13), G: uint8(y * 29), B: 80, A: 255})
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	return Upload{Source: bytes.NewReader(encoded.Bytes()), OriginalName: "photo.png"}
}
func variantRows(t *testing.T, f attachmentFixture, id OperationID) []store.Variant {
	t.Helper()
	var rows []store.Variant
	err := f.Store.Read(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		v := store.Variants
		var err error
		rows, err = orm.All(ctx, tx, store.Variants.Query().Where(orm.Eq(v.FileID, fileID(id))).OrderBy(orm.Asc(v.Name), orm.Asc(v.CreatedAt)))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
func assertVariantsCleaned(t *testing.T, f attachmentFixture, disk *storage.Disk, id OperationID) {
	t.Helper()
	rows := variantRows(t, f, id)
	if len(rows) == 0 {
		t.Fatal("original had no variant journal")
	}
	for _, row := range rows {
		key, err := storage.ParseKey(row.ObjectKey)
		if err != nil {
			t.Fatal(err)
		}
		if row.State != string(VariantCleaned) {
			t.Fatal("variant did not follow its original's lifecycle", row.Name, row.State, row.LastFailure)
		}
		if _, err := disk.Stat(t.Context(), key, storage.ReadOptions{}); !errors.Is(err, storage.NotFound) {
			t.Fatal("cleaned variant object retained", err)
		}
	}
}

func TestPostgresAttachmentVariantsGenerateAndFollowTheOriginal(t *testing.T) {
	f := openAttachments(t)
	m, disk, links := linkedManager(t, f, testPhotos.Registration())
	owner := member(t, 1)
	first, err := testPhotos.Add(t.Context(), m, owner, pngUpload(t, 16, 8))
	if err != nil || first.Publication != Published || first.PendingVariants {
		t.Fatal("synchronous variant generation failed", err)
	}
	original := attachmentOf(t, first)
	thumbnail, ok := original.Variant(testThumbnail)
	if !ok || thumbnail.MediaType != "image/webp" || thumbnail.Width != 4 || thumbnail.Height != 2 || len(original.Variants()) != 2 {
		t.Fatal("published attachment lacks its variants", original.Variants())
	}
	if original.Info().MediaType != "image/png" || original.Info().OriginalName != "photo.png" {
		t.Fatal("variant generation changed the original")
	}
	files, err := testPhotos.List(t.Context(), m, owner)
	if err != nil || len(files) != 1 || len(files[0].Variants()) != 2 {
		t.Fatal("loaded attachment lacks its variants", err)
	}
	links.mu.Lock()
	before := links.stats
	links.mu.Unlock()
	address, err := testPhotos.VariantPublicURLOf(t.Context(), m, files[0], testThumbnail)
	if err != nil || !strings.HasPrefix(address, "https://cdn.example/foundry-attachments/") || !strings.Contains(address, "/variants/") {
		t.Fatal("variant public URL", err, address)
	}
	if _, err := testPhotos.VariantTemporaryURLOf(t.Context(), m, files[0], testPreview, storage.LinkOptions{ExpiresIn: time.Minute}); err != nil {
		t.Fatal(err)
	}
	links.mu.Lock()
	stats := links.stats
	links.mu.Unlock()
	if stats != before {
		t.Fatal("variant links performed storage I/O")
	}
	if _, err := testPhotos.VariantPublicURLOf(t.Context(), m, files[0], DefineVariant("undeclared", imaging.NewPlan())); !errors.Is(err, fault.Invalid) {
		t.Fatal("undeclared variant linked", err)
	}
	for _, stored := range files[0].variants {
		data, _, err := disk.ReadBytes(t.Context(), stored.key, 1<<20, storage.ReadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		info, err := imaging.Inspect(data, f.image.Limits())
		if err != nil || info.Width != stored.info.Width || info.Height != stored.info.Height || storage.MediaType(info.Format.MediaType()) != stored.info.MediaType {
			t.Fatal("stored variant is not the derived image", err)
		}
	}

	// Replacing the original removes its variants with it.
	second, err := testPhotos.Replace(t.Context(), m, owner, pngUpload(t, 8, 8))
	if err != nil || len(second.PendingCleanup) != 0 || len(attachmentOf(t, second).Variants()) != 2 {
		t.Fatal("replacement variants", err)
	}
	assertVariantsCleaned(t, f, disk, first.Operation)

	// A retained original is handed over without its derived variants.
	retained, err := testPhotos.DetachKeepFile(t.Context(), m, owner, attachmentOf(t, second).ID())
	if err != nil || !retained.File.IsSet() {
		t.Fatal("retain", err)
	}
	assertVariantsCleaned(t, f, disk, second.Operation)
	kept, _ := retained.File.Get()
	if _, err := disk.Stat(t.Context(), kept.Key, storage.ReadOptions{}); err != nil {
		t.Fatal("retained original was removed", err)
	}

	// Owner deletion cleans variants before the original.
	other := member(t, 2)
	third, err := testPhotos.Add(t.Context(), m, other, pngUpload(t, 6, 6))
	if err != nil {
		t.Fatal(err)
	}
	err = f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM extension_members WHERE id=2`); err != nil {
			return err
		}
		return Cleanup(ctx, tx, m, extensiontest.Members, other, lifecycle.Delete, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	assertVariantsCleaned(t, f, disk, third.Operation)
	if journal(t, f, third.Operation).State != string(Cleaned) {
		t.Fatal("owner deletion left the original")
	}
}

func TestPostgresAttachmentVariantFailuresKeepCleanupRetryable(t *testing.T) {
	f := openAttachments(t, testPhotos.Registration())
	owner := member(t, 1)
	variantKey := func(key storage.ObjectKey) bool { return strings.Contains(key.String(), "/variants/") }
	// A lost variant acknowledgement never unpublishes the original.
	f.backend.setPut(func(ctx context.Context, key storage.ObjectKey, source io.Reader, options storage.PutOptions) (storage.ObjectInfo, error) {
		if variantKey(key) {
			return storage.ObjectInfo{}, storage.Failure(storage.Unavailable, storage.PutOperation, storage.Unknown, nil)
		}
		return f.backend.Backend.Put(ctx, key, source, options)
	})
	result, err := testPhotos.Add(t.Context(), f.manager, owner, pngUpload(t, 8, 8))
	if err == nil || result.Publication != Published || !result.PendingVariants || len(attachmentOf(t, result).Variants()) != 0 {
		t.Fatal("variant failure changed publication", err)
	}
	f.backend.setPut(nil)
	for _, row := range variantRows(t, f, result.Operation) {
		if row.State != string(VariantUncertain) {
			t.Fatal("unknown variant write was not uncertain", row.State)
		}
	}
	// Explicit generation creates the missing variants; retries are idempotent.
	if err := f.manager.GenerateVariants(t.Context(), result.Operation); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.GenerateVariants(t.Context(), result.Operation); err != nil {
		t.Fatal(err)
	}
	ready := 0
	for _, row := range variantRows(t, f, result.Operation) {
		if row.State == string(VariantReady) {
			ready++
		}
	}
	if ready != 2 {
		t.Fatal("idempotent generation duplicated or missed variants", ready)
	}
	// Aged unresolved variant intents are settled by the ordinary sweep.
	err = f.Store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE foundry_attachment_variants SET updated_at = updated_at - interval '2 hours' WHERE state = $1`, string(VariantUncertain))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.ReconcilePending(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	for _, row := range variantRows(t, f, result.Operation) {
		if row.State != string(VariantReady) && row.State != string(VariantCleaned) {
			t.Fatal("aged variant intent was not settled", row.State)
		}
	}
	// A failed variant deletion keeps the original pending, then retries.
	f.backend.setDelete(func(ctx context.Context, key storage.ObjectKey, options storage.DeleteOptions) error {
		if variantKey(key) {
			return storage.Failure(storage.Unavailable, storage.DeleteOperation, storage.Unchanged, nil)
		}
		return f.backend.Backend.Delete(ctx, key, options)
	})
	change, err := testPhotos.Detach(t.Context(), f.manager, owner, attachmentOf(t, result).ID())
	if err == nil || len(change.PendingCleanup) != 1 || journal(t, f, result.Operation).State != string(CleanupPending) {
		t.Fatal("variant deletion failure did not keep the original pending", err)
	}
	original := journal(t, f, result.Operation)
	key, _ := storage.ParseKey(original.ObjectKey)
	if _, err := f.disk.Stat(t.Context(), key, storage.ReadOptions{}); err != nil {
		t.Fatal("original deleted before its variants", err)
	}
	f.backend.setDelete(nil)
	if state, err := f.manager.Reconcile(t.Context(), result.Operation); err != nil || state.State != Cleaned {
		t.Fatal("cleanup retry", err)
	}
	assertVariantsCleaned(t, f, f.disk, result.Operation)
}

func TestPostgresAttachmentVariantsQueueThroughTypedJob(t *testing.T) {
	f := openAttachmentsWith(t, append(Migrations(), outbox.Migrations()...), nil, nil)
	m, _, _ := linkedManager(t, f, testPhotos.Registration())
	policy := jobs.DefaultPolicy("variants")
	policy.Backoff, policy.Jitter = []time.Duration{time.Millisecond}, 0
	job := DefineVariantJob("attachments.variants", policy)
	declaration, err := job.Declare(m)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := jobs.NewRegistry(declaration)
	if err != nil {
		t.Fatal(err)
	}
	config := memory.DefaultConfig()
	config.Clock = clock.System{}
	backend, err := inline.New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	dispatcher, err := jobs.NewDispatcher(backend, registry, jobs.DefaultDispatchConfig(testkit.Namespace(t)))
	if err != nil {
		t.Fatal(err)
	}
	producer, err := jobs.PrepareOutbox("attachments", dispatcher)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := job.ToOutbox(producer)
	if err != nil {
		t.Fatal(err)
	}
	photos := testPhotos.WithVariantQueue(queue)
	owner := member(t, 1)
	result, err := photos.Add(t.Context(), m, owner, pngUpload(t, 12, 12))
	if err != nil || !result.PendingVariants || len(attachmentOf(t, result).Variants()) != 0 {
		t.Fatal("queued variants were generated synchronously", err)
	}
	var queued int
	err = f.Store.Read(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		return database.ScanOne(ctx, tx, `SELECT count(*) FROM foundry_outbox`, nil, &queued)
	})
	if err != nil || queued != 1 {
		t.Fatal("publication transaction did not enqueue one variant job", err, queued)
	}
	// Deliver the job as a worker would; the handler is idempotent.
	for range 2 {
		if _, err := job.definition.Dispatch(t.Context(), dispatcher, VariantRequest{Operation: result.Operation}, jobs.Options[VariantRequest]{}); err != nil {
			t.Fatal(err)
		}
	}
	files, err := photos.List(t.Context(), m, owner)
	if err != nil || len(files) != 1 || len(files[0].Variants()) != 2 {
		t.Fatal("variant job did not generate variants", err)
	}
	if _, err := photos.VariantPublicURLOf(t.Context(), m, files[0], testPreview); err != nil {
		t.Fatal(err)
	}
	ready := 0
	for _, row := range variantRows(t, f, result.Operation) {
		if row.State == string(VariantReady) {
			ready++
		}
	}
	if ready != 2 {
		t.Fatal("repeated job duplicated variants", ready)
	}
}

func TestPostgresAttachmentVariantRegenerationPagesAndReplaces(t *testing.T) {
	f := openAttachments(t, testPhotos.Registration())
	var operations []OperationID
	for id := int64(1); id <= 3; id++ {
		result, err := testPhotos.Add(t.Context(), f.manager, member(t, id), pngUpload(t, 10, 10))
		if err != nil {
			t.Fatal(err)
		}
		operations = append(operations, result.Operation)
	}
	before := variantRows(t, f, operations[0])
	var regenerated []OperationID
	options := RegenerationOptions{Limit: 2}
	pages := 0
	for {
		page, err := testPhotos.RegenerateVariants(t.Context(), f.manager, options)
		if err != nil || len(page.Failed) != 0 {
			t.Fatal("regeneration failed", err, page.Failed)
		}
		pages++
		regenerated = append(regenerated, page.Regenerated...)
		if page.Next.IsZero() {
			break
		}
		options.Cursor = page.Next
	}
	if pages != 2 || len(regenerated) != 3 {
		t.Fatal("regeneration did not page through every ready attachment", pages, len(regenerated))
	}
	after := variantRows(t, f, operations[0])
	if len(after) != 4 {
		t.Fatal("regeneration did not replace both variants", len(after))
	}
	for _, row := range before {
		index := slices.IndexFunc(after, func(candidate store.Variant) bool { return candidate.ID == row.ID })
		if index < 0 || after[index].State != string(VariantCleaned) {
			t.Fatal("replaced variant was not cleaned")
		}
	}
	// Missing-only regeneration leaves complete attachments unchanged.
	page, err := testPhotos.RegenerateVariants(t.Context(), f.manager, RegenerationOptions{Missing: true, Limit: 10})
	if err != nil || len(page.Regenerated) != 3 || len(variantRows(t, f, operations[0])) != 4 {
		t.Fatal("missing-only regeneration rewrote existing variants", err)
	}
	for _, options := range []RegenerationOptions{{Limit: 0}, {Limit: MaxRegenerationBatch + 1}} {
		if _, err := testPhotos.RegenerateVariants(t.Context(), f.manager, options); !errors.Is(err, fault.Invalid) {
			t.Fatal("unbounded regeneration accepted", err)
		}
	}
	if _, err := f.manager.RegenerateVariants(t.Context(), extensiontest.Members.Name(), testSingle.Name(), RegenerationOptions{Limit: 1}); !errors.Is(err, fault.Invalid) {
		t.Fatal("collection without variants regenerated", err)
	}
}

func readyVariants(t *testing.T, f attachmentFixture, id OperationID) []store.Variant {
	t.Helper()
	var ready []store.Variant
	for _, row := range variantRows(t, f, id) {
		if row.State == string(VariantReady) {
			ready = append(ready, row)
		}
	}
	return ready
}
func assertVariantsStillReady(t *testing.T, f attachmentFixture, id OperationID, previous []store.Variant) {
	t.Helper()
	current := variantRows(t, f, id)
	for _, row := range previous {
		index := slices.IndexFunc(current, func(candidate store.Variant) bool { return candidate.ID == row.ID })
		if index < 0 || current[index].State != string(VariantReady) {
			t.Errorf("variant %s no longer ready", row.Name)
			continue
		}
		key, err := storage.ParseKey(row.ObjectKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.disk.Stat(t.Context(), key, storage.ReadOptions{}); err != nil {
			t.Errorf("object of ready variant %s was deleted: %v", row.Name, err)
		}
	}
}

// Failed regenerations are listed and keep their previous variants: a failed
// second variant must not leave the first already replaced and deleted.
func TestPostgresAttachmentFailedRegenerationKeepsPreviousVariants(t *testing.T) {
	f := openAttachments(t, testPhotos.Registration())
	result, err := testPhotos.Add(t.Context(), f.manager, member(t, 1), pngUpload(t, 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	previous := readyVariants(t, f, result.Operation)
	if len(previous) != 2 {
		t.Fatal("fixture did not generate both variants", len(previous))
	}
	var puts atomic.Int32
	f.backend.setPut(func(ctx context.Context, key storage.ObjectKey, source io.Reader, options storage.PutOptions) (storage.ObjectInfo, error) {
		if strings.Contains(key.String(), "/variants/") && puts.Add(1) == 2 {
			return storage.ObjectInfo{}, storage.Failure(storage.Unavailable, storage.PutOperation, storage.Unchanged, nil)
		}
		return f.backend.Backend.Put(ctx, key, source, options)
	})
	page, err := testPhotos.RegenerateVariants(t.Context(), f.manager, RegenerationOptions{Limit: 10})
	if err != nil || !slices.Contains(page.Failed, result.Operation) {
		t.Fatal("regeneration did not report the failed attachment", err, page)
	}
	assertVariantsStillReady(t, f, result.Operation, previous)
	files, err := testPhotos.List(t.Context(), f.manager, member(t, 1))
	if err != nil || len(files) != 1 || len(files[0].Variants()) != len(previous) {
		t.Fatalf("previous variant set is no longer listed: %v", err)
	}
}

// GenerateVariants generates only variants without a ready file, so a duplicate
// delivery that overlaps the first must not replace the variants it published.
func TestPostgresAttachmentOverlappingMissingOnlyGenerationKeepsReadyVariants(t *testing.T) {
	f := openAttachmentsOn(t, nil, func(inner storage.Backend) storage.Backend {
		return &versionedBackend{Backend: inner, current: make(map[storage.ObjectKey]storage.VersionID), versionOnly: true}
	}, testPhotos.Registration())
	f.backend.setPut(func(ctx context.Context, key storage.ObjectKey, source io.Reader, options storage.PutOptions) (storage.ObjectInfo, error) {
		if strings.Contains(key.String(), "/variants/") {
			return storage.ObjectInfo{}, storage.Failure(storage.Unavailable, storage.PutOperation, storage.Unchanged, nil)
		}
		return f.backend.Backend.Put(ctx, key, source, options)
	})
	result, err := testPhotos.Add(t.Context(), f.manager, member(t, 1), pngUpload(t, 10, 10))
	if err == nil || !result.PendingVariants {
		t.Fatal("fixture did not leave variants pending", err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	var once sync.Once
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	f.backend.setPut(func(ctx context.Context, key storage.ObjectKey, source io.Reader, options storage.PutOptions) (storage.ObjectInfo, error) {
		if strings.Contains(key.String(), "/variants/") && held.CompareAndSwap(false, true) {
			once.Do(func() { close(entered) })
			<-release
		}
		return f.backend.Backend.Put(ctx, key, source, options)
	})
	first := make(chan error, 1)
	go func() { first <- f.manager.GenerateVariants(context.Background(), result.Operation) }()
	<-entered
	if err := f.manager.GenerateVariants(t.Context(), result.Operation); err != nil {
		unblock()
		<-first
		t.Fatal(err)
	}
	completed := readyVariants(t, f, result.Operation)
	unblock()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if len(completed) != 2 {
		t.Fatal("second delivery did not generate both variants", len(completed))
	}
	assertVariantsStillReady(t, f, result.Operation, completed)
	var discarded int
	for _, row := range variantRows(t, f, result.Operation) {
		if row.State != string(VariantCleaned) || row.ObjectVersion == "" {
			continue
		}
		discarded++
		key, err := storage.ParseKey(row.ObjectKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.disk.Stat(t.Context(), key, storage.ReadOptions{Version: storage.VersionID(row.ObjectVersion)}); !errors.Is(err, storage.NotFound) {
			t.Errorf("losing variant version still exists: %v", err)
		}
	}
	if discarded != len(completed) {
		t.Errorf("cleaned %d losing versions, want %d", discarded, len(completed))
	}
}

// Variant cleanup keeps the original in cleanup until every variant is
// confirmed deleted, including a variant whose acknowledgement is still held.
func TestPostgresAttachmentDetachKeepsOriginalWhileVariantWriteIsHeld(t *testing.T) {
	f := openAttachments(t, testPhotos.Registration())
	owner := member(t, 1)
	f.backend.setPut(func(ctx context.Context, key storage.ObjectKey, source io.Reader, options storage.PutOptions) (storage.ObjectInfo, error) {
		if strings.Contains(key.String(), "/variants/") {
			return storage.ObjectInfo{}, storage.Failure(storage.Unavailable, storage.PutOperation, storage.Unchanged, nil)
		}
		return f.backend.Backend.Put(ctx, key, source, options)
	})
	result, err := testPhotos.Add(t.Context(), f.manager, owner, pngUpload(t, 10, 10))
	if err == nil || !result.PendingVariants {
		t.Fatal("fixture did not leave variants pending", err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	var once sync.Once
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	f.backend.setPut(func(ctx context.Context, key storage.ObjectKey, source io.Reader, options storage.PutOptions) (storage.ObjectInfo, error) {
		if !strings.Contains(key.String(), "/variants/") {
			return f.backend.Backend.Put(ctx, key, source, options)
		}
		info, err := f.backend.Backend.Put(ctx, key, source, options)
		if held.CompareAndSwap(false, true) {
			once.Do(func() { close(entered) })
			<-release // the object is stored; its acknowledgement is held
		}
		return info, err
	})
	generated := make(chan error, 1)
	go func() { generated <- f.manager.GenerateVariants(context.Background(), result.Operation) }()
	<-entered
	_, detachErr := testPhotos.Detach(t.Context(), f.manager, owner, attachmentOf(t, result).ID())
	original := journal(t, f, result.Operation)
	key, parseErr := storage.ParseKey(original.ObjectKey)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	_, statErr := f.disk.Stat(t.Context(), key, storage.ReadOptions{})
	unblock()
	<-generated
	if statErr != nil || original.State != string(CleanupPending) {
		t.Errorf("original was deleted (state %s, stat %v, detach %v) while a variant write was unsettled", original.State, statErr, detachErr)
	}
	if state, err := f.manager.Reconcile(t.Context(), result.Operation); err != nil || state.State != Cleaned {
		t.Fatalf("original did not settle after the variant write completed: %v", err)
	}
}

func TestVariantDeclarationsRequireImagesAndUniqueNames(t *testing.T) {
	thumbnail := DefineVariant("thumbnail", imaging.NewPlan().Fit(4, 4, false))
	for _, policy := range []Policy{
		{Disk: testDisk, Cardinality: Single, Accepted: []storage.MediaType{"text/plain"}, Variants: []Variant{thumbnail}},
		{Disk: testDisk, Cardinality: Single, AnyMedia: true, Variants: []Variant{thumbnail}},
		{Disk: testDisk, Cardinality: Single, Accepted: []storage.MediaType{"image/png"}, Variants: []Variant{thumbnail, thumbnail}},
		{Disk: testDisk, Cardinality: Single, Accepted: []storage.MediaType{"image/png"}, Variants: []Variant{DefineVariant("Bad Name", imaging.NewPlan())}},
	} {
		if policy.normalized().Validate() == nil {
			t.Fatal("invalid variant policy accepted")
		}
	}
	if err := (Policy{Disk: testDisk, Cardinality: Single, Accepted: []storage.MediaType{"image/png", "image/jpeg", "image/avif", "image/svg+xml", "image/heic"}, Variants: []Variant{thumbnail}}).normalized().Validate(); err != nil {
		t.Fatal(err)
	}
}

// attachments.md: loading returns only declared variants ("Variants no longer
// declared are not returned"). Regenerating under policies whose variant names
// differ leaves earlier names ready; the loader's row bound must not turn those
// undeclared rows into a failure to read the attachment.
func TestPostgresAttachmentVariantNameChangesKeepAttachmentReadable(t *testing.T) {
	f := openAttachments(t)
	policyOf := func(prefix string, count int) Collection[extensiontest.Member, int64] {
		variants := make([]Variant, 0, count)
		for i := range count {
			variants = append(variants, DefineVariant(VariantName(prefix+string(rune('a'+i))), imaging.NewPlan().Fit(4, 4, false).Format(imaging.PNG)))
		}
		return Define(extensiontest.Members, "photos", Policy{Disk: testDisk, Cardinality: Single, Accepted: []storage.MediaType{"image/png"}, Variants: variants})
	}
	managerOf := func(collection Collection[extensiontest.Member, int64]) *Manager {
		m, err := New(Dependencies{Store: f.Store, Disks: f.registry, Image: f.image, Locales: f.locales}, DefaultConfig(), collection.Registration())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := m.Close(ctx); err != nil {
				t.Error(err)
			}
		})
		return m
	}
	owner := member(t, 1)
	first, second, third := policyOf("first", 8), policyOf("second", 8), policyOf("third", 1)
	if _, err := first.Add(t.Context(), managerOf(first), owner, pngUpload(t, 10, 10)); err != nil {
		t.Fatal(err)
	}
	for _, collection := range []Collection[extensiontest.Member, int64]{second, third} {
		page, err := collection.RegenerateVariants(t.Context(), managerOf(collection), RegenerationOptions{Limit: 10})
		if err != nil || len(page.Failed) != 0 {
			t.Fatal("regeneration failed", err, page.Failed)
		}
	}
	m := managerOf(third)
	files, err := third.List(t.Context(), m, owner)
	if err != nil || len(files) != 1 || len(files[0].Variants()) != 1 {
		t.Errorf("attachment unreadable after variant names changed: %d files, err %v", len(files), err)
	}
}

// Retired declarations leave ready variants of other names on the file. A
// missing-only run must still see the ready rows of the names declared now.
func TestPostgresAttachmentMissingOnlySelectionIgnoresReadyVariantsOfUndeclaredNames(t *testing.T) {
	f := openAttachments(t)
	policyOf := func(prefix string, count int) Collection[extensiontest.Member, int64] {
		variants := make([]Variant, 0, count)
		for i := range count {
			variants = append(variants, DefineVariant(VariantName(prefix+string(rune('a'+i))), imaging.NewPlan().Fit(4, 4, false).Format(imaging.PNG)))
		}
		return Define(extensiontest.Members, "photos", Policy{Disk: testDisk, Cardinality: Single, Accepted: []storage.MediaType{"image/png"}, Variants: variants})
	}
	managerOf := func(collection Collection[extensiontest.Member, int64]) *Manager {
		m, err := New(Dependencies{Store: f.Store, Disks: f.registry, Image: f.image, Locales: f.locales}, DefaultConfig(), collection.Registration())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := m.Close(ctx); err != nil {
				t.Error(err)
			}
		})
		return m
	}
	owner := member(t, 1)
	first, second, third := policyOf("first", 8), policyOf("second", 8), policyOf("third", 1)
	added, err := first.Add(t.Context(), managerOf(first), owner, pngUpload(t, 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	for _, collection := range []Collection[extensiontest.Member, int64]{second, third} {
		page, err := collection.RegenerateVariants(t.Context(), managerOf(collection), RegenerationOptions{Limit: 10})
		if err != nil || len(page.Failed) != 0 {
			t.Fatal("regeneration failed", err, page.Failed)
		}
	}
	// Seventeen ready rows: sixteen retained first, the declared "thirda" inserted last and
	// sorting last, so an insertion-order or ascending-name scan puts it outside a LIMIT 16.
	_, selected, err := managerOf(third).variantSource(t.Context(), fileID(added.Operation), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 0 {
		t.Fatalf("missing-only generation selected %d variants although every declared variant is ready", len(selected))
	}
}
