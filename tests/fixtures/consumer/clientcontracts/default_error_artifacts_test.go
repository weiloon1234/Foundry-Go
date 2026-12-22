package clientcontracts_test

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/typescript"
)

// Pins the single-file client of an application without error presentations.
func TestDefaultInlineClientBytes(t *testing.T) {
	for _, control := range []struct{ cohort, inline string }{
		{"client", "a64dd80bfd561e0b353c79d7a55d6c6a1d369a5c64e0e95454f97e01ced17ef0"},
		{"reporting", "e987b449c98ebf23ee265379c3395bb14bda6cd333373b859e44942621aa5307"},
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
