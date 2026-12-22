package data

import (
	"math"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Order selects ascending or descending score order for sorted-set reads.
type Order uint8

const (
	// Ascending reads the lowest score first, breaking ties by member bytes. It is the zero Order.
	Ascending Order = iota
	// Descending reads in the exact reverse of Ascending: the highest score first.
	Descending
)

// Validate returns fault.Invalid unless the order is Ascending or Descending.
func (o Order) Validate() error {
	if o != Ascending && o != Descending {
		return safeerror.NewFault(fault.Invalid, "invalid Redis sorted set order")
	}
	return nil
}

// Window selects at most Count members after skipping Offset, in Order.
// Count must be positive and within the collection's Limits.Entries.
type Window struct {
	// Offset is how many members to skip in Order, from 0 to MaxEntries. With a score range it skips matching
	// members.
	Offset int
	// Count is the most members returned. It must be from 1 to Limits.Entries; zero is refused.
	Count int
	// Order is the score direction of the read; the zero value is Ascending.
	Order Order
}

// First returns a window over the first count members in ascending score order.
func First(count int) Window { return Window{Count: count} }

// Last returns a window over the first count members in descending score order.
func Last(count int) Window { return Window{Count: count, Order: Descending} }

func (w Window) validate(l Limits) error {
	if err := w.Order.Validate(); err != nil {
		return err
	}
	if w.Offset < 0 || w.Offset > MaxEntries || w.Count < 1 || w.Count > l.Entries {
		return safeerror.NewFault(fault.Invalid, "Redis sorted set window exceeds its bound")
	}
	return nil
}

// ScoreRange bounds sorted-set scores, inclusive unless excluded. Use
// math.Inf for an open end. Negative and positive infinity select every score.
// NaN is invalid.
type ScoreRange struct {
	// Min is the lowest score selected, in either Order. Zero means score 0, not an open end; use math.Inf(-1)
	// for no lower bound.
	Min float64
	// Max is the highest score selected and must not be below Min. Zero means score 0, not an open end; use
	// math.Inf(1) for no upper bound.
	Max float64
	// ExcludeMin leaves out members whose score equals Min.
	ExcludeMin bool
	// ExcludeMax leaves out members whose score equals Max.
	ExcludeMax bool
}

// Between selects scores from min through max inclusive.
func Between(min, max float64) ScoreRange { return ScoreRange{Min: min, Max: max} }

// Validate returns fault.Invalid for NaN bounds or a minimum above the maximum.
func (r ScoreRange) Validate() error {
	if math.IsNaN(r.Min) || math.IsNaN(r.Max) || r.Min > r.Max {
		return safeerror.NewFault(fault.Invalid, "invalid Redis sorted set score range")
	}
	return nil
}

// ValidateScore rejects NaN, which Redis cannot order.
func ValidateScore(score float64) error {
	if math.IsNaN(score) {
		return safeerror.NewFault(fault.Invalid, "Redis sorted set score must be a number")
	}
	return nil
}

// End selects the head (Front) or tail (Back) of a list.
type End uint8

const (
	// Front is the head of a list, used by PushFront and PopFront. It is the zero End.
	Front End = iota
	// Back is the tail of a list, used by Push and PopBack.
	Back
)

// Validate returns fault.Invalid unless the end is Front or Back.
func (e End) Validate() error {
	if e != Front && e != Back {
		return safeerror.NewFault(fault.Invalid, "invalid Redis list end")
	}
	return nil
}

// ValidateIndexRange bounds list indices; negative values count from the tail.
func ValidateIndexRange(start, stop int64) error {
	if start < -MaxEntries || start > MaxEntries || stop < -MaxEntries || stop > MaxEntries {
		return safeerror.NewFault(fault.Invalid, "Redis list index range exceeds its bound")
	}
	return nil
}
