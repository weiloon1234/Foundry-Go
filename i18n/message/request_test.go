package message_test

import (
	"reflect"
	"testing"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/i18n/message"
)

type RequestArgs struct {
	Name string `json:"name"`
}

func TestFormatRequestUsesTheRequestLocaleElseTheDefault(t *testing.T) {
	typ := reflect.TypeFor[RequestArgs]()
	root := contract.TypeID(typ.PkgPath() + "." + typ.Name())
	m := message.Define("request.welcome", contract.DefineJSON[RequestArgs](contract.Schema{Root: root, Types: []contract.Type{
		{ID: root, Kind: contract.ObjectKind, Properties: []contract.Property{{Name: "name", Type: "text", Required: true}}},
		{ID: "text", Kind: contract.StringKind},
	}}), message.Options{})
	definition, err := m.Definition()
	if err != nil {
		t.Fatal(err)
	}
	set, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := i18n.NewCatalog(t.Context(), set, i18n.CatalogOptions{}, []i18n.MessageDefinition{definition}, map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{
		"en": {"request.welcome": {Text: "Hello {{name}}"}},
		"ms": {"request.welcome": {Text: "Helo {{name}}"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := i18n.WithLocale(t.Context(), catalog, "ms")
	if err != nil {
		t.Fatal(err)
	}
	args := RequestArgs{Name: "{{name}}"}
	if result, err := message.FormatRequest(t.Context(), catalog, m, args); err != nil || result.Text != "Hello {{name}}" || result.Locale != "en" {
		t.Error(result, err)
	}
	if result, err := message.FormatRequest(selected, catalog, m, args); err != nil || result.Text != "Helo {{name}}" || result.Locale != "ms" {
		t.Error(result, err)
	}
	if _, err := message.FormatRequest(t.Context(), nil, m, args); err == nil {
		t.Error("nil catalog accepted")
	}
	if _, err := message.FormatRequest(nil, catalog, m, args); err == nil {
		t.Error("nil context accepted")
	}
	if _, err := message.FormatRequest(t.Context(), catalog, message.Message[RequestArgs]{}, args); err == nil {
		t.Error("zero message accepted")
	}
}
