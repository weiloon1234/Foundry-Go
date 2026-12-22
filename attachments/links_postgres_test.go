package attachments

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	extensionidentity "github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/extensiontest"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/storage/local"
)

// linkingBackend adds link signing to real local storage and records every
// storage request made while links are derived.
type linkingBackend struct {
	storage.Backend
	mu     sync.Mutex
	stats  int
	signed []storage.LinkOptions
	// hold, when set, blocks every signing call until it returns.
	hold func()
}

func (b *linkingBackend) Stat(ctx context.Context, key storage.ObjectKey, options storage.ReadOptions) (storage.ObjectInfo, error) {
	b.mu.Lock()
	b.stats++
	b.mu.Unlock()
	return b.Backend.Stat(ctx, key, options)
}
func (b *linkingBackend) PublicURL(_ context.Context, key storage.ObjectKey) (string, error) {
	return "https://cdn.example/" + key.String(), nil
}
func (b *linkingBackend) TemporaryURL(_ context.Context, key storage.ObjectKey, options storage.LinkOptions) (storage.TemporaryURL, error) {
	b.mu.Lock()
	b.signed = append(b.signed, options)
	hold := b.hold
	b.mu.Unlock()
	if hold != nil {
		hold()
	}
	return storage.NewTemporaryURL("https://signed.example/"+key.String()+"?signature=fixture", time.Now().Add(options.ExpiresIn))
}

// linkedManager binds the test disk to link-signing local storage with public
// visibility, sharing the fixture's database and image engine.
func linkedManager(t *testing.T, f attachmentFixture, registrations ...Registration) (*Manager, *storage.Disk, *linkingBackend) {
	t.Helper()
	backend, err := local.Open(t.Context(), local.DefaultConfig(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	links := &linkingBackend{Backend: backend}
	config := storage.DefaultConfig()
	config.Visibility = storage.Public
	disk, err := testDisk.Bind(links, config)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := storage.NewRegistry(disk)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Dependencies{Store: f.Store, Disks: registry, Image: f.image}, DefaultConfig(), registrations...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Error(err)
		}
		if err := disk.Close(ctx); err != nil {
			t.Error(err)
		}
		if err := backend.Close(); err != nil {
			t.Error(err)
		}
	})
	return m, disk, links
}

func TestPostgresAttachmentLinksDeriveFromLoadedRowsWithoutIO(t *testing.T) {
	f := openAttachments(t)
	m, disk, links := linkedManager(t, f, testSingle.Registration(), testMultiple.Registration())
	owner := member(t, 1)
	for _, text := range []string{"first document", "second document"} {
		if _, err := testMultiple.Add(t.Context(), m, owner, uploadText(text)); err != nil {
			t.Fatal(err)
		}
	}
	files, err := testMultiple.List(t.Context(), m, owner)
	if err != nil || len(files) != 2 {
		t.Fatal(err)
	}
	links.mu.Lock()
	before := links.stats
	links.mu.Unlock()
	urls, err := testMultiple.PublicURLsOf(t.Context(), m, files)
	if err != nil || len(urls) != 2 || urls[0] != "https://cdn.example/"+files[0].key.String() || urls[1] != "https://cdn.example/"+files[1].key.String() {
		t.Fatal("public URLs were not derived in order", err, urls)
	}
	link, err := testMultiple.TemporaryURLOf(t.Context(), m, files[0], storage.LinkOptions{ExpiresIn: time.Minute, ResponseContentDisposition: `attachment; filename="note.txt"`})
	if err != nil || !strings.HasPrefix(link.URL(), "https://signed.example/") {
		t.Fatal("temporary link was not signed", err)
	}
	links.mu.Lock()
	stats, signed := links.stats, append([]storage.LinkOptions(nil), links.signed...)
	links.mu.Unlock()
	if stats != before || len(signed) != 1 || signed[0].Version != files[0].version || signed[0].ResponseContentDisposition != `attachment; filename="note.txt"` {
		t.Fatal("links from loaded rows performed storage I/O or lost their pin", stats-before, signed)
	}
	// A loaded attachment only yields links through its own collection.
	if _, err := testSingle.PublicURLOf(t.Context(), m, files[0]); err == nil {
		t.Fatal("attachment linked through another collection")
	}
	if _, err := testMultiple.TemporaryURLOf(t.Context(), m, files[0], storage.LinkOptions{ExpiresIn: time.Minute, Version: "other"}); err == nil {
		t.Fatal("caller replaced the stored version pin")
	}
	// Streaming reads verify the pinned digest and hold one disk stream slot.
	body, file, err := testMultiple.Open(t.Context(), m, owner, files[1].ID())
	if err != nil || file.ID() != files[1].ID() || disk.Stats().Streams != 1 {
		t.Fatal("attachment stream did not open", err)
	}
	data, err := io.ReadAll(body)
	if closeErr := body.Close(); err != nil || closeErr != nil || string(data) != "second document" {
		t.Fatal("attachment stream changed bytes", err, closeErr)
	}
	if disk.Stats().Streams != 0 {
		t.Fatal("closed attachment stream retained capacity")
	}
}

