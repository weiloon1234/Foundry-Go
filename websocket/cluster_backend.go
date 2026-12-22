package websocket

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/keyaddress"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/pubsub"
)

// Instance identifies the model type for a cluster process instance.
type Instance struct{}

// InstanceID identifies a cluster process instance.
type InstanceID = model.ID[Instance]

// Scope distinguishes whole-channel membership from an exact room. Adapters use
// its opaque Hash; applications retain Channel/Target rather than constructing it.
type Scope struct {
	// Channel is the declared channel the scope belongs to.
	Channel ChannelID `json:"channel"`
	// Room is the canonical text of the room key; empty when HasRoom is false.
	Room string `json:"room"`
	// HasRoom is true for one room and false for the whole channel.
	HasRoom bool `json:"has_room"`
}

// Validate checks the channel and the distinction between a whole channel and an exact
// room.
func (s Scope) Validate() error {
	if !identifier.Semantic(string(s.Channel)) || s.HasRoom && !validRoom(s.Room) || !s.HasRoom && s.Room != "" {
		return safeerror.NewFault(fault.Invalid, "invalid WebSocket scope")
	}
	return nil
}

// Hash returns the SHA-256 digest of the scope's JSON representation.
func (s Scope) Hash() string {
	data, _ := json.Marshal(s)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func (k subscriptionKey) scope() Scope {
	return Scope{Channel: k.channel, Room: k.room, HasRoom: k.hasRoom}
}
func (s Scope) key() subscriptionKey {
	return subscriptionKey{channel: s.Channel, room: s.Room, hasRoom: s.HasRoom}
}

// ClusterLimits are immutable authority policy, shared by every process in one
// namespace. Metadata lives as long as connections or replay can remain live.
type ClusterLimits struct {
	// Connections is how many live connection leases the namespace admits, from
	// ClusterConfig.MaxConnections.
	Connections int `json:"connections"`
	// ConnectionsPerSubject is how many connections may hold private-channel memberships of one
	// subject, from ClusterConfig.MaxConnectionsPerSubject.
	ConnectionsPerSubject int `json:"connections_per_subject"`
	// Subscriptions is how many memberships one connection may hold, from Config.MaxSubscriptions.
	Subscriptions int `json:"subscriptions"`
	// PresenceMembers is how many distinct subjects one presence scope may hold, from
	// Config.MaxPresenceMembers.
	PresenceMembers int `json:"presence_members"`
	// MemberBytes is the largest encoded data of one presence member, from Config.MaxMemberBytes.
	MemberBytes int `json:"member_bytes"`
	// FrameBytes is the largest event frame, from Config.MaxFrameBytes.
	FrameBytes int `json:"frame_bytes"`
	// ConnectionTTL is the lease of a connection: it and its memberships expire unless renewed within
	// it.
	ConnectionTTL time.Duration `json:"connection_ttl"`
	// Retention is how long idle namespace metadata is kept: twice ConnectionTTL or the longest replay
	// TTL, whichever is larger, and at most 24 hours.
	Retention time.Duration `json:"retention"`
}

// Validate checks connection, subscription, presence, frame and lease bounds.
func (l ClusterLimits) Validate() error {
	if !validPresenceBounds(l.PresenceMembers, l.MemberBytes, l.FrameBytes) {
		return safeerror.NewFault(fault.Invalid, "cluster presence cannot fit its bounded frame")
	}
	if l.Connections < 1 || l.Connections > 1<<20 || l.ConnectionsPerSubject < 1 || l.ConnectionsPerSubject > l.Connections || l.Subscriptions < 1 || l.Subscriptions > 1024 || l.PresenceMembers < 1 || l.PresenceMembers > 4096 || l.MemberBytes < 2 || l.MemberBytes > 1<<20 || l.FrameBytes < 4096 || l.FrameBytes > 1<<20 || l.ConnectionTTL < 100*time.Millisecond || l.ConnectionTTL > 5*time.Minute || l.ConnectionTTL%time.Millisecond != 0 || l.Retention < 2*l.ConnectionTTL || l.Retention > 24*time.Hour || l.Retention%time.Millisecond != 0 {
		return safeerror.NewFault(fault.Invalid, "invalid WebSocket cluster authority bounds")
	}
	return nil
}

// ClusterKey binds an adapter address to the cluster's policy fingerprint and authority
// limits. It also carries the two facts every backend call needs: whether the
// namespace has history and the namespace's fan-out topic.
type ClusterKey struct {
	address keyaddress.Address
	policy  string
	limits  ClusterLimits
	history bool
	topic   pubsub.Channel
}

// clusterTopic builds the namespace's fan-out topic. NewClusterKey and the hub
// use this one function.
func clusterTopic(namespace keyspace.Namespace) (pubsub.Channel, error) {
	return pubsub.NewChannel(namespace, "realtime", 1, "fanout")
}

// NewClusterKey validates and binds a namespace, policy fingerprint, cluster
// authority limits and the history gate: history is true exactly when some
// channel of the registry retains replay.
func NewClusterKey(namespace keyspace.Namespace, policy string, limits ClusterLimits, history bool) (ClusterKey, error) {
	address, err := keyaddress.New(namespace, "realtime", "cluster")
	if err != nil {
		return ClusterKey{}, err
	}
	topic, err := clusterTopic(namespace)
	if err != nil {
		return ClusterKey{}, err
	}
	key := ClusterKey{address, policy, limits, history, topic}
	return key, key.Validate()
}

// Validate checks the address, policy fingerprint and cluster limits.
func (k ClusterKey) Validate() error {
	if err := k.address.Validate(); err != nil {
		return err
	}
	if !validDigest(k.policy) {
		return safeerror.NewFault(fault.Invalid, "invalid WebSocket cluster policy fingerprint")
	}
	if err := k.topic.Validate(); err != nil {
		return err
	}
	return k.limits.Validate()
}

// String returns the physical cluster address, or an empty string for an invalid key.
func (k ClusterKey) String() string {
	if k.Validate() != nil {
		return ""
	}
	return k.address.String(KeyFeature)
}

// Namespace returns the application namespace.
func (k ClusterKey) Namespace() keyspace.Namespace { return k.address.Namespace }

// Policy returns the cluster policy fingerprint.
func (k ClusterKey) Policy() string { return k.policy }

// Limits returns the cluster authority bounds.
func (k ClusterKey) Limits() ClusterLimits { return k.limits }

// History reports whether some channel of the registry retains replay, the
// history gate that selects an adapter's program and metadata layout.
func (k ClusterKey) History() bool { return k.history }

// Topic returns the namespace's fan-out topic.
func (k ClusterKey) Topic() pubsub.Channel { return k.topic }
func validDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// ClusterMembership is an adapter boundary. Data contains only the channel's safe
// member DTO. Subject is an opaque guard/provider/stored-identity digest.
type ClusterMembership struct {
	// Scope is the whole channel or the room being joined.
	Scope Scope
	// Subject is a digest of the guard, provider and stored identity; empty on a public channel and
	// required when Presence is true.
	Subject MemberID
	// Presence is true when the channel lists its members.
	Presence bool
	// Data is the member DTO as JSON; empty unless Presence is true.
	Data json.RawMessage
}

// Validate checks the scope, subject digest and bounded presence JSON; non-presence
// memberships must have no data.
func (m ClusterMembership) Validate(limits ClusterLimits) error {
	if err := m.Scope.Validate(); err != nil {
		return err
	}
	if m.Subject != "" && !validDigest(string(m.Subject)) {
		return safeerror.NewFault(fault.Invalid, "invalid WebSocket subject key")
	}
	if !m.Presence {
		if len(m.Data) != 0 {
			return safeerror.NewFault(fault.Invalid, "non-presence membership has member data")
		}
		return nil
	}
	if m.Subject == "" {
		return safeerror.NewFault(fault.Invalid, "presence membership needs a subject")
	}
	_, err := jsonwire.Decode(m.Data, jsonwire.Limits{Bytes: limits.MemberBytes, Depth: jsonwire.MaxDepth, Nodes: 65536})
	return err
}

// PresenceSnapshot carries authority order so concurrent refreshes cannot replace
// newer counts with an older result. Revisions are bounded positive Redis integers.
type PresenceSnapshot struct {
	// Revision orders snapshots of the authority, from 1 to 2^53-1. The hub ignores one that is not
	// higher than the revision it holds.
	Revision uint64 `json:"revision"`
	// Members holds one entry for each subject with a live lease in the scope.
	Members []MemberFrame `json:"members"`
}

// ClusterBackend borrows the existing live pub/sub transport and adds bounded
// atomic lease/membership/history capabilities. Mutations are attempted once;
// errors may represent an unknown outcome. Expired connections never resurrect.
// Members excludes expired leases and counts each subject's distinct connections.
// Close/Leave are idempotent and never delete another instance's live ownership.
type ClusterBackend interface {
	pubsub.Backend
	// WebSocketCheck checks the cluster authority and policy compatibility.
	WebSocketCheck(context.Context, ClusterKey) error
	// WebSocketOpen admits a connection lease under the cluster capacity bounds.
	WebSocketOpen(context.Context, ClusterKey, InstanceID, ConnectionID) error
	// WebSocketTouch renews an owned live connection lease without resurrecting an expired
	// connection.
	WebSocketTouch(context.Context, ClusterKey, InstanceID, ConnectionID) error
	// WebSocketJoin registers membership for a live connection and returns the presence
	// snapshot.
	WebSocketJoin(context.Context, ClusterKey, InstanceID, ConnectionID, ClusterMembership) (PresenceSnapshot, error)
	// WebSocketLeave idempotently releases the connection's membership in scope.
	WebSocketLeave(context.Context, ClusterKey, InstanceID, ConnectionID, Scope) error
	// WebSocketClose idempotently releases the connection and its memberships without
	// deleting another instance's ownership.
	WebSocketClose(context.Context, ClusterKey, InstanceID, ConnectionID) error
	// WebSocketMembers returns presence members and connection counts, excluding expired
	// leases.
	WebSocketMembers(context.Context, ClusterKey, Scope) (PresenceSnapshot, error)
	// WebSocketPublish appends a publication to its scope's history within the
	// replay policy's bounds and publishes its fan-out envelope to the key's topic
	// in the same atomic step: either both happened or neither did.
	//
	// A refusal that proves nothing was appended or published must be wrapped by
	// NotApplied: an invalid request, a refused permission, a message id the scope
	// already retains, and a script or transaction that was refused before it ran.
	// Every other failure (a transport error, a timeout, a lost reply, an error
	// reply the adapter cannot classify) is an unknown outcome and is returned
	// plain: the append and the publication may have happened. A policy conflict
	// stays terminal for the hub, wrapped or not.
	//
	// Revisions are one counter for the whole namespace, not one per scope: every
	// append takes the next number, so the entries of a room and of its
	// whole-channel scope are ordered against each other.
	WebSocketPublish(context.Context, ClusterKey, PublishRequest) (PublishResult, error)
	// WebSocketHistory reads the retained history of one scope: a fresh replay of
	// the newest events or the events after a resume position. It never writes
	// history and never creates the namespace epoch. The hub refuses, as an
	// unavailable authority, an answer that contradicts its request (see
	// HistoryResult), so an adapter must return exactly what it retains.
	WebSocketHistory(context.Context, ClusterKey, HistoryRequest) (HistoryResult, error)
}

// HistoryEntry is one retained event of a scope.
type HistoryEntry struct {
	// MessageID is the id of the retained event, unique within its scope.
	MessageID MessageID
	// Revision is internal ordering; it is never sent to a client.
	Revision uint64
	// Frame is the canonical event frame, the bytes the envelope carries.
	Frame []byte
}

// EnvelopeTemplate is the fan-out envelope of a history publication. Package
// websocket builds it; an adapter does not construct one. The adapter publishes
// Head followed by Tail filled with the epoch, the revision and the previous
// revision of the scope, in the same atomic step as the append.
type EnvelopeTemplate struct {
	// Head is the envelope as the hub's marshaller produces it, without its
	// closing brace.
	Head string
	// Tail is `,"epoch":"%s","rev":%s,"prev_rev":%s}`: exactly three %s verbs.
	Tail string
}

// Fill returns the complete envelope for the given epoch, revision and previous
// revision. It is for Go adapters and fakes that publish through the hub's own
// marshalling; the result is the same bytes a script produces by formatting Tail
// after Head.
func (e EnvelopeTemplate) Fill(epoch string, revision, previous uint64) []byte {
	return []byte(e.Head + fmt.Sprintf(e.Tail, epoch, strconv.FormatUint(revision, 10), strconv.FormatUint(previous, 10)))
}

// PublishRequest is one atomic append-and-publish of a history channel.
type PublishRequest struct {
	// Scope is the scope the event is appended to: a room, or the whole channel.
	Scope Scope
	// Policy is the channel's history policy, which the adapter pins and checks
	// against the one the namespace already holds.
	Policy ReplayConfig
	// MessageID identifies the event. An adapter refuses, as NotApplied, an id the
	// scope still retains: ids are unique per scope and nothing was appended.
	MessageID MessageID
	// Frame is the history entry and the envelope's frame.
	Frame []byte
	// MaxScopes is the per-channel cap on scopes with retained history; the
	// whole-channel scope counts. It is an argument of the call and not part of the
	// pinned policy. When an append that starts a scope (one the channel does not
	// yet retain) would exceed it, the adapter evicts, whole and in the same
	// atomic step, the one scope of the channel whose newest entry expires first,
	// and reports it in PublishResult.Evicted. An append to a retained scope never
	// evicts.
	MaxScopes int
	// Envelope is published to ClusterKey.Topic.
	Envelope EnvelopeTemplate
}

// PublishResult reports the position a publication took in its scope.
type PublishResult struct {
	// Epoch is the namespace incarnation, 32 lowercase hexadecimal digits.
	Epoch string
	// Revision is the number the event took in its scope; it orders the scope's
	// events and is never sent to a client.
	Revision uint64
	// PrevRevision is the revision of the scope's newest retained entry before
	// this event, 0 when there was none.
	PrevRevision uint64
	// Evicted counts scopes evicted by the cap in this call (0 or 1).
	Evicted int
	// Repaired reports that an invalid scope was deleted in this call.
	Repaired bool
}

// ResumeVerdict is the answer of a history read to a resume request.
type ResumeVerdict uint8

const (
	// ResumeNotRequested is the verdict of a fresh read.
	ResumeNotRequested ResumeVerdict = iota
	// ResumeAccepted means the position is retained and the entries after it are returned.
	ResumeAccepted
	// ResumeNotRetained means the position is not retained in the scope.
	ResumeNotRetained
	// ResumeAfterBroadcast means a channel-wide broadcast was appended after the position.
	ResumeAfterBroadcast
)

// HistoryRequest reads one scope's history.
type HistoryRequest struct {
	// Scope is the scope whose history is read: a room, or the whole channel.
	Scope Scope
	// Policy is the channel's history policy, checked against the one the
	// namespace holds.
	Policy ReplayConfig
	// Count is the replay count of a fresh read; 0 for a resume or replay: 0.
	// A fresh read of a room scope returns the merged tail of the room's own
	// entries and the channel's whole-channel entries, ordered by revision and
	// cut to the newest Count. A fresh read of a whole-channel scope returns its
	// own tail.
	Count int
	// Resume is the position of a resume; the zero value means a fresh read. A
	// resume returns only the scope's own entries after the position, never the
	// whole-channel scope's: the hub proves those from the live chain.
	Resume MessageID
}

// HistoryResult is the answer of a history read. The hub refuses an answer that
// breaks any of these rules, as an unavailable authority and never as an answer:
// ResumeNotRequested exactly for a fresh read; ResumeAccepted with an epoch and
// a head, whose head is the resume position when no entry follows and otherwise
// the last entry (same id, revision equal to ScopeRevision); ResumeAfterBroadcast
// only for a room scope; entries only with ResumeNotRequested or ResumeAccepted,
// at most the policy's count, at most twice its bytes in total, ascending by
// revision, without a repeated id and none newer than the head (a resume) or the
// newer of the two revisions (a fresh read); revisions in 1 to 2^53-1.
type HistoryResult struct {
	// Epoch is empty when the namespace has no epoch; every other field is then zero or empty.
	// A resume with no epoch is ResumeNotRetained.
	Epoch string
	// Verdict answers the request: ResumeNotRequested for a fresh read, otherwise
	// whether the resume position was accepted.
	Verdict ResumeVerdict
	// Head is the newest retained event of Scope, zero if none. Only the scope's
	// own entries count: a room's Head never names a whole-channel event.
	Head MessageID
	// ScopeRevision is the revision of Head, zero exactly when Head is zero.
	ScopeRevision uint64
	// WholeRevision is the newest retained revision of the channel's whole-channel
	// scope (equal to ScopeRevision for that scope, zero when it retains nothing).
	WholeRevision uint64
	// Entries are ascending by revision; empty unless the verdict is ResumeAccepted
	// or the read was fresh.
	Entries []HistoryEntry
}

// NotApplied marks an adapter error as a definite refusal: nothing was appended
// or published, so NotPublished reports it and a retry cannot duplicate.
func NotApplied(err error) error {
	if err == nil {
		return nil
	}
	return safeerror.Retain(err, &notPublished{err})
}

// ValidateClusterOperation checks context cancellation and cluster key validity before
// adapter work.
func ValidateClusterOperation(ctx context.Context, key ClusterKey) error {
	if ctx == nil {
		return safeerror.NewFault(fault.Invalid, "WebSocket cluster operation requires context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return key.Validate()
}

// ValidateClusterConnection checks context, cluster key and nonzero instance and
// connection identities.
func ValidateClusterConnection(ctx context.Context, key ClusterKey, instance InstanceID, connection ConnectionID) error {
	if err := ValidateClusterOperation(ctx, key); err != nil {
		return err
	}
	if instance.IsZero() || connection.IsZero() {
		return safeerror.NewFault(fault.Invalid, "WebSocket cluster operation needs instance and connection identities")
	}
	return nil
}

// KeyFeature is the physical address family owned by this adapter.
const KeyFeature keyspace.Feature = "websocket"
