// Package blanktext decides which text shows nothing to a person. The table is
// fixed, so the server and a generated client agree whatever Unicode version
// the browser has.
package blanktext

import (
	"fmt"
	"strings"
	"unicode"
)

// invisible holds Unicode white space, the default-ignorable characters (such as
// zero-width spaces, direction marks, joiners and fillers) and the empty Braille
// pattern U+2800.
var invisible = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x0009, Hi: 0x000d, Stride: 1},
		{Lo: 0x0020, Hi: 0x0020, Stride: 1},
		{Lo: 0x0085, Hi: 0x0085, Stride: 1},
		{Lo: 0x00a0, Hi: 0x00a0, Stride: 1},
		{Lo: 0x00ad, Hi: 0x00ad, Stride: 1},
		{Lo: 0x034f, Hi: 0x034f, Stride: 1},
		{Lo: 0x061c, Hi: 0x061c, Stride: 1},
		{Lo: 0x115f, Hi: 0x1160, Stride: 1},
		{Lo: 0x1680, Hi: 0x1680, Stride: 1},
		{Lo: 0x17b4, Hi: 0x17b5, Stride: 1},
		{Lo: 0x180b, Hi: 0x180f, Stride: 1},
		{Lo: 0x2000, Hi: 0x200f, Stride: 1},
		{Lo: 0x2028, Hi: 0x202f, Stride: 1},
		{Lo: 0x205f, Hi: 0x206f, Stride: 1},
		{Lo: 0x2800, Hi: 0x2800, Stride: 1},
		{Lo: 0x3000, Hi: 0x3000, Stride: 1},
		{Lo: 0x3164, Hi: 0x3164, Stride: 1},
		{Lo: 0xfe00, Hi: 0xfe0f, Stride: 1},
		{Lo: 0xfeff, Hi: 0xfeff, Stride: 1},
		{Lo: 0xffa0, Hi: 0xffa0, Stride: 1},
		{Lo: 0xfff0, Hi: 0xfff8, Stride: 1},
	},
	R32: []unicode.Range32{
		{Lo: 0x1bca0, Hi: 0x1bca3, Stride: 1},
		{Lo: 0x1d173, Hi: 0x1d17a, Stride: 1},
		{Lo: 0xe0000, Hi: 0xe0fff, Stride: 1},
	},
	LatinOffset: 5,
}

// Invisible reports whether r alone shows nothing.
func Invisible(r rune) bool { return unicode.Is(invisible, r) }

// Is reports whether text is empty or holds invisible characters only. One
// visible character is enough for false, so joiners inside a word or an emoji
// never matter.
func Is(text string) bool {
	for _, r := range text {
		if !Invisible(r) {
			return false
		}
	}
	return true
}

// Pattern is the same decision as a JavaScript regular expression with the flag u.
func Pattern() string {
	var out strings.Builder
	out.WriteString("^[")
	for _, r := range invisible.R16 {
		fmt.Fprintf(&out, `\u{%x}-\u{%x}`, r.Lo, r.Hi)
	}
	for _, r := range invisible.R32 {
		fmt.Fprintf(&out, `\u{%x}-\u{%x}`, r.Lo, r.Hi)
	}
	out.WriteString("]*$")
	return out.String()
}
