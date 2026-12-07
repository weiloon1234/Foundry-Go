// Package safeformat preserves standard string formatting for safe labels.
package safeformat

import (
	"fmt"
	"io"
)

// Label formats safe text as a Stringer and GoStringer would. Verbs that do
// not accept strings receive the plain label instead of inspecting the value.
func Label(state fmt.State, verb rune, label string) {
	switch verb {
	case 's', 'v':
		_, _ = fmt.Fprintf(state, fmt.FormatString(state, 's'), label)
	case 'q', 'x', 'X':
		_, _ = fmt.Fprintf(state, fmt.FormatString(state, verb), label)
	default:
		_, _ = io.WriteString(state, label)
	}
}
