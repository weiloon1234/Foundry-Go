package invalid

import (
	f "foundry.test/consumer/clientcontracts"
	h "github.com/weiloon1234/Foundry-Go/http"
)

var _ = h.MapFailures(f.MemberExists, h.Conflict)
