package localization

import (
	"testing"
	"testing/fstest"

	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/i18n/message"
)

func TestMessageFamilySharesArgumentsAndChecksCompleteness(t *testing.T) {
	locales, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{"en/section.json": {Data: []byte(`{"section":{"heading":"About {{place}}","summary":"In {{place}}"}}`)}}
	catalog, err := SectionCatalog(t.Context(), files, locales)
	if err != nil {
		t.Fatal(err)
	}
	result, err := SectionText(t.Context(), catalog, "en", SectionArgsKeySectionSummary, "Ipoh")
	if err != nil || result.Text != "In Ipoh" {
		t.Fatal(result, err)
	}
	// An untyped constant converts to the key type; the message refuses it.
	if _, err := SectionText(t.Context(), catalog, "en", "section.unknown", "Ipoh"); err == nil {
		t.Fatal("unknown key accepted")
	}
	own, err := message.Definitions(SectionArgsRegistrations()...)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckTranslations(t.Context(), locales, files, own, nil); err == nil {
		t.Fatal("untranslated locale accepted")
	}
	files["ms/section.json"] = &fstest.MapFile{Data: []byte(`{"section":{"heading":"Mengenai {{place}}","summary":"Di {{place}}"}}`)}
	if err := CheckTranslations(t.Context(), locales, files, own, nil); err != nil {
		t.Fatal(err)
	}
}
