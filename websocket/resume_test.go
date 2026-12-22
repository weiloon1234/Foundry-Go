package websocket_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/model"
	client "github.com/weiloon1234/Foundry-Go/testkit/websocket"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

type historyFixture struct {
	serverFixture
	orders, audit, plain ws.Channel[Chat, int64, ws.Anonymous]
	ordersOut, auditOut  ws.Outgoing[Chat, Echo]
}

func historyChannel(id ws.ChannelID, replay ws.ReplayConfig) ws.Channel[Chat, int64, ws.Anonymous] {
	channel := ws.Public[Chat](id, ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	if replay.Messages > 0 {
		channel = channel.WithReplay(replay)
	}
	return channel
}

// newHistory serves `orders` (history under replay), `audit` (history under the
// same bounds) and `plain` (no history).
func newHistory(t *testing.T, replay ws.ReplayConfig, config ws.Config, authentication *foundryhttp.Authentication) historyFixture {
	t.Helper()
	h := historyFixture{orders: historyChannel("orders", replay), audit: historyChannel("audit", replay), plain: historyChannel("plain", ws.ReplayConfig{})}
	h.ordersOut = ws.DefineOutgoing(h.orders, "updated", echoContract())
	h.auditOut = ws.DefineOutgoing(h.audit, "updated", echoContract())
	plainOut := ws.DefineOutgoing(h.plain, "updated", echoContract())
	h.serverFixture = serve(t, registry(t, ws.Register(h.orders, h.ordersOut.Registration()), ws.Register(h.audit, h.auditOut.Registration()), ws.Register(h.plain, plainOut.Registration())), authentication, config)
	return h
}

var defaultReplay = ws.ReplayConfig{Messages: 8, Bytes: 8192, TTL: time.Minute}

func (h historyFixture) publish(t *testing.T, roomID int64, text string) ws.MessageID {
	t.Helper()
	id, err := ws.Publish(t.Context(), h.hub, h.orders, roomID, h.ordersOut, Echo{text})
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func (h historyFixture) broadcast(t *testing.T, text string) ws.MessageID {
	t.Helper()
	id, err := ws.Broadcast(t.Context(), h.hub, h.orders, h.ordersOut, Echo{text})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func resume(t *testing.T, c *client.Client, id ws.RequestID, channel ws.ChannelID, target *string, from ws.MessageID) ws.Response {
	t.Helper()
	send(t, c, ws.Request{Action: ws.Subscribe, ID: id, Channel: channel, Room: target, Resume: &from})
	return receive(t, c, ws.Subscribed)
}

// barrier unsubscribes and returns every event that arrived before the
// answer: frames are ordered on the wire, so nothing is left behind it.
func barrier(t *testing.T, c *client.Client, id ws.RequestID, channel ws.ChannelID, target *string) []ws.Response {
	t.Helper()
	send(t, c, ws.Request{Action: ws.Unsubscribe, ID: id, Channel: channel, Room: target})
	var events []ws.Response
	for {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		r, err := c.Receive(ctx)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		switch r.Type {
		case ws.Unsubscribed:
			return events
		case ws.EventResponse:
			events = append(events, r)
		default:
			t.Fatalf("unexpected %s while waiting for the barrier", r.Type)
		}
	}
}

func ids(events []ws.Response) []ws.MessageID {
	result := make([]ws.MessageID, len(events))
	for i, event := range events {
		result[i] = event.MessageID
	}
	return result
}
func same(a, b []ws.MessageID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestResumeDeliversExactlyTheMissedEventsThenLive(t *testing.T) {
	h := newHistory(t, defaultReplay, ws.DefaultConfig(), nil)
	first := h.dial(t, nil)
	if r := subscribe(t, first, "live", "orders", room("1")); r.Status != ws.SubscriptionFresh || !r.Head.IsZero() {
		t.Fatal("a scope that retains nothing answers fresh without head")
	}
	e1, e2 := h.publish(t, 1, "one"), h.publish(t, 1, "two")
	if receive(t, first, ws.EventResponse).MessageID != e1 || receive(t, first, ws.EventResponse).MessageID != e2 {
		t.Fatal("live events lost")
	}
	first.Close()
	// Events of other rooms and channels while away must not appear.
	h.publish(t, 2, "other-room")
	e3, e4 := h.publish(t, 1, "three"), h.publish(t, 1, "four")

	second := h.dial(t, nil)
	answer := resume(t, second, "resume", "orders", room("1"), e2)
	if answer.Status != ws.SubscriptionResumed || answer.Head != e4 {
		t.Fatalf("expected resumed with head %s, got %s head %s", e4, answer.Status, answer.Head)
	}
	if r := receive(t, second, ws.EventResponse); r.MessageID != e3 || !r.Replayed {
		t.Fatal("first missed event not replayed")
	}
	if r := receive(t, second, ws.EventResponse); r.MessageID != e4 || !r.Replayed {
		t.Fatal("second missed event not replayed")
	}
	e5 := h.publish(t, 1, "five")
	if r := receive(t, second, ws.EventResponse); r.MessageID != e5 || r.Replayed {
		t.Fatal("live event after the replay missing or marked replayed")
	}
	if rest := barrier(t, second, "leave", "orders", room("1")); len(rest) != 0 {
		t.Fatal("duplicate or extra event after resume")
	}
	// Resuming at the newest event replays nothing and still reports the head.
	third := h.dial(t, nil)
	if r := resume(t, third, "newest", "orders", room("1"), e5); r.Status != ws.SubscriptionResumed || r.Head != e5 {
		t.Fatal("resume at the newest event must answer resumed with that head")
	}
	if rest := barrier(t, third, "leave", "orders", room("1")); len(rest) != 0 {
		t.Fatal("nothing was missed")
	}
}

func TestResumeAnswersResyncForEveryUnprovableCase(t *testing.T) {
	h := newHistory(t, defaultReplay, ws.DefaultConfig(), nil)
	a1, a2 := h.publish(t, 1, "a1"), h.publish(t, 1, "a2")
	b1 := h.publish(t, 2, "b1")
	auditID, err := ws.Publish(t.Context(), h.hub, h.audit, 1, h.auditOut, Echo{"audit"})
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := model.NewIDAt[ws.Publication](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		channel ws.ChannelID
		target  *string
		from    ws.MessageID
		head    ws.MessageID
	}{
		{"unknown id", "orders", room("1"), unknown, a2},
		{"id of another room", "orders", room("1"), b1, a2},
		{"id of another channel", "orders", room("1"), auditID, a2},
		{"room id on the whole channel", "orders", nil, a1, ws.MessageID{}},
		{"channel without history", "plain", room("1"), a1, ws.MessageID{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			peer := h.dial(t, nil)
			answer := resume(t, peer, "resume", test.channel, test.target, test.from)
			if answer.Status != ws.SubscriptionResync || answer.Head != test.head {
				t.Fatalf("expected resync with head %s, got %s head %s", test.head, answer.Status, answer.Head)
			}
			if events := barrier(t, peer, "leave", test.channel, test.target); len(events) != 0 {
				t.Fatal("a resync replayed events")
			}
		})
	}
	// The subscription of a resync is established and live from now.
	peer := h.dial(t, nil)
	if resume(t, peer, "again", "orders", room("1"), unknown).Status != ws.SubscriptionResync {
		t.Fatal("unknown id must resync")
	}
	live := h.publish(t, 1, "live")
	if receive(t, peer, ws.EventResponse).MessageID != live {
		t.Fatal("a resync subscription must receive live events")
	}
}

func TestResumeAfterTrimmingByCountAndBytes(t *testing.T) {
	t.Run("count", func(t *testing.T) {
		h := newHistory(t, ws.ReplayConfig{Messages: 2, Bytes: 8192, TTL: time.Minute}, ws.DefaultConfig(), nil)
		e1, e2 := h.publish(t, 1, "one"), h.publish(t, 1, "two")
		peer := h.dial(t, nil)
		if r := resume(t, peer, "r1", "orders", room("1"), e1); r.Status != ws.SubscriptionResumed || r.Head != e2 {
			t.Fatal("e1 is retained while the scope holds two events")
		}
		if events := barrier(t, peer, "l1", "orders", room("1")); len(events) != 1 || events[0].MessageID != e2 {
			t.Fatal("expected exactly e2")
		}
		e3 := h.publish(t, 1, "three")
		if r := resume(t, peer, "r2", "orders", room("1"), e1); r.Status != ws.SubscriptionResync {
			t.Fatal("e1 was trimmed by count; its successors cannot be proven")
		}
		barrier(t, peer, "l2", "orders", room("1"))
		if r := resume(t, peer, "r3", "orders", room("1"), e2); r.Status != ws.SubscriptionResumed {
			t.Fatal("e2 is still retained")
		}
		if events := barrier(t, peer, "l3", "orders", room("1")); len(events) != 1 || events[0].MessageID != e3 {
			t.Fatal("expected exactly e3")
		}
	})
	t.Run("bytes", func(t *testing.T) {
		// Two frames fit 320 bytes, four do not, and the count bound is far away.
		h := newHistory(t, ws.ReplayConfig{Messages: 8, Bytes: 320, TTL: time.Minute}, ws.DefaultConfig(), nil)
		var published []ws.MessageID
		for _, text := range []string{"one", "two", "tre", "for"} {
			published = append(published, h.publish(t, 1, text))
		}
		peer := h.dial(t, nil)
		if r := resume(t, peer, "r1", "orders", room("1"), published[0]); r.Status != ws.SubscriptionResync {
			t.Fatal("the oldest event must have been trimmed by bytes")
		}
		barrier(t, peer, "l1", "orders", room("1"))
		if r := resume(t, peer, "r2", "orders", room("1"), published[2]); r.Status != ws.SubscriptionResumed {
			t.Fatal("the newest events must stay retained")
		}
		if events := barrier(t, peer, "l2", "orders", room("1")); len(events) != 1 || events[0].MessageID != published[3] {
			t.Fatal("expected exactly the newest event")
		}
	})
}

func TestRoomTrafficNeverEvictsAnotherRoom(t *testing.T) {
	h := newHistory(t, ws.ReplayConfig{Messages: 3, Bytes: 8192, TTL: time.Minute}, ws.DefaultConfig(), nil)
	first := h.publish(t, 1, "kept")
	for i := 0; i < 10; i++ {
		h.publish(t, 2, "noise")
	}
	peer := h.dial(t, nil)
	if r := resume(t, peer, "r", "orders", room("1"), first); r.Status != ws.SubscriptionResumed || r.Head != first {
		t.Fatal("ten events in room 2 evicted room 1")
	}
}

func TestScopeCapEvictsWholeScopesAndCountsThem(t *testing.T) {
	config := ws.DefaultConfig()
	config.MaxHistoryScopes = 2
	h := newHistory(t, defaultReplay, config, nil)
	one := h.publish(t, 1, "one")
	two := h.publish(t, 2, "two")
	three := h.publish(t, 3, "three") // evicts the scope whose newest event expires first: room 1
	for _, test := range []struct {
		room int64
		from ws.MessageID
		want ws.SubscriptionStatus
	}{{1, one, ws.SubscriptionResync}, {2, two, ws.SubscriptionResumed}, {3, three, ws.SubscriptionResumed}} {
		peer := h.dial(t, nil)
		target := room(map[int64]string{1: "1", 2: "2", 3: "3"}[test.room])
		if r := resume(t, peer, "r", "orders", target, test.from); r.Status != test.want {
			t.Fatalf("room %d: expected %s, got %s", test.room, test.want, r.Status)
		}
	}
	if h.hub.Snapshot().HistoryEvictions != 1 {
		t.Fatal("scope eviction not counted")
	}
	// The whole-channel scope counts toward the cap like a room.
	h.broadcast(t, "all") // evicts room 2
	peer := h.dial(t, nil)
	if resume(t, peer, "r", "orders", room("2"), two).Status != ws.SubscriptionResync || h.hub.Snapshot().HistoryEvictions != 2 {
		t.Fatal("the whole-channel scope did not count toward the cap")
	}
}

func TestResumeRefusesWhenABroadcastCameAfterThePosition(t *testing.T) {
	h := newHistory(t, defaultReplay, ws.DefaultConfig(), nil)
	e1 := h.publish(t, 1, "one")
	b := h.broadcast(t, "all")
	// A broadcast after the room's position: the room cannot prove it missed nothing.
	peer := h.dial(t, nil)
	if r := resume(t, peer, "r1", "orders", room("1"), e1); r.Status != ws.SubscriptionResync || r.Head != e1 {
		t.Fatal("a broadcast newer than the room position must answer resync, and a broadcast is never a room head")
	}
	barrier(t, peer, "l1", "orders", room("1"))
	// The whole-channel scope has its own position and ignores room events.
	h.publish(t, 1, "room-noise")
	if r := resume(t, peer, "r2", "orders", nil, b); r.Status != ws.SubscriptionResumed || r.Head != b {
		t.Fatal("a whole-channel resume must ignore room events")
	}
	if events := barrier(t, peer, "l2", "orders", nil); len(events) != 0 {
		t.Fatal("room events reached a whole-channel resume")
	}
	// Once the room processes a newer event of its own, its position is usable again.
	e3 := h.publish(t, 1, "three")
	if r := resume(t, peer, "r3", "orders", room("1"), e3); r.Status != ws.SubscriptionResumed {
		t.Fatal("a position newer than the broadcast must resume")
	}
	// An event before the broadcast is not affected by it when the position is newer.
	h2 := newHistory(t, defaultReplay, ws.DefaultConfig(), nil)
	h2.broadcast(t, "first")
	e := h2.publish(t, 1, "after")
	other := h2.dial(t, nil)
	if resume(t, other, "r", "orders", room("1"), e).Status != ws.SubscriptionResumed {
		t.Fatal("a broadcast older than the position must not force a resync")
	}
}

func TestResumeOverBudgetKeepsTheConnection(t *testing.T) {
	config := ws.DefaultConfig()
	config.MaxFrameBytes, config.MaxQueuedBytes = 8192, 8192
	config.Payload.Bytes = 3500
	config.MaxPresenceMembers = 4
	big := strings.Repeat("x", 3000)
	h := newHistory(t, ws.ReplayConfig{Messages: 4, Bytes: 16000, TTL: time.Minute}, config, nil)
	e1 := h.publish(t, 1, big)
	for range 3 {
		h.publish(t, 1, big)
	}
	peer := h.dial(t, nil)
	// Three events of about 3 KiB replayed to a connection that may queue 8 KiB.
	answer := resume(t, peer, "r", "orders", room("1"), e1)
	if answer.Status != ws.SubscriptionResync {
		t.Fatal("a replay that exceeds the connection budget must answer resync")
	}
	if events := barrier(t, peer, "l", "orders", room("1")); len(events) != 0 {
		t.Fatal("a resync over budget delivered entries")
	}
	snapshot := h.hub.Snapshot()
	if snapshot.Resyncs.Budget != 1 || snapshot.Resyncs.Total() != 1 || snapshot.SlowConsumers != 0 || snapshot.Connections != 1 {
		t.Fatalf("budget resync must keep the connection and count one reason: %+v", snapshot)
	}
	// The default replay of a fresh subscribe is checked the same way.
	if subscribe(t, peer, "fresh", "orders", room("1")).Status != ws.SubscriptionResync {
		t.Fatal("a default replay over budget must answer resync")
	}
	if h.hub.Snapshot().Resyncs.Budget != 2 || h.hub.Snapshot().SlowConsumers != 0 {
		t.Fatal("the connection was disconnected by its own replay")
	}
}

func TestUnsubscribeThenResumeOnTheSameConnectionDeliversTheReplay(t *testing.T) {
	h := newHistory(t, defaultReplay, ws.DefaultConfig(), nil)
	e1 := h.publish(t, 1, "one")
	peer := h.dial(t, nil)
	subscribe(t, peer, "first", "orders", room("1"))
	// The default replay delivered e1 once on this connection.
	if r := receive(t, peer, ws.EventResponse); r.MessageID != e1 || !r.Replayed {
		t.Fatal("default replay missing")
	}
	e2 := h.publish(t, 1, "two")
	if receive(t, peer, ws.EventResponse).MessageID != e2 {
		t.Fatal("live event lost")
	}
	send(t, peer, ws.Request{Action: ws.Unsubscribe, ID: "leave", Channel: "orders", Room: room("1")})
	receive(t, peer, ws.Unsubscribed)
	// e2 was already delivered on this connection, yet the resume replays it.
	if r := resume(t, peer, "again", "orders", room("1"), e1); r.Status != ws.SubscriptionResumed {
		t.Fatal("resume must be answered resumed")
	}
	if r := receive(t, peer, ws.EventResponse); r.MessageID != e2 || !r.Replayed {
		t.Fatal("the replay of a resume was swallowed by connection-level suppression")
	}
	// The connection is now active on room 1 and on the whole channel: a
	// broadcast reaching it through both keys is still delivered once.
	subscribe(t, peer, "whole", "orders", nil)
	b := h.broadcast(t, "all")
	if receive(t, peer, ws.EventResponse).MessageID != b {
		t.Fatal("broadcast missing")
	}
	if rest := barrier(t, peer, "z", "orders", room("1")); len(rest) != 0 {
		t.Fatal("a broadcast reaching the connection through two keys was delivered twice")
	}
}

func TestSubscribeRacingAPublishNeitherLosesNorDuplicates(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	replay := defaultReplay
	var once sync.Once
	channel := historyChannel("orders", replay).WithHooks(ws.Hooks[int64, ws.Anonymous]{Joined: func(context.Context, ws.MessageContext[int64, ws.Anonymous]) error {
		once.Do(func() {
			entered <- struct{}{}
			<-release
		})
		return nil
	}})
	out := ws.DefineOutgoing(channel, "updated", echoContract())
	f := serve(t, registry(t, ws.Register(channel, out.Registration())), nil, ws.DefaultConfig())
	publish := func(text string) ws.MessageID {
		id, err := ws.Publish(t.Context(), f.hub, channel, 1, out, Echo{text})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	e1, e2 := publish("one"), publish("two")
	peer := f.dial(t, nil)
	// The subscription is pending (reserved, not yet joined) while e3 is
	// published: e3 is both retained in history and buffered for the pending
	// subscription, and must arrive once.
	from := e1
	send(t, peer, ws.Request{Action: ws.Subscribe, ID: "race", Channel: "orders", Room: room("1"), Resume: &from})
	<-entered
	e3 := publish("three")
	close(release)
	answer := receive(t, peer, ws.Subscribed)
	if answer.Status != ws.SubscriptionResumed || answer.Head != e3 {
		t.Fatalf("expected resumed with head %s, got %s head %s", e3, answer.Status, answer.Head)
	}
	e4 := publish("four")
	events := barrier(t, peer, "leave", "orders", room("1"))
	if !same(ids(events), []ws.MessageID{e2, e3, e4}) {
		t.Fatalf("expected the later events once and in order, got %d events", len(events))
	}
	if !events[0].Replayed || !events[1].Replayed || events[2].Replayed {
		t.Fatal("replayed marker wrong across the handoff")
	}
}

func TestFreshSubscribeNeverDeliversAnOlderEventAfterTheReplay(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	channel := historyChannel("orders", ws.ReplayConfig{Messages: 1, Bytes: 8192, TTL: time.Minute}).WithHooks(ws.Hooks[int64, ws.Anonymous]{Joined: func(context.Context, ws.MessageContext[int64, ws.Anonymous]) error {
		once.Do(func() {
			entered <- struct{}{}
			<-release
		})
		return nil
	}})
	out := ws.DefineOutgoing(channel, "updated", echoContract())
	f := serve(t, registry(t, ws.Register(channel, out.Registration())), nil, ws.DefaultConfig())
	publish := func(text string) ws.MessageID {
		id, err := ws.Publish(t.Context(), f.hub, channel, 1, out, Echo{text})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	peer := f.dial(t, nil)
	send(t, peer, ws.Request{Action: ws.Subscribe, ID: "race", Channel: "orders", Room: room("1")})
	<-entered
	// Both are buffered for the pending subscription; the history keeps one.
	publish("one")
	newest := publish("two")
	close(release)
	answer := receive(t, peer, ws.Subscribed)
	if answer.Status != ws.SubscriptionFresh || answer.Head != newest {
		t.Fatalf("expected fresh with head %s, got %s head %s", newest, answer.Status, answer.Head)
	}
	events := barrier(t, peer, "leave", "orders", room("1"))
	if !same(ids(events), []ws.MessageID{newest}) || !events[0].Replayed {
		t.Fatalf("an event older than the replayed one was delivered after it: %v", ids(events))
	}
}

func TestConcurrentPublishersAndResumeKeepOrderWithoutGaps(t *testing.T) {
	replay := ws.ReplayConfig{Messages: 200, Bytes: 64 << 10, TTL: time.Minute}
	config := ws.DefaultConfig()
	config.OutboundQueue = 256
	config.MaxHistoryScopes = 128
	h := newHistory(t, replay, config, nil)
	start := h.publish(t, 1, "start")
	var published []ws.MessageID
	var mu sync.Mutex
	var group sync.WaitGroup
	group.Add(1)
	go func() {
		defer group.Done()
		for i := 0; i < 120; i++ {
			id, err := ws.Publish(t.Context(), h.hub, h.orders, 1, h.ordersOut, Echo{"n"})
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			published = append(published, id)
			mu.Unlock()
		}
	}()
	peer := h.dial(t, nil)
	answer := resume(t, peer, "race", "orders", room("1"), start)
	group.Wait()
	if answer.Status != ws.SubscriptionResumed {
		t.Fatalf("resume racing publishers answered %s", answer.Status)
	}
	events := barrier(t, peer, "leave", "orders", room("1"))
	if !same(ids(events), published) {
		t.Fatalf("gap or duplicate: received %d of %d events", len(events), len(published))
	}
}

func TestResumeAuthorizesBeforeItLooksAtThePosition(t *testing.T) {
	a := authentication(t)
	users := ws.OwnedRooms[AccountChannel]("accounts", ws.DefineRooms(foundryhttp.IntegerPath[int64]()), a.users, (Account{}).FoundryReference()).WithAccessScopes(a.scopes).WithReplay(defaultReplay)
	out := ws.DefineOutgoing(users, "updated", echoContract())
	f := serve(t, registry(t, ws.Register(users, out.Registration())), a.transport, ws.DefaultConfig())
	own, err := ws.Publish(t.Context(), f.hub, users, 7, out, Echo{"own"})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := ws.Publish(t.Context(), f.hub, users, 8, out, Echo{"foreign"})
	if err != nil {
		t.Fatal(err)
	}
	// Another account's room with a position that is valid there: forbidden, not resync.
	peer := f.dial(t, userHeaders())
	send(t, peer, ws.Request{Action: ws.Subscribe, ID: "foreign", Channel: "accounts", Room: room("8"), Resume: &foreign})
	if r := receive(t, peer, ws.ErrorResponse); r.Code != ws.Forbidden || r.Status != "" || !r.Head.IsZero() {
		t.Fatal("an unauthorized resume learned something about its position")
	}
	// No credential: unauthenticated, whatever the id.
	anonymous := f.dial(t, nil)
	send(t, anonymous, ws.Request{Action: ws.Subscribe, ID: "anonymous", Channel: "accounts", Room: room("7"), Resume: &own})
	if r := receive(t, anonymous, ws.ErrorResponse); r.Code != ws.Unauthenticated || r.Status != "" {
		t.Fatal("an anonymous resume was not refused before the position was read")
	}
	// A credential revoked after the connection opened is refused with a valid id.
	a.disabled.Store(true)
	send(t, peer, ws.Request{Action: ws.Subscribe, ID: "revoked", Channel: "accounts", Room: room("7"), Resume: &own})
	if r := receive(t, peer, ws.ErrorResponse); r.Status != "" || !r.Head.IsZero() || (r.Code != ws.Unauthenticated && r.Code != ws.Forbidden) {
		t.Fatalf("a revoked credential resumed: %s", r.Code)
	}
	a.disabled.Store(false)
	if snapshot := f.hub.Snapshot(); snapshot.Resumed != 0 || snapshot.Resyncs.Total() != 0 {
		t.Fatal("a refused request counted as a continuity outcome")
	}
	good := f.dial(t, userHeaders())
	if r := resume(t, good, "own", "accounts", room("7"), own); r.Status != ws.SubscriptionResumed {
		t.Fatal("the authorized owner must resume")
	}
}

func TestResumeCountersEqualTheOutcomes(t *testing.T) {
	a := authentication(t)
	h := newHistory(t, defaultReplay, ws.DefaultConfig(), a.transport)
	e1, e2, e3 := h.publish(t, 1, "one"), h.publish(t, 1, "two"), h.publish(t, 1, "three")
	_ = e2
	unknown, err := model.NewIDAt[ws.Publication](time.Now())
	if err != nil {
		t.Fatal(err)
	}
	peer := h.dial(t, nil)
	resume(t, peer, "resumed", "orders", room("1"), e1)
	if events := barrier(t, peer, "l1", "orders", room("1")); len(events) != 2 {
		t.Fatal("expected two replayed events")
	}
	resume(t, peer, "unknown", "orders", room("1"), unknown)
	barrier(t, peer, "l2", "orders", room("1"))
	resume(t, peer, "plain", "plain", room("1"), unknown)
	barrier(t, peer, "l3", "plain", room("1"))
	h.broadcast(t, "all")
	resume(t, peer, "broadcast", "orders", room("1"), e3)
	barrier(t, peer, "l4", "orders", room("1"))

	snapshot := h.hub.Snapshot()
	want := ws.ResyncCounts{NotRetained: 1, NoHistory: 1, Broadcast: 1}
	if snapshot.Resumed != 1 || snapshot.ResumeReplayed != 2 || snapshot.Resyncs != want || snapshot.Resyncs.Total() != 3 {
		t.Fatalf("hub counters differ from the outcomes: %+v", snapshot)
	}
	request := httptest.NewRequest(http.MethodGet, "http://localhost/diagnostics", nil)
	request.Header = userHeaders()
	credentials, err := a.transport.CaptureCredentials(request)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := a.transport.Registry().NewScope(t.Context(), credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Close()
	report, err := ws.Diagnose(scope.Context(), h.hub, a.users, func(context.Context, Account) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, channel := range report.Channels {
		switch channel.ID {
		case "orders":
			if channel.Resumed != 1 || channel.ResumeReplayed != 2 || channel.Replayed != 2 || channel.Resyncs != (ws.ResyncCounts{NotRetained: 1, Broadcast: 1}) {
				t.Fatalf("orders counters: %+v", channel)
			}
		case "plain":
			if channel.Resumed != 0 || channel.Resyncs != (ws.ResyncCounts{NoHistory: 1}) {
				t.Fatalf("plain counters: %+v", channel)
			}
		default:
			if channel.Resumed != 0 || channel.Resyncs.Total() != 0 {
				t.Fatalf("%s counters: %+v", channel.ID, channel)
			}
		}
	}
}

func TestHistoryBudgetValidationNamesTheNumbersAndTheWaysOut(t *testing.T) {
	channel := historyChannel("orders", ws.ReplayConfig{Messages: 100, Bytes: 256 << 10, TTL: time.Minute})
	r := registry(t, ws.Register(channel))
	_, err := ws.New(r, nil, ws.DefaultConfig())
	if err == nil {
		t.Fatal("a history worst case above the budget was accepted")
	}
	// 1024 scopes x (2 x 262,144 + 512 x 100 + 1,024) = 590,348,288 B.
	for _, part := range []string{"history worst case 563.0 MiB exceeds the budget 256.0 MiB", "channel `orders`: 1024 scopes x 576,512 B", "ReplayConfig.Bytes", "Messages", "MaxHistoryScopes", "MaxHistoryBytes"} {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("message lacks %q: %s", part, err)
		}
	}
	config := ws.DefaultConfig()
	config.MaxHistoryScopes = 400 // 230.6 MiB
	hub, err := ws.New(r, nil, config)
	if err != nil {
		t.Fatalf("lowering MaxHistoryScopes must fix it: %v", err)
	}
	_ = hub.Stop(t.Context())
	config = ws.DefaultConfig()
	config.MaxHistoryBytes = 1 << 30
	hub, err = ws.New(r, nil, config)
	if err != nil {
		t.Fatalf("raising MaxHistoryBytes must fix it: %v", err)
	}
	_ = hub.Stop(t.Context())
}

func TestHistoryLimitRangesAreValidated(t *testing.T) {
	for name, mutate := range map[string]func(*ws.Config){
		"scopes zero":      func(c *ws.Config) { c.MaxHistoryScopes = 0 },
		"scopes too large": func(c *ws.Config) { c.MaxHistoryScopes = 262145 },
		"bytes too small":  func(c *ws.Config) { c.MaxHistoryBytes = 1<<20 - 1 },
		"bytes too large":  func(c *ws.Config) { c.MaxHistoryBytes = 64<<30 + 1 },
	} {
		c := ws.DefaultConfig()
		mutate(&c)
		if c.Validate() == nil {
			t.Fatal(name, "accepted")
		}
	}
	c := ws.DefaultConfig()
	if c.MaxHistoryScopes != 1024 || c.MaxHistoryBytes != 256<<20 || c.Validate() != nil {
		t.Fatal("history defaults changed")
	}
	c.MaxHistoryScopes, c.MaxHistoryBytes = 262144, 64<<30
	if c.Validate() != nil {
		t.Fatal("history range edges refused")
	}
}

func TestLocalHistoryEstimateCoversTheStoredPayloadAndTheFrame(t *testing.T) {
	replay := ws.ReplayConfig{Messages: 60, Bytes: 1 << 20, TTL: time.Minute}
	config := ws.DefaultConfig()
	config.MaxHistoryScopes = 16
	h := newHistory(t, replay, config, nil)
	text := strings.Repeat("x", 15<<10)
	settle := func() uint64 {
		runtime.GC()
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	before := settle()
	for range replay.Messages {
		h.publish(t, 1, text)
	}
	after := settle()
	runtime.KeepAlive(h)
	growth := int64(after) - int64(before)
	estimate := 2*int64(replay.Bytes) + 512*int64(replay.Messages) + 1024
	// Only a loose upper bound: the heap number depends on the allocator. The
	// exact accounting is asserted on the scope's own bookkeeping by
	// TestLocalHistoryAccountingCountsTheStoredPayloadAndTheFrame.
	if growth > estimate {
		t.Fatalf("a full scope grew the heap by %d bytes; the local estimate is %d", growth, estimate)
	}
}

func TestAHubThatRestartedHoldsNoPositionToResume(t *testing.T) {
	before := newHistory(t, defaultReplay, ws.DefaultConfig(), nil)
	id := before.publish(t, 1, "lost with the process")
	after := newHistory(t, defaultReplay, ws.DefaultConfig(), nil)
	peer := after.dial(t, nil)
	if r := resume(t, peer, "r", "orders", room("1"), id); r.Status != ws.SubscriptionResync || !r.Head.IsZero() {
		t.Fatal("a local hub keeps no history across a restart; the position must be refused")
	}
	if after.hub.Snapshot().Resyncs.NotRetained != 1 {
		t.Fatal("restart resync not counted as not retained")
	}
}

func TestHeadIsTheOwnScopesNewestEventWhateverTheReplayCount(t *testing.T) {
	h := newHistory(t, defaultReplay, ws.DefaultConfig(), nil)
	h.publish(t, 1, "one")
	last := h.publish(t, 1, "two")
	h.publish(t, 2, "other-room")
	h.broadcast(t, "broadcast-is-never-a-room-head")
	zero, one := 0, 1
	for name, replay := range map[string]*int{"default": nil, "zero": &zero, "one": &one} {
		t.Run(name, func(t *testing.T) {
			peer := h.dial(t, nil)
			send(t, peer, ws.Request{Action: ws.Subscribe, ID: "s", Channel: "orders", Room: room("1"), Replay: replay})
			answer := receive(t, peer, ws.Subscribed)
			if answer.Status != ws.SubscriptionFresh || answer.Head != last {
				t.Fatalf("head must be the room's newest event %s, got %s (%s)", last, answer.Head, answer.Status)
			}
		})
	}
}

func TestReplayMergesARoomWithBroadcastsInPublicationOrder(t *testing.T) {
	h := newHistory(t, defaultReplay, ws.DefaultConfig(), nil)
	r1 := h.publish(t, 1, "r1")
	h.publish(t, 2, "other-room")
	b1 := h.broadcast(t, "b1")
	r2 := h.publish(t, 1, "r2")
	b2 := h.broadcast(t, "b2")
	peer := h.dial(t, nil)
	send(t, peer, ws.Request{Action: ws.Subscribe, ID: "s", Channel: "orders", Room: room("1")})
	receive(t, peer, ws.Subscribed)
	events := barrier(t, peer, "l", "orders", room("1"))
	if !same(ids(events), []ws.MessageID{r1, b1, r2, b2}) {
		t.Fatalf("replay must be the room's events and the broadcasts in publication order, got %d events", len(events))
	}
	// Only the newest N are replayed, still in order.
	two := 2
	send(t, peer, ws.Request{Action: ws.Subscribe, ID: "t", Channel: "orders", Room: room("1"), Replay: &two})
	receive(t, peer, ws.Subscribed)
	if got := barrier(t, peer, "m", "orders", room("1")); !same(ids(got), []ws.MessageID{r2, b2}) {
		t.Fatal("replay: 2 must be the two newest events in order")
	}
}
