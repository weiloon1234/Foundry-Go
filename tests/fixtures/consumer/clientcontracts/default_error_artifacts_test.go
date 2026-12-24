package clientcontracts_test

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/typescript"
)

// Pins the single-file client of an application without error presentations.
func TestDefaultInlineClientBytes(t *testing.T) {
	for _, control := range []struct{ cohort, inline string }{
		{"client", "1edffa93aa33a5b3866f2736bc4669f97ec25a1085d0e0d3727072ec2f89c509"},
		{"reporting", "e270fae9ace3e61ea2854d28a45ee138f1e60b7ad55800914fd144cfb728e1bc"},
	} {
		t.Run(control.cohort, func(t *testing.T) {
			source, _ := contractBaselineSource(t, control.cohort)
			inline, err := typescript.Render(source)
			if err != nil {
				t.Fatal(err)
			}
			if got := artifactHash(inline); got != control.inline {
				t.Fatalf("inline client changed: %s", got)
			}
		})
	}
}
