package invalid

import (
	"foundry.test/consumer/models"
	"github.com/weiloon1234/Foundry-Go/database/orm"
	"github.com/weiloon1234/Foundry-Go/value"
)

func invalid() {
	_ = orm.SetNullable(models.Users.Email, value.Of("member@example.test"))
}
