package lockout

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Status identifies an allowed, locked or expired lockout decision.
type Status uint8

const (
	// StatusAllowed means no lock applies: an admitted attempt may verify, or a completion found no lock.
	StatusAllowed Status = iota + 1
	// StatusLocked means a lock is active, including one this failure started; RetryAfter says for how
	// long.
	StatusLocked
	// StatusExpired is reported on completion only: the attempt's window expired, was reset or was
	// replaced.
	StatusExpired
)

// Decision describes the authority's state after an operation. RetryAfter is
// relative to that operation. Triggered is true only for the failure that starts
// a lock; it can drive an in-process notification, never a durable delivery claim.
type Decision struct {
	// Status says whether the operation found the window allowed, locked or expired. The zero value is
	// invalid.
	Status Status
	// RetryAfter is the remaining time of a lock, in whole milliseconds up to Policy.LockFor, and zero when
	// not locked.
	RetryAfter time.Duration
	// Triggered is true only on the completion whose failure started the lock.
	Triggered bool
}

// Validate checks status and retry metadata against policy, returning fault.Internal
// for an invalid adapter decision.
func (d Decision) Validate(p Policy) error {
	if err := p.Validate(); err != nil {
		return err
	}
	switch d.Status {
	case StatusAllowed, StatusExpired:
		if d.RetryAfter == 0 && !d.Triggered {
			return nil
		}
	case StatusLocked:
		if d.RetryAfter > 0 && d.RetryAfter <= p.LockFor && d.RetryAfter%time.Millisecond == 0 {
			return nil
		}
	}
	return safeerror.NewFault(fault.Internal, "invalid lockout decision")
}

// Admission returns a snapshot only for an allowed attempt.
type Admission struct {
	// Decision is StatusAllowed or StatusLocked; admission never starts a lock.
	Decision Decision
	// Snapshot is passed to LockoutFinish for this attempt; it is zero when the attempt is locked.
	Snapshot Snapshot
}

// Validate checks that admission is either allowed with a valid snapshot or locked
// without one.
func (a Admission) Validate(p Policy) error {
	if err := a.Decision.Validate(p); err != nil {
		return err
	}
	if a.Decision.Triggered {
		return safeerror.NewFault(fault.Internal, "admission cannot start a lock")
	}
	if a.Decision.Status == StatusAllowed {
		return a.Snapshot.Validate()
	}
	if a.Decision.Status == StatusLocked && a.Snapshot == (Snapshot{}) {
		return nil
	}
	return safeerror.NewFault(fault.Internal, "invalid lockout admission")
}

// Outcome identifies whether an admitted credential attempt failed or succeeded.
type Outcome uint8

const (
	// Failed records a wrong credential, which counts toward the lock threshold.
	Failed Outcome = iota + 1
	// Succeeded records a correct credential; it clears the window only when no other attempt completed in
	// it since admission.
	Succeeded
)

// Validate accepts only Failed and Succeeded.
func (o Outcome) Validate() error {
	if o != Failed && o != Succeeded {
		return safeerror.NewFault(fault.Invalid, "invalid lockout attempt outcome")
	}
	return nil
}
