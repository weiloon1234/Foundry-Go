package outbox

// PublicationState describes transfer to a durable delivery authority, not
// successful execution of its eventual handler. Failure remains inspectable.
type PublicationState string

const (
	// Pending marks a message waiting for publication: just enqueued, waiting to retry, or requeued.
	Pending PublicationState = "pending"
	// Published marks a message its delivery authority accepted, which does not mean it was handled.
	// Publisher.Prune deletes such rows.
	Published PublicationState = "published"
	// PublicationFailed marks a message the publisher gave up on: the route returned fault.Invalid (other than
	// the Redis job queue's own refusal) or the attempt budget ran out. The row stays until Publisher.Requeue.
	PublicationFailed PublicationState = "failed"
)
