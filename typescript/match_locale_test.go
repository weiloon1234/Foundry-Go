package typescript

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/i18n"
)

// The browser selects the locale of a page and the server the locale of its
// answers, so both must select the same one for every region.
func TestClientLocaleMatchDecidesAsGoDoes(t *testing.T) {
	for _, supported := range [][]i18n.LocaleID{
		{"en", "zh-Hans", "zh-Hant", "sr-Latn", "ms"},
		{"en", "en-GB", "zh", "zh-Hant", "sr", "sr-Latn", "pa-Arab"},
		{"en", "zh", "pt-BR"},
	} {
		locales, err := i18n.NewLocaleSet("en", supported...)
		if err != nil {
			t.Fatal(err)
		}
		tags := []string{"", "not a tag", "en-u-ca-gregory", "zh-Hans-CN", "zh-Hant-HK", "zh-Latn", "sr-Cyrl-RS", "sr-Latn-ME", "pt", "pt-PT", "zh-TW-u-nu-hanidec", "EN-gb", "fr-CA"}
		for _, language := range []string{"en", "zh", "sr", "pa", "ms", "und"} {
			tags = append(tags, language)
			for _, region := range []string{"AU", "BA", "CN", "GB", "HK", "IN", "ME", "MO", "MY", "PK", "RO", "RS", "SG", "TW", "US", "419"} {
				tags = append(tags, language+"-"+region)
			}
		}
		want := make(map[string]string, len(tags))
		matched := 0
		for _, tag := range tags {
			if locale, ok := locales.MatchTag(tag); ok {
				want[tag] = string(locale)
				matched++
			} else {
				want[tag] = ""
			}
		}
		if matched < 20 {
			t.Fatal("the samples select too few locales", matched)
		}
		source, err := manifest.Build(t.Context(), manifest.Sources{})
		if err != nil {
			t.Fatal(err)
		}
		document, err := source.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		document.Locales = &manifest.Locales{Default: locales.Default(), Supported: locales.Locales()}
		data, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if source, err = manifest.Decode(data); err != nil {
			t.Fatal(err)
		}
		output, err := Render(source)
		if err != nil {
			t.Fatal(err)
		}
		expected, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		runReleaseTypeScript(t, output, fmt.Sprintf(`
for (const [tag, locale] of Object.entries(%s)) assert.equal(sdk.matchLocale(tag) ?? "", locale, tag);
`, expected))
	}
}

func TestClientWithoutACatalogMatchesNoLocale(t *testing.T) {
	source, err := manifest.Build(t.Context(), manifest.Sources{})
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), "const localeScripts: Readonly<Record<string, string>> = {};") {
		t.Fatal("a client without locales carries script data")
	}
	runReleaseTypeScript(t, output, `assert.equal(sdk.matchLocale("en"), undefined);`)
}
