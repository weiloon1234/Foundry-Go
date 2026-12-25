package typescript

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	"github.com/weiloon1234/Foundry-Go/i18n"
)

// Of a message definition the runtime reads only the plural. The text that every application carries holds no
// other definition, and manifestJSON is still the whole document.
func TestEmbeddedManifestSplitsMessageDefinitions(t *testing.T) {
	plural := i18n.MessageDefinition{Key: "cart.items", Plural: "count", Kind: i18n.Cardinal}
	literals := regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	for name, locales := range map[string]*manifest.Locales{
		"no catalogue":            nil,
		"only plurals":            {Default: "en", Messages: []i18n.MessageDefinition{plural}},
		"before a plural":         {Default: "en", Messages: []i18n.MessageDefinition{{Key: "a.title"}, plural}},
		"after a plural":          {Default: "en", Messages: []i18n.MessageDefinition{plural, {Key: "z.title"}}},
		"in both lists":           {Default: "en", Messages: []i18n.MessageDefinition{plural, {Key: "z.title"}}, FrontendMessages: []i18n.MessageDefinition{{Key: "a.title"}, {Key: "b.items", Plural: "count", Kind: i18n.Cardinal}}},
		"no plural":               {Default: "en", Messages: []i18n.MessageDefinition{{Key: "a.title"}}},
		"cut inside a character":  {Default: "en", Messages: []i18n.MessageDefinition{{Key: "\u00e8"}, {Key: "\u00e9", Plural: "count", Kind: i18n.Cardinal}}},
		"same end in a character": {Default: "en", Messages: []i18n.MessageDefinition{{Key: "a", Plural: "\u00e9"}, {Key: "\u0169"}}},
	} {
		t.Run(name, func(t *testing.T) {
			document := manifest.Document{Version: manifest.Version, Locales: locales}
			data, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			text, err := embeddedManifest(document, string(data))
			if err != nil {
				t.Fatal(err)
			}
			var parts []string
			for _, literal := range literals.FindAllString(text, -1) {
				var part string
				if err := json.Unmarshal([]byte(literal), &part); err != nil {
					t.Fatal(err)
				}
				parts = append(parts, part)
			}
			if len(parts) == 1 {
				if parts[0] != string(data) || !strings.Contains(text, "return manifestJSON;") || name != "no catalogue" && name != "only plurals" {
					t.Fatal("the document is not embedded once", text)
				}
				return
			}
			// manifestStart, manifestEnd, the middle of manifestJSON, the separator of join, the middle of runtimeJSON.
			if len(parts) != 5 || parts[0]+parts[2]+parts[1] != string(data) {
				t.Fatal("manifestJSON is not the document", text)
			}
			var reduced manifest.Document
			if err := json.Unmarshal([]byte(parts[0]+parts[4]+parts[1]), &reduced); err != nil {
				t.Fatal(err)
			}
			for _, lists := range [][2][]i18n.MessageDefinition{{locales.Messages, reduced.Locales.Messages}, {locales.FrontendMessages, reduced.Locales.FrontendMessages}} {
				var want, got []i18n.MessageKey
				for _, definition := range lists[0] {
					if definition.Plural != "" {
						want = append(want, definition.Key)
					}
				}
				for _, definition := range lists[1] {
					got = append(got, definition.Key)
				}
				if !slices.Equal(want, got) {
					t.Fatal("the runtime text describes other messages", got, want)
				}
			}
		})
	}
}
