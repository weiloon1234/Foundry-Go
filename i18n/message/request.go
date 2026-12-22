package message

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/i18n"
)

// FormatRequest formats m in the request's locale, i18n.RequestLocale, or in the
// catalog's default locale when the context carries none. Argument typing,
// fallback and refusals are those of Message.Format. The text is plain and is
// not escaped.
// Example: result, err := message.FormatRequest(ctx, catalog, WelcomeArgsMessage(), WelcomeArgs{Name: "Ada"})
func FormatRequest[A any](ctx context.Context, catalog *i18n.Catalog, m Message[A], args A) (i18n.Result, error) {
	locale, ok := i18n.RequestLocale(ctx)
	if !ok {
		set, err := catalog.Snapshot(ctx)
		if err != nil {
			return i18n.Result{}, err
		}
		locale = set.Default()
	}
	return m.Format(ctx, catalog, locale, args)
}
