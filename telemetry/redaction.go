package telemetry

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/http"
)

func validIdentity(text string) bool {
	if len(text) == 0 || len(text) > maxIdentityBytes || strings.Contains(text, "..") {
		return false
	}
	for i, c := range []byte(text) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if i > 0 && (c == '.' || c == '_' || c == '-') {
			continue
		}
		return false
	}
	return true
}

func validDigest(text string) bool {
	if len(text) != sha256.Size*2 {
		return false
	}
	for _, c := range text {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func fingerprint(issue observedIssue) Fingerprint {
	return Fingerprint(digest(string(issue.Source) + "|" + issue.Code + "|" + string(issue.Route) + "|" + string(issue.Release)))
}

// failureName names a failure by type and code, never by text, such as "*database.Error unavailable". It is
// empty without a type. An issue is grouped by it, so failures with different causes get different names.
func failureName(d fault.Diagnostic) string {
	if len(d.Types) == 0 {
		return ""
	}
	name := d.Types[len(d.Types)-1]
	if i := slices.IndexFunc(d.Types, func(text string) bool { return !wrapsOnly(text) }); i >= 0 {
		name = d.Types[i]
	}
	if i := slices.IndexFunc(d.Attributes, func(a fault.Attribute) bool { return a.Key == "database_code" }); i >= 0 {
		name += " " + d.Attributes[i].Value
	} else if len(d.Faults) > 0 {
		name += " " + string(d.Faults[0].Code)
	}
	return safeIdentifier(name, maxIdentityBytes)
}

// wrapsOnly reports an error type that says nothing about the cause: it adds context around another error, or
// any failure can have it.
func wrapsOnly(errorType string) bool {
	switch errorType {
	case "*fmt.wrapError", "*fmt.wrapErrors", "*errors.joinError", "*errors.errorString", "*fault.Error",
		"*http.responseError", "*http.declaredResponseError", "*http.DetailedError", "http.untranslatedError",
		"*jobs.permanentError", "*jobs.payloadError", "*lifecore.failure", "*jsoncodec.callbackFailure", "*jsoncodec.streamFailure",
		"*websocket.notPublished", "pubsub.handlerFailure", "pubsub.keyFailure":
		return true
	}
	return strings.HasPrefix(errorType, "*safeerror.")
}

func safeIdentifier(text string, limit int) string {
	// Bound work before inspecting text even for directly supplied reports.
	text = text[:min(len(text), limit)]
	return strings.Clone(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, text))
}

// environmentFile reports whether the lowercased path names a dotenv file such as
// /.env, /app/.env.local or /prod.env. ".env" counts when it starts a segment or
// no letter a-z follows it, so /users/jane.envoy is not one.
func environmentFile(path string) bool {
	for start := 0; ; {
		found := strings.Index(path[start:], ".env")
		if found < 0 {
			return false
		}
		found += start
		start = found + len(".env")
		if found == 0 || path[found-1] == '/' || start == len(path) || path[start] < 'a' || path[start] > 'z' {
			return true
		}
	}
}

func classifySecurityPath(raw string) (string, bool) {
	// The HTTP owner already bounds this input. Keep direct callers bounded too.
	raw = raw[:min(len(raw), http.MaxSecurityPathBytes)]
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return "malformed_path", true
	}
	lower := strings.ToLower(decoded)
	switch {
	case environmentFile(lower):
		return "environment_probe", true
	case strings.Contains(lower, "/.git"):
		return "repository_probe", true
	case strings.Contains(lower, "../") || strings.Contains(lower, "..\\"):
		return "traversal_probe", true
	case strings.Contains(lower, "wp-admin") || strings.Contains(lower, "wp-login") || strings.Contains(lower, "phpmyadmin"):
		return "platform_probe", true
	}
	return "", false
}
