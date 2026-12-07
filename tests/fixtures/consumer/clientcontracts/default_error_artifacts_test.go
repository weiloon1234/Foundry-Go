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
		{"client", "0f50f40e0d9ce50645a0d65f5c13255e0a1352d37e0940c7c50f5f5b6d6fed1b", "ef6de16fe7a7ddf8a89f836fb64d5119167fe927fd911c4430bb6fefe50e1ff7"},
		{"reporting", "ee9751184fca573e09e280db94ccb714e26f7f109c2cd09ed99a478987f2cb4c", "20f257055e421d890af62a523125e54059c94bae5f4c6ad8044513b627208ad1"},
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
