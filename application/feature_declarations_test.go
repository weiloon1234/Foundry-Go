package application_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/weiloon1234/Foundry-Go/application"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/health"
	"github.com/weiloon1234/Foundry-Go/i18n"
)

func TestFeatureDeclarationRefusalsNameKindAndSettingsKey(t *testing.T) {
	message := func(application.Services) (application.FeatureDeclarations, error) {
		return application.FeatureDeclarations{Catalog: map[i18n.LocaleID]map[i18n.MessageKey]i18n.Template{"en": {"greeting": {Text: "Hello"}}}}, nil
	}
	readiness := func(application.Services) (application.FeatureDeclarations, error) {
		return application.FeatureDeclarations{Readiness: make([]health.Probe, 1)}, nil
	}
	for _, tc := range []struct {
		name     string
		features []application.Features
		kind     fault.Code
		message  string
	}{
		{"catalog", []application.Features{message}, fault.Invalid, "message catalog declarations require features.locales.enabled"},
		{"readiness", []application.Features{readiness}, fault.Invalid, "readiness probe declarations require features.health.enabled"},
		{"duplicate", []application.Features{message, message}, fault.Duplicate, `locale "en" declares message "greeting" twice`},
	} {
		s := settings()
		s.Features.Locales.Enabled, s.Features.Health.Enabled = false, false
		builder := application.New(s, quiet())
		for _, construct := range tc.features {
			builder.Features(construct)
		}
		app, err := builder.Build(t.Context())
		if err == nil {
			stop(t, app)
			t.Fatal(tc.name, "was accepted")
		}
		if !errors.Is(err, tc.kind) || !strings.Contains(err.Error(), tc.message) {
			t.Error(tc.name, err)
		}
	}
}

func TestCatalogDeclarationsDeclareEveryKeyOfTheTrees(t *testing.T) {
	greeting := i18n.MessageDefinition{Key: "mail.greeting", Parameters: []i18n.Parameter{{Name: "name", Kind: i18n.TextParameter}}}
	locales, err := i18n.NewLocaleSet("en", "en", "ms")
	if err != nil {
		t.Fatal(err)
	}
	shared := fstest.MapFS{
		"en/ui.json":    {Data: []byte(`{"ui":{"save":"Save"}}`)},
		"en/error.json": {Data: []byte(`{"http":{"error":{"internal_error":"Sorry"}}}`)},
		"ms/ui.json":    {Data: []byte(`{"ui":{"save":"Simpan"}}`)},
	}
	backend := fstest.MapFS{"en/mail.json": {Data: []byte(`{"mail":{"greeting":"Hello {{name}}","subject":"Welcome"}}`)}}
	declared, err := application.CatalogDeclarations(t.Context(), locales, []i18n.MessageDefinition{greeting}, shared, backend)
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]i18n.MessageKey, len(declared.Messages))
	for i, definition := range declared.Messages {
		keys[i] = definition.Key
	}
	if want := []i18n.MessageKey{"mail.greeting", "mail.subject", "ui.save"}; !slices.Equal(keys, want) {
		t.Fatal("messages", keys, "want", want)
	}
	if declared.Catalog["ms"]["ui.save"].Text != "Simpan" || declared.Catalog["en"]["mail.greeting"].Text != "Hello {{name}}" {
		t.Fatal("catalog", declared.Catalog)
	}
	s := settings()
	s.Features.Locales.Enabled = true
	s.Features.Locales.Locales = locales.Locales()
	app, err := application.New(s, quiet()).Features(func(application.Services) (application.FeatureDeclarations, error) { return declared, nil }).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stop(t, app)

	_, err = application.CatalogDeclarations(t.Context(), locales, nil, shared, fstest.MapFS{"en/more.json": {Data: []byte(`{"ui":{"save":"Keep"}}`)}})
	if !errors.Is(err, fault.Duplicate) || !strings.Contains(err.Error(), `"ui.save"`) || !strings.Contains(err.Error(), `"en"`) {
		t.Fatal("two texts of one key were accepted", err)
	}
	if _, err := application.CatalogDeclarations(t.Context(), locales, nil, nil); err == nil {
		t.Fatal("a missing tree was accepted")
	}
}
