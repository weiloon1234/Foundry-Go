package i18n_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
)

func completenessLocales(t *testing.T, fallback i18n.LocaleID) i18n.LocaleSet {
	t.Helper()
	set, err := i18n.NewLocaleSet(fallback, "en", "en-GB", "ms")
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func completenessSubjects(t *testing.T, err error) []string {
	t.Helper()
	findings, other := diagnostic.Findings(err)
	if len(other) != 0 {
		t.Fatal(other)
	}
	var result []string
	for _, finding := range findings {
		result = append(result, finding.Subject+" "+finding.Problem)
	}
	return result
}

func TestCheckCompleteReportsMissingAndUnknownKeys(t *testing.T) {
	text := i18n.Template{Text: "private application text"}
	input := i18n.Completeness{
		Locales:  completenessLocales(t, "en"),
		Messages: []i18n.MessageDefinition{{Key: "b.title"}, {Key: "a.title"}},
		BuiltIn:  []i18n.MessageDefinition{{Key: "validation.required"}},
		Templates: map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{
			"en": {"a.title": text, "b.title": text, "z.extra": text},
			"ms": {"a.title": text},
			"fr": {"a.title": text},
		},
	}
	err := i18n.CheckComplete(t.Context(), input)
	want := []string{
		`locale "fr" has templates but is not a configured locale`,
		`message "b.title" has no template for locale "ms"`,
		`message "validation.required" has no template for locale "ms"`,
		`message "z.extra" has a template for locale "en" but no declaration`,
	}
	if got := completenessSubjects(t, err); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings = %q", got)
	}
	if strings.Contains(err.Error(), text.Text) {
		t.Fatal("finding holds template text")
	}
}

func TestCheckCompleteBuiltInEnglishFollowsTheDefaultLocale(t *testing.T) {
	input := i18n.Completeness{
		Locales:   completenessLocales(t, "ms"),
		BuiltIn:   []i18n.MessageDefinition{{Key: "validation.required"}},
		Templates: map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"ms": {"validation.required": {Text: "Wajib"}}},
	}
	got := completenessSubjects(t, i18n.CheckComplete(t.Context(), input))
	want := []string{`message "validation.required" has no template for locale "en"`, `message "validation.required" has no template for locale "en-GB"`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings = %q", got)
	}
	input.Templates["en"] = map[i18n.MessageKey]i18n.Template{"validation.required": {Text: "Required"}}
	if err := i18n.CheckComplete(t.Context(), input); err != nil {
		t.Fatal(err)
	}
}

func TestCheckCompleteBoundsItsFindingsAndRefusesInvalidInput(t *testing.T) {
	var messages []i18n.MessageDefinition
	for i := range 80 {
		messages = append(messages, i18n.MessageDefinition{Key: i18n.MessageKey("k" + strconv.Itoa(i))})
	}
	got := completenessSubjects(t, i18n.CheckComplete(t.Context(), i18n.Completeness{Locales: completenessLocales(t, "en"), Messages: messages}))
	// 80 keys are missing from three locales: 100 are listed and 140 counted.
	if len(got) != 101 || got[100] != "catalogue 140 more findings are not listed" {
		t.Fatalf("findings = %d, last = %q", len(got), got[len(got)-1])
	}
	if i18n.CheckComplete(t.Context(), i18n.Completeness{}) == nil {
		t.Fatal("missing locales accepted")
	}
	if i18n.CheckComplete(t.Context(), i18n.Completeness{Locales: completenessLocales(t, "en"), Messages: []i18n.MessageDefinition{{Key: "Upper"}}}) == nil {
		t.Fatal("invalid definition accepted")
	}
}
