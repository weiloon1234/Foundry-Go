package websocket

import (
	"context"
	"sync/atomic"

	"github.com/weiloon1234/Foundry-Go/auth"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/callback"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

type channelCounters struct {
	incoming, accepted, completed, failures, published, delivered, replayed atomic.Uint64
	historyCounters
}

// historyCounters are the resume outcome and history maintenance counters of a
// hub and of each channel.
type historyCounters struct {
	resumed, resumeReplayed, historyEvictions, scopeRepairs atomic.Uint64
	resyncs                                                 resyncCounters
}

// resyncReason is the closed list of reasons a subscription answers resync.
// Reasons are counters only and never reach a client.
type resyncReason uint8

const (
	// resyncNotRetained: the id is not retained in the scope (trimmed, expired,
	// evicted, another scope or channel, a restarted hub, an invalid scope).
	resyncNotRetained resyncReason = iota
	// resyncNoHistory: the channel retains no history.
	resyncNoHistory
	// resyncBroadcast: a channel-wide broadcast was appended after the position.
	resyncBroadcast
	// resyncBudget: the replay does not fit the connection's or hub's queues.
	resyncBudget
	// resyncLiveGap: a live frame was lost or the incarnation changed.
	resyncLiveGap
	// resyncStreamGap: the fan-out stream broke during the handoff, or, with
	// RetainConnectionsOnGap, while the subscription stayed open.
	resyncStreamGap
)

type resyncCounters struct {
	notRetained, noHistory, broadcast, budget, liveGap, streamGap atomic.Uint64
}

func (c *resyncCounters) add(reason resyncReason) {
	switch reason {
	case resyncNotRetained:
		c.notRetained.Add(1)
	case resyncNoHistory:
		c.noHistory.Add(1)
	case resyncBroadcast:
		c.broadcast.Add(1)
	case resyncBudget:
		c.budget.Add(1)
	case resyncLiveGap:
		c.liveGap.Add(1)
	case resyncStreamGap:
		c.streamGap.Add(1)
	}
}
func (c *resyncCounters) load() ResyncCounts {
	return ResyncCounts{NotRetained: c.notRetained.Load(), NoHistory: c.noHistory.Load(), Broadcast: c.broadcast.Load(), Budget: c.budget.Load(), LiveGap: c.liveGap.Load(), StreamGap: c.streamGap.Load()}
}

// ResyncCounts counts the subscriptions that answered resync, by reason.
type ResyncCounts struct {
	// NotRetained: the id was not retained in the scope.
	NotRetained uint64
	// NoHistory: the channel retains no history.
	NoHistory uint64
	// Broadcast: a channel-wide broadcast was appended after the position.
	Broadcast uint64
	// Budget: the replay did not fit the connection or hub queue budgets.
	Budget uint64
	// LiveGap: a live frame was lost or the history incarnation changed.
	LiveGap uint64
	// StreamGap: the fan-out stream broke during a handoff, or, with
	// RetainConnectionsOnGap, while the subscription stayed open.
	StreamGap uint64
}

// Total returns the number of resync answers over every reason.
func (r ResyncCounts) Total() uint64 {
	return r.NotRetained + r.NoHistory + r.Broadcast + r.Budget + r.LiveGap + r.StreamGap
}

// ChannelSnapshot reports one channel's subscription count and message counters.
type ChannelSnapshot struct {
	ID                                                                      ChannelID
	Subscriptions                                                           int
	Incoming, Accepted, Completed, Failures, Published, Delivered, Replayed uint64
	// Resumed counts subscriptions answered resumed; ResumeReplayed the events
	// those answers replayed. Resyncs counts resync answers by reason.
	Resumed, ResumeReplayed uint64
	Resyncs                 ResyncCounts
	// HistoryEvictions counts scopes evicted whole by the scope cap or the byte
	// budget; ScopeRepairs counts invalid scopes deleted by the publishing process.
	HistoryEvictions, ScopeRepairs uint64
}

// Diagnostics reports hub resources, failure counters and per-channel statistics.
type Diagnostics struct {
	Runtime                                                         Snapshot
	QueuedFrames, QueuedBytes                                       int
	HeartbeatFailures, RateRejected, Revocations, ForcedDisconnects uint64
	// CleanupFailures counts cluster membership releases or stream closes that
	// failed; leases expire by TTL and presence is reconciled.
	CleanupFailures uint64
	Channels        []ChannelSnapshot
}

// Diagnose requires both a typed authenticated guard and explicit management
// policy. No public HTTP endpoint is installed. Compose with the existing HTTP
// authentication adapter; its scope determines the administrative subject.
func Diagnose[M any](ctx context.Context, hub *Hub, guard auth.Guard[M], authorize func(context.Context, M) error) (Diagnostics, error) {
	if authorize == nil {
		return Diagnostics{}, safeerror.NewFault(fault.Invalid, "WebSocket diagnostics require an authorization policy")
	}
	ctx, finish, err := hub.operation(ctx)
	if err != nil {
		return Diagnostics{}, err
	}
	defer finish()
	err = callback.Isolated("WebSocket diagnostics authorization", func() error {
		subject, err := guard.Require(ctx)
		if err != nil {
			return err
		}
		if err := authorize(ctx, subject); err != nil {
			return err
		}
		return ctx.Err()
	})
	if err != nil {
		return Diagnostics{}, err
	}
	return hub.diagnostics(), nil
}
func (h *Hub) diagnostics() Diagnostics {
	h.mu.Lock()
	result := Diagnostics{Runtime: h.snapshotLocked(), Channels: make([]ChannelSnapshot, 0, len(h.registry.ordered))}
	subscriptions := make(map[ChannelID]int, len(h.registry.channels))
	for key, connections := range h.subscribers {
		subscriptions[key.channel] += len(connections)
	}
	for _, connection := range h.connections {
		result.QueuedFrames += len(connection.outbound)
		for _, pending := range connection.pending {
			result.QueuedFrames += len(pending.frames)
		}
	}
	h.mu.Unlock()
	result.QueuedBytes = int(h.queuedBytes.Load())
	result.HeartbeatFailures, result.RateRejected = h.counters.heartbeatFailures.Load(), h.counters.rateRejected.Load()
	result.Revocations, result.ForcedDisconnects = h.counters.revocations.Load(), h.counters.forcedDisconnects.Load()
	result.CleanupFailures = h.counters.cleanupFailures.Load()
	for _, channel := range h.registry.ordered {
		metric := h.metrics[channel.id]
		result.Channels = append(result.Channels, ChannelSnapshot{ID: channel.id, Subscriptions: subscriptions[channel.id], Incoming: metric.incoming.Load(), Accepted: metric.accepted.Load(), Completed: metric.completed.Load(), Failures: metric.failures.Load(), Published: metric.published.Load(), Delivered: metric.delivered.Load(), Replayed: metric.replayed.Load(),
			Resumed: metric.resumed.Load(), ResumeReplayed: metric.resumeReplayed.Load(), Resyncs: metric.resyncs.load(), HistoryEvictions: metric.historyEvictions.Load(), ScopeRepairs: metric.scopeRepairs.Load()})
	}
	return result
}
