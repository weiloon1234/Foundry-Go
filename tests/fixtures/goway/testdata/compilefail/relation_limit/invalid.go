package invalid

import (
	"foundry.test/goway/models/reads"
)

var _ = reads.MemberGroups.Limit(1)
