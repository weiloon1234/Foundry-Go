package websocket

import (
	"context"
	"strings"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// maxClusterRevision is the largest revision an adapter may report: a Redis
// score is exact up to 2^53.
const maxClusterRevision = 1<<53 - 1

// framePosition is where a history publication sits in its scope: the
// incarnation (epoch), its revision and the revision of the scope's newest
// retained entry before it. The zero value is a frame without a position, which
// every event of a channel without history is.
type framePosition struct {
	epoch     string
	rev, prev uint64
}

// chainState is one live chain a hub follows: the incarnation and the last
// revision it processed for a scope. A chain that is not anchored takes the
// position of its next frame. State is O(1) per chain; nothing is buffered.
//
// floor is the head of the history read the chain was anchored from: a frame of
// the same incarnation at or below it is covered by that read, however late it
// reaches the receive loop, and is dropped from the chain check. It is zero for
// a chain anchored by a frame. awaitFirst marks a chain anchored from a read
// that found no history at all: its first frame must start the scope
// (prev_rev 0); anything else means an earlier frame was lost.
type chainState struct {
	epoch      string
	lastRev    uint64
	anchored   bool
	floor      uint64
	awaitFirst bool
}

func validEpoch(epoch string) bool {
	if len(epoch) != 32 || strings.Trim(epoch, "0") == "" {
		return false
	}
	for _, r := range epoch {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// chainKey names the chain a publication belongs to: its room, or the whole
// channel for a broadcast.
func chainKey(response Response) subscriptionKey {
	key := subscriptionKey{channel: response.Channel}
	if response.Room != nil {
		key.room, key.hasRoom = *response.Room, true
	}
	return key
}

func (h *Hub) retainsHistory(channel ChannelID) bool {
	definition := h.registry.channels[channel]
	return definition != nil && definition.replay.Messages > 0
}

// chainAffects reports whether a gap in chain affects a subscription key: a room
// chain only its room, the whole-channel chain every key of the channel.
func chainAffects(chain, key subscriptionKey) bool {
	if chain.hasRoom {
		return chain == key
	}
	return chain.channel == key.channel
}

// resyncKeyLocked pushes one resync frame to every active subscription of key.
func (h *Hub) resyncKeyLocked(key subscriptionKey, reason resyncReason) {
	connections := h.subscribers[key]
	if len(connections) == 0 {
		return
	}
	frame, err := h.encode(Response{Type: ResyncResponse, Channel: key.channel, Room: key.roomPointer()})
	if err != nil {
		// A subscriber that cannot be told must not keep a stream it cannot trust.
		for connection := range connections {
			connection.cancel()
		}
		return
	}
	for connection := range connections {
		connection.enqueueLocked(frame)
		h.countResyncLocked(key.channel, reason)
	}
}

// resyncChainLocked tells every active subscription a gap in the chain affects
// and flags the pending ones, which answer resync at promotion.
func (h *Hub) resyncChainLocked(chain subscriptionKey, reason resyncReason) {
	if chain.hasRoom {
		h.resyncKeyLocked(chain, reason)
	} else {
		for key := range h.channelKeys[chain.channel] {
			h.resyncKeyLocked(key, reason)
		}
	}
	for key, connections := range h.pendingSubscribers {
		if chainAffects(chain, key) {
			for _, pending := range connections {
				pending.lost = true
			}
		}
	}
}

// resyncHistoryLocked tells every active subscription of every channel with
// history to resync and flags every pending one: continuity is unknown.
func (h *Hub) resyncHistoryLocked(reason resyncReason) {
	for channel, keys := range h.channelKeys {
		if !h.retainsHistory(channel) {
			continue
		}
		for key := range keys {
			h.resyncKeyLocked(key, reason)
		}
	}
	for key, connections := range h.pendingSubscribers {
		if h.retainsHistory(key.channel) {
			for _, pending := range connections {
				pending.lost = true
			}
		}
	}
}

// unanchorChainsLocked makes every chain take the position of its next frame.
func (h *Hub) unanchorChainsLocked() {
	for _, state := range h.chains {
		state.anchored, state.floor, state.awaitFirst = false, 0, false
	}
}

// lostFrame handles an envelope of this namespace's version and policy that
// failed: a frame of unknown chain may have been lost.
func (h *Hub) lostFrame() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing || h.cluster == nil {
		return
	}
	h.unanchorChainsLocked()
	h.resyncHistoryLocked(resyncLiveGap)
}

// checkChainLocked applies the live chain rules to a history publication
// before it is routed: a frame is delivered when its incarnation is unchanged
// and it continues the chain; every other case pushes resync for the chain and
// then delivers the frame that revealed it.
func (h *Hub) checkChainLocked(response Response, position framePosition) {
	key := chainKey(response)
	state := h.chains[key]
	if state == nil {
		return // no active subscription needs the chain; pending ones verify at handoff
	}
	switch {
	case !state.anchored:
		if state.awaitFirst && position.prev != 0 {
			h.resyncChainLocked(key, resyncLiveGap)
		}
		state.epoch, state.lastRev, state.anchored = position.epoch, position.rev, true
		state.floor, state.awaitFirst = 0, false
	case position.epoch != state.epoch:
		h.resyncChainLocked(key, resyncLiveGap)
		state.epoch, state.lastRev, state.floor = position.epoch, position.rev, 0
	case position.rev <= state.floor:
		// Covered by the read the chain was anchored from: nothing to check.
	case position.rev <= state.lastRev:
		// An anomaly costs exactly one resync: the chain re-anchors at its next
		// frame instead of taking the lower revision and breaking on it.
		h.resyncChainLocked(key, resyncLiveGap)
		state.anchored, state.floor = false, 0
	case position.prev == state.lastRev || position.prev == 0:
		state.lastRev = position.rev
	default:
		h.resyncChainLocked(key, resyncLiveGap)
		state.lastRev = position.rev
	}
}

// pruneChainsLocked drops the chains no active subscription needs after the
// subscription of key left: its own room chain, and the whole-channel chain once
// the channel has no active subscription.
func (h *Hub) pruneChainsLocked(key subscriptionKey) {
	if key.hasRoom && len(h.subscribers[key]) == 0 {
		delete(h.chains, key)
	}
	if len(h.channelKeys[key.channel]) == 0 {
		delete(h.chains, subscriptionKey{channel: key.channel})
	}
}

// clusterRead is one validated distributed history read.
type clusterRead struct {
	epoch              string
	verdict            ResumeVerdict
	head               MessageID
	scopeRev, wholeRev uint64
	frames             []historyFrame
}

// handoffResult is the outcome of verifying the frames buffered since the
// reservation against the read, in one hold of hub.mu.
type handoffResult struct {
	frames []historyFrame
	reason resyncReason
	ok     bool
}

// verifyHandoffLocked decides whether a distributed read can be joined to the
// live frames buffered since the subscription's reservation. Frames the read
// covers are dropped; the rest must continue the read's chain without a gap and
// in the read's incarnation. Any mismatch is a resync and nothing is replayed.
func (h *Hub) verifyHandoffLocked(key subscriptionKey, read clusterRead, pending *pendingSubscription) handoffResult {
	if pending.generation != h.cluster.streamGeneration {
		return handoffResult{reason: resyncStreamGap}
	}
	if pending.lost {
		return handoffResult{reason: resyncLiveGap}
	}
	type chainRun struct {
		epoch string
		last  uint64
		head  uint64
	}
	runs := map[subscriptionKey]*chainRun{key: {epoch: read.epoch, last: read.scopeRev, head: read.scopeRev}}
	if key.hasRoom {
		runs[subscriptionKey{channel: key.channel}] = &chainRun{epoch: read.epoch, last: read.wholeRev, head: read.wholeRev}
	}
	var verified []historyFrame
	for _, frame := range pending.frames {
		run := runs[chainKey(frame.response)]
		if run == nil {
			return handoffResult{reason: resyncLiveGap}
		}
		if run.epoch == "" {
			// The read saw no history at all: nothing is covered and the chain
			// starts at 0 in the incarnation of its first frame.
			run.epoch = frame.position.epoch
		}
		if frame.position.epoch != run.epoch {
			return handoffResult{reason: resyncLiveGap}
		}
		if read.epoch != "" && frame.position.rev <= run.head {
			continue // covered by the read
		}
		if frame.position.prev != run.last && frame.position.prev != 0 {
			return handoffResult{reason: resyncLiveGap}
		}
		run.last = frame.position.rev
		verified = append(verified, frame)
	}
	return handoffResult{frames: verified, ok: true}
}

// anchorChainsLocked makes the subscription's chains tracked and anchored. A
// chain another subscription already follows keeps its state; the others
// anchor at the last frame of the handoff for that chain, or at the read's head
// when no later frame was seen. frames are the pending frames that count (the
// verified ones, or every buffered one after a resync).
func (h *Hub) anchorChainsLocked(key subscriptionKey, read clusterRead, frames []historyFrame) {
	anchor := func(chain subscriptionKey, head uint64) {
		state := h.chains[chain]
		if state == nil {
			state = &chainState{}
			h.chains[chain] = state
		}
		if state.anchored {
			return
		}
		epoch, rev := read.epoch, head
		for _, frame := range frames {
			if chainKey(frame.response) == chain && (frame.position.epoch != read.epoch || frame.position.rev > rev) {
				epoch, rev = frame.position.epoch, frame.position.rev
			}
		}
		state.epoch, state.lastRev, state.anchored = epoch, rev, epoch != ""
		state.floor, state.awaitFirst = 0, false
		if epoch == read.epoch {
			state.floor = head
		}
		state.awaitFirst = read.epoch == "" && epoch == ""
	}
	anchor(key, read.scopeRev)
	if key.hasRoom {
		anchor(subscriptionKey{channel: key.channel}, read.wholeRev)
	}
}

// decodeClusterRead validates an adapter's history answer against the request
// and decodes its entries. It runs inside the cluster call.
func (h *Hub) decodeClusterRead(ctx context.Context, subscription *subscriptionState, request HistoryRequest, result HistoryResult) (clusterRead, error) {
	replay := subscription.channel.replay
	invalid := func(message string) (clusterRead, error) {
		return clusterRead{}, safeerror.NewFault(fault.Invalid, message)
	}
	switch {
	case result.Epoch != "" && !validEpoch(result.Epoch):
		return invalid("cluster history has an invalid epoch")
	case result.Epoch == "" && (!result.Head.IsZero() || result.ScopeRevision != 0 || result.WholeRevision != 0 || len(result.Entries) != 0):
		return invalid("cluster history without an epoch holds state")
	case request.Resume.IsZero() != (result.Verdict == ResumeNotRequested) || result.Verdict > ResumeAfterBroadcast:
		return invalid("cluster history verdict does not match its request")
	case result.Head.IsZero() != (result.ScopeRevision == 0) || result.ScopeRevision > maxClusterRevision || result.WholeRevision > maxClusterRevision:
		return invalid("cluster history head or revision is invalid")
	case len(result.Entries) > replay.Messages:
		return invalid("cluster replay exceeds its count bound")
	case len(result.Entries) != 0 && result.Verdict != ResumeNotRequested && result.Verdict != ResumeAccepted:
		return invalid("cluster history returned entries without a resumed position")
	case result.Verdict == ResumeAfterBroadcast && !subscription.key.hasRoom:
		return invalid("cluster history reports a broadcast after a whole-channel position")
	case result.Verdict == ResumeAccepted && (result.Epoch == "" || result.Head.IsZero()):
		return invalid("cluster history accepts a position it does not retain")
	case result.Verdict == ResumeAccepted && len(result.Entries) == 0 && result.Head != request.Resume:
		return invalid("cluster history accepts a position that is not its head")
	case result.Verdict == ResumeAccepted && len(result.Entries) != 0 && (result.Entries[len(result.Entries)-1].MessageID != result.Head || result.Entries[len(result.Entries)-1].Revision != result.ScopeRevision):
		return invalid("cluster history resume does not end at its head")
	}
	read := clusterRead{epoch: result.Epoch, verdict: result.Verdict, head: result.Head, scopeRev: result.ScopeRevision, wholeRev: result.WholeRevision}
	if !subscription.key.hasRoom && read.wholeRev != read.scopeRev {
		return invalid("cluster history revisions disagree for a whole-channel scope")
	}
	// Entries are never newer than the heads the handoff trusts: a resume holds
	// only the scope's own entries, a fresh room read also the whole channel's.
	newest := read.scopeRev
	if read.verdict == ResumeNotRequested {
		newest = max(newest, read.wholeRev)
	}
	bytes, previous := 0, uint64(0)
	seen := make(map[MessageID]struct{}, len(result.Entries))
	for _, entry := range result.Entries {
		bytes += len(entry.Frame)
		if bytes > 2*replay.Bytes {
			return invalid("cluster replay exceeds its byte bound")
		}
		if entry.Revision == 0 || entry.Revision > maxClusterRevision || entry.Revision <= previous {
			return invalid("cluster history revisions are not ascending")
		}
		if entry.Revision > newest {
			return invalid("cluster history entry is newer than its head")
		}
		if _, duplicate := seen[entry.MessageID]; duplicate {
			return invalid("cluster history repeats a message id")
		}
		seen[entry.MessageID] = struct{}{}
		previous = entry.Revision
		frame := append([]byte(nil), entry.Frame...)
		response, err := h.decodePublication(ctx, frame)
		if err != nil {
			return clusterRead{}, err
		}
		if response.Channel != subscription.key.channel || response.MessageID != entry.MessageID {
			return invalid("cluster replay crossed channel boundaries")
		}
		if reaches(response, subscription.key) {
			read.frames = append(read.frames, historyFrame{response: response, data: frame})
		}
	}
	return read, nil
}
