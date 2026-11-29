package manifest_test

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/i18n"
)

// englishCatalogue is the smallest real catalogue that renders keys: one enabled
// locale with a parameter-free template for each key.
func englishCatalogue(t testing.TB, keys ...i18n.MessageKey) *i18n.Catalog {
	t.Helper()
	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		t.Fatal(err)
	}
	definitions := make([]i18n.MessageDefinition, len(keys))
	templates := make(map[i18n.MessageKey]i18n.Template, len(keys))
	for i, key := range keys {
		definitions[i] = i18n.MessageDefinition{Key: key}
		templates[key] = i18n.Template{Text: string(key)}
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, definitions, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"en": templates})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}
