package clientcontracts_test

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/typescript"
)

// Pins the single-file client of an application without error presentations.
func TestDefaultInlineClientBytes(t *testing.T) {
	for _, control := range []struct{ cohort, inline string }{
		{"client", "a5ac873f0b94cade24171ad7d89280bece448d8234f2f27c5a43d95d18630ce9"},
		{"reporting", "070ac442bfd65cbc290e9b3defa71b7c1953a33b5600f7708b97e6d2b9f28dfd"},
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
