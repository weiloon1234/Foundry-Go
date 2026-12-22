package localization

import (
	"context"
	"io/fs"

	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/i18n/message"
)

// doc-example:begin message-family

//foundry:message keys=section.heading,section.summary
type SectionArgs struct {
	Place string `json:"place"`
}

// doc-example:end message-family

// doc-example:begin message-family-use

// SectionCatalog registers every declared section key at once.
func SectionCatalog(ctx context.Context, files fs.FS, locales i18n.LocaleCatalog) (*i18n.Catalog, error) {
	return message.Load(ctx, files, locales, i18n.CatalogOptions{}, SectionArgsRegistrations()...)
}

// SectionText takes the closed key type, so a string variable does not compile.
func SectionText(ctx context.Context, catalog *i18n.Catalog, locale i18n.LocaleID, key SectionArgsKey, place string) (i18n.Result, error) {
	return SectionArgsMessage(key).Format(ctx, catalog, locale, SectionArgs{Place: place})
}

// doc-example:end message-family-use

// doc-example:begin catalog-completeness

// CheckTranslations is called from a test. files is one catalogue's merged tree,
// own are the application's definitions and builtIn are the framework's, from
// application.MessageDefinitions().
func CheckTranslations(ctx context.Context, locales i18n.LocaleCatalog, files fs.FS, own, builtIn []i18n.MessageDefinition) error {
	templates, err := i18n.ReadTemplates(ctx, files, locales)
	if err != nil {
		return err
	}
	return i18n.CheckComplete(ctx, i18n.Completeness{Locales: locales, Messages: own, BuiltIn: builtIn, Templates: templates})
}

// doc-example:end catalog-completeness
