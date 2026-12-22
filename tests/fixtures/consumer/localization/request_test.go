package localization_test

import (
	"testing"

	"foundry.test/consumer/localization"
	"github.com/weiloon1234/Foundry-Go/i18n"
)

func TestStoredLocaleSelectsRequestFormatting(t *testing.T) {
	catalog, err := localization.Catalog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for stored, want := range map[i18n.LocaleID]string{"ms": "ms", "ms-MY": "ms", "": "en", "fr": "en", "en_US": "en"} {
		ctx, err := localization.ForRecipient(t.Context(), catalog, stored)
		if err != nil {
			t.Fatal(stored, err)
		}
		if locale, _ := i18n.RequestLocale(ctx); string(locale) != want {
			t.Error(stored, locale)
		}
	}
	ctx, err := localization.ForRecipient(t.Context(), catalog, "ms")
	if err != nil {
		t.Fatal(err)
	}
	if text, err := localization.Greet(ctx, catalog, "Ada"); err != nil || text != "Helo Ada" {
		t.Error(text, err)
	}
	if text, err := localization.ReadyLabel(t.Context(), catalog); err != nil || text == "" {
		t.Error(text, err)
	}
}