// Link signing uses the manager's read pool, so Close waits for a blocked
// signer and rejects new signing while the borrowed disk is still live.
func TestPostgresAttachmentLoadedLinkSigningIsAdmittedAndDrained(t *testing.T) {
	t.Run("original", func(t *testing.T) {
		t.Parallel()
		f := openAttachments(t)
		m, _, links := linkedManager(t, f, testMultiple.Registration())
		result, err := testMultiple.Add(t.Context(), m, member(t, 1), uploadText("signed document"))
		if err != nil {
			t.Fatal(err)
		}
		file := attachmentOf(t, result)
		assertLoadedSigningDrains(t, m, links, func(ctx context.Context) (storage.TemporaryURL, error) {
			return testMultiple.TemporaryURLOf(ctx, m, file, storage.LinkOptions{ExpiresIn: time.Minute})
		})
	})
	t.Run("variant", func(t *testing.T) {
		t.Parallel()
		f := openAttachments(t, testPhotos.Registration())
		m, _, links := linkedManager(t, f, testPhotos.Registration())
		result, err := testPhotos.Add(t.Context(), m, member(t, 1), pngUpload(t, 10, 10))
		if err != nil {
			t.Fatal(err)
		}
		file := attachmentOf(t, result)
		assertLoadedSigningDrains(t, m, links, func(ctx context.Context) (storage.TemporaryURL, error) {
			return testPhotos.VariantTemporaryURLOf(ctx, m, file, testPreview, storage.LinkOptions{ExpiresIn: time.Minute})
		})
	})
}

func assertLoadedSigningDrains(t *testing.T, m *Manager, links *linkingBackend, sign func(context.Context) (storage.TemporaryURL, error)) {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	links.mu.Lock()
	links.hold = func() {
		var first bool
		once.Do(func() { first = true })
		if first {
			close(entered)
			<-release
		}
	}
	links.mu.Unlock()
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	signed := make(chan error, 1)
	go func() {
		_, err := sign(context.Background())
		signed <- err
	}()
	select {
	case <-entered:
	case err := <-signed:
		t.Fatal("signing exited before reaching the barrier", err)
	case <-time.After(5 * time.Second):
		t.Fatal("signer did not reach the barrier")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := m.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Close returned %v while a signer still held the disk", err)
	}
	select {
	case <-m.Done():
		t.Error("manager Done closed while a signer was still running")
	default:
	}
	if _, err := sign(context.Background()); err == nil {
		t.Error("a closing manager admitted new link signing")
	}
	unblock()
	<-signed
	select {
	case <-m.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("manager did not finish after the signer exited")
	}
}

