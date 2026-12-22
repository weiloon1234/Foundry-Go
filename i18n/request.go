package i18n

import "context"

// RequestLabel resolves a parameter-free message in the request's locale,
// RequestLocale, or in the catalog's default locale when the context carries
// none. Templates, fallback and refusals are those of Label.
// Example: title, err := catalog.RequestLabel(ctx, "enum.order.status.paid")
func (c *Catalog) RequestLabel(ctx context.Context, key MessageKey) (string, error) {
	locale, ok := RequestLocale(ctx)
	if !ok {
		set, err := c.Snapshot(ctx)
		if err != nil {
			return "", err
		}
		locale = set.Default()
	}
	return c.Label(ctx, locale, key)
}
