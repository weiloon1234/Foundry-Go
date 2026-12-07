package websocket

import (
	"context"
	"time"

	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/errorgraph"
)

// joinCluster joins the authority and, for a channel with history, reads the
// scope's history in the same call. resume is the position of a resume request.
func (c *connectionState) joinCluster(ctx context.Context, subscription *subscriptionState, data []byte, count int, resume *MessageID) (clusterRead, PresenceSnapshot, error) {
	h := c.hub
	state := h.cluster
	var presence PresenceSnapshot
	var read clusterRead
	err := h.clusterCall(ctx, func(ctx context.Context) error {
		membership := ClusterMembership{Scope: subscription.key.scope(), Subject: subscription.subjectID, Presence: subscription.member != "", Data: data}
		var err error
		presence, err = state.backend.WebSocketJoin(ctx, state.key, state.instance, c.id, membership)
		replaced := false
		if err != nil && isMembershipConflict(err) {
			// Release the authority's conflicting record for this connection
			// before joining with the new one.
			if err := state.backend.WebSocketLeave(ctx, state.key, state.instance, c.id, membership.Scope); err != nil {
				return err
			}
			replaced = true
			presence, err = state.backend.WebSocketJoin(ctx, state.key, state.instance, c.id, membership)
		}
		if err != nil {
			return err
		}
		if subscription.member != "" {
			presence, err = h.validateClusterPresence(ctx, subscription.key, presence)
			if err != nil {
				return err
			}
		}
		if subscription.channel.replay.Messages > 0 {
			// One read inside the join, also for replay: 0 (it returns the head and
			// the chain anchors in a constant number of commands).
			request := HistoryRequest{Scope: subscription.key.scope(), Policy: subscription.channel.replay, Count: count}
			if resume != nil {
				request.Resume = *resume
			}
			result, err := state.backend.WebSocketHistory(ctx, state.key, request)
			if err != nil {
				return err
			}
			if read, err = h.decodeClusterRead(ctx, subscription, request, result); err != nil {
				return err
			}
			if len(read.frames) > count && resume == nil {
				read.frames = read.frames[len(read.frames)-count:]
			}
		}
		if subscription.member != "" || replaced {
			scope := subscription.key.scope()
			return h.publishEnvelope(ctx, clusterEnvelope{Kind: clusterPresenceChanged, Scope: &scope})
		}
		return nil
	})
	return read, presence, err
}

// isMembershipConflict inspects an adapter error with the bounded walker; it
// runs inside clusterCall's callback isolation.
func isMembershipConflict(err error) bool {
	found := false
	errorgraph.Walk(err, func(current error) bool {
		found = errorgraph.Matches(current, MembershipConflict)
		return !found
	})
	return found
}
func (c *connectionState) leaveCluster(ctx context.Context, subscription *subscriptionState) (bool, error) {
	if !subscription.clusterJoined {
		return false, nil
	}
	h := c.hub
	state := h.cluster
	scope := subscription.key.scope()
	left := false
	err := h.clusterCall(ctx, func(ctx context.Context) error {
		if err := state.backend.WebSocketLeave(ctx, state.key, state.instance, c.id, scope); err != nil {
			return err
		}
		left = true
		return nil
	})
	if left {
		return true, nil
	}
	if subscription.member != "" {
		c.failedLeavePresence = &scope
	}
	h.mu.Lock()
	c.startRetryDrainLocked()
	h.mu.Unlock()
	return false, err
}

func (h *Hub) notifyPresenceLeave(ctx context.Context, scope Scope) {
	ctx, cancel := context.WithTimeout(ctx, h.cluster.config.OperationTimeout)
	defer cancel()
	err := callback.Isolated("WebSocket presence notification", func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return h.publishEnvelope(ctx, clusterEnvelope{Kind: clusterPresenceChanged, Scope: &scope})
	})
	if err != nil {
		h.clusterDegraded(err)
	}
}

// touchCluster renews this connection's lease. A transient authority failure is
// tolerated until the last renewed lease would expire; lost ownership (expired or
// reassigned record) or a terminal fault disconnects the connection.
func (c *connectionState) touchCluster(now time.Time) bool {
	h := c.hub
	state := h.cluster
	// A renewal ends before the next one is due; its own deadline is a
	// transient authority delay like any other, never a lost lease.
	ctx, cancel := context.WithTimeout(c.ctx, min(state.config.ConnectionTTL/3, state.config.OperationTimeout))
	defer cancel()
	err := h.clusterCall(ctx, func(ctx context.Context) error {
		if c.closeStatus.Load() != 0 {
			return codeFailure(Stopping)
		}
		return state.backend.WebSocketTouch(ctx, state.key, state.instance, c.id)
	})
	if c.closeStatus.Load() != 0 {
		return false
	}
	transient := clusterCode(err) == Unavailable
	if err != nil && !transient && c.ctx.Err() == nil && ctx.Err() != nil {
		h.clusterDegraded(err)
		transient = true
	}
	switch {
	case err == nil:
		c.leaseUntil = now.Add(state.config.ConnectionTTL)
		return true
	case c.ctx.Err() != nil:
		return false
	case transient && time.Now().Add(state.config.OperationTimeout).Before(c.leaseUntil):
		return true
	default:
		c.cancel()
		return false
	}
}

// Disconnect releases every remote membership in one atomic operation before
// per-channel domain cleanup. A failed release is counted and reconciled: the
// lease expires by TTL and affected presence scopes are refreshed locally.
func (c *connectionState) closeCluster(subscriptions []*subscriptionState) {
	if !c.clusterOpened {
		return
	}
	c.clusterOpened = false
	h := c.hub
	state := h.cluster
	var scopes []Scope
	if c.failedLeavePresence != nil {
		scopes = append(scopes, *c.failedLeavePresence)
	}
	for _, subscription := range subscriptions {
		if subscription.member != "" {
			scopes = append(scopes, subscription.key.scope())
		}
	}
	err := h.clusterCall(context.Background(), func(ctx context.Context) error {
		if err := state.backend.WebSocketClose(ctx, state.key, state.instance, c.id); err != nil {
			return err
		}
		for i := range scopes {
			if err := h.publishEnvelope(ctx, clusterEnvelope{Kind: clusterPresenceChanged, Scope: &scopes[i]}); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		return
	}
	h.counters.cleanupFailures.Add(1)
	h.mu.Lock()
	marked := false
	for _, scope := range scopes {
		marked = h.markPresenceLocked(scope.key()) || marked
	}
	h.mu.Unlock()
	if marked {
		h.wakePresence()
	}
}
