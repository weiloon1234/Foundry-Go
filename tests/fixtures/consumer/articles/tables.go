package articles

import (
	"github.com/weiloon1234/Foundry-Go/attachments"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/extensions/slots"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/imaging"
	"github.com/weiloon1234/Foundry-Go/metadata"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/storage"

	"github.com/weiloon1234/Foundry-Go/translations"
	"github.com/weiloon1234/Foundry-Go/value"
)

// AuthorArticles loads the author's articles. Example: Authors.Query().With(AuthorArticles).
var AuthorArticles = orm.HasManyOf(Authors.Articles, Authors.Key(), Articles.AuthorID)

// ArticleAuthor loads the article's author. Example: Articles.Query().With(ArticleAuthor).
var ArticleAuthor = orm.BelongsToOf(Articles.Author, Articles.AuthorID, Authors.Key())

// ArticleIdentity preserves the concrete stored identity. Example: ArticleIdentity.ReferenceOf(article).
var ArticleIdentity = orm.IdentityOf(Articles.Table, Articles.Key())

// AuthorIdentity preserves the concrete stored identity. Example: AuthorIdentity.ReferenceOf(author).
var AuthorIdentity = orm.IdentityOf(Authors.Table, Authors.Key())

// ArticleOwner pins the historical extension owner scope. Example: extensions.ORMIdentity(ArticleOwner).Reference(id).
var ArticleOwner = extensions.DefineORMOwner("articles", ArticleIdentity, extensions.OwnerOptions{StorageModel: "articles"})

// doc-example:begin article-slot-handles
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

// doc-example:end article-slot-handles

// ArticleSlots reuses the existing policies and stored names. Example: ArticleSlots.From(runtime).
var ArticleSlots = func() ArticleSlotHandles {
	return ArticleSlotHandles{
		Title:     translations.TextOf(ArticleOwner, "title", translations.Options{MaxBytes: 512, Require: i18n.DefaultLocale}, extensions.BindSlot(Articles.Key(), Articles.Title)),
		Summary:   translations.TextOf(ArticleOwner, "summary", translations.Options{}, extensions.BindSlot(Articles.Key(), Articles.Summary)),
		Logo:      attachments.OneOf(ArticleOwner, "logo", attachments.Policy{Disk: Files, Accepted: []storage.MediaType{"image/png"}, Image: value.Set(imaging.NewPlan().Fill(32, 32, false).Format(imaging.PNG))}, extensions.BindSlot(Articles.Key(), Articles.Logo)),
		Galleries: attachments.ManyOf(ArticleOwner, "galleries", attachments.Policy{Disk: Files, MaxFiles: 4, Accepted: []storage.MediaType{"image/png"}, Variants: []attachments.Variant{Thumbnail}}, extensions.BindSlot(Articles.Key(), Articles.Galleries)),
		SEO:       metadata.ValueOf(ArticleOwner, "seo", metadata.Spec[SEO]{}, SEOJSON(), extensions.BindSlot(Articles.Key(), Articles.SEO)),
	}
}()

// From borrows each runtime manager once. Example: bound:=ArticleSlots.From(runtime).
// doc-example:begin bind-slot-managers
func (d ArticleSlotHandles) From(runtime slots.Runtime) ArticleSlotHandles {
	d.Title = d.Title.From(runtime.Translations)
	d.Summary = d.Summary.From(runtime.Translations)
	d.Logo = d.Logo.From(runtime.Attachments)
	d.Galleries = d.Galleries.From(runtime.Attachments)
	d.SEO = d.SEO.From(runtime.Metadata)
	return d
}

// doc-example:end bind-slot-managers

// All returns typed eager loaders. Example: Articles.Query().With(bound.All()...).
// doc-example:begin slot-relations
func (d ArticleSlotHandles) All() []orm.Relation[Article] {
	return []orm.Relation[Article]{d.Title.Relation(Articles.Title), d.Summary.Relation(Articles.Summary), d.Logo.Relation(Articles.Logo), d.Galleries.Relation(Articles.Galleries), d.SEO.Relation(Articles.SEO)}
}

// doc-example:end slot-relations

// ORMExtensionDeclaration declares the article slots and their ORM deletion
// cleanup observer.
// Example: builder.Models(ORMExtensionDeclaration()).
func ORMExtensionDeclaration() slots.Declaration {
	return slots.DeclareORM(ArticleOwner, slots.Parts{
		Translations: []translations.Registration{ArticleSlots.Title.Registration(), ArticleSlots.Summary.Registration()},
		Attachments:  []attachments.Registration{ArticleSlots.Logo.Registration(), ArticleSlots.Galleries.Registration()},
		Metadata:     []metadata.Registration{ArticleSlots.SEO.Registration()},
		Slots:        []extensions.SlotDescription{ArticleSlots.Title.Describe(), ArticleSlots.Summary.Describe(), ArticleSlots.Logo.Describe(), ArticleSlots.Galleries.Describe(), ArticleSlots.SEO.Describe()},
	})
}

// Tables publishes both declarations. Example: orm.Check(Tables()...).
func Tables() []orm.CheckedTable { return []orm.CheckedTable{Authors, Articles} }
