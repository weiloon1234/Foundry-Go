package http

import (
	"mime"
	stdhttp "net/http"
	"path"
	"slices"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// SPAConfig declares an unmatched-route fallback. Prefix and Exclude are
// absolute URL prefixes. Index is relative to Assets. Only explicit text/html
// navigation to extensionless missing paths falls back to Index. Existing files
// still use asset selection; Runtime can transform selected HTML documents.
// Declared API routes and native method errors take precedence.
type SPAConfig struct {
	// Prefix is "/" or a path without a trailing slash; the SPA covers it and
	// everything below it. A router holds one SPA per prefix.
	Prefix string
	// Index is the required entry file, which the asset hidden-path policy must
	// allow. It is looked up per request, so a missing file answers 404.
	Index AssetPath
	// Exclude lists up to 64 prefixes, written like Prefix and without duplicates,
	// that the SPA does not answer, such as API namespaces.
	Exclude []string
	// CacheControl applies to every file and redirect the SPA serves, not only to
	// Index; empty sends none. Documents changed by Runtime are sent no-store.
	CacheControl HeaderValue
	// Runtime injects public data into successful HTML documents. Zero disables it.
	Runtime SPARuntime
}

// DefaultSPAConfig returns a root mount with index.html and no-cache headers.
func DefaultSPAConfig() SPAConfig {
	return SPAConfig{Prefix: "/", Index: "index.html", CacheControl: "no-cache"}
}

// Validate checks the mount prefix, index, cache header and bounded unique exclusion
// prefixes, plus an enabled runtime descriptor.
func (c SPAConfig) Validate() error {
	if c.Runtime.state != nil {
		if err := c.Runtime.Validate(); err != nil {
			return err
		}
	}
	if _, err := assetPrefix(c.Prefix); err != nil {
		return err
	}
	if err := assetFilePath(c.Index); err != nil {
		return err
	}
	if err := c.CacheControl.Validate(); err != nil {
		return err
	}
	if len(c.Exclude) > 64 {
		return safeerror.NewFault(fault.Invalid, "SPA exclusions exceed limit")
	}
	seen := make(map[string]bool, len(c.Exclude))
	for _, prefix := range c.Exclude {
		if _, err := assetPrefix(prefix); err != nil {
			return err
		}
		if seen[prefix] {
			return safeerror.NewFault(fault.Duplicate, "duplicate SPA exclusion")
		}
		seen[prefix] = true
	}
	return nil
}
func (c SPAConfig) snapshot() SPAConfig { c.Exclude = slices.Clone(c.Exclude); return c }
func matchesAssetPrefix(location, prefix string) bool {
	return prefix == "" || prefix == "/" || location == prefix || strings.HasPrefix(location, prefix+"/")
}

// IsHTMLNavigation reports whether r is a GET/HEAD navigation to an
// extensionless asset name whose bounded Accept header permits text/html (q > 0).
// name is relative to the asset source, and may end with a directory slash.
func IsHTMLNavigation(r *stdhttp.Request, name string) bool {
	if r == nil || (r.Method != stdhttp.MethodGet && r.Method != stdhttp.MethodHead) {
		return false
	}
	values := r.Header.Values("Accept")
	if path.Ext(strings.TrimSuffix(name, "/")) != "" || len(values) > 32 {
		return false
	}
	total := 0
	for _, line := range values {
		if len(line) > 4096-total {
			return false
		}
		total += len(line)
	}
	count := 0
	eligible := false
	for _, line := range values {
		start := 0
		quoted := false
		escaped := false
		for i := 0; i <= len(line); i++ {
			if i < len(line) {
				c := line[i]
				if escaped {
					escaped = false
					continue
				}
				if quoted && c == '\\' {
					escaped = true
					continue
				}
				if c == '"' {
					quoted = !quoted
					continue
				}
				if c != ',' || quoted {
					continue
				}
			}
			if quoted || escaped {
				return false
			}
			count++
			if count > 32 {
				return false
			}
			media, params, err := mime.ParseMediaType(strings.TrimSpace(line[start:i]))
			start = i + 1
			if err != nil || media != "text/html" {
				continue
			}
			quality, exists := params["q"]
			if !exists || positiveHTMLQuality(quality) {
				eligible = true
			}
		}
	}
	return eligible
}
func positiveHTMLQuality(text string) bool {
	if text == "1" {
		return true
	}
	if text == "0" {
		return false
	}
	if len(text) < 2 || len(text) > 5 || text[1] != '.' || (text[0] != '0' && text[0] != '1') {
		return false
	}
	positive := text[0] == '1'
	for _, digit := range text[2:] {
		if digit < '0' || digit > '9' || text[0] == '1' && digit != '0' {
			return false
		}
		positive = positive || digit != '0'
	}
	return positive
}
