package blanktext

import (
	"testing"
	"unicode"
)

// The fixed table holds what Unicode calls white space or default ignorable,
// and the empty Braille pattern. Prepended marks, interlinear annotations and
// hieroglyph controls are format characters that show something.
func TestTableFollowsUnicode(t *testing.T) {
	t.Parallel()
	for r := rune(0); r <= unicode.MaxRune; r++ {
		ignorable := unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Cf, unicode.Variation_Selector) &&
			!unicode.Is(unicode.Prepended_Concatenation_Mark, r) && (r < 0xfff9 || r > 0xfffb) && (r < 0x13430 || r > 0x1345f)
		want := unicode.IsSpace(r) || ignorable || r == 0x2800
		if got := unicode.Is(invisible, r); got != want {
			t.Errorf("%U: invisible=%t, want %t", r, got, want)
		}
	}
}
