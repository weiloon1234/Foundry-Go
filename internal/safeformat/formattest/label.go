// Package formattest checks labels against Go's original Stringer dispatch.
package formattest

import (
	"fmt"
	"testing"
)

type originalLabel string

func (l originalLabel) String() string   { return string(l) }
func (l originalLabel) GoString() string { return string(l) }

// CheckLabel compares accepted verbs to a label with only String and GoString.
func CheckLabel(t testing.TB, value fmt.Stringer) {
	t.Helper()
	label := originalLabel(value.String())
	for _, format := range []string{
		"%s", "%v", "%q", "%x", "%X",
		"%#v", "%+v", "%#20.5v", "%-+20.5v", "%020.5s", "%-20.5s",
		"%#20.5q", "%+020.5q", "%-#20.5x", "% #020.5X",
	} {
		if want, got := fmt.Sprintf(format, label), fmt.Sprintf(format, value); got != want {
			t.Errorf("%T with %s changed its previous safe output, wanted %q", value, format, want)
		}
	}
	for _, format := range []string{"%d", "%t", "%08d", "%10.3f", "%+U"} {
		if fmt.Sprintf(format, value) != string(label) {
			t.Errorf("%T with %s did not render its safe label", value, format)
		}
	}
}
