package i18n

import "testing"

func TestLabelStateOfUsesSupportedParentsWithoutCrossLanguageFallback(t *testing.T) {
	set, err := NewLocaleSet("ms", "ms", "en", "en-GB", "fr", "zh", "zh-Hant")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := NewCatalog(t.Context(), set, CatalogOptions{Fallback: "fr"}, []MessageDefinition{
		{Key: "name"}, {Key: "empty"}, {Key: "foreign"},
		{Key: "argument", Parameters: []Parameter{{Name: "value", Kind: TextParameter}}},
	}, map[LocaleID]map[MessageKey]Template{
		"en": {"name": {Text: "Name"}, "empty": {Text: ""}, "argument": {Text: "{{value}}"}},
		"fr": {"foreign": {Text: "Nom"}},
		"zh": {"name": {Text: "名称"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		locale LocaleID
		key    MessageKey
		want   LabelState
	}{
		{"en", "name", LabelResolved}, {"en-GB", "name", LabelResolved}, {"en-GB", "empty", LabelResolved},
		{"ms", "name", LabelUntranslated}, {"en", "foreign", LabelUntranslated}, {"fr", "foreign", LabelResolved},
		{"zh-Hant", "name", LabelUntranslated}, {"de", "name", LabelUntranslated},
		{"en", "unknown", LabelUndeclared}, {"de", "unknown", LabelUndeclared},
		{"en", "argument", LabelParameterized}, {"ms", "argument", LabelParameterized},
	} {
		if got := catalog.LabelStateOf(test.locale, test.key); got != test.want {
			t.Errorf("LabelStateOf(%q, %q) = %v, want %v", test.locale, test.key, got, test.want)
		}
	}
	if got := (*Catalog)(nil).LabelStateOf("en", "name"); got != LabelUndeclared {
		t.Fatalf("nil catalogue answered %v", got)
	}
}
