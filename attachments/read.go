package attachments

import orm "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"context"
	"crypto/sha256"
	"hash"
	"io"
	"mime"
	"slices"
	"strings"
	"time"

	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/imaging"
	"github.com/weiloon1234/Foundry-Go/internal/atomicfile"
	store "github.com/weiloon1234/Foundry-Go/internal/attachmentstore"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/storage"
	"github.com/weiloon1234/Foundry-Go/value"
)

const (
	// MaxBatchFiles is the most files one Load, LoadLocalized, Matching or PublicURLsOf call handles. Loading or matching
	// more fails with fault.Conflict and PublicURLsOf with fault.Invalid. Slot loading splits its owners to fit.
	MaxBatchFiles = 4096
	// MaxBatchPropertiesBytes is the most property JSON, summed over its files, that one load returns. Above it Load fails
	// with fault.Conflict; slot loading retries with fewer owners, which cannot split the files of a single owner.
	MaxBatchPropertiesBytes = 4 << 20
)

// errBatchLimit reports a batch beyond MaxBatchFiles or MaxBatchPropertiesBytes;
// slot loading retries such a batch in smaller parts.
var errBatchLimit = attachmentFailure(fault.Conflict, "attachment batch exceeds its row or property limit")

// Batch is a bounded snapshot of ready attachments and owner visibility; lookups
// perform no I/O.
type Batch[M any, K comparable] struct {
	collection Collection[M, K]
	active     map[string]bool
	files      map[string][]Attachment[M, K]
	// subjects are the subject keys of the loaded owners, in load order.
	subjects []string
}

// Get returns an independent slice of loaded ready attachments; inactive or unloaded
// owners return not found.
func (b Batch[M, K]) Get(owner model.Reference[M, K]) ([]Attachment[M, K], error) {
	if b.active == nil || b.files == nil {
		return nil, invalid()
	}
	subject, err := b.collection.definition.owner.SubjectKey(owner)
	if err != nil {
		return nil, err
	}
	return b.get(subject)
}

// getAt returns the files of the i-th loaded owner with the subject key
// derived while loading.
func (b Batch[M, K]) getAt(i int) ([]Attachment[M, K], error) {
	if b.active == nil || b.files == nil || i < 0 || i >= len(b.subjects) {
		return nil, invalid()
	}
	return b.get(b.subjects[i])
}
func (b Batch[M, K]) get(subject string) ([]Attachment[M, K], error) {
	if !b.active[subject] {
		return nil, safeerror.Owned(string(database.NotFound), database.NotFound)
	}
	return slices.Clone(b.files[subject]), nil
}

// Load snapshots owner visibility and ready attachments within the shared row and
// property budgets.
func (c Collection[M, K]) Load(ctx context.Context, m *Manager, owners []model.Reference[M, K]) (Batch[M, K], error) {
	if err := c.check(m); err != nil {
		return Batch[M, K]{}, err
	}
	var result Batch[M, K]
	err := m.reads.Run(ctx, "attachment batch", func(ctx context.Context) error {
		var err error
		result, err = c.loadRows(ctx, m, owners, value.Optional[ID[M]]{})
		return err
	})
	if err != nil {
		return Batch[M, K]{}, err
	}
	return result, nil
}
func (c Collection[M, K]) loadRows(ctx context.Context, m *Manager, owners []model.Reference[M, K], only value.Optional[ID[M]]) (Batch[M, K], error) {
	var result Batch[M, K]
	err := m.store.Read(ctx, func(ctx context.Context, tx *database.Tx) error {
		locale, err := c.localeName(ctx, m)
		if err != nil {
			return err
		}
		result, err = c.scanRows(ctx, tx, m, owners, []string{locale}, only)
		return err
	})
	if err != nil {
		return Batch[M, K]{}, err
	}
	return result, nil
}

