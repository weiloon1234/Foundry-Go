package clientcontracts_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/weiloon1234/Foundry-Go/openapi"
	"github.com/weiloon1234/Foundry-Go/typescript"
)

// Captured from the pre-presentation renderer. Pinning the ownership document
// fixes the exact name and hash of every split output as well as the record's bytes.
func TestPrePresentationDefaultArtifacts(t *testing.T) {
	for _, control := range []struct{ cohort, inline, ownership string }{
		{"client", "3194c083b110fc50bf3baf9469107339dca036a2264b1a54dc0a09163ed65352", "6680280ff13ae373175a69ea93da125230b5fa820c8b2a29ca893caea04e9912"},
		{"reporting", "7c06cbe7c9e314f5950cfb1cfcaa2be1e6900eeb7e49efe216954bfa3aab2e59", "7b6cb1453c873db481456bf7cf36b5404aa8596328d087ba4298ad5bbd2f3222"},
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
