package application_test

import (
	"errors"
	"strings"
	"testing"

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
