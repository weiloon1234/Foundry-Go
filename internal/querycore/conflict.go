package querycore

import (
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"slices"

	"github.com/weiloon1234/Foundry-Go/fault"
)

// Conflict contains SQL policy data only; public facades retain model ownership.
type Conflict struct {
	// Keys are the index columns or expressions of ON CONFLICT. DO UPDATE needs them unless Named is set;
	// DO NOTHING also accepts none.
	Keys []ValueExpression
	// Constraint is the constraint name of ON CONFLICT ON CONSTRAINT, read only when Named is set.
	Constraint string
	// Named selects the constraint form; Keys and TargetCondition must then be empty.
	Named bool
	// Action is what a conflicting row does; the zero value is refused.
	Action ConflictAction
	// Updates are the DO UPDATE assignments: required for ConflictDoUpdate and refused for ConflictNothing.
	Updates []ConflictUpdate
	// Assigned says that Updates stay empty until the insert knows which columns its rows assign.
	Assigned bool
	// Condition limits DO UPDATE to stored rows matching these predicates on the model's table.
	Condition []Expression
	// RowCondition limits DO UPDATE with predicates over ConflictStoredTable and ConflictProposedTable.
	RowCondition []Expression
	// TargetCondition is the predicate of a partial unique index; it requires Keys.
	TargetCondition []Expression
}

type ConflictAction uint8

const (
	_ ConflictAction = iota
	ConflictNothing
	ConflictDoUpdate
)

type ConflictUpdate struct {
	// Field is the assigned column of the model's table; the primary key and a repeated column are refused.
	// Exactly one of Literal, Incoming, Null and Value supplies its value.
	Field FieldRef
	// Literal is a fixed value to bind, nil when another source is used.
	Literal *AssignmentValue
	// MutatedLiteral reports that Literal already holds the output of the field's Go mutator.
	MutatedLiteral bool
	// Incoming assigns the value proposed for insertion (EXCLUDED) in the same column.
	Incoming bool
	// Null assigns NULL; the column must be nullable.
	Null bool
	// Value is a calculation over the stored and proposed rows. A field with a Go mutator accepts only its own
	// proposed value here.
	Value ValueExpression
}

const ConflictStoredTable = "foundry_conflict_stored"

// WithUpdatedTimestamp copies the normalized proposed instant during DO UPDATE.
// Example: policy.WithUpdatedTimestamp("users", "updated_at").
func (p Conflict) WithUpdatedTimestamp(table, name string) Conflict {
	if p.Action != ConflictDoUpdate {
		return p
	}
	p.Updates = slices.Clone(p.Updates)
	update := ConflictUpdate{Field: FieldRef{Table: table, Column: name}, Incoming: true}
	i := slices.IndexFunc(p.Updates, func(u ConflictUpdate) bool { return u.Field.Column == name })
	if i < 0 {
		p.Updates = append(p.Updates, update)
	} else {
		p.Updates[i] = update
	}
	return p
}

// CheckReturned rejects an unconditional update suppressed by destination scopes.
// Example: policy.CheckReturned(query, 2, 1).
func (p Conflict) CheckReturned(q QueryCore, requested, returned int) error {
	if p.Action != ConflictDoUpdate || len(p.Condition) != 0 || len(p.RowCondition) != 0 || returned >= requested || len(q.visibilityPredicates()) == 0 {
		return nil
	}
	return safeerror.NewFault(fault.Conflict, "upsert conflicts with a row outside the model's visibility scopes")
}
