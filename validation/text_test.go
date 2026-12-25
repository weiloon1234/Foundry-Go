package validation_test

import (
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/email"
	"github.com/weiloon1234/Foundry-Go/validation"
	"github.com/weiloon1234/Foundry-Go/value"
)

func acceptsText(t *testing.T, rule validation.Rule[string], input string) bool {
	t.Helper()
	err := validation.Check(rule, t.Context(), input, validation.DefaultLimits())
	if err != nil {
		rejection(t, err)
	}
	return err == nil
}

// PostgreSQL text cannot hold NUL, so a rule that accepts it only moves the
// failure into the database codec, where it is a server fault.
func TestTextRulesRefuseNUL(t *testing.T) {
	t.Parallel()
	for name, rule := range map[string]validation.Rule[string]{
		"non blank":   validation.NonBlank[string](),
		"non empty":   validation.NonEmpty[string](),
		"min length":  validation.MinLength[string](1),
		"max length":  validation.MaxLength[string](80),
		"max bytes":   validation.MaxBytes[string](80),
		"matches":     validation.Matches[string](`^a`),
		"not matches": validation.NotMatches[string](`^b`),
		"prefix":      validation.StartsWith("a"),
		"exclusion":   validation.NotOneOf("other"),
	} {
		if !acceptsText(t, rule, "ab") || acceptsText(t, rule, "a\x00b") {
			t.Errorf("%s: a NUL character must be the only difference", name)
		}
	}
	// A password is hashed, not stored as text.
	if !acceptsText(t, validation.Password[string](validation.PasswordOptions{MinLength: 1, MaxLength: 80}), "a\x00b") {
		t.Error("a password with NUL was accepted before and hashes correctly")
	}
}

func TestBlankTextShowsNothing(t *testing.T) {
	t.Parallel()
	required := func(input string) bool {
		return validation.Check(validation.Required[string](), t.Context(), value.Set(input), validation.DefaultLimits()) == nil
	}
	for _, blank := range []string{"", " \t", "\u3000", "\u200b", "\u200e", "\ufeff", "\u2060", "\u00ad", "\u115f", "\u3164", "\u2800", "\u202e", "\ufe0f", "\U000e0020", " \u200b \u200d"} {
		if acceptsText(t, validation.NonBlank[string](), blank) || acceptsText(t, validation.NonEmpty[string](), blank) || required(blank) {
			t.Errorf("%+q shows nothing but passed", blank)
		}
	}
	for name, text := range map[string]string{
		"letter between marks":  "\u200ea\u200b",
		"family emoji (joiner)": "\U0001f468\u200d\U0001f469\u200d\U0001f467",
		"emoji presentation":    "\u2764\ufe0f",
		"flag of tags":          "\U0001f3f4\U000e0067\U000e0062\U000e007f",
		"Persian non-joiner":    "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645",
		"Hindi joiner":          "\u0915\u094d\u200d\u0937",
		"Hangul":                "\ud55c\uae00",
		"punctuation":           "-",
	} {
		if !acceptsText(t, validation.NonBlank[string](), text) || !acceptsText(t, validation.NonEmpty[string](), text) || !required(text) {
			t.Errorf("%s: visible text was refused", name)
		}
	}
	// Empty promises at most white space to its caller, so invisible characters
	// still fail it.
	if !acceptsText(t, validation.Empty[string](), " ") || acceptsText(t, validation.Empty[string](), "\u200b") {
		t.Error("Empty accepts something else than white space")
	}
}

// The rule accepts more than the mailers can send to, so a field for mail checks both.
func TestEmailAcceptsAtLeastWhatTheMailerCanSendTo(t *testing.T) {
	t.Parallel()
	for address, accepted := range map[string]bool{
		"member@example.test": true, "user@localhost": true, "user@[127.0.0.1]": true, "o'brien+tag@example.test": true, "user@xn--fsqu00a.xn--g6w251d": true,
		// Correct addresses that only other mailers can send to.
		"\uff4dember@example.test": true, "john@\u4f8b\u3048.jp": true, `"jo hn"@example.test`: true, strings.Repeat("l", 65) + "@example.test": true,
		"\u200bmember@example.test": false, "\u200emember@example.test": false, "\u202amember@example.test": false, "member@example.test\u200b": false, "member@example.test\ufeff": false,
		"member@exam\u200bple.test": false, "mem\u00adber@example.test": false, "\"jo\u00a0hn\"@example.test": false,
		"a@b@example.test": false, ".a@example.test": false, "a..b@example.test": false, "@example.test": false, "a@": false, "a\x00@example.test": false,
		"Member <member@example.test>": false, "<member@example.test>": false, " member@example.test": false,
	} {
		_, err := email.NewAddress(address, "")
		if got := acceptsText(t, validation.Email[string](), address); got != accepted || err == nil && !got {
			t.Errorf("%+q: rule accepts=%t, want %t; mailer accepts=%t", address, got, accepted, err == nil)
		}
	}
}
