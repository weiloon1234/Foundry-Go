# Model extension slots

<a id="agent-entry"></a>
## Agent entry

- [Declare slots on the model](#recipe-declare-slots)
- [Declare policies outside the table](#recipe-slot-policies)
- [Stored names and owner identity](#recipe-stored-slot-identity)
- [Application assembly](#recipe-register-slots)
- [Loading slots](#recipe-load-slots)
- [Reading loaded slots](#recipe-read-slots)
- [Writing slots](#recipe-write-slots)
- [Request input and validation](#recipe-validate-slots)
- [Deletion cleanup](#recipe-slot-cleanup)

## Overview

Declare translations, attachments and metadata as ordinary model fields. Generate
their bindings with the model directive and declare their policies separately. Slots
store data in shared framework tables, not columns in the model's own table.
The [articles consumer](../../tests/fixtures/consumer/articles/tables.go) contains
the full declaration and HTTP workflow.

`Article` and its generated `Articles` table are the application's own model. Two `Article` declarations appear below. The blocks for the model, its owner, `ArticleSlots` (a `Descriptors`), `ArticleDeclaration`, `LoadArticles` and `SaveArticle` use the minimal one: an `int64` key and the slots `Title`, `Cover`, `Gallery` and `SEO`. The other blocks use the `Article` of the articles consumer: a `model.ID[Article]` key and the slots `Title`, `Summary`, `Logo`, `Galleries` and `SEO`; there `ArticleSlots` is an `ArticleSlotHandles`. Framework imports from `github.com/weiloon1234/Foundry-Go`: `attachments`, `contract`, `database`, `database/orm`, `extensions`, `extensions/slots`, `i18n`, `metadata`, `storage`, `translations`, `validation`, `value`; the framework's `http` package is imported as `foundryhttp`.

<a id="recipe-declare-slots"></a>
## Declare slots on the model

The minimal `Article` uses an integer key and four slot kinds:

<!-- compiled-source: tests/fixtures/goway/models/extensions/models.go#model-extension-slots-article -->
```go
// Article is a methodless extension owner. Example: Article{ID:1}.
//
//foundry:model table=extension_articles var=Articles key=ID identity=false
type Article struct {
	// Table owns the primary key. Example: orm.Eq(Articles.Key(), 1).
	ID int64
	// Title binds translated text. Example: extensions.BindSlot(Articles.Key(),Articles.Title).
	Title translations.Text
	// Cover binds one attachment. Example: extensions.BindSlot(Articles.Key(),Articles.Cover).
	Cover attachments.One[Article]
	// Gallery binds multiple attachments. Example: extensions.BindSlot(Articles.Key(),Articles.Gallery).
	Gallery attachments.Many[Article]
	// SEO binds a concrete metadata value. Example: extensions.BindSlot(Articles.Key(),Articles.SEO).
	SEO metadata.Value[string]
}
```

Its table namespace exposes `orm.Slot[Article, V]` handles; `V` is the exact
slot field type. The model directive generates each typed slot binding.
The owner derives from the table and its primary key:

<!-- compiled-source: tests/fixtures/goway/models/extensions/models.go#model-extension-slots-owner -->
```go
var Owner = extensions.DefineORMOwner("articles", orm.IdentityOf(Articles.Table, Articles.Key()), extensions.OwnerOptions{StorageModel: "extension_articles"})
```

`attachments.One[M]` and `attachments.Many[M]` must use the enclosing model type.
Slot bindings retain the concrete owner, key and value. A translation handle cannot
load an attachment slot, and a handle for one owner cannot be used on another.
Slots are excluded from parent SQL, assignments and automatic column audit.

<a id="recipe-slot-policies"></a>
## Declare policies outside the table

Bind each slot's policy once, in an application-owned namespace. `Descriptors` is that
namespace's struct type, with one handle field per slot, and `Owner` is the owner declared above:

<!-- compiled-source: tests/fixtures/goway/models/extensions/slot_recipes.go#model-extension-slots-article-extensions -->
```go
// ArticleSlots binds policies to the exact stored slot types.
var ArticleSlots = Descriptors{
	Title:   translations.TextOf(Owner, "title", translations.Options{}, extensions.BindSlot(Articles.Key(), Articles.Title)),
	Cover:   attachments.OneOf(Owner, "cover", attachments.Policy{Disk: storage.DefineDisk("local"), Accepted: []storage.MediaType{"image/png"}}, extensions.BindSlot(Articles.Key(), Articles.Cover)),
	Gallery: attachments.ManyOf(Owner, "gallery", attachments.Policy{Disk: storage.DefineDisk("local"), Accepted: []storage.MediaType{"image/png"}}, extensions.BindSlot(Articles.Key(), Articles.Gallery)),
	SEO:     metadata.ValueOf(Owner, "seo", metadata.Spec[string]{}, contract.StringJSON[string](), extensions.BindSlot(Articles.Key(), Articles.SEO)),
}
```

`TextOf`, `OneOf`, `ManyOf` and `ValueOf` produce thin typed handles backed by
shared state. Their `From` methods borrow the existing translation, attachment
and metadata managers. Group them in an application-owned namespace whose `From`
and `All` methods compose those handles; `All` returns `[]orm.Relation[Article]`,
built with each handle's `Relation(tableSlot)`.

The articles consumer groups its concrete handles in `ArticleSlotHandles`, one field per slot of its `Article`:

<!-- compiled-source: tests/fixtures/consumer/articles/tables.go#article-slot-handles -->
```go
// ArticleSlotHandles groups the thin external-store handles. The field examples use
// bound := ArticleSlots.From(runtime); ArticleSlots itself is not bound to any manager.
type ArticleSlotHandles struct {
	// Title is the localized article heading shown to readers; it keeps its locale input and owner. Example: bound.Title.Rule(); the unbound ArticleSlots.Title.Rule() always fails validation.
	Title translations.TextHandle[Article, model.ID[Article]]
	// Summary keeps its optional locale input. Example: bound.Summary.MergeRule().
	Summary translations.TextHandle[Article, model.ID[Article]]
	// Logo keeps single-file capability. Example: bound.Logo.Accepts(ctx,file).
	Logo attachments.OneHandle[Article, model.ID[Article]]
	// Galleries keeps multi-file capability. Example: bound.Galleries.Accepts(ctx,file).
	Galleries attachments.ManyHandle[Article, model.ID[Article]]
	// SEO keeps its concrete value type. Example: bound.SEO.Save(ctx,article,SEO{}).
	SEO metadata.ValueHandle[Article, model.ID[Article], SEO]
}
```

Its `From` binds each handle to its manager, and `All` lists the loaders:

<!-- compiled-source: tests/fixtures/consumer/articles/tables.go#bind-slot-managers -->
```go
func (d ArticleSlotHandles) From(runtime slots.Runtime) ArticleSlotHandles {
	d.Title = d.Title.From(runtime.Translations)
	d.Summary = d.Summary.From(runtime.Translations)
	d.Logo = d.Logo.From(runtime.Attachments)
	d.Galleries = d.Galleries.From(runtime.Attachments)
	d.SEO = d.SEO.From(runtime.Metadata)
	return d
}
```

`All` lists the slot relations of the article table:

<!-- compiled-source: tests/fixtures/consumer/articles/tables.go#slot-relations -->
```go
func (d ArticleSlotHandles) All() []orm.Relation[Article] {
	return []orm.Relation[Article]{d.Title.Relation(Articles.Title), d.Summary.Relation(Articles.Summary), d.Logo.Relation(Articles.Logo), d.Galleries.Relation(Articles.Galleries), d.SEO.Relation(Articles.SEO)}
}
```

| Field | Shared storage | Policy |
| --- | --- | --- |
| `translations.Text` | `foundry_model_translations` | `translations.Options`; default 64 KiB per value and no required locale |
| `attachments.One[M]`, `attachments.Many[M]` | `foundry_attachments` and a disk | `attachments.Policy`; a disk is required, plus accepted media types, `AnyMedia` or an image plan |
| `metadata.Value[V]` | `foundry_model_metadata` | `metadata.Spec[V]` and an explicit JSON descriptor; default version 1 |

The example accepts PNG files; configure the named disk before assembly. Cardinality
comes from the handle kind; a conflicting policy is invalid. Localized collections
use the explicit `attachments.Define` and `ForLocale` path, not slot policies.

`translations.Options.Require` accepts `i18n.OptionalLocales`, `i18n.DefaultLocale`
or `i18n.AllLocales`. Complete input rules and exact synchronization enforce it;
merge operations retain other locales. A metadata value uses the same generated
DTO codec or explicit `contract` descriptor as its public value contract. Adding
optional DTO fields needs no storage migration. Removing or renaming fields needs
a metadata version change because strict decoding rejects stored unknown fields.

<a id="recipe-stored-slot-identity"></a>
## Stored names and owner identity

The owner name, `StorageModel`, and each slot's name are explicit persisted identity.
Keep these literals stable when renaming a Go field or table. A Go field rename
alone does not move slot data. Changing `"title"` to a different stored name hides
its old rows until you restore the name or migrate the data.

Stored names use lowercase letters, digits, `_`, `.` or `-`, start with a letter
or digit and hold at most 128 bytes. Each name is unique among the owner's text
slots, among its attachment slots (`One` and `Many` together) and among its
metadata slots; assembly rejects a duplicate. See
[owner renames and recovery](model-extensions.md#owner-identity-and-table-renames)
for `StorageModel`, `PreviousModels` and maintenance commands. Attachment object
paths embed the scope, so declare the stable storage model before renaming a table.

<a id="recipe-register-slots"></a>
## Application assembly

Return `slots.DeclareORM(owner, parts)` from an application-owned declaration
function. `parts` lists the handles' `Registration()` and `Describe()` values:

<!-- compiled-source: tests/fixtures/goway/models/extensions/slot_recipes.go#model-extension-slots-article-declaration -->
```go
func ArticleDeclaration() slots.Declaration {
	return slots.DeclareORM(Owner, slots.Parts{
		Translations: []translations.Registration{ArticleSlots.Title.Registration()},
		Attachments:  []attachments.Registration{ArticleSlots.Cover.Registration(), ArticleSlots.Gallery.Registration()},
		Metadata:     []metadata.Registration{ArticleSlots.SEO.Registration()},
		Slots:        []extensions.SlotDescription{ArticleSlots.Title.Describe(), ArticleSlots.Cover.Describe(), ArticleSlots.Gallery.Describe(), ArticleSlots.SEO.Describe()},
	})
}
```

Pass that declaration to `application.Builder.Models`. Register the model's checked
tables separately through `application.WithTables`. Assembly rejects duplicate
registrations and missing feature dependencies before acquiring resources. Every
slot needs extensions; translated slots need locales, and attachments need storage
and attachments enabled.

The articles consumer's service keeps its extension store and the bound handles:

<!-- compiled-source: tests/fixtures/consumer/articles/http.go#article-service -->
```go
// Service maps typed requests to slot writes and loads. Its store supplies the
// transactions; an application with ordinary tables uses its database handle.
type Service struct {
	store   *extensions.Store
	handles ArticleSlotHandles
}

// NewService binds the extension runtime once.
func NewService(store *extensions.Store, runtime slots.Runtime) *Service {
	return &Service{store: store, handles: ArticleSlots.From(runtime)}
}
```

In the next block, `Tables()` returns the application's checked tables (`[]orm.CheckedTable`) and `ORMExtensionDeclaration()` is its declaration function, written as above for the `Article` of this consumer:

<!-- compiled-source: tests/fixtures/consumer/articles/slot_recipes.go#configure-slots -->
```go
func ConfigureSlots(settings application.Settings) *application.Builder {
	return application.New(settings, application.WithTables(Tables()...)).Models(ORMExtensionDeclaration())
}

func ServiceFrom(services application.Services) (*Service, error) {
	runtime, err := services.ModelExtensions()
	if err != nil {
		return nil, err
	}
	return NewService(runtime.Store, runtime), nil
}
```

Bind managers once in a constructor using `services.ModelExtensions()` and your
namespace's `From(runtime)`. A nil manager leaves its handle unbound. Direct
foundation assembly registers the declaration's cleanup observers for every pool
that can delete its owner and supplies `slots.Runtime.Store` for cross-pool cleanup.

<a id="recipe-load-slots"></a>
## Loading slots

`LoadArticles` loads articles together with their slots:

<!-- compiled-source: tests/fixtures/goway/models/extensions/slot_recipes.go#model-extension-slots-articles -->
```go
func LoadArticles(ctx context.Context, db database.Executor, runtime slots.Runtime) ([]Article, error) {
	bound := ArticleSlots.From(runtime)
	return orm.All(ctx, db, Articles.Query().With(bound.All()...))
}
```

A bound handle's `Relation` participates in `With`, nested relations, `orm.LoadFrom`
and `orm.LoadMissingFrom`. Both loading functions honor the source query's relation
limits. `orm.Count` and `Exists` do not load slots.
Repeated slots fail validation; unbound handles fail before parent SQL.

Each slot uses the manager's batch queries per parent batch: an active-owner check
and text pages, files and variants, or metadata values. Relation batches default
to 500 parents. Attachment batches also respect the 4096-file bound. Oversized
row or byte batches split and retry, until each owner fits or fails alone.
Fetched and attached values consume the query's relation budget, including depth.
Load only the slots a response needs.

A parent read through a `*database.Tx` on the store's pool lets slot reads join
that transaction through a savepoint. Other executors use the store's read-only
snapshot. Parent reads and slot reads remain separate statements. Inactive owners,
including soft-deleted models read with `WithTrashed`, keep unloaded slots.

<a id="recipe-read-slots"></a>
## Reading loaded slots

`SEO` is the metadata DTO of the articles consumer's `Article`, with optional `Keywords` and `Canonical` fields.

<!-- compiled-source: tests/fixtures/consumer/articles/slot_recipes.go#loaded-slot-values -->
```go
func EditorValues(article Article) (map[i18n.LocaleID]string, value.Optional[SEO], error) {
	title, loaded := article.Title.Values()
	if !loaded {
		return nil, value.Optional[SEO]{}, errors.New("article title was not loaded")
	}
	seo, loaded := article.SEO.Get()
	if !loaded {
		return nil, value.Optional[SEO]{}, errors.New("article metadata was not loaded")
	}
	return title.Entries(), seo, nil
}
```

`DisplayTitle` resolves the title slot for the request locale:

<!-- compiled-source: tests/fixtures/consumer/articles/slot_recipes.go#resolve-slot-text -->
```go
func DisplayTitle(ctx context.Context, article Article) (value.Optional[string], error) {
	resolved, err := article.Title.ResolveRequest(ctx)
	if err != nil {
		return value.Optional[string]{}, err
	}
	text, present := resolved.Get()
	if !present {
		return value.Optional[string]{}, nil
	}
	return value.Set(text.Text), nil
}
```

Reads never perform I/O. Loaded state distinguishes an unloaded slot from a loaded
empty value. Translations expose `Exact`, `Resolve`, `ResolveRequest` and `Values`.
Their fallback is the requested locale, supported regional parents, catalog default,
then remaining supported locales. Empty text is a present value.

`attachments.One.Get` and `metadata.Value.Get` return the optional value and a
loaded flag. `attachments.Many` exposes `Get`, `Len` and ordered `All`.
Attachment handles derive `PublicURL`, `PublicURLs`, `URL`, `TemporaryURL` and
`VariantURL` from loaded values without fetching those rows or objects again.
Signing can retrieve cloud credentials. Authorize access before creating links.
Script-capable files retain the download-only default.
Slots refuse implicit JSON serialization. Map loaded values into explicit DTOs.

<a id="recipe-write-slots"></a>
## Writing slots

`SaveArticle` writes the title and SEO slots in the caller's transaction:

<!-- compiled-source: tests/fixtures/goway/models/extensions/slot_recipes.go#model-extension-slots-save-article -->
```go
func SaveArticle(ctx context.Context, tx *database.Tx, bound Descriptors, article Article, title map[i18n.LocaleID]string, seo string) error {
	if err := bound.Title.SyncIn(ctx, tx, article, title); err != nil {
		return err
	}
	return bound.SEO.SaveIn(ctx, tx, article, seo)
}
```

For concrete metadata, including removal, the articles service uses its `handles` field. `ArticleInput` is its request body DTO: `Title` and `Summary` are `map[i18n.LocaleID]string` and `SEO` is a `value.Optional[SEO]`:

<!-- compiled-source: tests/fixtures/consumer/articles/http.go#write-slot-values -->
```go
func (s *Service) writeText(ctx context.Context, tx *database.Tx, article Article, in ArticleInput) error {
	if err := s.handles.Title.SyncIn(ctx, tx, article, in.Title); err != nil {
		return err
	}
	if err := s.handles.Summary.SyncIn(ctx, tx, article, in.Summary); err != nil {
		return err
	}
	if seo, ok := in.SEO.Get(); ok {
		return s.handles.SEO.SaveIn(ctx, tx, article, seo)
	}
	_, err := s.handles.SEO.ForgetIn(ctx, tx, article)
	return err
}
```

The `In` forms join the caller's transaction through savepoints. Other forms use
the manager's transaction. Parent rollback rolls back text and metadata writes.
Unknown commit outcomes require reconciliation, never an automatic retry.

`TextHandle.Save` merges locales. `Sync` makes supported locales match complete
input and enforces required locales. Run `SyncIn` at READ COMMITTED. It returns
`fault.Invalid` at REPEATABLE READ or SERIALIZABLE. `Forget` removes one locale, and `Clear`
removes the field. `ValueHandle.Save` writes the declared metadata version and
contract; `Forget` removes it. Both have transaction-bound `In` forms.

For attachment handles, use the [publication and recovery recipe](attachments.md#recipe-publish-files)
and [transactional retirement](attachments.md#recipe-retire-files). The
[collection and file-source recipe](attachments.md#recipe-declare-collection)
shows publication from request-owned uploads.

<a id="recipe-validate-slots"></a>
## Request input and validation

A `map[i18n.LocaleID]string` retains locale-keyed JSON and TypeScript contracts.
Use `value.Optional` for PATCH omission or a JSON multipart part. `ArticleInputValidationFields()` is generated from `ArticleInput`.

Inputs: `s *Service`.

The articles consumer binds its complete input to the handle's rule:

<!-- compiled-source: tests/fixtures/consumer/articles/http.go#article-input-rules -->
```go
input := ArticleInputValidationFields()
textRules := validation.All(
	validation.Rules(input.Slug, validation.NonBlank[string]()),
	validation.Rules(input.Author, validation.NonBlank[string]()),
	validation.Rules(input.Title, s.handles.Title.Rule()),
	validation.Rules(input.Summary, s.handles.Summary.Rule()),
)
```

`Rule` enforces complete input for `SyncIn`. `MergeRule` validates partial input
for `SaveIn`, without requiring omitted locales. Both use one locale snapshot.
Unsupported keys report `foundry.supported_locale`, required blank or missing
locales report `foundry.required`, and oversized text reports `foundry.max_bytes`.
NUL text reports `foundry.not_matches`. Unbound rules fail registration.

`Accepts(ctx, file)` applies the write policy's name, size, detected media and
image checks without database or storage work. It buffers under manager admission.
The eventual write remains authoritative. An attachment collection without a slot
has the same check: `Collection.Accepts(ctx, manager, file)`. `ArticleMediaValidationFields()` is generated from the multipart body `ArticleMedia`, whose `Galleries` field has the type `Gallery`, a slice of `foundryhttp.UploadedFile`.

Inputs: `s *Service`.

Wrap `Accepts` in a typed `validation.Custom` rule and bind the media rules:

<!-- compiled-source: tests/fixtures/consumer/articles/http.go#slot-upload-rules -->
```go
media := ArticleMediaValidationFields()
logo := validation.Custom(validation.Spec{ID: "articles.logo", Message: "The logo is not an accepted image."}, func(ctx context.Context, file foundryhttp.UploadedFile) (bool, error) {
	return s.handles.Logo.Accepts(ctx, file)
})
gallery := validation.Custom(validation.Spec{ID: "articles.gallery", Message: "The gallery image is not accepted."}, func(ctx context.Context, file foundryhttp.UploadedFile) (bool, error) {
	return s.handles.Galleries.Accepts(ctx, file)
})
mediaRules := validation.All(
	validation.Rules(media.Title, validation.Optional(s.handles.Title.MergeRule())),
	validation.Rules(media.Logo, validation.Optional(logo)),
	validation.Rules(media.Galleries, validation.MaxItems[Gallery](s.handles.Galleries.Describe().MaxFiles), validation.Each[Gallery](gallery)),
)
```

## Inspection and maintenance

`inspection.Sources{Models: app.Models()}` adds an `extensions` section to [declaration inspection](developer-tooling-and-testing.md#doctor-and-declaration-inspection):
each owner's persisted identity and every slot's field, kind, stored name,
storage table and policy bounds. `App.Models()` returns exactly the declarations registered with
`Builder.Models`, so inspection cannot drift from assembly. It reads declarations
only, so an agent or operator can see a model's extension storage without
starting services.

If the explicit stored-name literal changes, its rows remain under the old name. The read-only `undeclared` commands list stored names in an
owner's current scope that no registered slot or declaration uses:

```sh
translations undeclared --owner articles [--format text|json]
metadata undeclared --owner articles
attachments undeclared --owner articles
```

`translations.InspectUndeclared`, `metadata.InspectUndeclared` and
`attachments.InspectUndeclared` provide the same report. They read distinct names
with one query returning at most 257 names, and the report lists at most 256.
PostgreSQL still scans the owner's rows, so run them as maintenance. Beyond 256
stored names the report is marked truncated (`(truncated)` in text output) and
can omit undeclared names. They never
load stored text, values or files, and modify nothing. Restore the name
in the handle declaration, or remove the data deliberately through the explicit
APIs.

<a id="recipe-slot-cleanup"></a>
## Deletion cleanup

Each declaration registers a deletion observer (`orm.NewDeletionObserver`)
on every configured database connection. Its `Deleted` callback runs the existing
metadata, translation and attachment cleanup for every configured manager. Soft
deletion keeps the data for restoration; force deletion removes it. A deletion
observer takes part only in deletions: creates, updates, `UpdateAll` and
`Increment` keep their unhooked paths on every connection, while per-model
deletions take the observed path and set-based deletions (`DeleteAll`,
`ForceDeleteAll`), which would skip cleanup, still need `orm.WithoutModelHooks(query)`.

When the model is deleted through the extension store's connection, cleanup
joins the deletion transaction. The deletion and extension changes are atomic,
and a parent rollback keeps the data and suppresses file deletion. Through
another connection, cleanup starts a separate store transaction after the
deletion commits. It checks that the owner is still absent before deleting the
extension data and again before it commits. An owner created again under the same
key after that last check starts without the earlier owner's extension data and
attachment files; what the new owner itself writes is kept. Give new owners fresh
keys.
A rolled-back deletion schedules nothing. By default cross-pool cleanup is process-local after-commit
work: a failure is returned as the committed deletion's after-commit error, and a
crash before it runs leaves orphans for
[orphan inspection](model-extensions.md#cleanup-and-orphan-inspection) and
`PruneOrphans`.
The other connection must reach the model's table in the same database, as every
extension read and owner check already requires.

### Durable cleanup through the outbox

Set `features.extension_cleanup.jobs` to a job connection to make that cleanup
crash-safe, much as Laravel's database queue is when its `jobs` table shares the
transaction's connection, but on every connection:

```toml
[features.outbox]
enabled = true
jobs = { default = "extensions" }

[features.extension_cleanup]
jobs = "default"
```

Every configured connection then writes the outbox that the publisher relays, so
a deletion through another connection enqueues the `foundry.extensions.cleanup`
job (`slots.CleanupRequest`: owner name and persisted identity) inside its own
transaction. A rollback leaves no job, a commit keeps it, and a crash loses
nothing: the job waits in the outbox until a worker consuming the connection's
default queue runs it. The handler checks for the owner and calls each
configured manager's `CleanupIdentity` when the owner is absent. A repeated
delivery after successful cleanup finds no old data. The same key-reuse limit
applies. Retries
follow the default job policy; an exhausted or permanently failed job appears in
[failed-job inspection](jobs-operations.md#inspect-and-explicitly-retry) and can be
retried there, and an unknown owner or malformed identity fails permanently.

Build refuses the setting unless `features.extensions` and `features.outbox` are
enabled and `features.outbox.jobs` has a destination for the connection, which
needs a durable job backend. Startup checks that every configured database
connection reaches the outbox's database and server, so a connection elsewhere
fails `Start` instead of writing rows nothing publishes. Deletions through the
extension store's own connection still clean up inside their transaction. Direct
assembly declares `slots.DefineCleanupJob(...).Declare(runtime)`, binds one
producer per pool with `ToOutbox`, and sets `Runtime.CleanupQueue` for the deletion
observers only, since descriptors never need it.

Remove any hand-written cleanup hook when adopting slots; a duplicate cleanup
after deletion is harmless. Bulk model deletes skip observers, so
[orphan inspection](model-extensions.md#cleanup-and-orphan-inspection) and
`PruneOrphans` still apply.

### Explicit reads from ORM handles

Use `translations.FieldOf(slot)`, `metadata.KeyOf(slot)`,
`attachments.OneCollection(slot)` or `attachments.ManyCollection(slot)` when
an explicit batch read or collection operation is needed. Each function returns
the existing declaration, retaining its registration identity, owner, key and
value type. For example, `translations.FieldOf(bound.Title).Load(ctx, manager,
references)` reads the same field registered by `ArticleSlots.Title`.
The handles retain only shared callback state; the descriptor's larger API is
instantiated only by callers that request it. Zero handles return invalid zero
descriptors. Ordinary slot reads and writes continue to use the handle directly.

### Migrating a stored collection name

A slot's stored collection name is the explicit argument to
`attachments.ManyOf` or `attachments.OneOf` (for example `"public-media"`), never a
`foundry` tag: the generator recognizes the slot type, which is not a persisted column. Keep the
owner identity and `StorageModel` unchanged as well as the collection name. A
Go-field rename changes its binding, not that stored identity. See [attachment collections](attachments.md).
