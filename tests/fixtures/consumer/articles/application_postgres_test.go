package articles_test

import orm "github.com/weiloon1234/Foundry-Go/database/orm"

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"log/slog"
	"testing"
	"time"

	"foundry.test/consumer/articles"
	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/extensions"
	"github.com/weiloon1234/Foundry-Go/foundation"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/infrastructure"
	pgtest "github.com/weiloon1234/Foundry-Go/testkit/postgres"
)

// fixture is one started application with the article schema migrated into
// its own PostgreSQL namespace, retained on failure or explicit debugging opt-in.
type fixture struct {
	app      *application.App
	services application.Services
	store    *extensions.Store
	schema   string
}

// articleSettings configures the consumer's features over the test database
// and a prepared schema name, then applies configure.
func articleSettings(t *testing.T, configure ...func(*application.Settings)) (application.Settings, string, func(*database.DB)) {
	t.Helper()
	s := application.DefaultSettings()
	s.HTTP.Enabled = false
	s.Image.Enabled = true
	schema, create := pgtest.PrepareNamespace(t)
	connection := infrastructure.DefaultConnectionSettings()
	connection.Primary = infrastructure.PostgreSQLSettingsFromConfig(pgtest.Config(t))
	s.Services.Database.Connections = infrastructure.DatabaseConnections{"default": connection}
	disk := infrastructure.DefaultDiskSettings()
	disk.Local.Root = t.TempDir()
	s.Services.Storage.Default = articles.Files.ID()
	s.Services.Storage.Disks = infrastructure.Disks{articles.Files.ID(): disk}
	s.Features.Extensions.Enabled = true
	s.Features.Extensions.Schema = schema
	s.Features.Locales.Enabled = true
	s.Features.Locales.Locales = []i18n.LocaleID{"en", "ms", "zh"}
	s.Features.Attachments.Enabled = true
	for _, change := range configure {
		change(&s)
	}
	return s, schema, create
}

// startApplication assembles the consumer the way an application does: typed
// settings plus Models(articles.ORMExtensionDeclaration()). Migrations are applied
// explicitly; startup never creates schemas or tables.
func startApplication(t *testing.T, configure ...func(*application.Settings)) fixture {
	t.Helper()
	s, schema, create := articleSettings(t, configure...)
	return startArticleApplication(t, s, schema, create)
}

func buildArticleApplication(t *testing.T, s application.Settings, providers ...foundation.Provider) *application.App {
	t.Helper()
	app, err := application.New(s, application.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))).
		Models(articles.ORMExtensionDeclaration()).
		Register(providers...).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func startArticleApplication(t *testing.T, s application.Settings, schema string, create func(*database.DB)) fixture {
	t.Helper()
	app := buildArticleApplication(t, s)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := app.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := app.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	services := app.Resources()
	db, err := services.Database()
	if err != nil {
		t.Fatal(err)
	}
	if create != nil {
		create(db)
	}
	store, err := services.ExtensionStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		for _, target := range app.Migrations() {
			for _, definition := range target.Definitions {
				for _, sql := range definition.SQL {
					if _, err := tx.Exec(ctx, sql); err != nil {
						return err
					}
				}
			}
		}
		for _, sql := range []string{
			`CREATE TABLE article_authors(id uuid PRIMARY KEY,name text NOT NULL)`,
			`CREATE TABLE articles(id uuid PRIMARY KEY,slug text NOT NULL,author_id uuid NOT NULL REFERENCES article_authors(id),deleted_at timestamptz)`,
		} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return fixture{app: app, services: services, store: store, schema: schema}
}

// withWriter adds "writer", a second pool on the test database, so a test can
// delete through a connection other than the extension store's.
func withWriter(s *application.Settings) {
	s.Services.Database.Connections["writer"] = s.Services.Database.Connections["default"]
}

// throughWriter runs run in a transaction of the "writer" pool, whose search
// path selects the fixture's schema.
func (f fixture) throughWriter(t *testing.T, run func(context.Context, *database.Tx) error) error {
	t.Helper()
	writer, err := f.services.Databases.Connection("writer")
	if err != nil {
		t.Fatal(err)
	}
	return writer.Transaction(t.Context(), func(tx *database.Tx) error {
		if _, err := tx.Exec(t.Context(), `SET LOCAL search_path TO "`+f.schema+`"`); err != nil {
			return err
		}
		return run(t.Context(), tx)
	})
}

// createArticle writes one author and article in the store's schema.
func (f fixture) createArticle(t *testing.T, slug string) articles.Article {
	t.Helper()
	var article articles.Article
	if err := f.store.Write(t.Context(), func(ctx context.Context, tx *database.Tx) error {
		author, err := orm.Insert(ctx, tx, articles.Authors.Table, orm.Set(articles.Authors.Name, "Author "+slug))
		if err != nil {
			return err
		}
		article, err = orm.Insert(ctx, tx, articles.Articles.Table, orm.Set(articles.Articles.Slug, slug), orm.Set(articles.Articles.AuthorID, author.ID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return article
}

func pngImage(t *testing.T, size int) []byte {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewNRGBA(image.Rect(0, 0, size, size))); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