// scanRows is shared by exact-locale and all-locale reads. Owner visibility and
// attachment rows use the same transaction and bounded budget.
func (c Collection[M, K]) scanRows(ctx context.Context, tx *database.Tx, m *Manager, owners []model.Reference[M, K], locales []string, only value.Optional[ID[M]]) (Batch[M, K], error) {
	if id, ok := only.Get(); ok && id.IsZero() {
		return Batch[M, K]{}, invalid()
	}
	active, subjects, err := c.definition.owner.ActiveSubjects(ctx, tx, m.store.Registry(), owners)
	if err != nil {
		return Batch[M, K]{}, err
	}
	result := Batch[M, K]{collection: c, active: active, files: make(map[string][]Attachment[M, K], len(active)), subjects: subjects}
	if len(active) == 0 {
		return result, nil
	}
	keys := make([]string, 0, len(active))
	for key := range active {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	f := store.Files
	q := store.Files.Query().Where(orm.Eq(f.Scope, c.definition.owner.Scope()), orm.In(f.SubjectKey, keys...), orm.Eq(f.Collection, string(c.Name())), orm.In(f.Locale, locales...), orm.Eq(f.State, string(Ready)))
	if id, ok := only.Get(); ok {
		q = q.Where(orm.Eq(f.ID, model.IDFromBytes[store.File](id.Bytes())))
	}
	count, bytes := 0, 0
	counts := make(map[string]map[string]int, len(active))
	// Writes enforce Policy.MaxFiles. Rows stored under a higher cap stay
	// readable up to the framework bound.
	limit := MaxCollectionFiles
	if c.definition.policy.Cardinality == Single {
		limit = 1
	}
	err = orm.Each(ctx, tx, q.OrderBy(orm.Asc(f.SubjectKey), orm.Asc(f.Locale), orm.Asc(f.SortOrder), orm.Asc(f.ID)).Limit(MaxBatchFiles+1), func(row store.File) error {
		count++
		properties, err := row.Properties.Text()
		if err != nil {
			return err
		}
		bytes += len(properties)
		if count > MaxBatchFiles || bytes > MaxBatchPropertiesBytes {
			return errBatchLimit
		}
		if !active[row.SubjectKey] {
			return invalid()
		}
		selected := c
		if c.definition.policy.Localized {
			selected = c.ForLocale(i18n.LocaleID(row.Locale))
		}
		file, err := selected.attachment(m, row)
		if err != nil {
			return err
		}
		if counts[row.SubjectKey] == nil {
			counts[row.SubjectKey] = make(map[string]int)
		}
		counts[row.SubjectKey][row.Locale]++
		if counts[row.SubjectKey][row.Locale] > limit {
			return attachmentFailure(fault.Conflict, "stored attachment cardinality differs from its collection")
		}
		result.files[row.SubjectKey] = append(result.files[row.SubjectKey], file)
		return nil
	})
	if err != nil {
		return Batch[M, K]{}, err
	}
	if err := c.loadVariants(ctx, tx, result.files); err != nil {
		return Batch[M, K]{}, err
	}
	return result, nil
}

// List returns ready attachments for owner in collection order.
func (c Collection[M, K]) List(ctx context.Context, m *Manager, owner model.Reference[M, K]) ([]Attachment[M, K], error) {
	batch, err := c.Load(ctx, m, []model.Reference[M, K]{owner})
	if err != nil {
		return nil, err
	}
	return batch.Get(owner)
}

// ListIn returns ready attachments for owner in collection order through tx,
// a transaction of the extension store's pool, including its uncommitted changes.
// Reads preserve tx's isolation level and do not lock the owner; lock it before
// checking an invariant that a subsequent mutation must preserve.
func (c Collection[M, K]) ListIn(ctx context.Context, tx *database.Tx, m *Manager, owner model.Reference[M, K]) ([]Attachment[M, K], error) {
	if err := c.check(m); err != nil {
		return nil, err
	}
	if err := m.joinable(tx); err != nil {
		return nil, err
	}
	var batch Batch[M, K]
	err := m.reads.Run(ctx, "attachment batch", func(ctx context.Context) error {
		locale, err := c.localeName(ctx, m)
		if err != nil {
			return err
		}
		return m.store.Join(ctx, tx, func(ctx context.Context, tx *database.Tx) error {
			var err error
			batch, err = c.scanRows(ctx, tx, m, []model.Reference[M, K]{owner}, []string{locale}, value.Optional[ID[M]]{})
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return batch.Get(owner)
}

// FirstIn returns the first ready attachment in collection order through tx,
// or an unset value for an empty collection; see ListIn.
func (c Collection[M, K]) FirstIn(ctx context.Context, tx *database.Tx, m *Manager, owner model.Reference[M, K]) (value.Optional[Attachment[M, K]], error) {
	files, err := c.ListIn(ctx, tx, m, owner)
	if err != nil {
		return value.Optional[Attachment[M, K]]{}, err
	}
	if len(files) == 0 {
		return value.Optional[Attachment[M, K]]{}, nil
	}
	return value.Set(files[0]), nil
}

// First returns the first ready attachment in collection order, or an unset value for
// an empty collection.
func (c Collection[M, K]) First(ctx context.Context, m *Manager, owner model.Reference[M, K]) (value.Optional[Attachment[M, K]], error) {
	files, err := c.List(ctx, m, owner)
	if err != nil {
		return value.Optional[Attachment[M, K]]{}, err
	}
	if len(files) == 0 {
		return value.Optional[Attachment[M, K]]{}, nil
	}
	return value.Set(files[0]), nil
}
func (c Collection[M, K]) find(ctx context.Context, m *Manager, owner model.Reference[M, K], id ID[M]) (Attachment[M, K], error) {
	batch, err := c.loadRows(ctx, m, []model.Reference[M, K]{owner}, value.Set(id))
	if err != nil {
		return Attachment[M, K]{}, err
	}
	files, err := batch.Get(owner)
	if err != nil {
		return Attachment[M, K]{}, err
	}
	if len(files) != 1 {
		return Attachment[M, K]{}, safeerror.Owned(string(database.NotFound), database.NotFound)
	}
	return files[0], nil
}

// Find loads one ready attachment belonging to owner and this collection, returning not
// found when absent.
func (c Collection[M, K]) Find(ctx context.Context, m *Manager, owner model.Reference[M, K], id ID[M]) (Attachment[M, K], error) {
	if err := c.check(m); err != nil {
		return Attachment[M, K]{}, err
	}
	var result Attachment[M, K]
	err := m.reads.Run(ctx, "attachment lookup", func(ctx context.Context) error { var err error; result, err = c.find(ctx, m, owner, id); return err })
	if err != nil {
		return Attachment[M, K]{}, err
	}
	return result, nil
}

func readBytes[M any, K comparable](ctx context.Context, m *Manager, file Attachment[M, K], maximum int64) ([]byte, error) {
	if maximum < 1 || maximum > MaxBufferedBytes || file.info.Size > maximum {
		return nil, storageFailure(storage.LimitExceeded, storage.OpenOperation, storage.NotApplicable, nil)
	}
	disk, err := m.disks.Disk(file.disk)
	if err != nil {
		return nil, err
	}
	data, info, err := disk.ReadBytes(ctx, file.key, maximum, storage.ReadOptions{IfMatch: file.etag, Version: file.version})
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != file.info.Size {
		return nil, storageFailure(storage.IntegrityFailed, storage.OpenOperation, storage.NotApplicable, nil)
	}
	if !diskVerified(info, file.digest) && storage.SHA256(sha256.Sum256(data)) != file.digest {
		return nil, storageFailure(storage.IntegrityFailed, storage.OpenOperation, storage.NotApplicable, nil)
	}
	return data, nil
}

// diskVerified reports a complete read whose stored full-object checksum
// equals the attachment pin. The disk reader verified those bytes, so hashing them
// again is unnecessary.
func diskVerified(info storage.ReadInfo, digest storage.SHA256) bool {
	checksum, ok := info.Object.Checksum.Get()
	return ok && checksum == digest && info.Offset == 0 && info.Length == info.Object.Size
}

// ReadBytes reads a ready pinned object within maximum and verifies its length and
// full-object digest.
func (c Collection[M, K]) ReadBytes(ctx context.Context, m *Manager, owner model.Reference[M, K], id ID[M], maximum int64) ([]byte, error) {
	if err := c.check(m); err != nil {
		return nil, err
	}
	if maximum < 1 || maximum > MaxBufferedBytes {
		return nil, storageFailure(storage.LimitExceeded, storage.OpenOperation, storage.NotApplicable, nil)
	}
	var result []byte
	err := m.reads.Run(ctx, "attachment read", func(ctx context.Context) error {
		file, err := c.find(ctx, m, owner, id)
		if err != nil {
			return err
		}
		result, err = readBytes(ctx, m, file, maximum)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Image reads and verifies a ready attachment within image input bounds, then applies
// plan without changing storage.
func (c Collection[M, K]) Image(ctx context.Context, m *Manager, owner model.Reference[M, K], id ID[M], plan imaging.Plan) (imaging.Result, error) {
	if err := c.check(m); err != nil {
		return imaging.Result{}, err
	}
	if err := m.image.Validate(); err != nil {
		return imaging.Result{}, err
	}
	if err := plan.Validate(); err != nil {
		return imaging.Result{}, err
	}
	var result imaging.Result
	err := m.reads.Run(ctx, "attachment image", func(ctx context.Context) error {
		file, err := c.find(ctx, m, owner, id)
		if err != nil {
			return err
		}
		data, err := readBytes(ctx, m, file, min(MaxBufferedBytes, m.image.Limits().InputBytes))
		if err != nil {
			return err
		}
		result, err = m.image.ProcessBytes(ctx, data, plan)
		return err
	})
	if err != nil {
		return imaging.Result{}, err
	}
	return result, nil
}

// PublicURL rechecks ready membership, then derives the public URL of the
// pinned object. Keys are immutable per upload, so no storage request is made.
func (c Collection[M, K]) PublicURL(ctx context.Context, m *Manager, owner model.Reference[M, K], id ID[M]) (string, error) {
	if err := c.check(m); err != nil {
		return "", err
	}
	var result string
	err := m.reads.Run(ctx, "attachment public URL", func(ctx context.Context) error {
		file, err := c.find(ctx, m, owner, id)
		if err != nil {
			return err
		}
		result, err = c.publicURL(ctx, m, file)
		return err
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

// TemporaryURL rechecks ready membership, then signs a read link pinned to the
// stored version. Signing performs no storage request.
func (c Collection[M, K]) TemporaryURL(ctx context.Context, m *Manager, owner model.Reference[M, K], id ID[M], expires time.Duration) (storage.TemporaryURL, error) {
	if err := c.check(m); err != nil {
		return storage.TemporaryURL{}, err
	}
	if err := (storage.LinkOptions{ExpiresIn: expires}).Validate(); err != nil {
		return storage.TemporaryURL{}, err
	}
	var result storage.TemporaryURL
	err := m.reads.Run(ctx, "attachment temporary URL", func(ctx context.Context) error {
		file, err := c.find(ctx, m, owner, id)
		if err != nil {
			return err
		}
		result, err = c.signTemporaryURL(ctx, m, file.disk, file.key, file.version, file.info.MediaType, storage.LinkOptions{ExpiresIn: expires})
		return err
	})
	if err != nil {
		return storage.TemporaryURL{}, err
	}
	return result, nil
}

// PublicURLOf derives the public URL of an attachment already loaded through
// this collection (for example from Load or List) without database or storage
// I/O. Authorize access to the attachment first; the URL does not.
func (c Collection[M, K]) PublicURLOf(ctx context.Context, m *Manager, file Attachment[M, K]) (string, error) {
	if err := c.owns(m, file); err != nil {
		return "", err
	}
	return c.publicURL(ctx, m, file)
}

// PublicURLsOf maps loaded attachments to public URLs in order, for listing
// responses. It performs no database or storage I/O.
func (c Collection[M, K]) PublicURLsOf(ctx context.Context, m *Manager, files []Attachment[M, K]) ([]string, error) {
	if len(files) > MaxBatchFiles {
		return nil, invalid()
	}
	urls := make([]string, len(files))
	for i, file := range files {
		var err error
		if urls[i], err = c.PublicURLOf(ctx, m, file); err != nil {
			return nil, err
		}
	}
	return urls, nil
}

// TemporaryURLOf signs a read link for a loaded attachment, pinned to its
// stored version, without database or storage I/O. options.Version must be
// zero; response overrides (for example a download Content-Disposition using
// the original name) are signed into the link.
func (c Collection[M, K]) TemporaryURLOf(ctx context.Context, m *Manager, file Attachment[M, K], options storage.LinkOptions) (storage.TemporaryURL, error) {
	if err := c.owns(m, file); err != nil {
		return storage.TemporaryURL{}, err
	}
	if options.Version != "" {
		return storage.TemporaryURL{}, invalid()
	}
	return c.signLoadedTemporaryURL(ctx, m, file.disk, file.key, file.version, file.info.MediaType, options)
}

func (c Collection[M, K]) signLoadedTemporaryURL(ctx context.Context, m *Manager, disk storage.DiskID, key storage.ObjectKey, version storage.VersionID, media storage.MediaType, options storage.LinkOptions) (storage.TemporaryURL, error) {
	var link storage.TemporaryURL
	err := m.reads.Run(ctx, "attachment temporary URL", func(ctx context.Context) error {
		var err error
		link, err = c.signTemporaryURL(ctx, m, disk, key, version, media, options)
		return err
	})
	return link, err
}

func (c Collection[M, K]) publicURL(ctx context.Context, m *Manager, file Attachment[M, K]) (string, error) {
	// A stable public URL renders inline; script-capable files would run in
	// the serving origin (stored XSS) unless the policy explicitly allows it.
	if activeContent(file.info.MediaType) && !c.definition.policy.InlineActiveContent {
		return "", ActiveContentRefused
	}
	disk, err := m.disks.Disk(file.disk)
	if err != nil {
		return "", err
	}
	return disk.PublicURL(ctx, file.key)
}
func (c Collection[M, K]) signTemporaryURL(ctx context.Context, m *Manager, diskID storage.DiskID, key storage.ObjectKey, version storage.VersionID, media storage.MediaType, options storage.LinkOptions) (storage.TemporaryURL, error) {
	// Let disk validation reject oversized overrides without parsing them here.
	if !c.definition.policy.InlineActiveContent && len(options.ResponseContentType) <= storage.MaxContentTypeBytes && (activeContent(media) || activeContent(options.ResponseContentType)) {
		// Signed links to script-capable files always download.
		if options.ResponseContentDisposition == "" {
			options.ResponseContentDisposition = "attachment"
		} else {
			if err := options.Validate(); err != nil {
				return storage.TemporaryURL{}, err
			}
			disposition, _, err := mime.ParseMediaType(options.ResponseContentDisposition)
			if err != nil || disposition != "attachment" {
				return storage.TemporaryURL{}, ActiveContentRefused
			}
		}
	}
	disk, err := m.disks.Disk(diskID)
	if err != nil {
		return storage.TemporaryURL{}, err
	}
	options.Version = version
	return disk.TemporaryURL(ctx, key, options)
}

// ActiveContentRefused reports a refused link to a script-capable attachment
// (SVG, HTML, XML, JavaScript) whose policy requires a download.
// It matches fault.Invalid.
var ActiveContentRefused = safeerror.Sentinel(fault.Invalid, "script-capable attachment cannot be linked inline")

// activeContent reports media browsers can execute scripts from when a
// response renders inline: SVG and other XML documents, HTML and JavaScript.
func activeContent(media storage.MediaType) bool {
	text, _, _ := mime.ParseMediaType(string(media))
	switch text {
	case "text/html", "text/xml", "application/xml",
		"application/ecmascript", "application/javascript", "application/x-ecmascript", "application/x-javascript",
		"text/ecmascript", "text/javascript", "text/javascript1.0", "text/javascript1.1", "text/javascript1.2",
		"text/javascript1.3", "text/javascript1.4", "text/javascript1.5", "text/jscript", "text/livescript",
		"text/x-ecmascript", "text/x-javascript":
		return true
	}
	return strings.HasSuffix(text, "+xml")
}

// owns checks that a loaded attachment belongs to this registered collection,
// locale and disk. It never trusts a value from another collection.
func (c Collection[M, K]) owns(m *Manager, file Attachment[M, K]) error {
	if err := c.check(m); err != nil {
		return err
	}
	if file.IsZero() || file.scope != c.definition.owner.Scope() || file.collection != c.Name() || file.disk != c.definition.policy.Disk.ID() || file.locale != c.locale || file.key.IsZero() || file.etag == "" {
		return invalid()
	}
	return nil
}

// Open streams an attachment pinned to its stored ETag/version. The full
// SHA-256 and length are verified before the last bytes are returned (by the disk
// when the stored checksum matches the pin, otherwise here). Only the lookup uses
// manager read admission; the returned reader holds one disk stream slot until
// Close. Always close it, and close it before closing the disk.
func (c Collection[M, K]) Open(ctx context.Context, m *Manager, owner model.Reference[M, K], id ID[M]) (io.ReadCloser, Attachment[M, K], error) {
	if err := c.check(m); err != nil {
		return nil, Attachment[M, K]{}, err
	}
	var file Attachment[M, K]
	err := m.reads.Run(ctx, "attachment stream lookup", func(ctx context.Context) error { var err error; file, err = c.find(ctx, m, owner, id); return err })
	if err != nil {
		return nil, Attachment[M, K]{}, err
	}
	disk, err := m.disks.Disk(file.disk)
	if err != nil {
		return nil, Attachment[M, K]{}, err
	}
	body, info, err := disk.Open(ctx, file.key, storage.ReadOptions{IfMatch: file.etag, Version: file.version})
	if err != nil {
		return nil, Attachment[M, K]{}, err
	}
	if info.Length != file.info.Size || info.Offset != 0 || !matchesStoredObject(info.Object, file.info.Size, file.etag, file.version) {
		cleanup := body.Close()
		return nil, Attachment[M, K]{}, storageFailure(storage.IntegrityFailed, storage.OpenOperation, storage.NotApplicable, cleanup)
	}
	if diskVerified(info, file.digest) {
		return body, file, nil
	}
	return &verifiedReader{body: body, digest: sha256.New(), expected: file.digest, remaining: file.info.Size}, file, nil
}

// SaveFile reads a ready attachment into the local file path, for a program such as
// ffmpeg or for a cache. The file appears under its name only after its length and full
// SHA-256 were verified. On a failure an existing file at path keeps its content; see
// storage.Disk.SaveFile for the rules of path.
func (c Collection[M, K]) SaveFile(ctx context.Context, m *Manager, owner model.Reference[M, K], id ID[M], path string) (Attachment[M, K], error) {
	body, file, err := c.Open(ctx, m, owner, id)
	if err != nil {
		return Attachment[M, K]{}, err
	}
	if err := atomicfile.Save(path, body); err != nil {
		return Attachment[M, K]{}, err
	}
	return file, nil
}

// OpenSeek opens a ready attachment for bounded-memory, pinned ranged reads.
// Lookup uses manager read admission; the returned handle uses the caller context
// and disk stream admission. The caller must Close it before closing the disk.
// Like storage.Disk.OpenSeek, it verifies the stored SHA-256 only in a read from the
// first byte to the last, which a resumed download is not; use Open or SaveFile when the
// whole file must be verified.
func (c Collection[M, K]) OpenSeek(ctx context.Context, m *Manager, owner model.Reference[M, K], id ID[M]) (io.ReadSeekCloser, Attachment[M, K], error) {
	file, err := c.Find(ctx, m, owner, id)
	if err != nil {
		return nil, Attachment[M, K]{}, err
	}
	disk, err := m.disks.Disk(file.disk)
	if err != nil {
		return nil, Attachment[M, K]{}, err
	}
	body, info, err := disk.OpenSeek(ctx, file.key, storage.ReadOptions{IfMatch: file.etag, Version: file.version})
	if err != nil {
		return nil, Attachment[M, K]{}, err
	}
	if !matchesStoredObject(info, file.info.Size, file.etag, file.version) {
		return nil, Attachment[M, K]{}, storageFailure(storage.IntegrityFailed, storage.OpenOperation, storage.NotApplicable, body.Close())
	}
	return body, file, nil
}

func matchesStoredObject(info storage.ObjectInfo, size int64, etag storage.ETag, version storage.VersionID) bool {
	return info.Size == size && info.ETag == etag && (version == "" || info.Version == version)
}

// verifiedReader checks the pinned digest and exact length when the disk has no
// matching stored checksum to verify.
type verifiedReader struct {
	body      io.ReadCloser
	digest    hash.Hash
	expected  storage.SHA256
	remaining int64
}

// Read returns the last bytes only after the full-object length and digest matched, as
// the disk's own reader does. A caller that knows the size never asks for EOF.
func (r *verifiedReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if n > 0 {
		_, _ = r.digest.Write(p[:n])
		r.remaining -= int64(n)
	}
	if err == io.EOF || err == nil && r.remaining <= 0 {
		var actual storage.SHA256
		copy(actual[:], r.digest.Sum(nil))
		if r.remaining != 0 || actual != r.expected {
			return 0, storageFailure(storage.IntegrityFailed, storage.OpenOperation, storage.NotApplicable, nil)
		}
	}
	return n, err
}

// Close closes the underlying attachment stream.
func (r *verifiedReader) Close() error { return r.body.Close() }
