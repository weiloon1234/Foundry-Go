package goway_test

import (
	"github.com/weiloon1234/Foundry-Go/tests/oracle"
	"os"
	"testing"
)

var matchingOracle = oracle.NewReplayAt("goway", "../../oracle/testdata/stage8d-matching")

var frozenOracle = oracle.NewReplay("goway")

func TestMain(m *testing.M) { os.Exit(matchingOracle.Finish(frozenOracle.Main(m))) }
func oracleEqual(t *testing.T, site, current string) bool {
	t.Helper()
	return frozenOracle.Equal(t, site, current)
}
func oracleMatch(t *testing.T, site, current string) bool {
	t.Helper()
	return frozenOracle.Match(t, site, current)
}
