package attachments

// State is persisted, public diagnostic state, not a caller-controlled upload
// option. Writing/Uncertain require settlement; a timeout alone is not proof
// that a remote storage request has stopped. ReconcilePending settles them only
// after the disk Timeout plus Config.SettleAfter and only when storage is
// unambiguous; everything else waits for an operator Settle.
type State string

const (
	// Writing is recorded before the object is stored. A writer that stops here leaves the upload to be settled.
	Writing State = "writing"
	// Stored means the object is written but not published, as after Prepare. Reconciliation retires it after
	// Config.StoredGrace.
	Stored State = "stored"
	// Ready is a published member of its collection, the only state that loads, reads and links return.
	Ready State = "ready"
	// CleanupPending means the file was retired and its object still has to be deleted, for example during
	// Config.CleanupGrace or after a failed attempt.
	CleanupPending State = "cleanup"
	// Cleaned is final: the object was deleted or is not expected to exist, and the record stays as a tombstone.
	// ReconcilePending reclaims an object written late under its key.
	Cleaned State = "cleaned"
	// Retained means DetachKeepFile handed the object to the application; attachment cleanup never deletes it.
	Retained State = "retained"
	// Uncertain means the storage write may or may not take effect, or settlement is inspecting it. ReconcilePending
	// settles it when storage is unambiguous; otherwise it waits for an operator Settle.
	Uncertain State = "uncertain"
)

// Validate rejects an unrecognized persisted attachment state.
func (s State) Validate() error {
	switch s {
	case Writing, Stored, Ready, CleanupPending, Cleaned, Uncertain, Retained:
		return nil
	}
	return invalid()
}

// Settlement is an operator assertion, after inspecting the writer and storage
// provider, that no request can still publish this upload. It is never inferred
// from a lease, canceled context or one missing-object response; the automatic
// path relies instead on the configured writer/provider time bound.
type Settlement uint8

// WriterStoppedAndStorageSettled is the only value Settle accepts. Pass it after confirming that the uploading
// process stopped and the storage provider finished its request.
const WriterStoppedAndStorageSettled Settlement = 1
