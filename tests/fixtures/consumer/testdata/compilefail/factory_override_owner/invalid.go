package invalid

import (
	"foundry.test/consumer/models"
	"foundry.test/consumer/tooling"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/testkit/factory"
)

func invalid() {
	records, _ := tooling.Records()
	_, _ = records.WithStates(factory.Override(orm.Set(models.Users.Email, "member@example.test")))
}
