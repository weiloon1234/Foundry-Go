package identifier

import "unicode"

// JavaScript reports whether a name fits the generated SDK's identifier grammar.
func JavaScript(name string) bool {
	for index, r := range name {
		if r == '$' || r == '_' {
			continue
		}
		if unicode.In(r, unicode.Pattern_Syntax, unicode.Pattern_White_Space) {
			return false
		}
		if unicode.IsLetter(r) || unicode.In(r, unicode.Nl, unicode.Other_ID_Start) {
			continue
		}
		if index == 0 || !(unicode.In(r, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc, unicode.Other_ID_Continue) || r == '\u200c' || r == '\u200d') {
			return false
		}
	}
	return name != ""
}
