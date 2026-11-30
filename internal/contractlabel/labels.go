// Package contractlabel checks contract label keys against an i18n message catalog.
package contractlabel

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
)

// maxLabelSubjects is how many uses of one key a finding names; it states the
// count of the rest, so a heavily reused key stays one short line.
const maxLabelSubjects = 3

// Uses maps each label key to the declarations that use it.
type Uses map[i18n.MessageKey][]string

// Add records one label key use. Empty keys are skipped.
func (u Uses) Add(key i18n.MessageKey, subject string) {
	if key != "" {
		u[key] = append(u[key], subject)
	}
}

// AddPresentation records the label and help keys of a presentation hint.
func (u Uses) AddPresentation(hint contract.Presentation, subject string) {
	u.Add(hint.LabelKey, subject)
	u.Add(hint.HelpKey, subject+" help")
}

// AddTypes records every DTO property label and help key in types.
func (u Uses) AddTypes(types []contract.Type) {
	addTypes(u, types)
}

func addTypes(dst Uses, types []contract.Type) Uses {
	for _, typ := range types {
		for _, field := range typ.Properties {
			if field.Presentation.LabelKey == "" && field.Presentation.HelpKey == "" {
				continue
			}
			if dst == nil {
				dst = make(Uses)
			}
			dst.AddPresentation(field.Presentation, fmt.Sprintf("DTO %s field %s", typ.ID, field.Name))
		}
	}
	return dst
}

// Subject names at most maxLabelSubjects sorted, distinct uses and counts the rest.
func (u Uses) Subject(key i18n.MessageKey) string {
	uses := slices.Compact(slices.Sorted(slices.Values(u[key])))
	if len(uses) <= maxLabelSubjects {
		return strings.Join(uses, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(uses[:maxLabelSubjects], ", "), len(uses)-maxLabelSubjects)
}

// Check refuses label uses whose keys the catalogue cannot render in an enabled
// locale. With no catalogue or no enabled locale it makes one finding for the
// whole set; otherwise a key that is undeclared or needs parameters is one
// finding, and a declared key is one finding per locale that lacks its template.
func Check(ctx context.Context, uses Uses, locales []i18n.LocaleID, catalog *i18n.Catalog) error {
	if len(uses) == 0 {
		return nil
	}
	keys := make([]i18n.MessageKey, 0, len(uses))
	for key := range uses {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if catalog == nil || len(locales) == 0 {
		return diagnostic.LabelUntranslated.At("contracts", 0, 0).
			Say("label keys", fmt.Sprintf("%s declared (%s), but no locale catalogue is configured", declared(keys), listed(keys))).
			To("set `Catalog` in the contract sources to a message catalogue with an enabled locale, and add a template for each key to it").Err()
	}
	sortedLocales := slices.Clone(locales)
	slices.Sort(sortedLocales)
	var findings []diagnostic.Diagnostic
	for _, key := range keys {
		subject := uses.Subject(key)
	locale:
		for _, locale := range sortedLocales {
			if err := ctx.Err(); err != nil {
				return err
			}
			at := diagnostic.LabelUntranslated.At("contracts", 0, 0)
			switch catalog.LabelStateOf(locale, key) {
			case i18n.LabelResolved:
			case i18n.LabelUndeclared:
				findings = append(findings, at.
					Say(subject, fmt.Sprintf("label key %q is not declared in the message catalogue", key)).
					To(fmt.Sprintf("declare `%s` in the catalogue with a template for each enabled locale, or use a declared key", key)))
				break locale
			case i18n.LabelParameterized:
				findings = append(findings, at.
					Say(subject, fmt.Sprintf("label key %q names a message that needs parameters, so it cannot be rendered as a label", key)).
					To("use a message without parameters for the label"))
				break locale
			case i18n.LabelUntranslated:
				findings = append(findings, at.
					Say(subject, fmt.Sprintf("label key %q has no translation for locale %q", key, locale)).
					To(fmt.Sprintf("add `%s` to the `%s` catalogue", key, locale)))
			}
		}
	}
	return diagnostic.Join(findings)
}

// CheckTypes validates every DTO property label and help key in types against
// catalog without copying or freezing the catalog's message definitions.
// Types with no label keys accept a nil catalog.
func CheckTypes(ctx context.Context, types []contract.Type, catalog *i18n.Catalog) error {
	uses := addTypes(nil, types)
	if len(uses) == 0 {
		return nil
	}
	var locales []i18n.LocaleID
	if catalog != nil {
		set, err := catalog.Snapshot(ctx)
		if err != nil {
			return err
		}
		locales = set.Locales()
	}
	return Check(ctx, uses, locales, catalog)
}

// declared is the count clause of the no-catalogue finding.
func declared(keys []i18n.MessageKey) string {
	if len(keys) == 1 {
		return "1 label key is"
	}
	return fmt.Sprintf("%d label keys are", len(keys))
}

// listed names the first maxLabelSubjects keys and counts the rest.
func listed(keys []i18n.MessageKey) string {
	shown := keys[:min(len(keys), maxLabelSubjects)]
	names := make([]string, len(shown))
	for i, key := range shown {
		names[i] = string(key)
	}
	text := strings.Join(names, ", ")
	if len(keys) > len(shown) {
		text += fmt.Sprintf(" and %d more", len(keys)-len(shown))
	}
	return text
}
