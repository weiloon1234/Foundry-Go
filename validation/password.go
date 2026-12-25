package validation

import (
	"github.com/weiloon1234/Foundry-Go/secret"
	"unicode"
	"unicode/utf8"
)

// PasswordOptions counts Unicode code points. Composition requirements are
// opt-in; no normalization, trimming, hashing or external breach request occurs.
type PasswordOptions struct {
	// MinLength is the fewest code points allowed; it must be at least 1.
	MinLength int
	// MaxLength is the most code points allowed; it must not be less than MinLength.
	MaxLength int
	// Letters requires at least one Unicode letter, in any script.
	Letters bool
	// MixedCase requires at least one uppercase and at least one lowercase letter.
	MixedCase bool
	// Numbers requires at least one Unicode number character, not only the digits 0 to 9.
	Numbers bool
	// Symbols requires at least one punctuation or symbol character; a space does not count.
	Symbols bool
}

// DefaultPasswordOptions returns password length bounds of 12 through 128.
func DefaultPasswordOptions() PasswordOptions { return PasswordOptions{MinLength: 12, MaxLength: 128} }

// Validate checks that password length bounds are positive and ordered.
func (o PasswordOptions) Validate() error {
	if o.MinLength < 1 || o.MaxLength < o.MinLength {
		return invalid("invalid password length bounds")
	}
	return nil
}

// Password creates a password rule using the supplied options.
func Password[S ~string](options PasswordOptions) Rule[S] {
	return passwordRule(options, func(v S) string { return string(v) })
}

// PasswordValue accepts redacted password input such as auth/password.Plaintext.
// The secret is inspected only during Check and never enters public metadata.
func PasswordValue[P interface{ Secret() secret.String }](options PasswordOptions) Rule[P] {
	return passwordRule(options, func(v P) string { return v.Secret().Reveal() })
}
func passwordRule[T any](options PasswordOptions, text func(T) string) Rule[T] {
	if err := options.Validate(); err != nil {
		return failed[T](err)
	}
	spec := Spec{ID: "foundry.password", Parameters: []Parameter{
		parameter("min", options.MinLength), parameter("max", options.MaxLength), parameter("letters", options.Letters), parameter("mixed_case", options.MixedCase), parameter("numbers", options.Numbers), parameter("symbols", options.Symbols),
	}}
	return valueRule(spec, true, func(s *execution, input T) (bool, error) {
		v := text(input)
		// A password is hashed, never stored as text, so NUL does not matter.
		if !boundedText(s, v) {
			return false, nil
		}
		count := utf8.RuneCountInString(v)
		if count < options.MinLength || count > options.MaxLength {
			return false, nil
		}
		var letter, upper, lower, number, symbol bool
		for _, r := range v {
			letter = letter || unicode.IsLetter(r)
			upper = upper || unicode.IsUpper(r)
			lower = lower || unicode.IsLower(r)
			number = number || unicode.IsNumber(r)
			symbol = symbol || unicode.IsPunct(r) || unicode.IsSymbol(r)
		}
		return (!options.Letters || letter) && (!options.MixedCase || upper && lower) && (!options.Numbers || number) && (!options.Symbols || symbol), nil
	})
}
