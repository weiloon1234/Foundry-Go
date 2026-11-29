package clientcontracts

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"

	"foundry.test/consumer/localization"
	"foundry.test/consumer/reporting"
	"github.com/weiloon1234/Foundry-Go/http/pagination"
	"github.com/weiloon1234/Foundry-Go/i18n"
)

//go:embed locales
var catalogs embed.FS

// Catalog is the message catalogue behind the exported client contract. Every
// enabled locale has a template for each label key the contract declares: the
// localization fixture's messages, this package's field labels, the pagination
// labels and the reporting tables' labels.
func Catalog(ctx context.Context) (*i18n.Catalog, error) {
	base, err := localization.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	locales, err := base.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	own, err := fs.Sub(catalogs, "locales")
	if err != nil {
		return nil, err
	}
	shared, err := localization.LocalesFS()
	if err != nil {
		return nil, err
	}
	templates := make(map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template)
	for _, source := range []fs.FS{shared, own} {
		read, err := i18n.ReadTemplates(ctx, source, locales)
		if err != nil {
			return nil, err
		}
		if err := mergeTemplates(templates, read); err != nil {
			return nil, err
		}
	}
	if err := mergeTemplates(templates, reporting.LabelTemplates()); err != nil {
		return nil, err
	}
	definitions := slices.Concat(base.Definitions(), pagination.MessageDefinitions(), reporting.LabelDefinitions(), []i18n.MessageDefinition{
		{Key: "fields.amount"},
		{Key: "fields.asset_key"},
		{Key: "fields.contact"},
		{Key: "fields.country"},
		{Key: "fields.currency"},
		{Key: "fields.forced_optional_id"},
		{Key: "fields.item_id"},
		{Key: "fields.lines"},
		{Key: "fields.nullable_ids"},
		{Key: "fields.nullable_owner_id"},
		{Key: "fields.omitzero_id"},
		{Key: "fields.opaque_note"},
		{Key: "fields.optional_amount"},
		{Key: "fields.optional_owner_id"},
		{Key: "fields.optional_sku"},
		{Key: "fields.owner_id"},
		{Key: "fields.password"},
		{Key: "fields.pointer_owner_id"},
		{Key: "fields.recovery"},
		{Key: "fields.required_ids"},
		{Key: "fields.reset_token"},
		{Key: "fields.search"},
		{Key: "fields.sku"},
		{Key: "fields.totp"},
		{Key: "help.amount"},
	})
	return i18n.NewCatalog(ctx, locales, i18n.CatalogOptions{}, definitions, templates)
}

// mergeTemplates adds every template of src to dst; two sources never answer for one key.
func mergeTemplates(dst, src map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template) error {
	for locale, messages := range src {
		if dst[locale] == nil {
			dst[locale] = make(map[i18n.MessageKey]i18n.Template, len(messages))
		}
		for key, template := range messages {
			if _, exists := dst[locale][key]; exists {
				return fmt.Errorf("message %q is declared twice for locale %q", key, locale)
			}
			dst[locale][key] = template
		}
	}
	return nil
}
