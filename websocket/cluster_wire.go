package websocket

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/identifier"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type clusterKind string

const (
	clusterPublication          clusterKind = "publication"
	clusterDisconnectConnection clusterKind = "disconnect_connection"
	clusterDisconnectSubject    clusterKind = "disconnect_subject"
	clusterPresenceChanged      clusterKind = "presence_changed"
)

// clusterEnvelopeVersion is the inter-hub envelope's own version, separate from
// the client protocol: an application without history keeps the envelope it
// always had.
const clusterEnvelopeVersion = 1

// clusterEnvelopeTail is what an adapter appends to the head of a history
// envelope: the position of the event in its scope.
const clusterEnvelopeTail = `,"epoch":"%s","rev":%s,"prev_rev":%s}`

// errFrameVersion is the failure of an event frame of another client protocol
// version inside an envelope of this version: the sender is another release.
var errFrameVersion = safeerror.NewFault(fault.Invalid, "distributed publication has another protocol version")

type clusterEnvelope struct {
	Version  int         `json:"v"`
	Policy   string      `json:"policy"`
	Instance InstanceID  `json:"instance"`
	Kind     clusterKind `json:"kind"`
	// Base64 keeps the maximum frame expansion predictable and does not add a
	// second JSON nesting budget to the separately validated event frame.
	Frame      []byte       `json:"frame,omitempty"`
	Connection ConnectionID `json:"connection,omitzero"`
	Subject    MemberID     `json:"subject,omitempty"`
	Scope      *Scope       `json:"scope,omitempty"`
	// Epoch, Rev and PrevRev position a history publication in its scope. They
	// are written by the adapter's script, valid only together, and required
	// exactly for a channel that retains history.
	Epoch   string `json:"epoch,omitempty"`
	Rev     uint64 `json:"rev,omitempty"`
	PrevRev uint64 `json:"prev_rev,omitempty"`
	// positioned is set by decodeEnvelope when the three position members were
	// present and valid.
	positioned bool
}

func (e clusterEnvelope) position() framePosition {
	return framePosition{epoch: e.Epoch, rev: e.Rev, prev: e.PrevRev}
}

// foreign reports whether a partially decoded envelope names another version
// or policy than this hub's own, so that its sender is another release or
// registry whose scope keys no chain of this hub can contain.
func (e clusterEnvelope) foreign(policy string) bool {
	return e.Version != 0 && e.Version != clusterEnvelopeVersion || e.Policy != "" && e.Policy != policy
}

// marshalEnvelope stamps and marshals an envelope: the one marshaller of the
// fan-out envelope, used by every publication and by a history template's head.
func (h *Hub) marshalEnvelope(envelope clusterEnvelope) ([]byte, error) {
	envelope.Version = clusterEnvelopeVersion
	envelope.Policy = h.cluster.key.Policy()
	envelope.Instance = h.cluster.instance
	return json.Marshal(envelope)
}
func (h *Hub) publishEnvelope(ctx context.Context, envelope clusterEnvelope) error {
	data, err := h.marshalEnvelope(envelope)
	if err != nil {
		return err
	}
	if len(data) > h.cluster.config.Buffer.PayloadBytes {
		return safeerror.NewFault(fault.Invalid, "cluster envelope exceeds its transport bound")
	}
	_, err = h.cluster.backend.Publish(ctx, h.cluster.key.Topic(), data)
	return err
}
func (h *Hub) sendClusterControl(ctx context.Context, envelope clusterEnvelope) error {
	return h.clusterCall(ctx, func(ctx context.Context) error {
		if err := h.cluster.backend.WebSocketCheck(ctx, h.cluster.key); err != nil {
			return err
		}
		return h.publishEnvelope(ctx, envelope)
	})
}
func (h *Hub) publishDistributed(ctx context.Context, response Response, data []byte, except ConnectionID) error {
	policy := h.registry.channels[response.Channel].replay
	if !except.IsZero() && !h.cluster.config.ExcludeRemoteConnections {
		// Earlier releases reject envelopes that carry an exclusion, so a local
		// connection is excluded when this instance routes the echo instead.
		if err := h.excludeLocally(response.MessageID, except); err != nil {
			return NotApplied(err)
		}
		except = ConnectionID{}
	}
	var err error
	if policy.Messages > 0 {
		err = h.publishHistory(ctx, response, data, except, policy)
	} else {
		// Connection names an excluded live recipient on publications.
		err = h.clusterCall(ctx, func(ctx context.Context) error {
			return h.publishEnvelope(ctx, clusterEnvelope{Kind: clusterPublication, Frame: data, Connection: except})
		})
	}
	if err == nil {
		h.counters.publications.Add(1)
		h.metrics[response.Channel].published.Add(1)
	}
	// A successful exclusion is consumed by the echo, which may arrive after
	// this returns; expiry removes one whose echo is lost.
	return err
}

