//go:build !race

package consumer_test

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/testkit"
)

func TestInvalidPublicContractsFailCompilation(t *testing.T) {
	testkit.TrackExternalInputs(t)
	t.Parallel()
	checkCompilerCases(t, compilerCases(), runCompilerBatches)
}
