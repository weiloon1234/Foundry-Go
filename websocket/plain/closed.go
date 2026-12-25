package plain

import "github.com/weiloon1234/Foundry-Go/fault"

// CloseCause names what ended a connection first. Its value is the reason label of the metric
// foundry_plain_socket_closes_total.
type CloseCause string

const (
	// HandlerReturned means that the application handler returned nil.
	HandlerReturned CloseCause = "normal"
	// ApplicationClosed means that the application called Close or CloseWith.
	ApplicationClosed CloseCause = "application"
	// Expired means that the cutoff of ExpireAfter passed.
	Expired CloseCause = "expiry"
	// PeerClosed means that the peer sent a close frame.
	PeerClosed CloseCause = "peer_close"
	// TransportLost means that the connection broke without a close frame, or that a write failed or
	// took longer than Limits.WriteTimeout.
	TransportLost CloseCause = "transport_loss"
	// PongTimeout means that a ping failed or its answer did not arrive within Limits.PongTimeout.
	PongTimeout CloseCause = "heartbeat"
	// RateExceeded means that the peer sent more than Limits.MessagesPerSecond.
	RateExceeded CloseCause = "rate"
	// CapacityExceeded means that a queue slot or byte credit of Limits was used up.
	CapacityExceeded CloseCause = "capacity"
	// AssemblyTimeout means that a message took longer than Limits.AssemblyTimeout to arrive.
	AssemblyTimeout CloseCause = "assembly_timeout"
	// MessageTooLarge means that a message exceeded Limits.MaxMessageBytes.
	MessageTooLarge CloseCause = "oversize"
	// MessageRejected means that the descriptor refused a message.
	MessageRejected CloseCause = "descriptor"
	// BinaryMessage means that the peer sent a binary message; only text is accepted.
	BinaryMessage CloseCause = "binary"
	// InvalidText means that a message was not valid UTF-8.
	InvalidText CloseCause = "invalid_text"
	// ServerStopping means that the server shuts down.
	ServerStopping CloseCause = "drain"
	// InternalFailure means that the handler returned an error, or that the handler or a codec failed.
	InternalFailure CloseCause = "internal"
)

// ClosedError is the cause in the error of a connection that has ended. The error itself is
// fault.Closed.
// Example: var closed *plain.ClosedError; errors.As(err, &closed) && closed.Cause == plain.PongTimeout.
type ClosedError struct {
	// Cause is why the connection ended.
	Cause CloseCause
}

// Error names the cause.
func (e *ClosedError) Error() string { return "plain WebSocket closed: " + string(e.Cause) }

// Is matches fault.Closed.
func (*ClosedError) Is(target error) bool { return target == error(fault.Closed) }
