package websocket

import "context"

func (c *connectionState) subscribe(ctx context.Context, request Request, key subscriptionKey, channel *channelDefinition, access accessResult) (Response, error) {
	replayCount := channel.replay.Messages
	if request.Replay != nil {
		replayCount = *request.Replay
	}
	if request.Resume != nil {
		replayCount = 0 // a resume replays from its position, never a count
	}
	if replayCount > channel.replay.Messages {
		return Response{}, codeFailure(Malformed)
	}
	subscription := &subscriptionState{key: key, channel: channel, subject: access.reference, origin: access.origin, access: access.retained()}
	if channel.private {
		var err error
		subscription.subjectID, err = memberID(access.reference)
		if err != nil {
			return Response{}, err
		}
	}
	var data []byte
	if channel.member != nil {
		subscription.member = subscription.subjectID
		limits := c.hub.config.Payload
		limits.Bytes = c.hub.config.MaxMemberBytes
		var err error
		data, err = channel.member(ctx, access, limits)
		if err != nil {
			return Response{}, err
		}
	}
	subjectFull := false
	defer func() {
		if subjectFull {
			c.hub.limitReached(&c.hub.counters.subjectLimit, "max_connections_per_subject", c.hub.config.MaxConnectionsPerSubject)
		}
	}()
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.hub.closing || c.ctx.Err() != nil {
			return codeFailure(Stopping)
		}
		if c.subscriptions[key] != nil {
			return codeFailure(AlreadySubscribed)
		}
		if len(c.subscriptions) >= c.hub.config.MaxSubscriptions {
			return codeFailure(CapacityExceeded)
		}
		if subscription.subjectID != "" && !c.subjectAllowedLocked(subscription.subjectID) {
			subjectFull = true
			return codeFailure(CapacityExceeded)
		}
		if subscription.member != "" {
			if c.hub.cluster == nil {
				group, exists := c.hub.presence[key]
				if !exists && len(c.hub.presence) >= c.hub.config.MaxPresenceScopes {
					return codeFailure(CapacityExceeded)
				}
				if group[subscription.member] == nil && len(group) >= c.hub.config.MaxPresenceMembers {
					return codeFailure(CapacityExceeded)
				}
			} else if _, exists := c.hub.clusterPresence[key]; !exists && len(c.hub.clusterPresence) >= c.hub.config.MaxPresenceScopes {
				return codeFailure(CapacityExceeded)
			}
		}
		return nil
	}
	c.hub.mu.Lock()
	err := check()
	if err == nil && c.hub.cluster != nil && channel.replay.Messages > 0 && !c.hub.cluster.streaming {
		// The read could not be joined to live frames while the fan-out stream is down.
		err = codeFailure(Unavailable)
	}
	if err == nil {
		c.reservePendingLocked(subscription)
	}
	c.hub.mu.Unlock()
	if err != nil {
		return Response{}, err
	}
	admitted, joined := false, false
	defer func() {
		if !admitted {
			c.hub.mu.Lock()
			c.dropPendingLocked(key)
			c.hub.mu.Unlock()
			if joined {
				c.leave(subscription)
			}
		}
	}()
	if err := channel.join(ctx, c.hub, c.id, access); err != nil {
		return Response{}, err
	}
	joined = true
	var clusterRead clusterRead
	var presence PresenceSnapshot
	if c.hub.cluster != nil {
		subscription.clusterJoined = true // An uncertain join still needs compensation.
		clusterRead, presence, err = c.joinCluster(ctx, subscription, data, replayCount, request.Resume)
		if err != nil {
			return Response{}, err
		}
	}
	c.hub.mu.Lock()
	defer c.hub.mu.Unlock()
	if err := check(); err != nil {
		return Response{}, err
	}
	pending := c.pending[key]
	c.hub.promotePendingLocked(c, subscription, pending)
	admitted = true
	var changed *MemberFrame
	kind := PresenceJoined
	if subscription.member != "" && c.hub.cluster == nil {
		group := c.hub.presence[key]
		member := group[subscription.member]
		if member == nil {
			member = &presenceMember{data: data, connections: make(map[ConnectionID]bool)}
			group[subscription.member] = member
		} else {
			kind = PresenceUpdated
			member.data = data
		}
		member.connections[c.id] = true
		changed = &MemberFrame{ID: subscription.member, Data: member.data, Connections: len(member.connections)}
	}
	var read historyRead
	distributed := c.hub.cluster != nil && channel.replay.Messages > 0
	var handoff handoffResult
	if distributed {
		handoff = c.hub.verifyHandoffLocked(key, clusterRead, pending)
		read = c.hub.distributedRead(clusterRead, handoff)
	} else {
		// A local hub reads its own history; a channel without history answers
		// fresh, or resync (no_history) to a resume, without any read.
		read = c.hub.readHistoryLocked(key, channel.replay, request.Resume, replayCount)
	}
	response := Response{Type: Subscribed, ID: request.ID, Channel: request.Channel, Room: request.Room, Status: read.status, Head: read.head}
	if channel.member != nil {
		if c.hub.cluster == nil {
			response.Members = c.hub.memberFrames(key)
		} else {
			current := c.hub.clusterPresence[key]
			if current.Revision > presence.Revision {
				presence = current
			}
			response.Members = presence.Members
		}
	}
	encoded, err := c.hub.encode(response)
	if err != nil {
		c.cancel()
		return Response{}, err
	}
	live := pendingFrames(distributed, handoff, pending, read.frames)
	replayed := make([][]byte, 0, len(read.frames))
	if read.status != SubscriptionResync {
		bytes := int64(len(encoded))
		for _, frame := range read.frames {
			data, err := c.hub.encodeReplayed(frame.response)
			if err != nil {
				c.cancel()
				return Response{}, err
			}
			replayed = append(replayed, data)
			bytes += int64(len(data))
		}
		for _, frame := range live {
			bytes += int64(len(frame.data))
		}
		// A resume or a replay that does not fit the queues answers resync
		// instead of disconnecting the subscriber by its own replay.
		if (request.Resume != nil || len(read.frames) > 0) && !c.fitsLocked(1+len(read.frames)+len(live), bytes) {
			read.status, read.reason = SubscriptionResync, resyncBudget
			response.Status = read.status
			if encoded, err = c.hub.encode(response); err != nil {
				c.cancel()
				return Response{}, err
			}
		}
	}
	c.enqueueLocked(encoded)
	if distributed {
		// A verified outcome anchors each chain at its last verified frame; a
		// resync anchors at the last buffered frame, as the client's reload covers
		// everything up to the answer.
		anchoring := handoff.frames
		if read.status == SubscriptionResync {
			anchoring = pending.frames
		}
		c.hub.anchorChainsLocked(key, clusterRead, anchoring)
	}
	if read.status == SubscriptionResync {
		// The subscription is live from now; the client reloads its state, which
		// covers every event published before this answer.
		c.hub.countResyncLocked(key.channel, read.reason)
	} else {
		for i, frame := range read.frames {
			c.deliverReplayedLocked(frame.response, replayed[i], read.status == SubscriptionResumed)
		}
		for _, frame := range live {
			c.deliverPublicationLocked(frame.response, frame.data)
		}
		if read.status == SubscriptionResumed {
			c.hub.countResumedLocked(key.channel)
		}
	}
	if changed != nil {
		c.hub.presenceChangedLocked(key, kind, *changed)
	}
	if subscription.member != "" && c.hub.cluster != nil {
		c.hub.applyPresenceLocked(key, presence)
	}
	return Response{}, nil
}

