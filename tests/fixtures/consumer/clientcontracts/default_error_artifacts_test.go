package clientcontracts_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/typescript"
)

// The pre-presentation fixture uses the current renderer. Pinning the ownership
// document fixes the exact names and hashes of every split output.
func TestPrePresentationDefaultArtifacts(t *testing.T) {
	for _, control := range []struct{ cohort, inline, ownership string }{
		{"client", "28a593391c075307b44f1399236d30542c79d53c7d44fb9227e0d76579b33d25", "e4781dd8369b7e397127497d58a3297685869e93f5e3a2cdf26591efdfe99b6b"},
		{"reporting", "3e13b90d0d460b4eb2e63eb8e42b7e1233b0e584fe3c42dc616829ec590583d4", "0e8ebfb8a2eb761af697f0bdd1c69a45edb3dc3952a66ffd74a17bb63252ee36"},
	} {
		t.Run(control.cohort, func(t *testing.T) {
			source, surfaces := contractBaselineSource(t, control.cohort)
			inline, err := typescript.Render(source)
			if err != nil {
				t.Fatal(err)
			}
			if got := artifactHash(inline); got != control.inline {
				t.Fatalf("inline client changed: %s", got)
			}
			dir := t.TempDir()
			if _, err := typescript.Generate(t.Context(), source, typescript.Options{
				Dir: dir, Prefix: "contracts", Surfaces: surfaces, OpenAPI: openapi.Options{Title: "Consumer", APIVersion: "1"},
			}); err != nil {
				t.Fatal(err)
			}
			record := readArtifact(t, filepath.Join(dir, ".foundry-gen.json"))
			if got := artifactHash(record); got != control.ownership {
				t.Fatalf("ownership record changed: %s", got)
			}
			checkOwnershipHashes(t, dir, record)
			files, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			names := artifactNames(t, dir)
			for _, file := range files {
				// The publisher retains its advisory lock across publications.
				if file.Name() != ".foundry-generate.guard" && !slices.Contains(names, file.Name()) {
					t.Fatalf("unexpected unowned output %s", file.Name())
				}
			}
		})
	}
}
