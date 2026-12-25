package websockettest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	transport "github.com/coder/websocket"
	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/httplisten"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/pubsub"
	"github.com/weiloon1234/Foundry-Go/pubsub/memory"
	client "github.com/weiloon1234/Foundry-Go/testkit/websocket"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

// fakeCluster is an in-memory authority over the memory pub/sub adapter with
// fault injection, for cluster failure paths that need no Redis. It keeps the
// Redis script's membership semantics that these tests rely on: a presence
// change advances the revision and a differing re-join is a membership
// conflict. Quotas and lease expiry are not modelled; history is (see
// fake_history_test.go).
type fakeCluster struct {
	*memory.Backend
	mu        sync.Mutex
	revision  uint64
	owners    map[ws.ConnectionID]ws.InstanceID
	members   map[ws.ConnectionID]map[ws.Scope]ws.ClusterMembership
	failures  map[string][]error
	blocked   map[string]int
	onLeave   func(context.Context)
	calls     map[string][]time.Time
	published [][]byte
	topic     pubsub.Channel
	// flow counts what reached the stream: every envelope put on a topic and
	// every stream a hub holds, so awaitProcessed knows when each hub has
	// finished the envelopes it was sent.
	flow flow
	lose chan struct{}
	exit chan struct{}
	// keys records the cluster key of every check; the history state and its
	// fault hooks live in fake_history_test.go.
	keys []ws.ClusterKey
	history
}

func newFakeCluster(t *testing.T) *fakeCluster {
	t.Helper()
	backend, err := memory.New(64)
	must(t, err)
	t.Cleanup(func() { _ = backend.Close() })
	return &fakeCluster{Backend: backend, owners: make(map[ws.ConnectionID]ws.InstanceID), members: make(map[ws.ConnectionID]map[ws.Scope]ws.ClusterMembership),
		failures: make(map[string][]error), blocked: make(map[string]int), calls: make(map[string][]time.Time), lose: make(chan struct{}, 1), exit: make(chan struct{}, 1), history: newHistory()}
}

// fail queues errors returned by the next calls of op.
func (f *fakeCluster) fail(op string, errs ...error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[op] = append(f.failures[op], errs...)
}

// block makes the next n calls of op wait for their context to end.
func (f *fakeCluster) block(op string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blocked[op] += n
}
func (f *fakeCluster) count(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls[op])
}
func (f *fakeCluster) times(op string) []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls[op])
}
func (f *fakeCluster) enter(ctx context.Context, op string) error {
	f.mu.Lock()
	f.calls[op] = append(f.calls[op], time.Now())
	if f.blocked[op] > 0 {
		f.blocked[op]--
		f.mu.Unlock()
		<-ctx.Done()
		return ctx.Err()
	}
	if queued := f.failures[op]; len(queued) > 0 {
		f.failures[op] = queued[1:]
		f.mu.Unlock()
		return queued[0]
	}
	f.mu.Unlock()
	return ctx.Err()
}

// snapshotLocked aggregates the scope's presence members by subject.
func (f *fakeCluster) snapshotLocked(scope ws.Scope) ws.PresenceSnapshot {
	if f.revision == 0 {
		f.revision = 1
	}
	bySubject := make(map[ws.MemberID]*ws.MemberFrame)
	for _, scopes := range f.members {
		if m, ok := scopes[scope]; ok && m.Presence {
			if frame := bySubject[m.Subject]; frame != nil {
				frame.Connections++
			} else {
				bySubject[m.Subject] = &ws.MemberFrame{ID: m.Subject, Data: bytes.Clone(m.Data), Connections: 1}
			}
		}
	}
	snapshot := ws.PresenceSnapshot{Revision: f.revision, Members: []ws.MemberFrame{}}
	for _, frame := range bySubject {
		snapshot.Members = append(snapshot.Members, *frame)
	}
	slices.SortFunc(snapshot.Members, func(a, b ws.MemberFrame) int { return strings.Compare(string(a.ID), string(b.ID)) })
	return snapshot
}

