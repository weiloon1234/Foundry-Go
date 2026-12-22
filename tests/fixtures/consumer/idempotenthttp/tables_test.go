package idempotenthttp

import (
	"testing"

	"github.com/weiloon1234/Foundry-Go/database/orm"
)

func TestORMDeclarationsAreValid(t *testing.T) {
	if err := orm.Check(Tables()...); err != nil {
		t.Fatal(err)
	}
}
