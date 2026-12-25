package invalid

import (
	"foundry.test/consumer/jsonqueries"
	"github.com/weiloon1234/Foundry-Go/database/orm"
)

func invalid() { _ = orm.ContainsElement(jsonqueries.Documents.Tags, 3) }