// pendingFrames are the live frames buffered since reservation that the answer
// delivers after the replay. A distributed hub delivers those its handoff
// verified. A local hub delivers those published after the newest replayed
// event: an older one, left out by the replay count or a retention bound, would
// arrive out of publication order. Both slices are in publication order.
func pendingFrames(distributed bool, handoff handoffResult, pending *pendingSubscription, replay []historyFrame) []historyFrame {
	if distributed {
		return handoff.frames
	}
	if len(replay) == 0 {
		return pending.frames
	}
	newest, first := replay[len(replay)-1].rev, 0
	for first < len(pending.frames) && pending.frames[first].rev <= newest {
		first++
	}
	return pending.frames[first:]
}

// distributedRead turns a validated adapter read and its handoff verification
// into the answer: the adapter's verdict first, then the handoff.
func (h *Hub) distributedRead(read clusterRead, handoff handoffResult) historyRead {
	answer := historyRead{head: read.head}
	switch {
	case read.verdict == ResumeNotRetained:
		answer.status, answer.reason = SubscriptionResync, resyncNotRetained
	case read.verdict == ResumeAfterBroadcast:
		answer.status, answer.reason = SubscriptionResync, resyncBroadcast
	case !handoff.ok:
		answer.status, answer.reason = SubscriptionResync, handoff.reason
	case read.verdict == ResumeAccepted:
		answer.status, answer.frames = SubscriptionResumed, read.frames
	default:
		answer.status, answer.frames = SubscriptionFresh, read.frames
	}
	return answer
}

