// Package sqloutcome interprets concrete database evidence from transaction results.
package sqloutcome

import (
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ConfirmedOuterCommit checks an outer transaction's result. A nil outer
// transaction result confirms commit. A savepoint release proves only that
// nested work returned successfully. For errors, incomplete inspection or any
// conflicting concrete database outcome prevents commit confirmation. NoCommit
// among the causes of a Committed failure is no conflict: it is the transaction
// of an after-commit callback that never began.
func ConfirmedOuterCommit(err error) bool {
	if err == nil {
		return true
	}
	committed, conflict, complete := false, false, false
	below := -1 // The depth of the Committed failure whose causes are visited.
	inspection := callback.Isolated("inspect commit outcome", func() error {
		complete = errorgraph.WalkWithLeaf(err, func(current error, _ bool, depth int) bool {
			if depth <= below {
				below = -1
			}
			failure, ok := safeerror.Concrete(current).(*database.Error)
			if !ok || failure == nil {
				return true
			}
			switch outcome := failure.Outcome(); {
			case failure.Code() == database.CommitUnknown:
				conflict = true
			case outcome == database.Committed:
				committed = true
				if below < 0 {
					below = depth
				}
			case outcome == database.NoCommit && below >= 0, outcome == "", outcome == database.Unspecified:
			default:
				conflict = true
			}
			return !conflict
		})
		return nil
	})
	return inspection == nil && complete && committed && !conflict
}
