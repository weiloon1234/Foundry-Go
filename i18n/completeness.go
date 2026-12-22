package i18n

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
)

// maxCompletenessFindings bounds one report; a last finding counts the rest.
const maxCompletenessFindings = 100

// Completeness is what CheckComplete compares. All inputs are borrowed for the
// call and are not retained or changed.
type Completeness struct {
	// Locales supplies the configured locales and the default locale.
	Locales LocaleCatalog
	// Messages are the application's declared messages.
	Messages []MessageDefinition
	// BuiltIn are declared messages whose English text is built into Go code,
	// such as application.MessageDefinitions(). Other languages need a template
	// for each of them; an English locale needs none unless a default locale in
	// another language has one. A key listed in both fields is built in.
	BuiltIn []MessageDefinition
	// Templates holds the templates of one catalogue by locale and key, merged
	// from every tree that the catalogue loads, as ReadTemplates returns them.
	Templates map[LocaleID]map[MessageKey]Template
}

// CheckComplete reports every declared message without a template in a
// configured locale, every template whose key is not declared and every
// template locale that is not configured. A regional locale inherits the
// templates of its supported parents; the configured default does not answer for
// another locale. An English locale may omit a built-in message unless the
// default locale is another language that would answer for it instead.
//
// The error holds one finding per unconfigured template locale, then findings
// per locale and key, sorted by key and then locale. At most 100 are listed and
// a last one counts the rest. It names only keys and locales, never template
// text. Use it in an application's tests; the browser tree can be checked
// against the definitions DiscoverDefinitions returns for it.
// Example: err := i18n.CheckComplete(ctx, i18n.Completeness{Locales: set, Messages: own, BuiltIn: builtIn, Templates: templates})
func CheckComplete(ctx context.Context, input Completeness) error {
	if ctx == nil || input.Locales == nil {
		return invalidMessage()
	}
	set, err := SnapshotLocales(ctx, input.Locales)
	if err != nil {
		return err
	}
	if len(input.Messages) > MaxMessages || len(input.BuiltIn) > MaxMessages || len(input.Templates) > MaxLocales {
		return catalogError("", "", "", "the completeness input exceeds the catalog bounds")
	}
	// The value reports whether the declared key is built in.
	declared := make(map[MessageKey]bool, len(input.Messages)+len(input.BuiltIn))
	for i, definitions := range [...][]MessageDefinition{input.Messages, input.BuiltIn} {
		for _, definition := range definitions {
			if err := definition.Validate(); err != nil {
				return err
			}
			declared[definition.Key] = i == 1
		}
	}
	report := completenessReport{}
	keys := make(map[MessageKey]bool, len(declared))
	for key := range declared {
		keys[key] = true
	}
	for _, locale := range slices.Sorted(maps.Keys(input.Templates)) {
		if len(input.Templates[locale]) > MaxMessages {
			return catalogError(locale, "", "", "more than 10,000 messages")
		}
		if !set.Contains(locale) {
			report.add("locale "+boundedQuote(string(locale)), "has templates but is not a configured locale", "remove its catalogue or configure the locale")
			continue
		}
		for key := range input.Templates[locale] {
			keys[key] = true
		}
	}
	defaultIsEnglish := englishLocale(set.Default())
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		builtIn, known := declared[key]
		for _, locale := range set.ids {
			if !known {
				if _, exists := input.Templates[locale][key]; exists {
					report.add("message "+boundedQuote(string(key)), "has a template for locale "+strconv.Quote(string(locale))+" but no declaration", "declare the message or remove the template")
				}
				continue
			}
			if input.translated(set, locale, key) {
				continue
			}
			if builtIn && englishLocale(locale) && (defaultIsEnglish || !input.translated(set, set.Default(), key)) {
				continue
			}
			report.add("message "+boundedQuote(string(key)), "has no template for locale "+strconv.Quote(string(locale)), "add the key to the "+strconv.Quote(string(locale))+" catalogue")
		}
	}
	return report.err()
}

// translated reports a template in the locale or one of its supported parents.
func (c Completeness) translated(set LocaleSet, locale LocaleID, key MessageKey) bool {
	for _, candidate := range set.appendChain(nil, locale, locale) {
		if _, exists := c.Templates[candidate][key]; exists {
			return true
		}
	}
	return false
}

func englishLocale(id LocaleID) bool { return id == "en" || strings.HasPrefix(string(id), "en-") }

type completenessReport struct {
	findings []diagnostic.Diagnostic
	omitted  int
}

func (r *completenessReport) add(subject, problem, fix string) {
	if len(r.findings) >= maxCompletenessFindings {
		r.omitted++
		return
	}
	r.findings = append(r.findings, diagnostic.LabelUntranslated.At("translations", 0, 0).Say(subject, problem).To(fix))
}

func (r *completenessReport) err() error {
	if r.omitted > 0 {
		r.findings = append(r.findings, diagnostic.LabelUntranslated.At("translations", 0, 0).
			Say("catalogue", strconv.Itoa(r.omitted)+" more findings are not listed").
			To("fix the listed findings and check again"))
	}
	return diagnostic.Join(r.findings)
}