// maxClusterEnvelopeTail is the longest tail an adapter can produce.
var maxClusterEnvelopeTail = fmt.Sprintf(clusterEnvelopeTail, strings.Repeat("f", 32), fmt.Sprint(maxClusterRevision), fmt.Sprint(maxClusterRevision))

// publishHistory appends the event to its scope's history and publishes its
// envelope in one adapter call: both happened or neither did. Failures before
// the call are definite refusals.
func (h *Hub) publishHistory(ctx context.Context, response Response, data []byte, except ConnectionID, policy ReplayConfig) error {
	head, err := h.marshalEnvelope(clusterEnvelope{Kind: clusterPublication, Frame: data, Connection: except})
	if err != nil {
		return NotApplied(err)
	}
	if len(head)+len(maxClusterEnvelopeTail) > h.cluster.config.Buffer.PayloadBytes {
		return NotApplied(safeerror.NewFault(fault.Invalid, "cluster envelope exceeds its transport bound"))
	}
	request := PublishRequest{
		Scope: chainKey(response).scope(), Policy: policy, MessageID: response.MessageID, Frame: data,
		MaxScopes: h.cluster.config.MaxHistoryScopes,
		Envelope:  EnvelopeTemplate{Head: string(head[:len(head)-1]), Tail: clusterEnvelopeTail},
	}
	var result PublishResult
	err = h.clusterCall(ctx, func(ctx context.Context) error {
		var err error
		if result, err = h.cluster.backend.WebSocketPublish(ctx, h.cluster.key, request); err != nil {
			return err
		}
		if !validEpoch(result.Epoch) || result.Revision < 1 || result.Revision > maxClusterRevision || result.PrevRevision >= result.Revision || result.Evicted < 0 || result.Evicted > 1 {
			return safeerror.NewFault(fault.Invalid, "cluster publication returned an invalid position")
		}
		return nil
	})
	if err != nil {
		return err
	}
	if result.Evicted > 0 {
		h.countHistoryMaintenance(response.Channel, &h.counters.historyEvictions, func(c *channelCounters) *atomic.Uint64 { return &c.historyEvictions }, "WebSocket history scope evicted by the scope cap", uint64(result.Evicted))
	}
	if result.Repaired {
		h.countHistoryMaintenance(response.Channel, &h.counters.scopeRepairs, func(c *channelCounters) *atomic.Uint64 { return &c.scopeRepairs }, "WebSocket history scope repaired", 1)
	}
	return nil
}

// countHistoryMaintenance counts an eviction or repair reported by the
// publishing call, for the hub and the channel, and logs the first of each hub
// with the channel id only.
func (h *Hub) countHistoryMaintenance(channel ChannelID, total *atomic.Uint64, metric func(*channelCounters) *atomic.Uint64, message string, n uint64) {
	if total.Add(n) == n {
		h.log(slog.LevelWarn, message, slog.String("channel", string(channel)))
	}
	if counters := h.metrics[channel]; counters != nil {
		metric(counters).Add(n)
	}
}

// excludeLocally records an exclusion of this instance's own connection for
// the publication's echo. A connection hosted elsewhere needs the envelope
// field, which requires ExcludeRemoteConnections across the namespace.
func (h *Hub) excludeLocally(id MessageID, connection ConnectionID) error {
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, local := h.connections[connection]; !local {
		return safeerror.NewFault(fault.Invalid, "excluding a connection of another instance requires ClusterConfig.ExcludeRemoteConnections")
	}
	state := h.cluster
	expired := 0
	for expired < len(state.exclusionOrder) && !now.Before(state.exclusionOrder[expired].expires) {
		delete(state.exclusions, state.exclusionOrder[expired].id)
		expired++
	}
	state.exclusionOrder = state.exclusionOrder[expired:]
	if len(state.exclusions) >= maxLocalExclusions {
		return safeerror.NewFault(fault.Overloaded, "too many publications await their exclusion echo")
	}
	state.exclusions[id] = connection
	state.exclusionOrder = append(state.exclusionOrder, pendingExclusion{id: id, expires: now.Add(exclusionLifetime)})
	return nil
}

