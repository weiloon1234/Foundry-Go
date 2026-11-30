package manifest

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/internal/contractlabel"
	"github.com/weiloon1234/Foundry-Go/validation"
)

// labelUses maps each label key of the document to the declarations that use it.
type labelUses contractlabel.Uses

// collectLabels visits the validated, bounded document once, in typed fields.
// Empty keys are skipped.
func collectLabels(document Document) labelUses {
	uses := make(contractlabel.Uses)
	uses.AddTypes(document.Types)
	parameters := func(fields []Parameter, owner string) {
		for _, field := range fields {
			uses.AddPresentation(field.Presentation, owner+" "+field.Name)
		}
	}
	payload := func(body *Payload, owner string) {
		if body == nil {
			return
		}
		parameters(body.Fields, owner+" field")
		for _, part := range body.Parts {
			uses.AddPresentation(part.Presentation, owner+" part "+part.Name)
		}
	}
	var rules func(validation.Description, string)
	rules = func(rule validation.Description, owner string) {
		field := owner
		if rule.Field != "" {
			field += "/" + rule.Field
		}
		uses.Add(rule.LabelKey, field)
		uses.Add(rule.OtherLabelKey, owner+"/"+rule.OtherField)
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
			uses.AddPresentation(channel.Room.Presentation, "channel "+string(channel.ID)+" room")
		}
	}
	for _, table := range document.Tables {
		owner := "table " + string(table.ID)
		for _, column := range table.Columns {
			uses.Add(column.Label, owner+" column "+column.Name)
		}
		for _, filter := range table.Filters {
			uses.Add(filter.Label, owner+" filter "+filter.Name)
		}
	}
	for _, enumeration := range document.Enums {
		for _, item := range enumeration.Cases {
			uses.Add(item.LabelKey, "enum "+enumeration.PackagePath+"."+enumeration.Name+" case "+item.Name)
		}
	}
	for _, permission := range document.Permissions {
		uses.Add(permission.LabelKey, "permission "+string(permission.Name))
	}
	return labelUses(uses)
}

func (u labelUses) subject(key i18n.MessageKey) string {
	return contractlabel.Uses(u).Subject(key)
}

// checkLabels refuses a document whose label keys the catalogue cannot render
// in an enabled locale through the shared label-checking owner.
func checkLabels(ctx context.Context, document Document, catalog *i18n.Catalog) error {
	var locales []i18n.LocaleID
	if document.Locales != nil {
		locales = document.Locales.Supported
	}
	return contractlabel.Check(ctx, contractlabel.Uses(collectLabels(document)), locales, catalog)
}
