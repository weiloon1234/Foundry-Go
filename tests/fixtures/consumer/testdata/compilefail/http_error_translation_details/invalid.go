package invalid

import (
	"foundry.test/consumer/clientcontracts"
	"github.com/weiloon1234/Foundry-Go/database"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
)

// A detailed declaration needs a payload, so it cannot answer a translation.
var _ = foundryhttp.AnswerWith(clientcontracts.MemberExists, database.UniqueViolation)
