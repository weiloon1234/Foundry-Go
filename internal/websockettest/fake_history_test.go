package websockettest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/pubsub"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

// history is the fake authority's retained history, with the semantics the
// design gives the real one: an append is atomic with its publication, each
// scope keeps its own bounded prefix, one namespace epoch and a revision counter
// order everything, and a broadcast watermark guards room resumes. It is guarded
// by fakeCluster.mu.
type history struct {
	epoch     string
	revision  uint64
	scopes    map[string]*fakeScope
	order     map[ws.ChannelID][]string // scope hashes, least recently appended first
	watermark map[ws.ChannelID]uint64
	// Fault hooks.
	dropNext  int // history envelopes appended but never delivered
	holdNext  int // history envelopes appended but kept back until deliverHeld
	held      []heldEnvelope
	loseReply int // publications that ran whose reply is lost
	repair    int // publications that report a repaired scope
	gates     map[string]*gate
	// Observations.
	requests []ws.PublishRequest
}

type heldEnvelope struct {
	topic pubsub.Channel
	data  []byte
}

type fakeScope struct {
	entries   []ws.HistoryEntry
	deadlines []time.Time
	bytes     int
}

func newHistory() history {
	return history{scopes: make(map[string]*fakeScope), order: make(map[ws.ChannelID][]string), watermark: make(map[ws.ChannelID]uint64), gates: make(map[string]*gate)}
}

// gate pauses the first call of an operation, before its work or after it.
type gate struct {
	after       bool
	fired       bool
	reached     chan struct{}
	open        chan struct{}
	releaseOnce sync.Once
}

// hold pauses the next call of op (before its work, or after it was computed)
// until release; reached is closed when that call is paused.
func (f *fakeCluster) hold(op string, after bool) *gate {
	g := &gate{after: after, reached: make(chan struct{}), open: make(chan struct{})}
	f.mu.Lock()
	f.gates[op] = g
	f.mu.Unlock()
	return g
}
func (g *gate) release() { g.releaseOnce.Do(func() { close(g.open) }) }
func (f *fakeCluster) pause(ctx context.Context, op string, after bool) error {
	f.mu.Lock()
	g := f.gates[op]
	if g == nil || g.after != after || g.fired {
		f.mu.Unlock()
		return nil
	}
	g.fired = true
	f.mu.Unlock()
	close(g.reached)
	select {
	case <-g.open:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// dropEnvelopes makes the next n history publications append their entry but
// never reach the stream, like a frame lost on a healthy connection.
func (f *fakeCluster) dropEnvelopes(n int) { f.mu.Lock(); f.dropNext = n; f.mu.Unlock() }

// holdEnvelopes makes the next n history publications append their entry but
// keep their envelope back, like a frame still queued behind a slow stream; the
// test releases them with deliverHeld.
func (f *fakeCluster) holdEnvelopes(n int) { f.mu.Lock(); f.holdNext = n; f.mu.Unlock() }

// deliverHeld publishes the envelopes held back, in the order they were appended.
func (f *fakeCluster) deliverHeld(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	held := f.held
	f.held = nil
	f.mu.Unlock()
	for _, envelope := range held {
		_, err := f.Backend.Publish(t.Context(), envelope.topic, envelope.data)
		must(t, err)
	}
}

// loseReplies makes the next n publications run completely and then fail.
func (f *fakeCluster) loseReplies(n int) { f.mu.Lock(); f.loseReply = n; f.mu.Unlock() }

// rotate removes the namespace epoch like the script-cache load transaction
// does: every scope is invalid and the next append creates a new epoch.
func (f *fakeCluster) rotate() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.epoch = ""
	clear(f.scopes)
	clear(f.order)
	clear(f.watermark)
}

// expire makes every entry of the scope's retained history older than its TTL.
func (f *fakeCluster) expire(scope ws.Scope) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.scopes[scope.Hash()]; s != nil {
		for i := range s.deadlines {
			s.deadlines[i] = time.Now().Add(-time.Second)
		}
	}
}

