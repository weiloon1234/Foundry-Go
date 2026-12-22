// Package record supplies typed audit snapshots and model registration
// contracts below audit storage. Capturing a record performs no database I/O.
package record

import (
	"strings"
	"unicode"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Disclosure controls one model field's audit representation.
// Automatic includes ordinary fields and redacts sensitive codecs or conventional
// sensitive names.
// Exclude omits the entire field; Redact retains change flags without its value.
// Ignore omits the field and opts out of automatic update records when only
// ignored fields and the managed updated_at are touched. Exclude keeps that evidence.
// There is deliberately no option to override sensitive-value/name protection.
type Disclosure uint8

const (
	// Automatic, the zero value, stores the field's values but redacts them when its
	// codec is sensitive or SensitiveName matches the column.
	Automatic Disclosure = iota
	// Exclude leaves the field out of the record; an update that assigns or changes
	// it still writes a record.
	Exclude
	// Redact keeps the field with its assigned and changed flags but stores no
	// value, so reading a value returns fault.Missing.
	Redact
	// Ignore omits the field from audit records and, when an update touches only ignored fields and the managed updated_at, skips the automatic update record.
	Ignore
)

// Validate reports fault.Invalid for an unknown disclosure mode.
func (d Disclosure) Validate() error {
	if d > Ignore {
		return safeerror.NewFault(fault.Invalid, "invalid audit field disclosure")
	}
	return nil
}

func (d Disclosure) omits() bool { return d == Exclude || d == Ignore }

// Redaction identifies the sensitive-name policy recorded with stored audit data.
// Capture and restore support only CurrentRedaction.
type Redaction uint8

const (
	// RedactionV2 splits letter/digit boundaries, ignores digit
	// suffixes and simple plurals, recognizes joined names such as accesstoken,
	// and covers passphrase, OTP, PIN, CVV/CVC, SSN, card number, cookie, session
	// and recovery-code conventions.
	RedactionV2 Redaction = 2
	// CurrentRedaction is the policy applied to newly captured audit data.
	CurrentRedaction = RedactionV2
)

// Validate reports fault.Invalid for an unknown redaction policy version.
func (r Redaction) Validate() error {
	if r != CurrentRedaction {
		return safeerror.NewFault(fault.Invalid, "unknown audit redaction policy")
	}
	return nil
}

// SensitiveName is the current shared rule for stored columns and nested JSON
// keys. Explicit exclusions are still required for secrets whose names do not
// identify their meaning.
func SensitiveName(name string) bool { return CurrentRedaction.Sensitive(name) }

// Sensitive applies this policy version's naming rule. Unknown versions treat
// every name as sensitive rather than disclosing data under a guessed rule.
func (r Redaction) Sensitive(name string) bool {
	switch r {
	case RedactionV2:
		return sensitiveV2(name)
	default:
		return true
	}
}

// sensitiveWords are complete words recognized by RedactionV2 after singular
// normalization. Short abbreviations only match as whole words.
var sensitiveWords = map[string]struct{}{
	"password": {}, "passwd": {}, "passphrase": {}, "secret": {}, "token": {}, "credential": {},
	"authorization": {}, "apikey": {}, "privatekey": {}, "otp": {}, "pin": {}, "cvv": {}, "cvc": {},
	"ssn": {}, "cardnumber": {}, "cookie": {}, "session": {}, "recoverycode": {},
}

// sensitiveSuffixes also match joined lowercase names such as accesstoken or
// userpassword. Only long, unambiguous words participate.
var sensitiveSuffixes = []string{"password", "passwd", "passphrase", "secret", "token", "credential",
	"authorization", "apikey", "privatekey", "cardnumber", "recoverycode"}

// sensitivePairs are two-word conventions such as api_key or recovery-codes.
var sensitivePairs = map[[2]string]struct{}{
	{"api", "key"}: {}, {"private", "key"}: {}, {"card", "number"}: {}, {"recovery", "code"}: {},
}

func sensitiveV2(name string) bool {
	words := nameWords(name)
	for i, word := range words {
		for _, candidate := range singulars(word) {
			if _, ok := sensitiveWords[candidate]; ok {
				return true
			}
			for _, suffix := range sensitiveSuffixes {
				if strings.HasSuffix(candidate, suffix) {
					return true
				}
			}
			if i+1 < len(words) {
				for _, next := range singulars(words[i+1]) {
					if _, ok := sensitivePairs[[2]string{candidate, next}]; ok {
						return true
					}
				}
			}
		}
	}
	return false
}

// nameWords splits snake, kebab, dotted and camel-case names, including acronym
// and letter/digit boundaries. Digit runs are dropped so token2 matches token.
func nameWords(name string) []string {
	runes := []rune(name)
	words := make([]string, 0, 4)
	var current strings.Builder
	flush := func() {
		if current.Len() > 0 {
			words = append(words, current.String())
			current.Reset()
		}
	}
	for i, r := range runes {
		switch {
		case unicode.IsDigit(r):
			flush()
			continue
		case !unicode.IsLetter(r):
			flush()
			continue
		}
		if unicode.IsUpper(r) && i > 0 && (unicode.IsLower(runes[i-1]) ||
			(i+1 < len(runes) && unicode.IsUpper(runes[i-1]) && unicode.IsLower(runes[i+1]) && !pluralSuffix(runes, i+1))) {
			flush()
		}
		current.WriteRune(unicode.ToLower(r))
	}
	flush()
	return words
}

// pluralSuffix reports a lone lowercase "s" ending an acronym, as in PINs or
// IDs, which belongs to the acronym instead of starting a new word.
func pluralSuffix(runes []rune, at int) bool {
	return runes[at] == 's' && (at+1 == len(runes) || !unicode.IsLower(runes[at+1]))
}

// singulars returns a word with simple English plural endings removed. It is a
// conservative matching aid, not a grammar: tokens → token, cookies → cookie.
func singulars(word string) []string {
	result := []string{word}
	if len(word) > 3 && strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss") {
		result = append(result, word[:len(word)-1])
		if len(word) > 4 && strings.HasSuffix(word, "es") {
			result = append(result, word[:len(word)-2])
		}
	}
	return result
}
