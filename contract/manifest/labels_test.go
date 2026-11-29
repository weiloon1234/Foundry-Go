package manifest

import (
	"slices"
	"testing"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/datatable"
	"github.com/weiloon1234/Foundry-Go/enum"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

func labelCatalog(t *testing.T, translated bool) *i18n.Catalog {
	t.Helper()
	locales, err := i18n.NewLocaleSet("en", "en", "en-GB", "ms")
	if err != nil {
		t.Fatal(err)
	}
	messages := map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"en": {"rows.id": {Text: "ID"}}}
	if translated {
		messages["ms"] = map[i18n.MessageKey]i18n.Template{"rows.id": {Text: "Pengenal"}}
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, []i18n.MessageDefinition{{Key: "rows.id"}}, messages)
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func TestBuildRefusesUntranslatedColumnAndDTOField(t *testing.T) {
	for _, translated := range []bool{false, true} {
		sources := bindingSources(t)
		sources.Catalog = labelCatalog(t, translated)
		sources.Schemas = []contract.Schema{{Root: "Labelled", Types: []contract.Type{
			{ID: "Labelled", Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "id", Type: "label-string", Presentation: contract.Presentation{LabelKey: "rows.id"}}}},
			{ID: "label-string", Kind: contract.StringKind},
		}}}
		built, err := Build(t.Context(), sources)
		if translated {
			if err != nil || built == nil {
				t.Fatalf("translated export refused: %v", err)
			}
			continue
		}
		if built != nil || err == nil {
			t.Fatal("untranslated labels exported")
		}
		findings, other := diagnostic.Findings(err)
		if len(findings) != 1 || len(other) != 0 {
			t.Fatalf("findings = %v, other = %v", findings, other)
		}
		want := "contracts: [label-untranslated] DTO Labelled field id, table first column id, table second column id: label key \"rows.id\" has no translation for locale \"ms\"; add `rows.id` to the `ms` catalogue. Foundry guide: developer-tooling-and-testing#contract-labels"
		if got := findings[0].String(); got != want {
			t.Fatalf("finding = %s, want %s", got, want)
		}
	}
}

func TestLabelInventoryIncludesEveryTypedLocation(t *testing.T) {
	hint := func(name string) contract.Presentation {
		return contract.Presentation{LabelKey: i18n.MessageKey(name + ".label"), HelpKey: i18n.MessageKey(name + ".help")}
	}
	document := Document{
		Types: []contract.Type{{ID: "DTO", Properties: []contract.Property{{Name: "name", Presentation: hint("dto")}}}},
		HTTP: []Operation{{
			Route: foundryhttp.RouteInfo{ID: "orders.show"},
			Path:  []Parameter{{Name: "id", Presentation: hint("path")}}, Query: []Parameter{{Name: "page", Presentation: hint("query")}}, Headers: []Parameter{{Name: "token", Presentation: hint("header")}},
			Body:       &Payload{Fields: []Parameter{{Name: "form", Presentation: hint("form")}}, Parts: []Part{{Parameter: Parameter{Name: "upload", Presentation: hint("part")}}}},
			Response:   &Payload{Fields: []Parameter{{Name: "result", Presentation: hint("response")}}},
			Validation: &validation.Description{Children: []validation.Description{{Field: "field", LabelKey: "validation.label", OtherField: "other", OtherLabelKey: "validation.other"}}},
		}},
		Realtime:    &Realtime{Channels: []Channel{{ID: websocket.ChannelID("chat"), Room: Parameter{Presentation: hint("room")}}}},
		Tables:      []Table{{ID: "orders", Columns: []datatable.ColumnInfo{{Name: "total", Label: "column.label"}}, Filters: []datatable.NamedFilterInfo{{Name: "state", Label: "filter.label"}}}},
		Enums:       []enum.Definition{{PackagePath: "domain", Name: "State", Cases: []enum.WireCase{{Name: "Ready", LabelKey: "enum.label"}}}},
		Permissions: []auth.PermissionDescription{{Name: "manage", LabelKey: "permission.label"}},
	}
	want := map[i18n.MessageKey]string{
		"dto.label": "DTO DTO field name", "dto.help": "DTO DTO field name help",
		"path.label": "route orders.show path id", "path.help": "route orders.show path id help",
		"query.label": "route orders.show query page", "query.help": "route orders.show query page help",
		"header.label": "route orders.show header token", "header.help": "route orders.show header token help",
		"form.label": "route orders.show body field form", "form.help": "route orders.show body field form help",
		"part.label": "route orders.show body part upload", "part.help": "route orders.show body part upload help",
		"response.label": "route orders.show response field result", "response.help": "route orders.show response field result help",
		"validation.label": "route orders.show validation/field", "validation.other": "route orders.show validation/other",
		"room.label": "channel chat room", "room.help": "channel chat room help",
		"column.label": "table orders column total", "filter.label": "table orders filter state",
		"enum.label": "enum domain.State case Ready", "permission.label": "permission manage",
	}
	uses := collectLabels(document)
	if len(uses) != len(want) {
		t.Fatalf("collected %d keys, want %d: %v", len(uses), len(want), uses)
	}
	for key, subject := range want {
		if got := uses.subject(key); got != subject {
			t.Errorf("key %q is used by %q, want %q", key, got, subject)
		}
	}
	findings, other := diagnostic.Findings(checkLabels(t.Context(), Document{Types: document.Types, Locales: &Locales{Supported: []i18n.LocaleID{"en"}}}, labelCatalog(t, true)))
	if len(findings) != 2 || len(other) != 0 {
		t.Fatalf("findings = %v, other = %v", findings, other)
	}
}