// retained returns the ids the scope retains now, oldest first.
func (f *fakeCluster) retained(scope ws.Scope) []ws.MessageID {
	f.mu.Lock()
	defer f.mu.Unlock()
	var ids []ws.MessageID
	for _, entry := range f.liveLocked(scope.Hash()) {
		ids = append(ids, entry.MessageID)
	}
	return ids
}

// publishRequests returns the requests the authority received.
func (f *fakeCluster) publishRequests() []ws.PublishRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// liveLocked returns the scope's entries whose deadline has not passed. Deadlines
// are non-decreasing in revision order, so the expired set is a prefix.
func (f *fakeCluster) liveLocked(hash string) []ws.HistoryEntry {
	s := f.scopes[hash]
	if s == nil || f.epoch == "" {
		return nil
	}
	now := time.Now()
	for i := range s.entries {
		if s.deadlines[i].After(now) {
			return s.entries[i:]
		}
	}
	return nil
}

func (f *fakeCluster) dropScopeLocked(channel ws.ChannelID, hash string) {
	delete(f.scopes, hash)
	f.order[channel] = slices.DeleteFunc(f.order[channel], func(h string) bool { return h == hash })
}

func (f *fakeCluster) WebSocketPublish(ctx context.Context, key ws.ClusterKey, request ws.PublishRequest) (ws.PublishResult, error) {
	if err := f.enter(ctx, "publish"); err != nil {
		return ws.PublishResult{}, err
	}
	f.mu.Lock()
	f.requests = append(f.requests, request)
	if !key.History() {
		f.mu.Unlock()
		return ws.PublishResult{}, ws.NotApplied(safeerror.NewFault(fault.Conflict, "the namespace has no history"))
	}
	hash := request.Scope.Hash()
	if slices.ContainsFunc(f.liveLocked(hash), func(e ws.HistoryEntry) bool { return e.MessageID == request.MessageID }) {
		f.mu.Unlock()
		return ws.PublishResult{}, ws.NotApplied(safeerror.NewFault(fault.Conflict, "the event id is already retained"))
	}
	if f.epoch == "" {
		raw := make([]byte, 16)
		_, _ = rand.Read(raw)
		raw[0] |= 1
		f.epoch = hex.EncodeToString(raw)
		clear(f.scopes)
		clear(f.order)
		clear(f.watermark)
	}
	scope := f.scopes[hash]
	if scope != nil {
		live := f.liveLocked(hash)
		expired := len(scope.entries) - len(live)
		scope.entries, scope.deadlines = scope.entries[expired:], scope.deadlines[expired:]
		scope.bytes = 0
		for _, entry := range scope.entries {
			scope.bytes += len(entry.Frame)
		}
	}
	result := ws.PublishResult{Epoch: f.epoch}
	if f.repair > 0 {
		f.repair--
		result.Repaired = true
	}
	channel := request.Scope.Channel
	if scope != nil && len(scope.entries) == 0 {
		f.dropScopeLocked(channel, hash)
		scope = nil
	}
	if scope == nil {
		if len(f.order[channel]) >= request.MaxScopes {
			f.dropScopeLocked(channel, f.order[channel][0])
			result.Evicted = 1
		}
		scope = &fakeScope{}
		f.scopes[hash] = scope
	} else {
		result.PrevRevision = scope.entries[len(scope.entries)-1].Revision
	}
	trim := 0
	bytesAfter := scope.bytes
	for trim < len(scope.entries) && (len(scope.entries)-trim >= request.Policy.Messages || bytesAfter+len(request.Frame) > request.Policy.Bytes) {
		bytesAfter -= len(scope.entries[trim].Frame)
		trim++
	}
	scope.entries, scope.deadlines, scope.bytes = scope.entries[trim:], scope.deadlines[trim:], bytesAfter
	f.revision++
	result.Revision = f.revision
	scope.entries = append(scope.entries, ws.HistoryEntry{MessageID: request.MessageID, Revision: f.revision, Frame: bytes.Clone(request.Frame)})
	scope.deadlines = append(scope.deadlines, time.Now().Add(request.Policy.TTL))
	scope.bytes += len(request.Frame)
	f.order[channel] = append(slices.DeleteFunc(f.order[channel], func(h string) bool { return h == hash }), hash)
	if !request.Scope.HasRoom {
		f.watermark[channel] = f.revision
	}
	envelope := request.Envelope.Fill(f.epoch, result.Revision, result.PrevRevision)
	f.topic = key.Topic()
	f.published = append(f.published, bytes.Clone(envelope))
	deliver := true
	if f.dropNext > 0 {
		f.dropNext--
		deliver = false
	} else if f.holdNext > 0 {
		f.holdNext--
		f.held = append(f.held, heldEnvelope{topic: key.Topic(), data: bytes.Clone(envelope)})
		deliver = false
	}
	lose := f.loseReply > 0
	if lose {
		f.loseReply--
	}
	if deliver {
		// The script publishes inside its atomic step: concurrent publishers
		// reach the stream in revision order. It runs to completion whatever
		// happens to the caller.
		if _, err := f.Backend.Publish(context.WithoutCancel(ctx), key.Topic(), envelope); err != nil {
			f.mu.Unlock()
			return ws.PublishResult{}, err
		}
	}
	f.mu.Unlock()
	if lose {
		return ws.PublishResult{}, fault.New(fault.Timeout, "simulated lost reply")
	}
	return result, nil
}

