package clientcontracts_test

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/typescript"
)

// Pins the single-file client of an application without error presentations.
func TestDefaultInlineClientBytes(t *testing.T) {
	for _, control := range []struct{ cohort, inline string }{
		{"client", "262a9b5120be91d61594ea76304c6de8356bdb5c0ded4c6b278ac1dff66d3497"},
		{"reporting", "4e63b050a981886829c94dc20b114a575172ed075a828a70ebfcea0dbe9cc053"},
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
