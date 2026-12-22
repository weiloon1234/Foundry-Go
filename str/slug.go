// Package str provides rune-safe string helpers: slugs, limits, masks,
// English inflection and human-readable file sizes. Functions are pure, never
// modify their input and are safe for concurrent use.
package str

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Slug returns a lowercase URL slug separated by "-". Latin and Greek letters
// lose their diacritics ("Crème Brûlée" becomes "creme-brulee"), and Latin
// letters such as "ß", "æ" and "ø" fold to ASCII. Letters from other scripts are
// kept lowercase, in composed form (NFC), with the vowel signs and voicing marks
// that belong to them; optional accents and vowel points are removed. A
// compatibility character such as "ﬁ" or "™" counts as the characters it stands
// for. Whitespace, "-" and "_" separate words, and other punctuation and symbols
// are removed ("Don't stop!" becomes "dont-stop"). The result can be empty;
// validate it where one is required.
func Slug(text string) string {
	plain := isASCII(text)
	if !plain {
		text = decompose(text)
	}
	var builder strings.Builder
	builder.Grow(len(text))
	pending := false
	separate := func() {
		if pending && builder.Len() > 0 {
			builder.WriteByte('-')
		}
		pending = false
	}
	// base is the letter or digit that a following combining mark belongs to,
	// or zero where marks are removed.
	var base rune
	for _, r := range text {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		switch {
		case 'a' <= r && r <= 'z' || '0' <= r && r <= '9':
			separate()
			builder.WriteRune(r)
			base = 0
		case unicode.IsSpace(r) || r == '-' || r == '_':
			pending = true
			base = 0
		case unicode.In(r, unicode.Mn, unicode.Mc):
			if base != 0 && keepsMark(base, r) {
				builder.WriteRune(r)
			}
		case unicode.Is(unicode.Cf, r):
			// Joiners and other format characters are removed without ending
			// the letter that a later mark belongs to.
		case r < utf8.RuneSelf:
			// ASCII punctuation is removed.
			base = 0
		default:
			if ascii := folded(r); ascii != "" {
				separate()
				builder.WriteString(ascii)
				base = 0
			} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
				separate()
				base = unicode.ToLower(r)
				builder.WriteRune(base)
				if unicode.In(base, unicode.Latin, unicode.Greek) {
					base = 0
				}
			} else {
				base = 0
			}
		}
	}
	if plain {
		return builder.String()
	}
	return norm.NFC.String(builder.String())
}

// decompose applies compatibility decomposition to all of text except the Thai
// and Lao "am" vowels, whose parts composition does not join again.
func decompose(text string) string {
	var builder strings.Builder
	for {
		index := strings.IndexFunc(text, func(r rune) bool { return r == '\u0e33' || r == '\u0eb3' })
		if index < 0 {
			break
		}
		_, size := utf8.DecodeRuneInString(text[index:])
		builder.WriteString(norm.NFKD.String(text[:index]))
		builder.WriteString(text[index : index+size])
		text = text[index+size:]
	}
	builder.WriteString(norm.NFKD.String(text))
	return builder.String()
}

// optionalMarks are the accents, stress marks and vowel points that a word is
// also written without.
var optionalMarks = &unicode.RangeTable{R16: []unicode.Range16{
	{Lo: 0x0300, Hi: 0x036f, Stride: 1}, // accents and stress marks
	{Lo: 0x0591, Hi: 0x05c7, Stride: 1}, // Hebrew points and cantillation
	{Lo: 0x0610, Hi: 0x061a, Stride: 1}, // Arabic signs
	{Lo: 0x064b, Hi: 0x065f, Stride: 1}, // Arabic vowel points, hamza and maddah
	{Lo: 0x0670, Hi: 0x0670, Stride: 1}, // Arabic superscript alef
	{Lo: 0x06d6, Hi: 0x06ed, Stride: 1}, // Quranic annotation
	{Lo: 0x0730, Hi: 0x074a, Stride: 1}, // Syriac points
	{Lo: 0x0897, Hi: 0x089f, Stride: 1}, // extended Arabic marks
	{Lo: 0x08ca, Hi: 0x08ff, Stride: 1},
}}

// keepsMark reports whether mark is written after base, a letter of a script
// other than Latin and Greek. An optional mark is part of the letter only when
// both form one character. Variation selectors only choose a glyph.
func keepsMark(base, mark rune) bool {
	if unicode.Is(unicode.Variation_Selector, mark) {
		return false
	}
	return !unicode.Is(optionalMarks, mark) || utf8.RuneCountInString(norm.NFC.String(string([]rune{base, mark}))) == 1
}

// folded maps Latin letters that do not decompose to ASCII.
func folded(r rune) string {
	switch r {
	case 'ß':
		return "ss"
	case 'æ', 'Æ':
		return "ae"
	case 'œ', 'Œ':
		return "oe"
	case 'ø', 'Ø':
		return "o"
	case 'đ', 'Đ', 'ð', 'Ð':
		return "d"
	case 'ł', 'Ł':
		return "l"
	case 'þ', 'Þ':
		return "th"
	case 'ı':
		return "i"
	}
	return ""
}

func isASCII(text string) bool {
	for i := range len(text) {
		if text[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