func causeCatalog(t *testing.T) *i18n.Catalog {
	t.Helper()
	locales, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), locales, i18n.CatalogOptions{}, []i18n.MessageDefinition{
		{Key: "label.partial"}, {Key: "label.complete"},
		{Key: "label.params", Parameters: []i18n.Parameter{{Name: "value", Kind: i18n.TextParameter}}},
	}, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{
		"en": {"label.partial": {Text: "Partial"}, "label.complete": {Text: "Complete"}, "label.params": {Text: "{{value}}"}},
		"ms": {"label.complete": {Text: "Lengkap"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func labelledTypes(keys map[string]i18n.MessageKey) []contract.Type {
	names := make([]string, 0, len(keys))
	for name := range keys {
		names = append(names, name)
	}
	slices.Sort(names)
	var properties []contract.Property
	for _, name := range names {
		properties = append(properties, contract.Property{Name: name, Presentation: contract.Presentation{LabelKey: keys[name]}})
	}
	return []contract.Type{{ID: "T", Properties: properties}}
}

func TestLabelFindingsNameTheirCause(t *testing.T) {
	document := Document{
		Locales: &Locales{Supported: []i18n.LocaleID{"en", "ms"}},
		Types: labelledTypes(map[string]i18n.MessageKey{
			"unknown": "label.unknown", "params": "label.params", "partial": "label.partial", "complete": "label.complete",
		}),
	}
	findings, other := diagnostic.Findings(checkLabels(t.Context(), document, causeCatalog(t)))
	if len(other) != 0 {
		t.Fatal(other)
	}
	want := []string{
		"contracts: [label-untranslated] DTO T field params: label key \"label.params\" names a message that needs parameters, so it cannot be rendered as a label; use a message without parameters for the label. Foundry guide: developer-tooling-and-testing#contract-labels",
		"contracts: [label-untranslated] DTO T field partial: label key \"label.partial\" has no translation for locale \"ms\"; add `label.partial` to the `ms` catalogue. Foundry guide: developer-tooling-and-testing#contract-labels",
		"contracts: [label-untranslated] DTO T field unknown: label key \"label.unknown\" is not declared in the message catalogue; declare `label.unknown` in the catalogue with a template for each enabled locale, or use a declared key. Foundry guide: developer-tooling-and-testing#contract-labels",
	}
	if len(findings) != len(want) {
		t.Fatalf("findings = %v", findings)
	}
	for i := range want {
		if got := findings[i].String(); got != want[i] {
			t.Errorf("finding %d = %s\nwant %s", i, got, want[i])
		}
	}
}

func TestLabelFindingNamesAtMostThreeUses(t *testing.T) {
	keys := make(map[string]i18n.MessageKey)
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		keys[name] = "label.partial"
	}
	document := Document{Locales: &Locales{Supported: []i18n.LocaleID{"ms"}}, Types: labelledTypes(keys)}
	findings, _ := diagnostic.Findings(checkLabels(t.Context(), document, causeCatalog(t)))
	if len(findings) != 1 || findings[0].Subject != "DTO T field a, DTO T field b, DTO T field c and 3 more" {
		t.Fatalf("findings = %v", findings)
	}
}

func TestBuildRefusesLabelsWithNoCatalogue(t *testing.T) {
	locales, err := i18n.NewLocaleSet("en", "en")
	if err != nil {
		t.Fatal(err)
	}
	const fix = "set `Catalog` in the contract sources to a message catalogue with an enabled locale, and add a template for each key to it. Foundry guide: developer-tooling-and-testing#contract-labels"
	for name, mutate := range map[string]func(*Sources){
		"no locales":   func(*Sources) {},
		"locales only": func(sources *Sources) { sources.Locales = locales },
	} {
		t.Run(name, func(t *testing.T) {
			sources := bindingSources(t)
			sources.Catalog = nil
			mutate(&sources)
			built, err := Build(t.Context(), sources)
			findings, other := diagnostic.Findings(err)
			if built != nil || len(findings) != 1 || len(other) != 0 {
				t.Fatalf("export without a catalogue: %v, %v, %v", built, findings, other)
			}
			want := "contracts: [label-untranslated] label keys: 1 label key is declared (rows.id), but no locale catalogue is configured; " + fix
			if got := findings[0].String(); got != want {
				t.Fatalf("finding = %s\nwant %s", got, want)
			}
		})
	}
}

func TestNoCatalogueFindingCountsEveryKeyOnce(t *testing.T) {
	types := labelledTypes(map[string]i18n.MessageKey{"a": "k.e", "b": "k.d", "c": "k.c", "d": "k.b", "e": "k.a", "same": "k.a"})
	for name, test := range map[string]struct {
		document Document
		catalog  *i18n.Catalog
	}{
		"no catalogue":     {Document{Types: types}, nil},
		"no locales block": {Document{Types: types}, causeCatalog(t)},
		"no enabled":       {Document{Types: types, Locales: &Locales{}}, causeCatalog(t)},
	} {
		findings, other := diagnostic.Findings(checkLabels(t.Context(), test.document, test.catalog))
		want := "5 label keys are declared (k.a, k.b, k.c and 2 more), but no locale catalogue is configured"
		if len(findings) != 1 || len(other) != 0 || findings[0].Subject != "label keys" || findings[0].Problem != want {
			t.Fatalf("%s: findings = %v, other = %v", name, findings, other)
		}
	}
	if err := checkLabels(t.Context(), Document{}, nil); err != nil {
		t.Fatalf("a document without labels needs no catalogue: %v", err)
	}
}
