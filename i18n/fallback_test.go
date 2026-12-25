package i18n

import (
	"slices"
	"testing"
)

func TestLocaleSetMatchUsesSupportedParentsOnly(t *testing.T) {
	set, err := NewLocaleSet("ms", "ms", "en", "zh-Hant", "pt-BR")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id, want LocaleID
		ok       bool
	}{{"en", "en", true}, {"en-GB", "en", true}, {"en-u-ca-gregory", "en", true}, {"zh-Hant-TW", "zh-Hant", true}, {"zh-Hans", "", false}, {"pt", "", false}, {"pt-PT", "", false}, {"fr-CA", "", false}} {
		got, ok := set.Match(test.id)
		if got != test.want || ok != test.ok {
			t.Fatal(test, got, ok)
		}
	}
	if got, ok := set.MatchTag("EN-gb"); !ok || got != "en" {
		t.Fatal("external tag normalization", got, ok)
	}
	if _, ok := set.MatchTag("bad!tag"); ok {
		t.Fatal("malformed tag matched")
	}
}

// A region implies a script, and a named script is never exchanged for another:
// Traditional Chinese does not fall back to zh, nor Latin Serbian to sr.
func TestLocaleRelativesKeepTheWritingSystem(t *testing.T) {
	set, err := NewLocaleSet("en", "en", "zh", "sr", "zh-Hant")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id, want LocaleID
		ok       bool
	}{
		{"zh-Hant-TW", "zh-Hant", true}, {"zh-Hans", "zh", true}, {"zh-Hans-CN", "zh", true}, {"zh-CN", "zh", true},
		{"zh-TW", "zh-Hant", true}, {"zh-HK", "zh-Hant", true}, {"zh-TW-u-nu-hanidec", "zh-Hant", true},
		{"sr-Latn", "", false}, {"sr-Latn-RS", "", false}, {"sr-Cyrl", "sr", true}, {"sr-RS", "sr", true}, {"en-u-nu-thai", "en", true},
	} {
		if got, ok := set.Match(test.id); got != test.want || ok != test.ok {
			t.Fatal(test, got, ok)
		}
	}
	chain, err := set.Fallbacks("zh-Hant")
	if err != nil || chain[1] != "en" {
		t.Fatal("script locale fell back to its language before the default", chain, err)
	}
	scripts, err := NewLocaleSet("en", "en", "zh-Hans", "zh-Hant")
	if err != nil {
		t.Fatal(err)
	}
	for header, want := range map[string]LocaleID{
		"zh-CN,zh;q=0.9,en;q=0.8": "zh-Hans", "zh-TW,zh;q=0.9,en;q=0.8": "zh-Hant", "zh,en;q=0.5": "zh-Hans", "zh-Latn,en;q=0.5": "en",
	} {
		if got, ok := scripts.MatchAcceptLanguage(header); !ok || got != want {
			t.Error(header, got, ok)
		}
	}
	simplified, err := NewLocaleSet("en", "en", "zh")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := simplified.Match("zh-TW"); !ok || got != "zh" {
		t.Fatal("a region without its own script locale lost its language", got, ok)
	}
	regional, err := NewLocaleSet("en", "en", "zh", "zh-Hant", "zh-TW")
	if err != nil {
		t.Fatal(err)
	}
	if chain, err := regional.Fallbacks("zh-TW"); err != nil || !slices.Equal(chain, []LocaleID{"zh-TW", "zh-Hant", "zh", "en"}) {
		t.Fatal("content of a region skipped its own script", chain, err)
	}
	siblings, err := NewLocaleSet("en", "en", "zh-CN", "zh-TW")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []LocaleID{"zh", "zh-HK", "zh-Hant-TW"} {
		if got, ok := siblings.Match(id); ok {
			t.Error("a locale of another region was selected", id, got)
		}
	}
}

func TestModelContentFallbacksTryRegionalParentBeforeDefault(t *testing.T) {
	set, err := NewLocaleSet("ms", "ms", "en", "en-GB", "zh", "zh-Hant", "zh-Hant-TW")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		requested LocaleID
		want      []LocaleID
	}{
		{"en-GB", []LocaleID{"en-GB", "en", "ms", "zh", "zh-Hant", "zh-Hant-TW"}},
		{"zh-Hant-TW", []LocaleID{"zh-Hant-TW", "zh-Hant", "ms", "en", "en-GB", "zh"}},
		{"zh-Hant", []LocaleID{"zh-Hant", "ms", "en", "en-GB", "zh", "zh-Hant-TW"}},
		{"ms", []LocaleID{"ms", "en", "en-GB", "zh", "zh-Hant", "zh-Hant-TW"}},
		{"en", []LocaleID{"en", "ms", "en-GB", "zh", "zh-Hant", "zh-Hant-TW"}},
	} {
		got, err := set.Fallbacks(test.requested)
		if err != nil || !slices.Equal(got, test.want) {
			t.Fatal(test.requested, got, err)
		}
	}
	if _, err := set.Fallbacks("en-AU"); err == nil {
		t.Fatal("unsupported requested locale used a parent")
	}
}

func TestCatalogLookupTriesRegionalParentThenConfiguredFallback(t *testing.T) {
	set, err := NewLocaleSet("ms", "ms", "en", "en-GB", "fr")
	if err != nil {
		t.Fatal(err)
	}
	definitions := []MessageDefinition{{Key: "colour"}, {Key: "local"}, {Key: "only.fr"}}
	c, err := NewCatalog(t.Context(), set, CatalogOptions{}, definitions, map[LocaleID]map[MessageKey]Template{
		"en":    {"colour": {Text: "Color"}},
		"en-GB": {"local": {Text: "Colour"}},
		"ms":    {"local": {Text: "Warna"}},
		"fr":    {"only.fr": {Text: "Couleur"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		locale      LocaleID
		key         MessageKey
		text        string
		selected    LocaleID
		fallback    bool
		wantMissing bool
	}{
		{"en-GB", "colour", "Color", "en", true, false},
		{"en-GB", "local", "Colour", "en-GB", false, false},
		{"en", "local", "Warna", "ms", true, false},
		{"en-GB", "only.fr", "only.fr", "", false, true},
	} {
		result, err := c.FormatDynamic(t.Context(), test.locale, test.key, nil)
		if err != nil || result.Text != test.text || result.Locale != test.selected || result.Fallback != test.fallback || result.Missing != test.wantMissing {
			t.Fatal(test, result, err)
		}
	}
}