// decodeEnvelope decodes a cluster envelope once, including its nested scope.
func decodeEnvelope(data []byte, maximum int) (clusterEnvelope, error) {
	var envelope clusterEnvelope
	present, err := decodeObject(data, maximum, func(name string) wireMember {
		switch name {
		case "v":
			return into(&envelope.Version)
		case "policy":
			return into(&envelope.Policy)
		case "instance":
			return into(&envelope.Instance)
		case "kind":
			return into(&envelope.Kind)
		case "frame":
			return into(&envelope.Frame)
		case "connection":
			return into(&envelope.Connection)
		case "subject":
			return into(&envelope.Subject)
		case "epoch":
			return into(&envelope.Epoch)
		case "rev":
			return into(&envelope.Rev)
		case "prev_rev":
			return into(&envelope.PrevRev)
		case "scope":
			return func(decoder *json.Decoder) error {
				var raw json.RawMessage
				if err := decoder.Decode(&raw); err != nil {
					return err
				}
				var scope Scope
				_, err := decodeObject(raw, len(raw), func(name string) wireMember {
					switch name {
					case "channel":
						return into(&scope.Channel)
					case "room":
						return into(&scope.Room)
					case "has_room":
						return into(&scope.HasRoom)
					}
					return nil
				})
				envelope.Scope = &scope
				return err
			}
		}
		return nil
	})
	if err != nil {
		return envelope, err
	}
	// The position members are valid only together.
	if members := countPresent(present, "epoch", "rev", "prev_rev"); members != 0 {
		if members != 3 || !validEpoch(envelope.Epoch) || envelope.Rev < 1 || envelope.Rev > maxClusterRevision || envelope.PrevRev >= envelope.Rev {
			return envelope, errWireEnvelope
		}
		envelope.positioned = true
	}
	return envelope, nil
}
func countPresent(present map[string]bool, names ...string) int {
	n := 0
	for _, name := range names {
		if present[name] {
			n++
		}
	}
	return n
}
func (h *Hub) decodePublication(ctx context.Context, data []byte) (Response, error) {
	response, err := DecodePublication(data, h.config.MaxFrameBytes)
	if err != nil {
		return Response{}, err
	}
	channel := h.registry.channels[response.Channel]
	if channel == nil {
		return Response{}, codeFailure(UnknownChannel)
	}
	event := channel.events[response.Event]
	if event == nil || event.direction != ServerToClient || event.wire == nil {
		return Response{}, codeFailure(WrongDirection)
	}
	if err := channel.room(ctx, response.Room); err != nil {
		return Response{}, err
	}
	if err := event.wire(ctx, response.Payload, h.config.Payload); err != nil {
		return Response{}, err
	}
	return response, nil
}

// receiveCluster decodes one envelope and applies it. An envelope of another
// version or policy (another release or registry in a roll) is dropped without
// touching any chain. Any other failure is a frame of unknown chain that may
// have been lost: continuity is unknown, so every history subscription of this
// hub resyncs and every chain takes the position of its next frame.
func (h *Hub) receiveCluster(ctx context.Context, data []byte) error {
	var ignored bool
	// A panic in an application callback (room or payload decoding) fails this
	// envelope like any other failure of a frame of this version.
	err := callback.Invoke("WebSocket cluster envelope", func() error {
		var err error
		ignored, err = h.processEnvelope(ctx, data)
		return err
	})
	if err != nil && !ignored {
		h.lostFrame()
	}
	return err
}

