// Package sqloutcome interprets concrete database evidence from transaction results.
package sqloutcome

import (
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ConfirmedOuterCommit checks an outer transaction's result. A nil outer
// transaction result confirms commit. A savepoint release proves only that
// nested work returned successfully. For errors, incomplete inspection or any
// conflicting concrete database outcome prevents commit confirmation.
func ConfirmedOuterCommit(err error) bool {
	if err == nil {
		return true
	}
	committed := false
	complete := callback.ErrorWalk(err, func(current error) bool {
		failure, ok := safeerror.Concrete(current).(*database.Error)
		if !ok || failure == nil {
			return true
		}
		outcome := failure.Outcome()
		if failure.Code() == database.CommitUnknown || outcome != "" && outcome != database.Unspecified && outcome != database.Committed {
			committed = false
			return false
		}
		committed = committed || outcome == database.Committed
		return true
	})
	return complete && committed
}
