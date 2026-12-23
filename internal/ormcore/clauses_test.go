package ormcore

import (
	"errors"
	"strings"
	"testing"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/querycore"
)

func TestClausesRefuseAnOversizedListAtOnce(t *testing.T) {
	const count = querycore.MaxExpressionNodes + 1
	for name, source := range map[string]Source{
		"group by": GroupBy(Source{}, make([]Expression, count)),
		"having":   Having(Source{}, make([]Predicate, count)),
		"order by": OrderBy(Source{}, make([]Order, count)),
		"distinct": Distinct(Source{}, querycore.DistinctOn, make([]Expression, count)),
	} {
		if !errors.Is(source.Err, fault.Invalid) || strings.Contains(source.Err.Error(), "\n") {
			t.Fatal(name, "checked the entries of a list that is too long")
		}
	}
}
