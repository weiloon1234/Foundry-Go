package websocket

import (
	"context"
	"strings"
	"testing"
	"time"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
)

type historyOwner struct{}

// historyHub builds a local hub whose channels retain history under the given
// bounds, for tests that drive the history owner directly under hub.mu.
func historyHub(t *testing.T, config Config, replays map[ChannelID]ReplayConfig) *Hub {
	t.Helper()
	var registrations []Registration
	for id, replay := range replays {
		registrations = append(registrations, Register(Public[historyOwner](id, DefineRooms(foundryhttp.IntegerPath[int64]())).WithReplay(replay)))
	}
	r, err := NewRegistry(registrations...)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(r, nil, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Stop(context.Background()) })
	return h
}

func retain(t *testing.T, h *Hub, channel ChannelID, roomText *string, text string) MessageID {
	t.Helper()
	id, err := model.NewIDAt[Publication](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	response := Response{Type: EventResponse, Channel: channel, Room: roomText, Event: "updated", MessageID: id, Payload: []byte(`{"text":"` + text + `"}`)}
	data, err := h.encode(response)
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.retainLocked(response, data)
	h.mu.Unlock()
	return id
}

func resumeLocal(h *Hub, channel ChannelID, roomText *string, from MessageID) historyRead {
	key := subscriptionKey{channel: channel}
	if roomText != nil {
		key.room, key.hasRoom = *roomText, true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readHistoryLocked(key, h.registry.channels[channel].replay, &from, 0)
}

func text(value string) *string { return &value }

// checkAccounting verifies the byte bookkeeping against the stored frames, so a
// trimming or eviction path that forgets an entry shows up here.
func checkAccounting(t *testing.T, h *Hub) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	var total int64
	listed := 0
	for key, scope := range h.history {
		bytes, held := 0, int64(0)
		for _, frame := range scope.frames {
			bytes += len(frame.data)
			held += frameHeld(frame)
		}
		if len(scope.frames) == 0 || bytes != scope.bytes || held != scope.held || scope.key != key || scope.element.Value != scope {
			t.Fatalf("scope bookkeeping broken for %v", key)
		}
		total += held
	}
	for channel, order := range h.historyOrder {
		listed += order.Len()
		if order.Len() == 0 || order.Len() > h.config.MaxHistoryScopes {
			t.Fatalf("channel %s lists %d scopes", channel, order.Len())
		}
	}
	if total != h.historyBytes || listed != len(h.history) {
		t.Fatalf("hub history bytes %d (want %d) or scope index %d (want %d) diverged", h.historyBytes, total, listed, len(h.history))
	}
}

func TestExpiredEntriesLeaveAScopeAsAPrefix(t *testing.T) {
	h := historyHub(t, DefaultConfig(), map[ChannelID]ReplayConfig{"orders": {Messages: 8, Bytes: 8192, TTL: time.Minute}})
	r1 := text("1")
	e1, e2, e3 := retain(t, h, "orders", r1, "a"), retain(t, h, "orders", r1, "b"), retain(t, h, "orders", r1, "c")
	expire := func(n int) {
		h.mu.Lock()
		defer h.mu.Unlock()
		scope := h.history[subscriptionKey{channel: "orders", room: "1", hasRoom: true}]
		for i := 0; i < n && i < len(scope.frames); i++ {
			scope.frames[i].expires = time.Now().Add(-time.Second)
		}
	}
	expire(1)
	if read := resumeLocal(h, "orders", r1, e1); read.status != SubscriptionResync || read.reason != resyncNotRetained {
		t.Fatal("an expired id must not be retained")
	}
	if read := resumeLocal(h, "orders", r1, e2); read.status != SubscriptionResumed || len(read.frames) != 1 || read.frames[0].response.MessageID != e3 {
		t.Fatal("entries after the expired prefix must still resume")
	}
	checkAccounting(t, h)
	expire(8)
	if read := resumeLocal(h, "orders", r1, e3); read.status != SubscriptionResync || !read.head.IsZero() {
		t.Fatal("a scope whose every entry expired retains nothing")
	}
	h.mu.Lock()
	empty := len(h.history) == 0 && len(h.historyOrder) == 0 && h.historyBytes == 0
	h.mu.Unlock()
	if !empty {
		t.Fatal("an expired scope was not dropped whole")
	}
	// Append prunes the expired prefix of a scope with live and expired entries.
	n1, n2 := retain(t, h, "orders", r1, "n1"), retain(t, h, "orders", r1, "n2")
	expire(1)
	n3 := retain(t, h, "orders", r1, "n3")
	if read := resumeLocal(h, "orders", r1, n1); read.status != SubscriptionResync {
		t.Fatal("expired entry still retained after an append")
	}
	if read := resumeLocal(h, "orders", r1, n2); read.status != SubscriptionResumed || len(read.frames) != 1 || read.frames[0].response.MessageID != n3 {
		t.Fatal("append broke the live entries")
	}
	checkAccounting(t, h)
}

func TestScopeCapEvictsTheLeastRecentlyAppendedScope(t *testing.T) {
	config := DefaultConfig()
	config.MaxHistoryScopes = 2
	h := historyHub(t, config, map[ChannelID]ReplayConfig{"orders": {Messages: 8, Bytes: 8192, TTL: time.Minute}})
	r1, r2, r3 := text("1"), text("2"), text("3")
	e1 := retain(t, h, "orders", r1, "a")
	e2 := retain(t, h, "orders", r2, "b")
	retain(t, h, "orders", r1, "again") // room 1 is now the most recent
	e3 := retain(t, h, "orders", r3, "c")
	if read := resumeLocal(h, "orders", r2, e2); read.status != SubscriptionResync {
		t.Fatal("the least recently appended scope must be the victim")
	}
	if read := resumeLocal(h, "orders", r1, e1); read.status != SubscriptionResumed {
		t.Fatal("a recently appended scope was evicted")
	}
	if read := resumeLocal(h, "orders", r3, e3); read.status != SubscriptionResumed {
		t.Fatal("the new scope is missing")
	}
	if h.counters.historyEvictions.Load() != 1 || h.metrics["orders"].historyEvictions.Load() != 1 {
		t.Fatal("eviction not counted for the hub and the channel")
	}
	checkAccounting(t, h)
}

func TestByteBudgetEvictsTheScopeWhoseNewestEntryExpiresFirst(t *testing.T) {
	h := historyHub(t, DefaultConfig(), map[ChannelID]ReplayConfig{
		"long":  {Messages: 8, Bytes: 8192, TTL: time.Hour},
		"short": {Messages: 8, Bytes: 8192, TTL: time.Minute},
	})
	r1 := text("1")
	long := retain(t, h, "long", r1, "x")
	short := retain(t, h, "short", r1, "x") // appended later, expires first
	other := retain(t, h, "long", text("2"), "x")
	h.mu.Lock()
	held := h.historyBytes
	h.config.MaxHistoryBytes = held - 1 // the guard: construction normally makes this unreachable
	h.mu.Unlock()
	extra := retain(t, h, "long", text("3"), "x")
	if read := resumeLocal(h, "short", r1, short); read.status != SubscriptionResync || read.reason != resyncNotRetained {
		t.Fatal("the scope whose newest entry expires first must be the victim, not the least recently appended")
	}
	for _, scope := range []struct {
		room *string
		id   MessageID
	}{{r1, long}, {text("2"), other}, {text("3"), extra}} {
		if read := resumeLocal(h, "long", scope.room, scope.id); read.status != SubscriptionResumed {
			t.Fatal("a scope that fits the budget was evicted")
		}
	}
	h.mu.Lock()
	within := h.historyBytes <= h.config.MaxHistoryBytes
	h.mu.Unlock()
	if !within || h.counters.historyEvictions.Load() == 0 {
		t.Fatal("the byte budget was not enforced and counted")
	}
	checkAccounting(t, h)
}

func TestTrimmingKeepsTheNewestEntriesAndAccounting(t *testing.T) {
	h := historyHub(t, DefaultConfig(), map[ChannelID]ReplayConfig{"orders": {Messages: 3, Bytes: 8192, TTL: time.Minute}})
	r1 := text("1")
	var published []MessageID
	for i := 0; i < 7; i++ {
		published = append(published, retain(t, h, "orders", r1, "x"))
		checkAccounting(t, h)
	}
	if read := resumeLocal(h, "orders", r1, published[3]); read.status != SubscriptionResync {
		t.Fatal("trimmed entry still retained")
	}
	read := resumeLocal(h, "orders", r1, published[4])
	if read.status != SubscriptionResumed || len(read.frames) != 2 || read.frames[0].response.MessageID != published[5] || read.frames[1].response.MessageID != published[6] || read.head != published[6] {
		t.Fatal("resume must deliver exactly the later retained entries in order")
	}
}

func TestPendingSubscriptionsBufferEvenWhenTheConnectionWasReachedThroughAnActiveKey(t *testing.T) {
	h := historyHub(t, DefaultConfig(), map[ChannelID]ReplayConfig{"orders": {Messages: 8, Bytes: 8192, TTL: time.Minute}})
	id, err := model.NewIDAt[Connection](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	defer func() { // the hub stops only after its connections are gone
		h.mu.Lock()
		delete(h.connections, id)
		h.mu.Unlock()
	}()
	c := &connectionState{hub: h, id: id, ctx: ctx, cancel: cancel, outbound: make(chan []byte, 8), subscriptions: make(map[subscriptionKey]*subscriptionState)}
	active := subscriptionKey{channel: "orders", room: "1", hasRoom: true}
	pendingB := subscriptionKey{channel: "orders", room: "2", hasRoom: true}
	pendingC := subscriptionKey{channel: "orders", room: "3", hasRoom: true}
	h.mu.Lock()
	h.connections[c.id] = c
	c.subscriptions[active] = &subscriptionState{key: active}
	h.indexSubscriptionLocked(c, active)
	c.reservePendingLocked(&subscriptionState{key: pendingB})
	c.reservePendingLocked(&subscriptionState{key: pendingC})
	h.mu.Unlock()

	send := func(except ConnectionID) {
		eventID, err := model.NewIDAt[Publication](time.Now())
		if err != nil {
			t.Fatal(err)
		}
		response := Response{Type: EventResponse, Channel: "orders", Event: "updated", MessageID: eventID, Payload: []byte(`{}`)}
		data, err := h.encode(response)
		if err != nil {
			t.Fatal(err)
		}
		h.mu.Lock()
		h.routePublicationLocked(response, data, except, framePosition{})
		h.mu.Unlock()
	}
	send(ConnectionID{}) // a broadcast reaches the active key and both pending ones
	if len(c.outbound) != 1 || len(c.pending[pendingB].frames) != 1 || len(c.pending[pendingC].frames) != 1 {
		t.Fatalf("each pending subscription must buffer for itself: queued %d, pending %d and %d", len(c.outbound), len(c.pending[pendingB].frames), len(c.pending[pendingC].frames))
	}
	send(c.id) // the excluded connection is skipped everywhere, pending included
	if len(c.outbound) != 1 || len(c.pending[pendingB].frames) != 1 || len(c.pending[pendingC].frames) != 1 {
		t.Fatal("an excluded connection received or buffered an event")
	}
}

func TestRecordingADeliveredIdTwiceKeepsItOnceInTheRing(t *testing.T) {
	config := DefaultConfig()
	config.DeduplicationEntries = 3
	h := historyHub(t, config, map[ChannelID]ReplayConfig{"orders": {Messages: 3, Bytes: 8192, TTL: time.Minute}})
	conn := &connectionState{hub: h}
	ids := make([]MessageID, 4)
	for i := range ids {
		id, err := model.NewIDAt[Publication](time.Now())
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}
	for _, id := range []MessageID{ids[0], ids[1], ids[0], ids[0], ids[1]} {
		conn.recordDeliveredLocked(id)
	}
	if len(conn.seenOrder) != 2 || len(conn.seen) != 2 {
		t.Fatalf("a repeated id entered the ring: %d ring entries, %d seen", len(conn.seenOrder), len(conn.seen))
	}
	// Repeating an id must not advance the eviction cursor: filling the ring
	// still evicts the oldest id, and only it.
	conn.recordDeliveredLocked(ids[2])
	conn.recordDeliveredLocked(ids[0])
	conn.recordDeliveredLocked(ids[3])
	if conn.seen[ids[0]] || !conn.seen[ids[1]] || !conn.seen[ids[2]] || !conn.seen[ids[3]] || len(conn.seenOrder) != 3 {
		t.Fatal("the ring forgot a live id or kept an evicted one")
	}
}

func TestLocalHistoryAccountingCountsTheStoredPayloadAndTheFrame(t *testing.T) {
	replay := ReplayConfig{Messages: 60, Bytes: 1 << 20, TTL: time.Minute}
	config := DefaultConfig()
	config.MaxHistoryScopes = 16
	h := historyHub(t, config, map[ChannelID]ReplayConfig{"orders": replay})
	room := text("1")
	body := strings.Repeat("x", 15<<10)
	for range replay.Messages {
		retain(t, h, "orders", room, body)
	}
	checkAccounting(t, h)
	h.mu.Lock()
	defer h.mu.Unlock()
	scope := h.history[subscriptionKey{channel: "orders", room: "1", hasRoom: true}]
	if scope == nil || len(scope.frames) != replay.Messages {
		t.Fatal("the scope did not retain the whole count")
	}
	// The payload is held beside the encoded frame, so the accounted bytes are
	// above the frame bytes alone and still inside the estimate construction uses.
	payloads := 0
	for _, frame := range scope.frames {
		payloads += len(frame.response.Payload)
	}
	if scope.held != int64(scope.bytes+payloads) || scope.held <= int64(scope.bytes) || scope.held > localScopeBytes(replay) || h.historyBytes != scope.held {
		t.Fatalf("accounted %d bytes for frames of %d and payloads of %d; the estimate is %d", scope.held, scope.bytes, payloads, localScopeBytes(replay))
	}
}
