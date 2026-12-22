package querycore

import (
	"database/sql/driver"
)

// MutationAssignment is lowered SQL data. The public Assignment keeps the
// owner, while validation and compilation share this value across models.
type MutationAssignment struct {
	Field FieldRef
	AssignmentValue
}

// AssignmentValue is shared by model drafts and conflict literals. Keeping the
// captured value independent of M avoids re-instantiating its codec closure for
// every model/query scope while the public Assignment/Conflict retain ownership.
type AssignmentValue struct {
	// Bind encodes the value for SQL; an assignment without it is refused.
	Bind func() (driver.Value, error)
	// Value retains the unencoded input so its type can be checked without running a codec or clone.
	Value *InputState
	// CopyValue returns a fresh copy of the input; when nil, InputValue returns the retained value itself.
	CopyValue func() any
	// Seal encrypts an encrypted field's plaintext for its row before binding.
	Seal   Sealer
	stored bool
}

// AsStored keeps a value derived from an existing stored key out of the input
// mutator pipeline. A replacement assignment carries its own input state.
func (v AssignmentValue) AsStored() AssignmentValue {
	v.stored = true
	return v
}

func (v AssignmentValue) InputValue() any {
	if v.CopyValue != nil {
		return v.CopyValue()
	}
	return StoredInput(v.Value)
}

type MutationKind uint8

const (
	InsertModel MutationKind = iota
	UpdateModel
	DeleteModel
	SoftDeleteModel
	RestoreModel
	ForceDeleteModel
)

// Deletes reports the kinds deletion observers observe: delete, soft delete
// and force delete.
func (k MutationKind) Deletes() bool {
	return k == DeleteModel || k == SoftDeleteModel || k == ForceDeleteModel
}