// countResyncLocked counts a resync answer under its single reason, for the hub
// and for the channel.
func (h *Hub) countResyncLocked(channel ChannelID, reason resyncReason) {
	h.counters.resyncs.add(reason)
	if metric := h.metrics[channel]; metric != nil {
		metric.resyncs.add(reason)
	}
}

// countResumedLocked counts a subscription answered resumed.
func (h *Hub) countResumedLocked(channel ChannelID) {
	h.counters.resumed.Add(1)
	if metric := h.metrics[channel]; metric != nil {
		metric.resumed.Add(1)
	}
}
func (c *connectionState) removeLocked(subscription *subscriptionState) {
	delete(c.subscriptions, subscription.key)
	c.hub.unindexSubscriptionLocked(c, subscription.key)
	c.hub.trackSubjectLocked(c, subscription.subjectID, -1)
	if subscription.member == "" {
		return
	}
	if c.hub.cluster != nil {
		c.hub.releasePresenceScopeLocked(subscription.key)
		return
	}
	group := c.hub.presence[subscription.key]
	member := group[subscription.member]
	if member == nil {
		return
	}
	delete(member.connections, c.id)
	frame := MemberFrame{ID: subscription.member, Data: member.data, Connections: len(member.connections)}
	kind := PresenceUpdated
	if frame.Connections == 0 {
		delete(group, subscription.member)
		kind = PresenceLeft
	}
	c.hub.releasePresenceScopeLocked(subscription.key)
	c.hub.presenceChangedLocked(subscription.key, kind, frame)
}
func (h *Hub) presenceChangedLocked(key subscriptionKey, kind ResponseType, member MemberFrame) {
	frame, err := h.encode(Response{Type: kind, Channel: key.channel, Room: key.roomPointer(), Member: &member})
	if err != nil {
		return
	}
	for connection := range h.subscribers[key] {
		connection.enqueueLocked(frame)
	}
}

// Subscription indexes are maintained with every hub.mu mutation so routing
// and presence notification visit only matching connections.
func (h *Hub) indexSubscriptionLocked(c *connectionState, key subscriptionKey) {
	connections := h.subscribers[key]
	if connections == nil {
		connections = make(map[*connectionState]struct{})
		h.subscribers[key] = connections
		keys := h.channelKeys[key.channel]
		if keys == nil {
			keys = make(map[subscriptionKey]struct{})
			h.channelKeys[key.channel] = keys
		}
		keys[key] = struct{}{}
	}
	connections[c] = struct{}{}
}
func (h *Hub) unindexSubscriptionLocked(c *connectionState, key subscriptionKey) {
	connections := h.subscribers[key]
	delete(connections, c)
	if len(connections) == 0 {
		delete(h.subscribers, key)
		keys := h.channelKeys[key.channel]
		delete(keys, key)
		if len(keys) == 0 {
			delete(h.channelKeys, key.channel)
		}
	}
	h.pruneChainsLocked(key)
}
