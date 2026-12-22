package websocket

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/pubsub"
)

// ClusterConfig distinguishes authority-wide quotas from Config's local limits.
// Transient authority failures fail only the affected operation. A lost fan-out
// stream is resubscribed with backoff; no mutation retry is inferred from the
// Redis client's ability to reconnect. A started Hub is terminated only by a
// policy conflict; a failed initial subscription is terminal too.
type ClusterConfig struct {
	// Namespace is the application and environment whose processes form one cluster. It is required.
	Namespace keyspace.Namespace
	// MaxConnections is how many connections the whole cluster admits: 1 to 1048576, default 65536.
	// Every process of the namespace must use the same value.
	MaxConnections int
	// MaxConnectionsPerSubject is how many connections, cluster-wide, one subject may hold private
	// subscriptions on: 1 to MaxConnections, default 8. Every process of the namespace must use the
	// same value.
	MaxConnectionsPerSubject int
	// ConnectionTTL is the lease of a connection, renewed every third of it: 100ms to 5m in whole
	// milliseconds, default 30s. Leases of a crashed process expire after it. Every process of the
	// namespace must use the same value.
	ConnectionTTL time.Duration
	// OperationTimeout bounds one cluster operation, which may make several adapter calls: 1ms to half
	// of ConnectionTTL, default 5s.
	OperationTimeout time.Duration
	// Buffer bounds the fan-out subscription (default 4096 messages, 32 MiB, 128 KiB per payload). A
	// full buffer loses the stream. PayloadBytes must hold Config.MaxFrameBytes in base64 plus 2 KiB.
	Buffer pubsub.Limits
	// RetainConnectionsOnGap keeps local sockets open across a lost fan-out
	// stream. Events published during the gap are then missed: silently on a
	// channel without history, while a channel with history sends a resync frame
	// once the stream is restored. The default closes the sockets with a
	// retryable status so clients reconnect and resume or request replay.
	RetainConnectionsOnGap bool
	// MaxHistoryScopes caps the scopes (a channel's rooms and its whole-channel
	// scope) that retain history, per channel. It is an argument of each
	// publication and not part of the pinned policy, so raising it needs no
	// cutover; each publisher enforces its own value.
	MaxHistoryScopes int
	// MaxHistoryBytes is the namespace budget of every channel's retained
	// history. Construction refuses a registry whose worst case exceeds it.
	MaxHistoryBytes int64
}

// DefaultClusterConfig returns default connection, lease, timeout and
// subscription-buffer bounds for namespace.
func DefaultClusterConfig(namespace keyspace.Namespace) ClusterConfig {
	return ClusterConfig{Namespace: namespace, MaxConnections: 65536, MaxConnectionsPerSubject: 8, ConnectionTTL: 30 * time.Second, OperationTimeout: 5 * time.Second, Buffer: pubsub.Limits{Messages: 4096, Bytes: 32 << 20, PayloadBytes: 128 << 10, Channels: 1}, MaxHistoryScopes: DefaultMaxHistoryScopes, MaxHistoryBytes: DefaultMaxHistoryBytes}
}

// Validate checks the namespace, connection and lease bounds, operation timeout and
// subscription buffer.
func (c ClusterConfig) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if c.MaxConnections < 1 || c.MaxConnections > 1<<20 || c.MaxConnectionsPerSubject < 1 || c.MaxConnectionsPerSubject > c.MaxConnections || c.ConnectionTTL < 100*time.Millisecond || c.ConnectionTTL > 5*time.Minute || c.ConnectionTTL%time.Millisecond != 0 || c.OperationTimeout < time.Millisecond || c.OperationTimeout > c.ConnectionTTL/2 {
		return safeerror.NewFault(fault.Invalid, "invalid WebSocket distributed bounds")
	}
	if err := validateHistoryLimits(c.MaxHistoryScopes, c.MaxHistoryBytes); err != nil {
		return err
	}
	return c.Buffer.Validate()
}

// clusterScopeBytes is the worst case one scope holds in the authority: the
// encoded frames, and an estimate of 512 bytes per message for the two sorted-set
// members and the hash field, and 1 KiB per scope. It is an upper-bound estimate
// that the adapter's measurements confirm.
func clusterScopeBytes(replay ReplayConfig) int64 {
	return int64(replay.Bytes) + 512*int64(replay.Messages) + 1024
}
