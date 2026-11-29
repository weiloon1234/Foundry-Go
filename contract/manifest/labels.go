package manifest

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/diagnostic"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// maxLabelSubjects is how many uses of one key a finding names; it states the
// count of the rest, so a heavily reused key stays one short line.
const maxLabelSubjects = 3

// labelUses maps each label key of the document to the declarations that use it.
type labelUses map[i18n.MessageKey][]string

// collectLabels visits the validated, bounded document once, in typed fields.
// Empty keys are skipped.
func collectLabels(document Document) labelUses {
	uses := make(labelUses)
	add := func(key i18n.MessageKey, subject string) {
		if key != "" {
			uses[key] = append(uses[key], subject)
		}
	}
	presentation := func(hint contract.Presentation, subject string) {
		add(hint.LabelKey, subject)
		add(hint.HelpKey, subject+" help")
	}
	for _, typ := range document.Types {
		for _, field := range typ.Properties {
			presentation(field.Presentation, fmt.Sprintf("DTO %s field %s", typ.ID, field.Name))
		}
	}
	parameters := func(fields []Parameter, owner string) {
		for _, field := range fields {
			presentation(field.Presentation, owner+" "+field.Name)
		}
	}
	payload := func(body *Payload, owner string) {
		if body == nil {
			return
		}
		parameters(body.Fields, owner+" field")
		for _, part := range body.Parts {
			presentation(part.Presentation, owner+" part "+part.Name)
		}
	}
	var rules func(validation.Description, string)
	rules = func(rule validation.Description, owner string) {
		field := owner
		if rule.Field != "" {
			field += "/" + rule.Field
		}
		add(rule.LabelKey, field)
		add(rule.OtherLabelKey, owner+"/"+rule.OtherField)
		for _, child := range rule.Children {
			rules(child, field)
		}
	}
	for _, operation := range document.HTTP {
		owner := "route " + string(operation.Route.ID)
		parameters(operation.Path, owner+" path")
		parameters(operation.Query, owner+" query")
		parameters(operation.Headers, owner+" header")
		payload(operation.Body, owner+" body")
		payload(operation.Response, owner+" response")
		if operation.Validation != nil {
			rules(*operation.Validation, owner+" validation")
		}
	}
	if document.Realtime != nil {
		for _, channel := range document.Realtime.Channels {
			presentation(channel.Room.Presentation, "channel "+string(channel.ID)+" room")
		}
	}
	for _, table := range document.Tables {
		owner := "table " + string(table.ID)
		for _, column := range table.Columns {
			add(column.Label, owner+" column "+column.Name)
		}
		for _, filter := range table.Filters {
			add(filter.Label, owner+" filter "+filter.Name)
		}
	}
	for _, enumeration := range document.Enums {
		for _, item := range enumeration.Cases {
			add(item.LabelKey, "enum "+enumeration.PackagePath+"."+enumeration.Name+" case "+item.Name)
		}
	}
	for _, permission := range document.Permissions {
		add(permission.LabelKey, "permission "+string(permission.Name))
	}
	return uses
}

// subject names at most maxLabelSubjects sorted, distinct uses and counts the rest.
func (u labelUses) subject(key i18n.MessageKey) string {
	uses := slices.Compact(slices.Sorted(slices.Values(u[key])))
	if len(uses) <= maxLabelSubjects {
		return strings.Join(uses, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(uses[:maxLabelSubjects], ", "), len(uses)-maxLabelSubjects)
}

// checkLabels refuses a document whose label keys the catalogue cannot render
// in an enabled locale. With no catalogue or no enabled locale it makes one
// finding for the whole document; otherwise a key that is undeclared or needs
// parameters is one finding, and a declared key is one finding per locale that
// lacks its template.
func checkLabels(ctx context.Context, document Document, catalog *i18n.Catalog) error {
	uses := collectLabels(document)
	if len(uses) == 0 {
		return nil
	}
	keys := make([]i18n.MessageKey, 0, len(uses))
	for key := range uses {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if catalog == nil || document.Locales == nil || len(document.Locales.Supported) == 0 {
		return diagnostic.LabelUntranslated.At("contracts", 0, 0).
			Say("label keys", fmt.Sprintf("%s declared (%s), but no locale catalogue is configured", declared(keys), listed(keys))).
			To("set `Catalog` in the contract sources to a message catalogue with an enabled locale, and add a template for each key to it").Err()
	}
	locales := slices.Clone(document.Locales.Supported)
	slices.Sort(locales)
	var findings []diagnostic.Diagnostic
	for _, key := range keys {
		subject := uses.subject(key)
	locale:
		for _, locale := range locales {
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
