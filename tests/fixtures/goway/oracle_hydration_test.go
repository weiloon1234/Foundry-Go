package goway_test

import (
	"fmt"
	"github.com/weiloon1234/Foundry-Go/tests/oracle"
)

func (g *goldenCapture) showHydrated(v any) {
	fmt.Fprintln(&g.output, oracleSnapshot([]any{oracle.ModelSnapshot(v)}))
}
func oracleSnapshot(v any) string { return oracle.Snapshot(v) }
