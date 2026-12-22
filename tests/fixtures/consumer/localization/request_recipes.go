package localization

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/i18n"
	"github.com/weiloon1234/Foundry-Go/i18n/message"
)

// doc-example:begin request-locale-format
// Greet formats in the request's locale, or the catalog default without one.
func Greet(ctx context.Context, catalog *i18n.Catalog, name string) (string, error) {
	result, err := message.FormatRequest(ctx, catalog, WelcomeArgsMessage(), WelcomeArgs{Name: name})
	return result.Text, err
}

// ReadyLabel resolves a parameter-free catalog label in the same locale.
func ReadyLabel(ctx context.Context, catalog *i18n.Catalog) (string, error) {
	return catalog.RequestLabel(ctx, "enum.localization.status.ready")
}

// doc-example:end request-locale-format

// doc-example:begin stored-locale
// ForRecipient selects a stored locale for a job or mail: the supported locale
// or its nearest parent, else the catalog default.
func ForRecipient(ctx context.Context, catalog *i18n.Catalog, stored i18n.LocaleID) (context.Context, error) {
	locale, err := catalog.Resolve(string(stored), "")
	if err != nil {
		return nil, err
	}
	return i18n.WithLocale(ctx, catalog, locale)
}

// doc-example:end stored-locale
