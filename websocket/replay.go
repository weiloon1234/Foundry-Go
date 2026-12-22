package websocket

import (
	"container/list"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// ReplayConfig bounds the history a channel retains per scope: a room, or the
// channel as a whole, keeps its own recent events, so traffic in one room cannot
// evict another room's events. Zero disables history. The same history serves
// `replay: N` and a client's resume by the id of its last processed event; TTL
// is a duration in nanoseconds in Go/JSON metadata, not a reconnect cursor.
type ReplayConfig struct {
	// Messages is the most events each scope keeps: 1 to MaxReplayMessages. A hub also needs it below
	// Config.OutboundQueue and at most Config.DeduplicationEntries.
	Messages int `json:"messages"`
	// Bytes is the most encoded frame bytes each scope keeps: 1 to 4 MiB. A publication whose frame is
	// larger is refused.
	Bytes int `json:"bytes"`
	// TTL is how long an event is kept: 1ms to 24h in whole milliseconds.
	TTL time.Duration `json:"ttl"`
}

// Validate checks replay count, byte and whole-millisecond retention bounds. A zero
// configuration disables replay and is valid.
func (c ReplayConfig) Validate() error {
	if c == (ReplayConfig{}) {
		return nil
	}
	if c.Messages < 1 || c.Messages > MaxReplayMessages || c.Bytes < 1 || c.Bytes > 4<<20 || c.TTL < time.Millisecond || c.TTL > 24*time.Hour || c.TTL%time.Millisecond != 0 {
		return safeerror.NewFault(fault.Invalid, "invalid WebSocket replay bounds")
	}
	return nil
}

// historyFrame is a retained event. rev is a hub-local counter that orders
// events across scopes; it is never sent. A pending frame of a local hub carries
// its event's rev; one of a distributed hub carries the position its envelope
// named instead.
type historyFrame struct {
	response Response
	data     []byte
	expires  time.Time
	rev      uint64
	// position is the frame's place in its scope's live chain; only frames
	// that arrived through a distributed hub's fan-out carry one.
	position framePosition
}

// scopeHistory is the retained history of one scope, oldest first. Entries leave
// a scope oldest-first (expiry, count, bytes) or the whole scope leaves at once,
// so if an event is retained every later event of the scope is retained.
type scopeHistory struct {
	key    subscriptionKey
	frames []historyFrame
	// bytes is the sum of the encoded frames, bounded by ReplayConfig.Bytes;
	// held also counts the stored response payloads and feeds MaxHistoryBytes.
	bytes   int
	held    int64
	element *list.Element
}

func frameHeld(frame historyFrame) int64 { return int64(len(frame.data) + len(frame.response.Payload)) }

// These helpers run under hub.mu. Only one source owns local publication,
// replay routing and ID suppression; distributed receive feeds the same paths.

// dropScopeLocked removes a scope with all its entries.
func (h *Hub) dropScopeLocked(scope *scopeHistory) {
	delete(h.history, scope.key)
	order := h.historyOrder[scope.key.channel]
	order.Remove(scope.element)
	if order.Len() == 0 {
		delete(h.historyOrder, scope.key.channel)
	}
	h.historyBytes -= scope.held
}

// trimLocked removes the n oldest entries of a scope.
func (h *Hub) trimLocked(scope *scopeHistory, n int) {
	for i := 0; i < n; i++ {
		held := frameHeld(scope.frames[i])
		scope.bytes -= len(scope.frames[i].data)
		scope.held -= held
		h.historyBytes -= held
		scope.frames[i] = historyFrame{}
	}
	scope.frames = scope.frames[n:]
}

// liveScopeLocked returns the scope after removing its expired prefix, or nil
// when it retains nothing (the scope is then dropped).
func (h *Hub) liveScopeLocked(key subscriptionKey, now time.Time) *scopeHistory {
	scope := h.history[key]
	if scope == nil {
		return nil
	}
	expired := 0
	for expired < len(scope.frames) && !now.Before(scope.frames[expired].expires) {
		expired++
	}
	h.trimLocked(scope, expired)
	if len(scope.frames) == 0 {
		h.dropScopeLocked(scope)
		return nil
	}
	return scope
}

// pruneChannelLocked drops the channel's scopes that retain nothing. All
// scopes of a channel share one TTL, so the least recently appended scope
// expires first and the walk stops at the first scope with a live entry.
func (h *Hub) pruneChannelLocked(channel ChannelID, now time.Time) {
	for order := h.historyOrder[channel]; order != nil; order = h.historyOrder[channel] {
		if h.liveScopeLocked(order.Front().Value.(*scopeHistory).key, now) != nil {
			return
		}
	}
}

// evictScopeLocked drops a whole scope to enforce a bound and counts it.
func (h *Hub) evictScopeLocked(scope *scopeHistory) {
	channel := scope.key.channel
	h.dropScopeLocked(scope)
	h.counters.historyEvictions.Add(1)
	if metric := h.metrics[channel]; metric != nil {
		metric.historyEvictions.Add(1)
	}
}

// enforceHistoryBytesLocked evicts whole scopes, the one whose newest entry
// expires first, until the retained bytes fit MaxHistoryBytes. Construction
// refuses a registry whose worst case exceeds the budget, so this is a guard.
func (h *Hub) enforceHistoryBytesLocked() {
	for h.historyBytes > h.config.MaxHistoryBytes {
		var victim *scopeHistory
		for _, order := range h.historyOrder {
			candidate := order.Front().Value.(*scopeHistory)
			if victim == nil || candidate.frames[len(candidate.frames)-1].expires.Before(victim.frames[len(victim.frames)-1].expires) {
				victim = candidate
			}
		}
		if victim == nil {
			return
		}
		h.evictScopeLocked(victim)
	}
}

// retainLocked appends the event to its scope: a room's, or the channel's for a
// broadcast. A broadcast also moves the channel's watermark so that a room
// position older than it cannot be resumed. The caller has checked the frame
// against ReplayConfig.Bytes.
func (h *Hub) retainLocked(response Response, data []byte) {
	policy := h.registry.channels[response.Channel].replay
	if policy.Messages == 0 {
		return
	}
	now := time.Now()
	h.revision++
	key := subscriptionKey{channel: response.Channel}
	if response.Room != nil {
		key.room, key.hasRoom = *response.Room, true
	}
	h.pruneChannelLocked(response.Channel, now)
	scope := h.liveScopeLocked(key, now)
	if scope == nil {
		for order := h.historyOrder[response.Channel]; order != nil && order.Len() >= h.config.MaxHistoryScopes; order = h.historyOrder[response.Channel] {
			h.evictScopeLocked(order.Front().Value.(*scopeHistory))
		}
		scope = &scopeHistory{key: key}
		order := h.historyOrder[response.Channel]
		if order == nil {
			order = list.New()
			h.historyOrder[response.Channel] = order
		}
		scope.element = order.PushBack(scope)
		h.history[key] = scope
	}
	trim, bytes := 0, scope.bytes
	for trim < len(scope.frames) && (len(scope.frames)-trim >= policy.Messages || bytes+len(data) > policy.Bytes) {
		bytes -= len(scope.frames[trim].data)
		trim++
	}
	h.trimLocked(scope, trim)
	frame := historyFrame{response: response, data: data, expires: now.Add(policy.TTL), rev: h.revision}
	scope.frames = append(scope.frames, frame)
	scope.bytes += len(data)
	scope.held += frameHeld(frame)
	h.historyBytes += frameHeld(frame)
	h.historyOrder[response.Channel].MoveToBack(scope.element)
	if response.Room == nil {
		h.broadcasts[response.Channel] = h.revision
	}
	h.enforceHistoryBytesLocked()
}

func reaches(response Response, key subscriptionKey) bool {
	return response.Channel == key.channel && (response.Room == nil || (key.hasRoom && *response.Room == key.room))
}

// historyRead is the answer of a subscribe to its history: the continuity
// status, the newest retained event id of the subscription's own scope and the
// events to replay in order.
type historyRead struct {
	status SubscriptionStatus
	reason resyncReason
	head   MessageID
	frames []historyFrame
}

// readHistoryLocked answers a local subscribe from history in one hold of
// hub.mu. With resume it applies the answer rule: resumed only if the id is
// retained in the scope and, for a room, no broadcast was appended after it;
// otherwise resync with its reason. Without resume it replays the newest count
// events that reach the subscription, merging a room with the channel scope.
// head never depends on count, and a broadcast is never a room's head.
func (h *Hub) readHistoryLocked(key subscriptionKey, replay ReplayConfig, resume *MessageID, count int) historyRead {
	read := historyRead{status: SubscriptionFresh}
	if replay.Messages == 0 {
		if resume != nil {
			read.status, read.reason = SubscriptionResync, resyncNoHistory
		}
		return read
	}
	now := time.Now()
	own := h.liveScopeLocked(key, now)
	if own != nil {
		read.head = own.frames[len(own.frames)-1].response.MessageID
	}
	if resume != nil {
		read.status = SubscriptionResync
		position := -1
		if own != nil {
			for i := range own.frames {
				if own.frames[i].response.MessageID == *resume {
					position = i
					break
				}
			}
		}
		switch {
		case position < 0:
			read.reason = resyncNotRetained
		case key.hasRoom && h.broadcasts[key.channel] > own.frames[position].rev:
			read.reason = resyncBroadcast
		default:
			read.status = SubscriptionResumed
			read.frames = append([]historyFrame(nil), own.frames[position+1:]...)
		}
		return read
	}
	if count == 0 {
		return read
	}
	var ownFrames, wholeFrames []historyFrame
	if own != nil {
		ownFrames = own.frames
	}
	if key.hasRoom {
		if whole := h.liveScopeLocked(subscriptionKey{channel: key.channel}, now); whole != nil {
			wholeFrames = whole.frames
		}
	}
	read.frames = newestMerged(ownFrames, wholeFrames, count)
	return read
}

// newestMerged returns the newest count events of two scopes in revision order.
func newestMerged(a, b []historyFrame, count int) []historyFrame {
	result := make([]historyFrame, 0, min(count, len(a)+len(b)))
	i, j := len(a)-1, len(b)-1
	for len(result) < count && (i >= 0 || j >= 0) {
		if j < 0 || (i >= 0 && a[i].rev > b[j].rev) {
			result = append(result, a[i])
			i--
		} else {
			result = append(result, b[j])
			j--
		}
	}
	for left, right := 0, len(result)-1; left < right; left, right = left+1, right-1 {
		result[left], result[right] = result[right], result[left]
	}
	return result
}

// fitsLocked reports whether a subscribe's answer, its replayed frames and its
// buffered live frames fit the connection's queue slots and byte budget and
// the hub's byte budget without disconnecting anything. The distributed hub
// asks the same question before it enqueues a replay.
func (c *connectionState) fitsLocked(frames int, bytes int64) bool {
	return frames <= cap(c.outbound)-len(c.outbound) &&
		c.queuedBytes.Load()+bytes <= int64(c.hub.config.MaxQueuedBytes) &&
		c.hub.queuedBytes.Load()+bytes <= c.hub.config.MaxTotalQueuedBytes
}

// recordDeliveredLocked remembers a delivered event id for live-frame suppression.
func (c *connectionState) recordDeliveredLocked(id MessageID) {
	if c.seen == nil {
		c.seen = make(map[MessageID]bool)
	}
	if c.seen[id] {
		return // the ring never holds an id twice, so evicting one entry cannot forget a live id
	}
	if len(c.seenOrder) == c.hub.config.DeduplicationEntries {
		delete(c.seen, c.seenOrder[c.seenNext])
		c.seenOrder[c.seenNext] = id
		c.seenNext = (c.seenNext + 1) % len(c.seenOrder)
	} else {
		c.seenOrder = append(c.seenOrder, id)
	}
	c.seen[id] = true
}

// encodeReplayed encodes an event with its replayed marker.
func (h *Hub) encodeReplayed(response Response) ([]byte, error) {
	response.Replayed = true
	return h.encode(response)
}

// deliverPublicationLocked queues a live event unless this connection already
// received that id (a broadcast reaching it through two keys, a duplicate stream
// delivery, or a buffered frame that a replay already delivered).
func (c *connectionState) deliverPublicationLocked(response Response, data []byte) bool {
	if c.seen[response.MessageID] {
		return false
	}
	if !c.enqueueLocked(data) {
		return false
	}
	c.recordDeliveredLocked(response.MessageID)
	if metric := c.hub.metrics[response.Channel]; metric != nil {
		metric.delivered.Add(1)
	}
	return true
}

// deliverReplayedLocked queues an event of a verified replay, already encoded
// with its replayed marker. A replay belongs to one subscription and is written
// once per subscribe: it is not suppressed by ids the connection delivered
// earlier (a client that unsubscribes and resumes on one connection needs it),
// but its ids are recorded so a buffered live copy of the same event is dropped.
func (c *connectionState) deliverReplayedLocked(response Response, data []byte, resumed bool) bool {
	if !c.enqueueLocked(data) {
		return false
	}
	c.recordDeliveredLocked(response.MessageID)
	if metric := c.hub.metrics[response.Channel]; metric != nil {
		metric.delivered.Add(1)
		metric.replayed.Add(1)
		if resumed {
			metric.resumeReplayed.Add(1)
		}
	}
	if resumed {
		c.hub.counters.resumeReplayed.Add(1)
	}
	return true
}

// routePublicationLocked visits only indexed subscribers of the publication's
// exact room, or of every key in its channel for a broadcast. A generation mark
// delivers once per connection despite overlapping whole-channel/room keys.
func (h *Hub) routePublicationLocked(response Response, data []byte, except ConnectionID, position framePosition) {
	h.routeGeneration++
	generation := h.routeGeneration
	excluded := h.connections[except]
	if excluded != nil {
		excluded.routeGeneration = generation
	}
	deliver := func(key subscriptionKey) {
		for connection := range h.subscribers[key] {
			if connection.routeGeneration != generation {
				connection.routeGeneration = generation
				connection.deliverPublicationLocked(response, data)
			}
		}
	}
	if response.Room == nil {
		for key := range h.channelKeys[response.Channel] {
			deliver(key)
		}
	} else {
		deliver(subscriptionKey{channel: response.Channel, room: *response.Room, hasRoom: true})
	}
	// Pending admissions are transient and each buffers for itself: a connection
	// active on one room and pending on another still buffers a broadcast for
	// the pending one, and the copy is dropped at promotion when the active
	// subscription already delivered it. Only the excluded connection is skipped.
	for key, connections := range h.pendingSubscribers {
		if !reaches(response, key) {
			continue
		}
		for connection, pending := range connections {
			if connection != excluded {
				connection.bufferPendingLocked(pending, response, data, position)
			}
		}
	}
}
