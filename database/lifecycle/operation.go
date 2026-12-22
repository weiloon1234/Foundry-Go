package lifecycle

// Operation identifies a normal model write. Bulk statements have separate
// semantics and do not dispatch per-model hooks.
type Operation uint8

const (
	// Create is the insert of one model; the Saving, Creating, Created and Saved hooks run.
	Create Operation = iota + 1
	// Update is a change to one model; the Saving, Updating, Updated and Saved hooks run.
	Update
	// Delete physically removes one model that has no soft deletes; the Deleting and Deleted hooks run.
	Delete
	// SoftDelete is a delete of a soft-delete model, which sets its deletion time. The Deleting and Deleted
	// hooks run; the Saving and Updating hooks do not.
	SoftDelete
	// Restore clears the deletion time of a soft-deleted model. The Restoring and Restored hooks run; the
	// Saving and Updating hooks do not.
	Restore
	// ForceDelete physically removes a soft-delete model. Hooks run in the order ForceDeleting, Deleting,
	// then after the write Deleted, ForceDeleted.
	ForceDelete
)

// String returns the operation name, or a fixed invalid-operation label for unknown values.
func (o Operation) String() string {
	switch o {
	case Create:
		return "create"
	case Update:
		return "update"
	case Delete:
		return "delete"
	case SoftDelete:
		return "soft_delete"
	case Restore:
		return "restore"
	case ForceDelete:
		return "force_delete"
	default:
		return "invalid model operation"
	}
}