// processEnvelope decodes and applies one envelope. ignored reports a failure
// that leaves every chain untouched: an envelope of another version or policy,
// or an event frame of another protocol version.
func (h *Hub) processEnvelope(ctx context.Context, data []byte) (ignored bool, err error) {
	policy := h.cluster.key.Policy()
	envelope, err := decodeEnvelope(data, h.cluster.config.Buffer.PayloadBytes)
	if err != nil {
		return envelope.foreign(policy), err
	}
	if envelope.Version != clusterEnvelopeVersion || envelope.Policy != policy {
		return true, safeerror.NewFault(fault.Conflict, "WebSocket cluster protocol or registry policy differs")
	}
	if err := h.applyEnvelope(ctx, envelope); err != nil {
		return err == errFrameVersion, err
	}
	return false, nil
}
func (h *Hub) applyEnvelope(ctx context.Context, envelope clusterEnvelope) error {
	if envelope.Instance.IsZero() {
		return safeerror.NewFault(fault.Conflict, "WebSocket cluster protocol or registry policy differs")
	}
	if envelope.positioned && envelope.Kind != clusterPublication {
		return safeerror.NewFault(fault.Invalid, "position members on a command envelope")
	}
	switch envelope.Kind {
	case clusterPublication:
		if envelope.Subject != "" || envelope.Scope != nil {
			return safeerror.NewFault(fault.Invalid, "invalid publication envelope")
		}
		response, err := h.decodePublication(ctx, envelope.Frame)
		if err != nil {
			return err
		}
		if envelope.positioned != h.retainsHistory(response.Channel) {
			return safeerror.NewFault(fault.Invalid, "publication position does not match its channel's history")
		}
		position := envelope.position()
		h.mu.Lock()
		defer h.mu.Unlock()
		except := envelope.Connection
		if local, ok := h.cluster.exclusions[response.MessageID]; ok && envelope.Instance == h.cluster.instance {
			except = local
			delete(h.cluster.exclusions, response.MessageID)
		}
		if !h.closing {
			if envelope.positioned {
				h.checkChainLocked(response, position)
			}
			h.routePublicationLocked(response, envelope.Frame, except, position)
		}
		return nil
	case clusterDisconnectConnection:
		if len(envelope.Frame) != 0 || envelope.Connection.IsZero() || envelope.Subject != "" || envelope.Scope != nil {
			return safeerror.NewFault(fault.Invalid, "invalid disconnect envelope")
		}
		h.disconnectConnection(envelope.Connection)
		return nil
	case clusterDisconnectSubject:
		if len(envelope.Frame) != 0 || !envelope.Connection.IsZero() || !validDigest(string(envelope.Subject)) || envelope.Scope != nil {
			return safeerror.NewFault(fault.Invalid, "invalid subject command")
		}
		h.disconnectSubject(envelope.Subject)
		return nil
	case clusterPresenceChanged:
		if len(envelope.Frame) != 0 || !envelope.Connection.IsZero() || envelope.Subject != "" || envelope.Scope == nil {
			return safeerror.NewFault(fault.Invalid, "invalid presence command")
		}
		if err := envelope.Scope.Validate(); err != nil {
			return err
		}
		// The worker refreshes from the authority off this receive loop.
		h.mu.Lock()
		marked := h.markPresenceLocked(envelope.Scope.key())
		h.mu.Unlock()
		if marked {
			h.wakePresence()
		}
		return nil
	default:
		return safeerror.NewFault(fault.Invalid, "unknown cluster command")
	}
}

// DecodePublication validates the stable event envelope for adapters and history
// in one strict pass. Runtime registries additionally validate the registered
// room and payload types.
func DecodePublication(data []byte, maxBytes int) (Response, error) {
	if maxBytes < 1 || maxBytes > 1<<20 {
		return Response{}, safeerror.NewFault(fault.Invalid, "invalid publication frame bound")
	}
	var response Response
	if _, err := decodeObject(data, maxBytes, func(name string) wireMember {
		switch name {
		case "v":
			return into(&response.Version)
		case "type":
			return into(&response.Type)
		case "id":
			return into(&response.ID)
		case "channel":
			return into(&response.Channel)
		case "room":
			return into(&response.Room)
		case "event":
			return into(&response.Event)
		case "message_id":
			return into(&response.MessageID)
		case "payload":
			return into(&response.Payload)
		case "code":
			return into(&response.Code)
		case "members":
			return into(&response.Members)
		case "member":
			return into(&response.Member)
		case "replayed":
			return into(&response.Replayed)
		}
		return nil
	}); err != nil {
		return Response{}, err
	}
	if response.Version != 0 && response.Version != ProtocolVersion {
		return Response{}, errFrameVersion
	}
	if response.Version == 0 || response.Type != EventResponse || response.MessageID.IsZero() || response.ID != "" || response.Code != "" || len(response.Members) != 0 || response.Member != nil || response.Replayed {
		return Response{}, safeerror.NewFault(fault.Invalid, "invalid distributed publication")
	}

	if !identifier.Semantic(string(response.Channel)) || !identifier.Semantic(string(response.Event)) || len(response.Payload) == 0 || response.Room != nil && !validRoom(*response.Room) {
		return Response{}, safeerror.NewFault(fault.Invalid, "invalid publication identifiers")
	}
	return response, nil
}