// A loaded attachment only yields links through the collection that loaded it,
// including a same-named collection of another owner scope.
func TestPostgresAttachmentLinksRejectForeignOwnerScope(t *testing.T) {
	f := openAttachments(t)
	m, _, _ := linkedManager(t, f, testMultiple.Registration())
	owner := member(t, 1)
	if _, err := testMultiple.Add(t.Context(), m, owner, uploadText("scoped document")); err != nil {
		t.Fatal(err)
	}
	files, err := testMultiple.List(t.Context(), m, owner)
	if err != nil || len(files) != 1 {
		t.Fatal(err)
	}
	alt := extensionidentity.DefineORMOwner("members_alt", extensiontest.MemberIdentity("extension_members"), extensionidentity.OwnerOptions{})
	altDocuments := Define(alt, "documents", Policy{Disk: testDisk, Cardinality: Multiple, MaxFiles: 3, Accepted: []storage.MediaType{"text/plain"}})
	owners, err := extensionidentity.NewRegistry(alt.Registration())
	if err != nil {
		t.Fatal(err)
	}
	altSettings := extensionidentity.DefaultConfig()
	altSettings.Schema = f.Schema
	altStore, err := extensionidentity.New(f.DB, owners, altSettings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := altStore.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	other := f
	other.Store = altStore
	altManager, _, altLinks := linkedManager(t, other, altDocuments.Registration())
	if _, err := altDocuments.TemporaryURLOf(t.Context(), altManager, files[0], storage.LinkOptions{ExpiresIn: time.Minute}); !errors.Is(err, fault.Invalid) {
		t.Errorf("foreign-scope attachment was signed: %v", err)
	}
	altLinks.mu.Lock()
	signed := len(altLinks.signed)
	altLinks.mu.Unlock()
	if signed != 0 {
		t.Errorf("signer saw %d requests for a foreign-scope attachment", signed)
	}
}

var (
	testDrawings       = Define(extensiontest.Members, "drawings", Policy{Disk: testDisk, Cardinality: Multiple, MaxFiles: 3, Accepted: []storage.MediaType{"image/svg+xml"}})
	testTrustedDrawing = Define(extensiontest.Members, "trusted-drawings", Policy{Disk: testDisk, Cardinality: Multiple, MaxFiles: 3, Accepted: []storage.MediaType{"image/svg+xml"}, InlineActiveContent: true})
)

// SVG, HTML and XML run scripts in the serving origin when rendered inline.
func TestPostgresAttachmentScriptCapableFilesAreNeverLinkedInlineByDefault(t *testing.T) {
	f := openAttachments(t)
	m, _, links := linkedManager(t, f, testDrawings.Registration(), testTrustedDrawing.Registration())
	owner := member(t, 1)
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(document.cookie)</script></svg>`
	result, err := testDrawings.Add(t.Context(), m, owner, Upload{Source: strings.NewReader(svg), OriginalName: "drawing.svg"})
	if err != nil {
		t.Fatal(err)
	}
	file := attachmentOf(t, result)
	if file.Info().MediaType != "image/svg+xml" {
		t.Fatal("SVG was not detected", file.Info().MediaType)
	}
	if _, err := testDrawings.PublicURLOf(t.Context(), m, file); !errors.Is(err, ActiveContentRefused) || !errors.Is(err, fault.Invalid) {
		t.Fatal("script-capable file got an inline public URL", err)
	}
	if _, err := testDrawings.PublicURL(t.Context(), m, owner, file.ID()); !errors.Is(err, ActiveContentRefused) {
		t.Fatal("script-capable file got an inline public URL", err)
	}
	if _, err := testDrawings.TemporaryURLOf(t.Context(), m, file, storage.LinkOptions{ExpiresIn: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := testDrawings.TemporaryURLOf(t.Context(), m, file, storage.LinkOptions{ExpiresIn: time.Minute, ResponseContentDisposition: `inline; filename="drawing.svg"`}); !errors.Is(err, ActiveContentRefused) {
		t.Fatal("script-capable file was signed for inline rendering", err)
	}
	if _, err := testDrawings.TemporaryURL(t.Context(), m, owner, file.ID(), time.Minute); err != nil {
		t.Fatal(err)
	}
	links.mu.Lock()
	signed := append([]storage.LinkOptions(nil), links.signed...)
	links.mu.Unlock()
	if len(signed) != 2 || signed[0].ResponseContentDisposition != "attachment" || signed[1].ResponseContentDisposition != "attachment" {
		t.Fatal("signed links to script-capable files do not force a download", signed)
	}
	trusted, err := testTrustedDrawing.Add(t.Context(), m, owner, Upload{Source: strings.NewReader(svg), OriginalName: "drawing.svg"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testTrustedDrawing.PublicURLOf(t.Context(), m, attachmentOf(t, trusted)); err != nil {
		t.Fatal("explicit InlineActiveContent policy was not honored", err)
	}
	for _, media := range []storage.MediaType{"image/svg+xml", "text/html", "application/xhtml+xml", "text/xml", "application/rss+xml", "text/javascript"} {
		if !activeContent(media) {
			t.Fatal("script-capable media not recognized", media)
		}
	}
	for _, media := range []storage.MediaType{"image/png", "application/pdf", "text/plain", "application/json"} {
		if activeContent(media) {
			t.Fatal("passive media treated as script-capable", media)
		}
	}
}

// Signed links to script-capable responses force a download (docs/guides/attachments.md:131-138);
// a response content-type override must not bypass that for a passive stored type.
func TestPostgresAttachmentSignedLinkWithActiveResponseTypeOverrideForcesDownload(t *testing.T) {
	f := openAttachments(t)
	m, _, links := linkedManager(t, f, testMultiple.Registration())
	owner := member(t, 1)
	if _, err := testMultiple.Add(t.Context(), m, owner, uploadText("benign note")); err != nil {
		t.Fatal(err)
	}
	files, err := testMultiple.List(t.Context(), m, owner)
	if err != nil || len(files) != 1 {
		t.Fatal(err)
	}
	longOverride := storage.MediaType("text/html; charset=" + strings.Repeat("x", storage.MaxContentTypeBytes))
	if _, err := testMultiple.TemporaryURLOf(t.Context(), m, files[0], storage.LinkOptions{
		ExpiresIn: time.Minute, ResponseContentType: longOverride, ResponseContentDisposition: "inline",
	}); !errors.Is(err, storage.Invalid) || errors.Is(err, ActiveContentRefused) {
		t.Fatal("oversized override should fail storage validation before the active-content policy", err)
	}
	assertActiveResponseLinksDownload(t, links, func(options storage.LinkOptions) (storage.TemporaryURL, error) {
		return testMultiple.TemporaryURLOf(t.Context(), m, files[0], options)
	})
}

func TestPostgresAttachmentVariantSignedLinkWithActiveResponseTypeOverrideForcesDownload(t *testing.T) {
	f := openAttachments(t)
	m, _, links := linkedManager(t, f, testPhotos.Registration())
	owner := member(t, 1)
	if _, err := testPhotos.Add(t.Context(), m, owner, pngUpload(t, 16, 8)); err != nil {
		t.Fatal(err)
	}
	files, err := testPhotos.List(t.Context(), m, owner)
	if err != nil || len(files) != 1 {
		t.Fatal("expected one ready attachment", err)
	}
	assertActiveResponseLinksDownload(t, links, func(options storage.LinkOptions) (storage.TemporaryURL, error) {
		return testPhotos.VariantTemporaryURLOf(t.Context(), m, files[0], testThumbnail, options)
	})
}

func assertActiveResponseLinksDownload(t *testing.T, links *linkingBackend, sign func(storage.LinkOptions) (storage.TemporaryURL, error)) {
	t.Helper()
	const explicitAttachment = `AtTaChMeNt; filename="download.txt"`
	var expected []storage.LinkOptions
	for _, media := range []storage.MediaType{
		"text/html; charset=utf-8", "application/xhtml+xml", "application/xml", "text/xml", "image/svg+xml",
		"application/x-javascript", "application/javascript", "text/javascript", "application/ecmascript", "text/ecmascript",
	} {
		t.Run(string(media), func(t *testing.T) {
			options := storage.LinkOptions{ExpiresIn: time.Minute, ResponseContentType: media}
			if _, err := sign(options); err != nil {
				t.Fatal("missing disposition should force a download", err)
			}
			options.ResponseContentDisposition = "attachment"
			expected = append(expected, options)
			options.ResponseContentDisposition = explicitAttachment
			if _, err := sign(options); err != nil {
				t.Fatal("valid attachment disposition was refused", err)
			}
			expected = append(expected, options)
			for _, rejected := range []string{"inline", "attachment/invalid", "attachment; broken"} {
				options.ResponseContentDisposition = rejected
				if _, err := sign(options); !errors.Is(err, ActiveContentRefused) {
					t.Errorf("expected active content refusal for disposition %q, got %v", rejected, err)
				}
			}
		})
	}
	links.mu.Lock()
	defer links.mu.Unlock()
	if len(links.signed) != len(expected) {
		t.Fatal("unexpected number of signed links", len(links.signed), len(expected))
	}
	for i, want := range expected {
		got := links.signed[i]
		if got.ResponseContentType != want.ResponseContentType || got.ResponseContentDisposition != want.ResponseContentDisposition {
			t.Errorf("response overrides were signed as %v, want %v", got, want)
		}
	}
}
