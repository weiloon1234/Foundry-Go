package http

import (
	"github.com/weiloon1234/Foundry-Go/database"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Diagnostic-only causes remain available to callers through errors.Is/As,
// but cannot supply transport classifications that their owner discarded before.
func walkTransportErrors(err error, visit func(error) bool) bool {
	return errorgraph.WalkPruned(err, visit, safeerror.IsDiagnostic)
}

func transportErrorAs[T error](err error) (value T, found, complete bool) {
	complete = walkTransportErrors(err, func(current error) bool {
		value, found = errorgraph.AsShallow[T](current)
		return !found
	})
	return value, found, complete
}

// databaseUnavailable reports whether err is a database outage that the caller
// may answer as a temporary failure: the failed operation wrote nothing, because
// it reports NoCommit or RolledBack or because the request only reads.
// One committed or uncertain outcome anywhere in err keeps the failure internal,
// as does a statement beside it that may have written something.
func databaseUnavailable(err error, reads bool) bool {
	unavailable, uncertain := false, false
	complete := walkTransportErrors(err, func(current error) bool {
		failure, ok := errorgraph.AsShallow[*database.Error](current)
		if !ok || failure == nil {
			return true
		}
		switch failure.Outcome() {
		case database.Committed, database.Unknown:
			uncertain = true
		case database.NoCommit, database.RolledBack:
			unavailable = unavailable || failure.Code() == database.Unavailable
		default:
			unavailable = unavailable || reads && failure.Code() == database.Unavailable
		}
		return !uncertain
	})
	return complete && unavailable && !uncertain && (reads || nothingWritten(err))
}

// nothingWritten reports that every database failure in err belongs to work that
// was not committed. The causes of such a failure were undone with it; a statement
// that the callback of a transaction ran on the pool looks the same here. Any other
// failure may be a statement outside a transaction that ran although it failed.
func nothingWritten(err error) bool {
	// Only the failure itself is a proof: an error that answers As for one can hide another.
	undone := func(current error) bool {
		failure, ok := safeerror.Concrete(current).(*database.Error)
		return ok && failure != nil && (failure.Outcome() == database.NoCommit || failure.Outcome() == database.RolledBack)
	}
	written := false
	complete := errorgraph.WalkPruned(err, func(current error) bool {
		failure, ok := errorgraph.AsShallow[*database.Error](current)
		written = ok && failure != nil && !undone(current)
		return !written
	}, func(current error) bool { return undone(current) || safeerror.IsDiagnostic(current) })
	return complete && !written
}

func transportErrorIs(err, target error) bool {
	matched := false
	complete := walkTransportErrors(err, func(current error) bool {
		matched = errorgraph.Matches(current, target)
		return !matched
	})
	return complete && matched
}
