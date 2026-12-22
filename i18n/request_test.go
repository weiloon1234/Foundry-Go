package i18n

import (
	"context"
	"errors"
	"testing"
)

func TestRequestLabelUsesTheRequestLocaleElseTheDefault(t *testing.T) {
	set, err := NewLocaleSet("en", "en", "ms", "ms-MY")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := NewCatalog(t.Context(), set, CatalogOptions{}, []MessageDefinition{{Key: "greeting"}, {Key: "only"}}, map[LocaleID]map[MessageKey]Template{
		"en": {"greeting": {Text: "Hello"}, "only": {Text: "English"}},
		"ms": {"greeting": {Text: "Helo"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	in := func(locale LocaleID) context.Context {
		ctx, err := WithLocale(t.Context(), catalog, locale)
		if err != nil {
			t.Fatal(err)
		}
		return ctx
	}
	for _, tc := range []struct {
		ctx  context.Context
		key  MessageKey
		want string
	}{
		{t.Context(), "greeting", "Hello"},
		{in("ms"), "greeting", "Helo"},
		{in("ms-MY"), "greeting", "Helo"},
		{in("ms"), "only", "English"},
	} {
		if got, err := catalog.RequestLabel(tc.ctx, tc.key); err != nil || got != tc.want {
			t.Error(tc.key, got, err)
		}
	}
	// A locale selected against another catalogue is refused, as by Label.
	other, err := NewLocaleSet("fr", "fr")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := WithLocale(t.Context(), other, "fr")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.RequestLabel(foreign, "greeting"); err == nil {
		t.Error("unsupported request locale accepted")
	}
	if _, err := catalog.RequestLabel(t.Context(), "undeclared"); err == nil {
		t.Error("undeclared key accepted")
	}
	if _, err := catalog.RequestLabel(nil, "greeting"); err == nil {
		t.Error("nil context accepted")
	}
	if _, err := (*Catalog)(nil).RequestLabel(t.Context(), "greeting"); err == nil {
		t.Error("nil catalog accepted")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := catalog.RequestLabel(cancelled, "greeting"); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}