func (f *fakeCluster) WebSocketHistory(ctx context.Context, key ws.ClusterKey, request ws.HistoryRequest) (ws.HistoryResult, error) {
	if err := f.enter(ctx, "history"); err != nil {
		return ws.HistoryResult{}, err
	}
	if err := f.pause(ctx, "history", false); err != nil {
		return ws.HistoryResult{}, err
	}
	f.mu.Lock()
	result := f.readLocked(key, request)
	f.mu.Unlock()
	if err := f.pause(ctx, "history", true); err != nil {
		return ws.HistoryResult{}, err
	}
	return result, nil
}

func (f *fakeCluster) readLocked(_ ws.ClusterKey, request ws.HistoryRequest) ws.HistoryResult {
	notRequested := request.Resume.IsZero()
	var result ws.HistoryResult
	if f.epoch == "" {
		if !notRequested {
			result.Verdict = ws.ResumeNotRetained
		}
		return result
	}
	result.Epoch = f.epoch
	own := f.liveLocked(request.Scope.Hash())
	whole := f.liveLocked(ws.Scope{Channel: request.Scope.Channel}.Hash())
	if len(own) > 0 {
		last := own[len(own)-1]
		result.Head, result.ScopeRevision = last.MessageID, last.Revision
	}
	result.WholeRevision = result.ScopeRevision
	if request.Scope.HasRoom {
		result.WholeRevision = 0
		if len(whole) > 0 {
			result.WholeRevision = whole[len(whole)-1].Revision
		}
	}
	clone := func(entries []ws.HistoryEntry) []ws.HistoryEntry {
		out := make([]ws.HistoryEntry, len(entries))
		for i, entry := range entries {
			out[i] = ws.HistoryEntry{MessageID: entry.MessageID, Revision: entry.Revision, Frame: bytes.Clone(entry.Frame)}
		}
		return out
	}
	if !notRequested {
		position := slices.IndexFunc(own, func(e ws.HistoryEntry) bool { return e.MessageID == request.Resume })
		switch {
		case position < 0:
			result.Verdict = ws.ResumeNotRetained
		case request.Scope.HasRoom && f.watermark[request.Scope.Channel] > own[position].Revision:
			result.Verdict = ws.ResumeAfterBroadcast
		default:
			result.Verdict = ws.ResumeAccepted
			result.Entries = clone(own[position+1:])
		}
		return result
	}
	if request.Count == 0 {
		return result
	}
	merged := slices.Clone(own)
	if request.Scope.HasRoom {
		merged = append(merged, whole...)
		slices.SortFunc(merged, func(a, b ws.HistoryEntry) int { return int(a.Revision) - int(b.Revision) })
	}
	if len(merged) > request.Count {
		merged = merged[len(merged)-request.Count:]
	}
	result.Entries = clone(merged)
	return result
}

var _ pubsub.Backend = (*fakeCluster)(nil)