func (f *fakeCluster) WebSocketCheck(ctx context.Context, key ws.ClusterKey) error {
	f.mu.Lock()
	f.keys = append(f.keys, key)
	f.mu.Unlock()
	return f.enter(ctx, "check")
}
func (f *fakeCluster) WebSocketOpen(ctx context.Context, _ ws.ClusterKey, instance ws.InstanceID, id ws.ConnectionID) error {
	if err := f.enter(ctx, "open"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.owners[id] = instance
	return nil
}
func (f *fakeCluster) WebSocketTouch(ctx context.Context, _ ws.ClusterKey, instance ws.InstanceID, id ws.ConnectionID) error {
	if err := f.enter(ctx, "touch"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners[id] != instance {
		return ws.Stopping
	}
	return nil
}
func (f *fakeCluster) WebSocketJoin(ctx context.Context, _ ws.ClusterKey, _ ws.InstanceID, id ws.ConnectionID, m ws.ClusterMembership) (ws.PresenceSnapshot, error) {
	if err := f.enter(ctx, "join"); err != nil {
		return ws.PresenceSnapshot{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if prior, ok := f.members[id][m.Scope]; ok && (prior.Subject != m.Subject || prior.Presence != m.Presence || !bytes.Equal(prior.Data, m.Data)) {
		return ws.PresenceSnapshot{}, ws.MembershipConflict
	}
	if f.members[id] == nil {
		f.members[id] = make(map[ws.Scope]ws.ClusterMembership)
	}
	m.Data = bytes.Clone(m.Data)
	f.members[id][m.Scope] = m
	if m.Presence {
		f.revision++
	}
	return f.snapshotLocked(m.Scope), nil
}
func (f *fakeCluster) WebSocketLeave(ctx context.Context, _ ws.ClusterKey, _ ws.InstanceID, id ws.ConnectionID, scope ws.Scope) error {
	if err := f.enter(ctx, "leave"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if prior, ok := f.members[id][scope]; ok {
		if prior.Presence {
			f.revision++
		}
		delete(f.members[id], scope)
	}
	if f.onLeave != nil {
		f.onLeave(ctx)
	}
	return nil
}
func (f *fakeCluster) WebSocketClose(ctx context.Context, _ ws.ClusterKey, _ ws.InstanceID, id ws.ConnectionID) error {
	if err := f.enter(ctx, "close"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.members[id] {
		if m.Presence {
			f.revision++
			break
		}
	}
	delete(f.members, id)
	delete(f.owners, id)
	return nil
}
func (f *fakeCluster) WebSocketMembers(ctx context.Context, _ ws.ClusterKey, scope ws.Scope) (ws.PresenceSnapshot, error) {
	if err := f.enter(ctx, "members"); err != nil {
		return ws.PresenceSnapshot{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshotLocked(scope), nil
}

// Publish records every fan-out envelope for wire assertions.
func (f *fakeCluster) Publish(ctx context.Context, channel pubsub.Channel, data []byte) (uint64, error) {
	f.mu.Lock()
	f.topic = channel
	f.published = append(f.published, bytes.Clone(data))
	f.mu.Unlock()
	return f.send(ctx, channel, data)
}

// inject delivers a raw envelope to subscribers without recording it.
func (f *fakeCluster) inject(t *testing.T, data []byte) {
	t.Helper()
	f.mu.Lock()
	topic := f.topic
	f.mu.Unlock()
	_, err := f.send(t.Context(), topic, data)
	must(t, err)
}

// envelopes returns recorded envelopes of one kind, decoded as JSON objects.
func (f *fakeCluster) envelopes(t *testing.T, kind string) []map[string]json.RawMessage {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var result []map[string]json.RawMessage
	for _, data := range f.published {
		var envelope map[string]json.RawMessage
		must(t, json.Unmarshal(data, &envelope))
		if string(envelope["kind"]) == `"`+kind+`"` {
			result = append(result, envelope)
		}
	}
	return result
}

func (f *fakeCluster) Subscribe(ctx context.Context, channels []pubsub.Channel, limits pubsub.Limits) (pubsub.Stream, error) {
	if err := f.enter(ctx, "subscribe"); err != nil {
		return nil, err
	}
	stream, err := f.Backend.Subscribe(ctx, channels, limits)
	if err != nil {
		return nil, err
	}
	return &faultStream{Stream: f.flow.track(stream, channels), lose: f.lose, exit: f.exit}, nil
}

// faultStream loses its delivery or calls runtime.Goexit in the reading
// goroutine (the hub's receive loop) when signalled.
type faultStream struct {
	pubsub.Stream
	lose <-chan struct{}
	exit <-chan struct{}
}

func (s *faultStream) Next(ctx context.Context) (pubsub.Message, error) {
	type result struct {
		message pubsub.Message
		err     error
	}
	read, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan result, 1)
	go func() {
		message, err := s.Stream.Next(read)
		results <- result{message, err}
	}()
	select {
	case r := <-results:
		return r.message, r.err
	case <-s.lose:
		cancel()
		<-results
		return pubsub.Message{}, pubsub.ErrDisconnected
	case <-s.exit:
		cancel()
		<-results
		runtime.Goexit()
		return pubsub.Message{}, nil
	}
}

func faultConfig(suffix string) ws.ClusterConfig {
	return ws.DefaultClusterConfig(keyspace.Namespace{Application: "faults", Environment: "test-" + suffix})
}

func TestTransientFailuresFailOnlyTheOperationAndPolicyConflictStops(t *testing.T) {
	channel := ws.Public[RoomOwner]("transient", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	f := newFakeCluster(t)
	s := serve(t, registry(t, ws.Register(channel)), nil, f, faultConfig("transient"))
	p := s.dial(t, false)
	f.fail("join", fault.New(fault.Timeout, "simulated latency spike"))
	p.send(t, ws.Request{Action: ws.Subscribe, ID: "blip", Channel: channel.ID(), Room: room("1")})
	if code := p.next(t, ws.ErrorResponse).Code; code != ws.Unavailable {
		t.Fatal("transient failure was not retryable", code)
	}
	if snapshot := s.hub.Snapshot(); snapshot.Stopping || snapshot.Failures == 0 {
		t.Fatal("transient failure stopped the hub or was not counted", snapshot)
	}
	p.subscribe(t, "retry", channel.ID(), room("1"), nil)
	if snapshot := s.hub.Snapshot(); snapshot.Degraded || snapshot.Stopping {
		t.Fatal("successful retry did not recover", snapshot)
	}
	f.fail("leave", fault.New(fault.Timeout, "simulated failover"))
	p.send(t, ws.Request{Action: ws.Unsubscribe, ID: "leave", Channel: channel.ID(), Room: room("1")})
	eventually(t, func() bool { return s.hub.Snapshot().Connections == 0 })
	if f.remainingMemberships() != 0 {
		t.Fatal("disconnect did not remove the failed socket's membership")
	}
	reconnected := s.dial(t, false)
	reconnected.subscribe(t, "rejoin", channel.ID(), room("1"), nil)
	if s.hub.Snapshot().Stopping {
		t.Fatal("failed leave stopped the hub")
	}
	f.fail("join", ws.PolicyConflict)
	other := s.dial(t, false)
	other.send(t, ws.Request{Action: ws.Subscribe, ID: "conflict", Channel: channel.ID(), Room: room("2")})
	eventually(t, func() bool { return s.hub.Snapshot().Stopping })
	stop, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := s.hub.Stop(stop); !errors.Is(err, ws.PolicyConflict) {
		t.Fatal("policy conflict was not terminal", err)
	}
}

func TestSubscribeReplacesConflictingMembershipWithOneLeave(t *testing.T) {
	adapter, guard, scopes := authenticated(t)
	channel := ws.Private[PresenceOwner]("membership-conflict", ws.DefineRooms(foundryhttp.IntegerPath[int64]()), guard, func(context.Context, Account, ws.Target[int64]) error { return nil }).WithAccessScopes(scopes)
	presence := ws.WithPresence(channel, textContract[Member](), func(context.Context, Account) (Member, error) { return Member{"current"}, nil })
	f := newFakeCluster(t)
	s := serve(t, registry(t, ws.Register(presence.Channel())), adapter, f, faultConfig("membership-conflict"))
	p := s.dial(t, true)
	p.subscribe(t, "first", channel.ID(), room("1"), nil)
	first := ws.Scope{Channel: channel.ID(), Room: "1", HasRoom: true}
	second := ws.Scope{Channel: channel.ID(), Room: "2", HasRoom: true}
	// Seed a record for the same connection in a scope it has yet to join locally.
	f.mu.Lock()
	for _, memberships := range f.members {
		prior := memberships[first]
		prior.Scope = second
		prior.Data = payload("stale")
		memberships[second] = prior
	}
	f.revision++
	f.mu.Unlock()
	joins, leaves := f.count("join"), f.count("leave")
	joined := p.subscribe(t, "replace", channel.ID(), room("2"), nil)
	if f.count("join") != joins+2 || f.count("leave") != leaves+1 || f.count("open") != 1 {
		t.Fatal("membership conflict did not resolve with one leave and a rejoin on the same connection")
	}
	if len(joined.Members) != 1 || !bytes.Equal(joined.Members[0].Data, payload("current")) {
		t.Fatal("rejoin did not replace the stored member data", joined.Members)
	}
}

func TestStreamLossClosesWith1013AndResubscribesWithBackoff(t *testing.T) {
	t.Parallel()
	channel := ws.Public[RoomOwner]("gaps", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	out := ws.DefineOutgoing(channel, "updated", textContract[Payload]())
	f := newFakeCluster(t)
	s := serve(t, registry(t, ws.Register(channel, out.Registration())), nil, f, faultConfig("gaps"))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	socket, err := client.Dial(ctx, "ws"+strings.TrimPrefix(s.http.URL, "http"), http.Header{"Origin": []string{s.http.URL}}, 64<<10)
	must(t, err)
	defer socket.Close()
	must(t, socket.Send(ctx, ws.Request{Version: ws.ProtocolVersion, Action: ws.Subscribe, ID: "join", Channel: channel.ID(), Room: room("1")}))
	if reply, err := socket.Receive(ctx); err != nil || reply.Type != ws.Subscribed {
		t.Fatal(reply, err)
	}
	// The first two resubscription checks fail, so the delays must grow.
	f.fail("check", fault.New(fault.Timeout, "authority still recovering"), fault.New(fault.Timeout, "authority still recovering"))
	checks := f.count("check")
	lost := time.Now()
	f.lose <- struct{}{}
	_, err = socket.Receive(ctx)
	if status := transport.CloseStatus(err); status != transport.StatusTryAgainLater {
		t.Fatal("gapped socket was not closed with 1013", status, err)
	}
	eventually(t, func() bool { s := s.hub.Snapshot(); return s.Streaming && s.Resubscriptions == 1 })
	attempts := f.times("check")[checks:]
	if len(attempts) != 3 {
		t.Fatal("unexpected resubscription attempts", len(attempts))
	}
	first, second, third := attempts[0].Sub(lost), attempts[1].Sub(attempts[0]), attempts[2].Sub(attempts[1])
	if first < 45*time.Millisecond || second < 95*time.Millisecond || third < 190*time.Millisecond {
		t.Fatal("resubscription did not back off exponentially", first, second, third)
	}
	if snapshot := s.hub.Snapshot(); snapshot.Gaps != 1 || snapshot.Degraded || snapshot.Stopping {
		t.Fatal("recovered gap left the hub degraded", snapshot)
	}
	again := s.dial(t, false)
	again.subscribe(t, "again", channel.ID(), room("1"), nil)
	id, err := ws.Publish(t.Context(), s.hub, channel, int64(1), out, Payload{"after"})
	must(t, err)
	if again.next(t, ws.EventResponse).MessageID != id {
		t.Fatal("resubscribed stream did not deliver")
	}
}

func TestRetainedConnectionsSurviveGapsAndPresenceIsResynchronized(t *testing.T) {
	adapter, guard, scopes := authenticated(t)
	channel := ws.Private[PresenceOwner]("members", ws.DefineRooms(foundryhttp.IntegerPath[int64]()), guard, func(context.Context, Account, ws.Target[int64]) error { return nil }).WithAccessScopes(scopes)
	presence := ws.WithPresence(channel, textContract[Member](), func(context.Context, Account) (Member, error) { return Member{"local"}, nil })
	f := newFakeCluster(t)
	cluster := faultConfig("retain")
	cluster.RetainConnectionsOnGap = true
	s := serve(t, registry(t, ws.Register(presence.Channel())), adapter, f, cluster)
	p := s.dial(t, true)
	p.subscribe(t, "join", channel.ID(), room("1"), nil)
	// Let the refresh triggered by this join finish first.
	eventually(t, func() bool { return f.count("members") >= 1 })
	time.Sleep(100 * time.Millisecond)
	// A remote member joined while this instance was not listening: only the
	// resynchronization after the gap can reveal it.
	remote, err := model.NewIDAt[ws.Connection](time.Now())
	must(t, err)
	scope := ws.Scope{Channel: channel.ID(), Room: "1", HasRoom: true}
	f.mu.Lock()
	f.members[remote] = map[ws.Scope]ws.ClusterMembership{scope: {Scope: scope, Subject: ws.MemberID(strings.Repeat("b", 64)), Presence: true, Data: json.RawMessage(`{"text":"remote"}`)}}
	f.revision++
	f.mu.Unlock()
	f.lose <- struct{}{}
	for {
		// Skip this connection's own join; the remote one follows the gap.
		joined := p.next(t, ws.PresenceJoined)
		if joined.Member != nil && joined.Member.ID == ws.MemberID(strings.Repeat("b", 64)) {
			break
		}
	}
	if snapshot := s.hub.Snapshot(); snapshot.Connections != 1 || snapshot.Resubscriptions != 1 || snapshot.Gaps != 1 {
		t.Fatal("retained connection was closed by the gap or presence refreshed before resubscription", snapshot)
	}
	// A burst of presence changes is coalesced into few authority reads.
	changes := f.envelopes(t, "presence_changed")
	if len(changes) == 0 {
		t.Fatal("join published no presence change")
	}
	burst, err := json.Marshal(changes[0])
	must(t, err)
	before := f.count("members")
	for range 40 {
		f.inject(t, burst)
	}
	eventually(t, func() bool { return f.count("members") > before })
	time.Sleep(200 * time.Millisecond)
	if reads := f.count("members") - before; reads > 3 {
		t.Fatal("presence refresh was not debounced", reads)
	}
}

// Virtual time over an in-memory connection keeps every renewal at its place in
// the lease, however long the machine pauses.
func TestLeaseRenewalToleratesTransientFailuresUntilTheLeaseEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		channel := ws.Public[RoomOwner]("leases", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		f := newFakeCluster(t)
		cluster := faultConfig("leases")
		cluster.ConnectionTTL = 600 * time.Millisecond
		cluster.OperationTimeout = 100 * time.Millisecond
		hub, err := ws.NewDistributed(registry(t, ws.Register(channel)), nil, localConfig(), f, cluster)
		must(t, err)
		must(t, hub.Start(t.Context()))
		listener := httplisten.NewPipe()
		server := &http.Server{Handler: hub}
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() {
			must(t, hub.Stop(context.Background()))
			must(t, server.Close())
		})
		origin := "http://" + listener.Addr().String()
		socket, _, err := transport.Dial(t.Context(), origin, &transport.DialOptions{
			HTTPClient: &http.Client{Transport: &http.Transport{DialContext: listener.DialContext}},
			HTTPHeader: http.Header{"Origin": []string{origin}}, Subprotocols: []string{ws.Subprotocol},
		})
		must(t, err)
		defer socket.CloseNow()
		exchange := func(request ws.Request, want ws.ResponseType) {
			t.Helper()
			request.Version = ws.ProtocolVersion
			data, err := json.Marshal(request)
			must(t, err)
			must(t, socket.Write(t.Context(), transport.MessageText, data))
			_, data, err = socket.Read(t.Context())
			must(t, err)
			var response ws.Response
			must(t, json.Unmarshal(data, &response))
			if response.Type != want {
				t.Fatal("unexpected response", response.Type, response.Code)
			}
		}
		exchange(ws.Request{Action: ws.Subscribe, ID: "join", Channel: channel.ID(), Room: room("1")}, ws.Subscribed)
		// One renewal times out: the lease still has room for another attempt.
		f.block("touch", 1)
		time.Sleep(cluster.ConnectionTTL)
		if touches := f.count("touch"); touches != 2 {
			t.Fatal("a renewal did not follow the one that timed out", touches)
		}
		exchange(ws.Request{Action: ws.Unsubscribe, ID: "alive", Channel: channel.ID(), Room: room("1")}, ws.Unsubscribed)
		if hub.Snapshot().Connections != 1 {
			t.Fatal("a tolerated renewal failure closed the connection")
		}
		// Renewals that keep failing end the connection before its lease expires.
		renewed := f.times("touch")[1]
		f.fail("touch", slices.Repeat([]error{fault.New(fault.Timeout, "authority unavailable")}, 64)...)
		closing, cancel := context.WithTimeout(t.Context(), 2*cluster.ConnectionTTL)
		defer cancel()
		if _, _, err := socket.Read(closing); err == nil {
			t.Fatal("unexpected frame")
		}
		if held := time.Since(renewed); held > cluster.ConnectionTTL {
			t.Fatal("connection outlived its unrenewed lease", held)
		}
		if hub.Snapshot().Stopping {
			t.Fatal("lease loss stopped the hub")
		}
	})
}

func TestAdapterGoexitInReceiveResubscribes(t *testing.T) {
	channel := ws.Public[RoomOwner]("goexit", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	f := newFakeCluster(t)
	s := serve(t, registry(t, ws.Register(channel)), nil, f, faultConfig("goexit"))
	subscriptions := f.count("subscribe")
	f.exit <- struct{}{}
	eventually(t, func() bool {
		snapshot := s.hub.Snapshot()
		return snapshot.Streaming && snapshot.Resubscriptions == 1 && f.count("subscribe") == subscriptions+1
	})
	if snapshot := s.hub.Snapshot(); snapshot.Stopping || snapshot.Gaps != 1 {
		t.Fatal("adapter Goexit stopped the hub or was not recorded as a gap", snapshot)
	}
}

func TestExclusionsTravelInTheEnvelopeAndUnknownEnvelopesAreDropped(t *testing.T) {
	channel := ws.Public[RoomOwner]("relays", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	out := ws.DefineOutgoing(channel, "updated", textContract[Payload]())
	incoming := ws.DefineIncoming(channel, "relay", textContract[Payload]())
	r := registry(t, ws.Register(channel, out.Registration(), incoming.RelayToOthers(out)))
	f := newFakeCluster(t)
	s := serve(t, r, nil, f, faultConfig("relays"))
	sender, receiver := s.dial(t, false), s.dial(t, false)
	sender.subscribe(t, "a", channel.ID(), room("1"), nil)
	receiver.subscribe(t, "b", channel.ID(), room("1"), nil)
	sender.send(t, ws.Request{Action: ws.Message, ID: "relay", Channel: channel.ID(), Room: room("1"), Event: "relay", Payload: payload("hello")})
	relayed := receiver.next(t, ws.EventResponse)
	sender.next(t, ws.Acknowledged)
	// The next publication is ordered after the relay's echo on the stream.
	barrier, err := ws.Publish(t.Context(), s.hub, channel, int64(1), out, Payload{"barrier"})
	must(t, err)
	if got := sender.next(t, ws.EventResponse).MessageID; got != barrier {
		t.Fatal("the sender received its own relay")
	}
	if receiver.next(t, ws.EventResponse).MessageID != barrier || relayed.MessageID == barrier {
		t.Fatal("receiver missed the ordered publications")
	}
	carried := 0
	for _, envelope := range f.envelopes(t, "publication") {
		if _, excluded := envelope["connection"]; excluded {
			carried++
		}
	}
	if carried != 1 {
		t.Fatal("the relay's exclusion was not carried by exactly its own envelope", carried)
	}
	// A connection of another instance is excluded the same way.
	elsewhere, err := model.NewIDAt[ws.Connection](time.Now())
	must(t, err)
	remote, err := ws.Publish(t.Context(), s.hub, channel, int64(1), out, Payload{"x"}, ws.ExceptConnection(elsewhere))
	must(t, err)
	if sender.next(t, ws.EventResponse).MessageID != remote || receiver.next(t, ws.EventResponse).MessageID != remote {
		t.Fatal("a connection of another instance changed local delivery")
	}
	if envelopes := f.envelopes(t, "publication"); string(envelopes[len(envelopes)-1]["connection"]) != `"`+elsewhere.String()+`"` {
		t.Fatal("the remote exclusion was not carried in the envelope")
	}
	// An envelope with a member this release does not know is dropped alone.
	publications := f.envelopes(t, "publication")
	extended := publications[len(publications)-1]
	extended["future"] = json.RawMessage(`1`)
	data, err := json.Marshal(extended)
	must(t, err)
	f.inject(t, data)
	eventually(t, func() bool { return s.hub.Snapshot().DroppedEnvelopes == 1 })
	if snapshot := s.hub.Snapshot(); snapshot.Stopping || !snapshot.Streaming {
		t.Fatal("an unknown envelope member stopped the stream", snapshot)
	}
	next, err := ws.Publish(t.Context(), s.hub, channel, int64(1), out, Payload{"after"})
	must(t, err)
	if receiver.next(t, ws.EventResponse).MessageID != next {
		t.Fatal("delivery did not continue after a dropped envelope")
	}

}

var _ ws.ClusterBackend = (*fakeCluster)(nil)

// remainingMemberships counts the authority records of every connection.
func (f *fakeCluster) remainingMemberships() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for _, scopes := range f.members {
		total += len(scopes)
	}
	return total
}

// awaitRenewals waits for two further lease renewals, so a leftover record would
// have been renewed twice, and reports whether the connection ended meanwhile.
func awaitRenewals(t *testing.T, f *fakeCluster, p *peer) (closed bool) {
	t.Helper()
	touches := f.count("touch")
	deadline := time.After(3 * time.Second)
	for f.count("touch") < touches+2 {
		select {
		case <-p.done:
			return true
		case <-deadline:
			t.Fatal("lease renewals did not run")
		case <-time.After(10 * time.Millisecond):
		}
	}
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// A membership whose leave failed against the authority must not outlive the
// local subscription for the life of the connection: it is retried, or the
// connection ends (the guide says missed cleanup expires, not that it renews).
func TestFailedLeaveDoesNotLeaveMembershipRenewedForTheLifeOfTheConnection(t *testing.T) {
	channel := ws.Public[RoomOwner]("failed-leave", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	f := newFakeCluster(t)
	cluster := faultConfig("failedleave")
	cluster.ConnectionTTL = 600 * time.Millisecond
	cluster.OperationTimeout = 100 * time.Millisecond
	s := serve(t, registry(t, ws.Register(channel)), nil, f, cluster)
	p := s.dial(t, false)
	p.subscribe(t, "join", channel.ID(), room("1"), nil)
	if f.remainingMemberships() != 1 {
		t.Fatal("join did not register a membership")
	}
	f.fail("leave", fault.New(fault.Timeout, "simulated failover"))
	p.send(t, ws.Request{Action: ws.Unsubscribe, ID: "leave", Channel: channel.ID(), Room: room("1")})
	if !awaitRenewals(t, f, p) {
		t.Fatal("connection kept renewing after a failed leave")
	}
}

// The same leftover after a subscribe that failed after the authority join:
// the compensating leave fails too and nothing retries it.
func TestFailedCompensationLeaveDoesNotLeaveMembershipRenewedForTheLifeOfTheConnection(t *testing.T) {
	channel := ws.Public[RoomOwner]("failed-compensation", ws.DefineRooms(foundryhttp.IntegerPath[int64]())).WithReplay(ws.ReplayConfig{Messages: 3, Bytes: 4096, TTL: time.Minute})
	f := newFakeCluster(t)
	cluster := faultConfig("failedcompensation")
	cluster.ConnectionTTL = 600 * time.Millisecond
	cluster.OperationTimeout = 100 * time.Millisecond
	s := serve(t, registry(t, ws.Register(channel)), nil, f, cluster)
	p := s.dial(t, false)
	// The join succeeds, the history read inside the same call fails, and so
	// does the compensating leave.
	f.fail("history", fault.New(fault.Timeout, "simulated latency spike"))
	f.fail("leave", fault.New(fault.Timeout, "simulated failover"))
	p.send(t, ws.Request{Action: ws.Subscribe, ID: "join", Channel: channel.ID(), Room: room("1")})
	if !awaitRenewals(t, f, p) {
		t.Fatal("connection kept renewing after a failed compensating leave")
	}
	if f.count("join") != 1 || f.count("leave") != 1 {
		t.Fatal("the sequence did not reach the compensating leave", f.count("join"), f.count("leave"))
	}
}

func TestFailedLeaveNotifiesOtherHubOfPresenceChange(t *testing.T) {
	adapter, guard, scopes := authenticated(t)
	channel := ws.Private[PresenceOwner]("failed-presence-leave", ws.DefineRooms(foundryhttp.IntegerPath[int64]()), guard, func(context.Context, Account, ws.Target[int64]) error { return nil }).WithAccessScopes(scopes)
	presence := ws.WithPresence(channel, textContract[Member](), func(context.Context, Account) (Member, error) { return Member{"safe"}, nil })
	r := registry(t, ws.Register(presence.Channel()))
	f := newFakeCluster(t)
	cluster := faultConfig("failed-presence-leave")
	first, second := serve(t, r, adapter, f, cluster), serve(t, r, adapter, f, cluster)
	leaving, observer := first.dial(t, true), second.dial(t, true)
	joined := observer.subscribe(t, "observe", channel.ID(), room("1"), nil)
	if len(joined.Members) != 1 || joined.Members[0].Connections != 1 {
		t.Fatal("observer did not see its own tab", joined.Members)
	}
	leaving.subscribe(t, "join", channel.ID(), room("1"), nil)
	both := observer.next(t, ws.PresenceUpdated)
	if both.Member == nil || both.Member.ID != joined.Members[0].ID || both.Member.Connections != 2 {
		t.Fatal("observer did not see both tabs", both.Member)
	}
	before := len(f.envelopes(t, "presence_changed"))
	f.fail("leave", fault.New(fault.Timeout, "simulated failover"))
	leaving.send(t, ws.Request{Action: ws.Unsubscribe, ID: "leave", Channel: channel.ID(), Room: room("1")})
	eventually(t, func() bool { return first.hub.Snapshot().Connections == 0 })
	changes := f.envelopes(t, "presence_changed")[before:]
	var scope ws.Scope
	if len(changes) != 1 {
		t.Fatal("disconnect did not publish a presence invalidation", len(changes))
	}
	must(t, json.Unmarshal(changes[0]["scope"], &scope))
	if want := (ws.Scope{Channel: channel.ID(), Room: "1", HasRoom: true}); scope != want {
		t.Fatal("disconnect invalidated the wrong scope", scope, want)
	}
	updated := observer.next(t, ws.PresenceUpdated)
	if updated.Member == nil || updated.Member.ID != joined.Members[0].ID || updated.Member.Connections != 1 {
		t.Fatal("observer did not see the failed leave", updated.Member)
	}
}

// A request that is not a WebSocket upgrade must not cost the authority an
// open and a close.
func TestNonUpgradeRequestCostsNoClusterOperations(t *testing.T) {
	channel := ws.Public[RoomOwner]("non-upgrade", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	f := newFakeCluster(t)
	s := serve(t, registry(t, ws.Register(channel)), nil, f, faultConfig("nonupgrade"))
	opens, closes := f.count("open"), f.count("close")
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.http.URL, nil)
	must(t, err)
	request.Header.Set("Origin", s.http.URL)
	request.Header.Set("Sec-WebSocket-Protocol", ws.Subprotocol)
	response, err := http.DefaultClient.Do(request)
	must(t, err)
	response.Body.Close()
	if response.StatusCode == http.StatusSwitchingProtocols {
		t.Fatal("a plain request was upgraded")
	}
	eventually(t, func() bool { return s.hub.Snapshot().Connections == 0 })
	if f.count("open") != opens || f.count("close") != closes {
		t.Fatal("a non-upgrade request reached the authority", response.StatusCode, f.count("open")-opens, f.count("close")-closes)
	}
}

func TestUpgradeWithFailedClusterOpenReturnsServiceUnavailable(t *testing.T) {
	for name, test := range map[string]struct {
		failure error
		refused uint64
	}{
		"failover": {fault.New(fault.Timeout, "simulated failover"), 0},
		"full":     {ws.CapacityExceeded, 1}, // The limit of the whole cluster counts like that of one hub.
	} {
		t.Run(name, func(t *testing.T) {
			channel := ws.Public[RoomOwner]("failed-open", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
			f := newFakeCluster(t)
			s := serve(t, registry(t, ws.Register(channel)), nil, f, faultConfig("failedopen"))
			f.fail("open", test.failure)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			socket, response, err := transport.Dial(ctx, s.http.URL, &transport.DialOptions{
				HTTPHeader:   http.Header{"Origin": []string{s.http.URL}},
				Subprotocols: []string{ws.Subprotocol},
			})
			if socket != nil {
				_ = socket.CloseNow()
			}
			if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
				t.Fatal("cluster open failure did not return HTTP 503", response, err)
			}
			if response.Header.Get("Sec-WebSocket-Accept") != "" {
				t.Fatal("refused response contained an upgrade header")
			}
			eventually(t, func() bool { return s.hub.Snapshot().Connections == 0 })
			if f.count("open") != 1 || f.count("close") != 1 {
				t.Fatal("uncertain open did not have one cleanup call", f.count("open"), f.count("close"))
			}
			if snapshot := s.hub.Snapshot(); snapshot.RefusedByConnectionLimit != test.refused || snapshot.Rejected != 1 {
				t.Fatal("refusals", snapshot.RefusedByConnectionLimit, snapshot.Rejected)
			}
		})
	}
}

// publishFailing wraps the fake authority so that only fan-out publishes fail.
type publishFailing struct {
	*fakeCluster
	fails    atomic.Bool
	stall    bool
	attempts atomic.Int64
}

func (p *publishFailing) Publish(ctx context.Context, channel pubsub.Channel, data []byte) (uint64, error) {
	if p.fails.Load() {
		if p.stall {
			<-ctx.Done()
			p.attempts.Add(1)
			return 0, ctx.Err()
		}
		p.attempts.Add(1)
		return 0, fault.New(fault.Timeout, "simulated publish failure")
	}
	return p.fakeCluster.Publish(ctx, channel, data)
}

func TestConfirmedPresenceLeaveSucceedsWhenPublishFails(t *testing.T) {
	for _, mode := range []string{"immediate", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			adapter, guard, scopes := authenticated(t)
			channel := ws.Private[PresenceOwner]("leave-publish-fails", ws.DefineRooms(foundryhttp.IntegerPath[int64]()), guard, func(context.Context, Account, ws.Target[int64]) error { return nil }).WithAccessScopes(scopes)
			presence := ws.WithPresence(channel, textContract[Member](), func(context.Context, Account) (Member, error) { return Member{"safe"}, nil })
			f := &publishFailing{fakeCluster: newFakeCluster(t), stall: mode == "deadline"}
			local := localConfig()
			local.OperationTimeout = 100 * time.Millisecond
			s := serveLocal(t, registry(t, ws.Register(presence.Channel())), adapter, f, faultConfig("leave-publish-fails"), local)
			p := s.dial(t, true)
			p.subscribe(t, "join", channel.ID(), room("1"), nil)
			before := s.hub.Snapshot().Failures
			f.fails.Store(true)
			p.send(t, ws.Request{Action: ws.Unsubscribe, ID: "leave", Channel: channel.ID(), Room: room("1")})
			if reply := p.next(t, ws.Unsubscribed); reply.ID != "leave" || f.remainingMemberships() != 0 {
				t.Fatal("confirmed leave did not reach the client and authority", reply)
			}
			if f.attempts.Load() == 0 || s.hub.Snapshot().Failures <= before {
				t.Fatal("publish failure did not reach cluster diagnostics")
			}
		})
	}
}

func TestConfirmedPresenceLeaveSucceedsAfterRecoveryCrossesDeadline(t *testing.T) {
	adapter, guard, scopes := authenticated(t)
	channel := ws.Private[PresenceOwner]("leave-before-deadline", ws.DefineRooms(foundryhttp.IntegerPath[int64]()), guard, func(context.Context, Account, ws.Target[int64]) error { return nil }).WithAccessScopes(scopes)
	presence := ws.WithPresence(channel, textContract[Member](), func(context.Context, Account) (Member, error) { return Member{"safe"}, nil })
	f := newFakeCluster(t)
	confirmed := make(chan context.Context, 1)
	f.onLeave = func(ctx context.Context) {
		select {
		case confirmed <- ctx:
		default:
		}
	}
	passedDeadline := make(chan struct{}, 1)
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
		if attr.Key == slog.MessageKey && attr.Value.String() == "WebSocket cluster recovered" {
			select {
			case ctx := <-confirmed:
				<-ctx.Done()
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					passedDeadline <- struct{}{}
				}
			default:
			}
		}
		return attr
	}}))
	local := localConfig()
	local.OperationTimeout = 100 * time.Millisecond
	backend := &dropBackend{ClusterBackend: f}
	s := serveLocal(t, registry(t, ws.Register(presence.Channel())), adapter, backend, faultConfig("leave-before-deadline"), local, ws.WithLogger(logger))
	p := s.dial(t, true)
	// Keep the join's invalidation from triggering a competing presence refresh.
	backend.arm(1)
	p.subscribe(t, "join", channel.ID(), room("1"), nil)
	f.fail("members", fault.New(fault.Timeout, "simulated presence read failure"))
	if _, err := presence.Members(t.Context(), s.hub, ws.Room(int64(1))); !errors.Is(err, ws.Unavailable) || !s.hub.Snapshot().Degraded {
		t.Fatal("failed presence read did not degrade the hub", err)
	}
	p.send(t, ws.Request{Action: ws.Unsubscribe, ID: "leave", Channel: channel.ID(), Room: room("1")})
	if reply := p.next(t, ws.Unsubscribed); reply.ID != "leave" || f.remainingMemberships() != 0 {
		t.Fatal("confirmed leave did not reach the client and authority", reply)
	}
	select {
	case <-passedDeadline:
	default:
		t.Fatal("the recovery log did not span the deadline after authority confirmation")
	}
}
