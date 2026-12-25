package websockettest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/pubsub"
	client "github.com/weiloon1234/Foundry-Go/testkit/websocket"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

// Run requires real Redis pub/sub and atomic membership/history operations.
// Every case receives its own bounded namespace; no shared data is enumerated.
// A history publication is one adapter call, so the duplicate-envelope technique
// of duplicateBackend applies only to channels without history (RunHistory).
func Run(t *testing.T, b ws.ClusterBackend, namespace keyspace.Namespace) {
	config := suffixedConfig(namespace)
	t.Run("fanout_replay_and_relay", func(t *testing.T) {
		joined := make(chan ws.ConnectionID, 8)
		channel := ws.Public[RoomOwner]("chat", ws.DefineRooms(foundryhttp.IntegerPath[int64]())).WithReplay(ws.ReplayConfig{Messages: 3, Bytes: 4096, TTL: time.Second}).WithHooks(ws.Hooks[int64, ws.Anonymous]{Joined: func(_ context.Context, m ws.MessageContext[int64, ws.Anonymous]) error {
			joined <- m.Connection
			return nil
		}})
		outgoing := ws.DefineOutgoing(channel, "updated", textContract[Payload]())
		incoming := ws.DefineIncoming(channel, "relay", textContract[Payload]()).AcknowledgeAccepted()
		r := registry(t, ws.Register(channel, outgoing.Registration(), incoming.Relay(outgoing)))
		cluster := config("fanout")
		first, second := serve(t, r, nil, b, cluster), serve(t, r, nil, b, cluster)
		publisher, err := ws.NewPublisher(r, localConfig(), b, cluster)
		must(t, err)
		t.Cleanup(func() { must(t, publisher.Close(context.Background())) })
		a, c := first.dial(t, false), second.dial(t, false)
		zero := 0
		a.subscribe(t, "room-a", channel.ID(), room("1"), &zero)
		c.subscribe(t, "room-c", channel.ID(), room("2"), &zero)
		<-joined
		secondID := <-joined
		c.subscribe(t, "whole-c", channel.ID(), nil, &zero)
		id, err := ws.Publish(t.Context(), publisher, channel, int64(1), outgoing, Payload{"private-room"})
		must(t, err)
		if a.next(t, ws.EventResponse).MessageID != id {
			t.Fatal("cross-instance room delivery lost identity")
		}
		// A same-stream channel broadcast acts as a fan-out ordering barrier. If room
		// isolation or duplicate suppression fails, its ID will not be the next one.
		all, err := ws.Broadcast(t.Context(), publisher, channel, outgoing, Payload{"all"})
		must(t, err)
		for _, p := range []*peer{a, c} {
			if p.next(t, ws.EventResponse).MessageID != all {
				t.Fatal("room leak or duplicate publication")
			}
		}
		// The sender receives acceptance and completion separately from its event;
		// Redis delivery may race completion, so collect the latter two without order.
		a.send(t, ws.Request{Action: ws.Message, ID: "relay", Channel: channel.ID(), Room: room("1"), Event: "relay", Payload: payload("relayed")})
		a.next(t, ws.Accepted)
		seen := map[ws.ResponseType]bool{}
		for len(seen) < 2 {
			select {
			case frame := <-a.frames:
				if frame.Type != ws.Acknowledged && frame.Type != ws.EventResponse {
					t.Fatal("unexpected relay response", frame.Type)
				}
				if seen[frame.Type] {
					t.Fatal("relay duplicate")
				}
				seen[frame.Type] = true
			case <-time.After(3 * time.Second):
				t.Fatal("relay incomplete")
			}
		}
		a.close()
		eventually(t, func() bool { return first.hub.Snapshot().Connections == 0 })
		reconnect := first.dial(t, false)
		reconnect.subscribe(t, "recent", channel.ID(), room("1"), nil)
		ids := make(map[ws.MessageID]bool)
		for i := 0; i < 3; i++ {
			frame := reconnect.next(t, ws.EventResponse)
			if !frame.Replayed || ids[frame.MessageID] {
				t.Fatal("history marker/deduplication failed")
			}
			ids[frame.MessageID] = true
		}
		reconnect.barrier(t, channel.ID(), room("1"))
		c.barrier(t, channel.ID(), nil)
		c.barrier(t, channel.ID(), room("2"))
		must(t, ws.DisconnectConnection(t.Context(), publisher, secondID))
		eventually(t, func() bool { return second.hub.Snapshot().Connections == 0 })
		if first.hub.Snapshot().Connections != 1 {
			t.Fatal("connection disconnect crossed instance/identity")
		}
	})
	t.Run("presence_tabs_limits_and_revocation", func(t *testing.T) {
		adapter, guard, scopes := authenticated(t)
		channel := ws.Private[PresenceOwner]("members", ws.DefineRooms(foundryhttp.IntegerPath[int64]()), guard, func(context.Context, Account, ws.Target[int64]) error { return nil }).WithAccessScopes(scopes)
		presence := ws.WithPresence(channel, textContract[Member](), func(context.Context, Account) (Member, error) { return Member{"safe"}, nil })
		r := registry(t, ws.Register(presence.Channel()))
		cluster := config("presence")
		cluster.MaxConnections = 3
		cluster.MaxConnectionsPerSubject = 2
		cluster.ConnectionTTL = 900 * time.Millisecond
		cluster.OperationTimeout = 200 * time.Millisecond
		first, second := serve(t, r, adapter, b, cluster), serve(t, r, adapter, b, cluster)
		a, c, excess := first.dial(t, true), second.dial(t, true), second.dial(t, true)
		a.subscribe(t, "one", channel.ID(), room("1"), nil)
		joined := c.subscribe(t, "two", channel.ID(), room("1"), nil)
		if len(joined.Members) != 1 || joined.Members[0].Connections != 2 || strings.Contains(string(joined.Members[0].Data), "never-export") {
			t.Fatal("cluster presence exposed model or miscounted tabs")
		}
		// A connection in multiple rooms consumes a single subject slot.
		c.subscribe(t, "second-room", channel.ID(), room("2"), nil)
		excess.send(t, ws.Request{Action: ws.Subscribe, ID: "over", Channel: channel.ID(), Room: room("1")})
		if excess.next(t, ws.ErrorResponse).Code != ws.CapacityExceeded {
			t.Fatal("distributed subject quota bypass")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		denied, err := client.Dial(ctx, "ws"+strings.TrimPrefix(first.http.URL, "http"), http.Header{"Origin": []string{first.http.URL}}, 64<<10)
		if denied != nil {
			denied.Close()
		}
		if err == nil {
			t.Fatal("cluster connection quota bypass")
		}
		if first.hub.Snapshot().Degraded || second.hub.Snapshot().Degraded {
			t.Fatal("ordinary capacity denial degraded authority")
		}
		a.close()
		eventually(t, func() bool {
			members, err := presence.Members(t.Context(), second.hub, ws.Room(int64(1)))
			return err == nil && len(members) == 1 && members[0].Connections == 1
		})
		// Surviving connections continuously touch their leases across multiple TTLs.
		time.Sleep(1100 * time.Millisecond)
		count, err := presence.Count(t.Context(), second.hub, ws.Room(int64(1)))
		must(t, err)
		if count != 1 {
			t.Fatal("live member expired")
		}
		publisher, err := ws.NewPublisher(r, localConfig(), b, cluster)
		must(t, err)
		defer publisher.Close(context.Background())
		must(t, ws.DisconnectSubject(t.Context(), publisher, guard, Account{ID: 7}.FoundryReference()))
		eventually(t, func() bool { return second.hub.Snapshot().Connections == 1 }) // Unsubscribed excess is not the subject.
		count, err = presence.Count(t.Context(), second.hub, ws.Room(int64(1)))
		must(t, err)
		if count != 0 {
			t.Fatal("last tab did not leave")
		}
	})
	t.Run("pending_replay_live_overlap", func(t *testing.T) {
		channel := ws.Public[RoomOwner]("overlap", ws.DefineRooms(foundryhttp.IntegerPath[int64]())).WithReplay(ws.ReplayConfig{Messages: 4, Bytes: 4096, TTL: time.Minute})
		out := ws.DefineOutgoing(channel, "updated", textContract[Payload]())
		r := registry(t, ws.Register(channel, out.Registration()))
		blocked := &historyBarrier{ClusterBackend: b, entered: make(chan struct{}), release: make(chan struct{}), observed: make(chan struct{})}
		defer blocked.unblock()
		cluster := config("overlap")
		first := serve(t, r, nil, blocked, cluster)
		second := serve(t, r, nil, b, cluster)
		peer := first.dial(t, false)
		peer.send(t, ws.Request{Action: ws.Subscribe, ID: "join", Channel: channel.ID(), Room: room("1")})
		select {
		case <-blocked.entered:
		case <-time.After(time.Second):
			t.Fatal("history not requested")
		}
		id, err := ws.Publish(t.Context(), second.hub, channel, int64(1), out, Payload{"during-admission"})
		must(t, err)
		// Wait until the live bridge has buffered the frame, independently of history.
		select {
		case <-blocked.observed:
		case <-time.After(time.Second):
			t.Fatal("live bridge did not buffer publication")
		}
		blocked.unblock()
		peer.next(t, ws.Subscribed)
		frame := peer.next(t, ws.EventResponse)
		if frame.MessageID != id || !frame.Replayed {
			t.Fatal("replay/live overlap lost publication")
		}
		peer.barrier(t, channel.ID(), room("1"))
	})
	t.Run("transport_gap_resubscribes", func(t *testing.T) {
		channel := ws.Public[RoomOwner]("gap", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		out := ws.DefineOutgoing(channel, "updated", textContract[Payload]())
		gap := &gapBackend{ClusterBackend: b, fail: make(chan struct{})}
		first := serve(t, registry(t, ws.Register(channel, out.Registration())), nil, gap, config("gap"))
		peer := first.dial(t, false)
		peer.subscribe(t, "join", channel.ID(), room("1"), nil)
		close(gap.fail)
		// Sockets that may have missed events close with a retryable status;
		// the hub itself (and so the process) keeps running and resubscribes.
		eventually(t, func() bool { s := first.hub.Snapshot(); return s.Gaps == 1 && s.Connections == 0 })
		select {
		case <-peer.done:
		case <-time.After(3 * time.Second):
			t.Fatal("gapped socket stayed open")
		}
		eventually(t, func() bool {
			s := first.hub.Snapshot()
			return s.Streaming && !s.Degraded && !s.Stopping && s.Resubscriptions == 1
		})
		again := first.dial(t, false)
		again.subscribe(t, "rejoin", channel.ID(), room("1"), nil)
		id, err := ws.Publish(t.Context(), first.hub, channel, int64(1), out, Payload{"after-gap"})
		must(t, err)
		if again.next(t, ws.EventResponse).MessageID != id {
			t.Fatal("resubscribed stream did not deliver")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := first.hub.Stop(ctx); err != nil {
			t.Fatal("recovered gap reported as terminal", err)
		}
		if first.hub.Snapshot().BackgroundTasks != 0 {
			t.Fatal("bridge leaked after recovery")
		}
	})
	t.Run("transient_failure_fails_only_the_operation", func(t *testing.T) {
		channel := ws.Public[RoomOwner]("transient", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		flaky := &flakyJoinBackend{ClusterBackend: b}
		flaky.failures.Store(1)
		first := serve(t, registry(t, ws.Register(channel)), nil, flaky, config("transient"))
		peer := first.dial(t, false)
		peer.send(t, ws.Request{Action: ws.Subscribe, ID: "blip", Channel: channel.ID(), Room: room("1")})
		if code := peer.next(t, ws.ErrorResponse).Code; code != ws.Unavailable {
			t.Fatal("transient authority failure was not retryable", code)
		}
		if s := first.hub.Snapshot(); s.Stopping || s.Failures == 0 {
			t.Fatal("transient failure terminated or was not counted", s)
		}
		peer.subscribe(t, "retry", channel.ID(), room("1"), nil)
		if s := first.hub.Snapshot(); s.Degraded || s.Stopping {
			t.Fatal("successful retry did not clear degradation", s)
		}
	})
	t.Run("policy_conflict_is_terminal", func(t *testing.T) {
		channel := ws.Public[RoomOwner]("conflict", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		conflict := &flakyJoinBackend{ClusterBackend: b, conflict: true}
		conflict.failures.Store(1)
		first := serve(t, registry(t, ws.Register(channel)), nil, conflict, config("conflict"))
		peer := first.dial(t, false)
		peer.send(t, ws.Request{Action: ws.Subscribe, ID: "conflict", Channel: channel.ID(), Room: room("1")})
		eventually(t, func() bool { return first.hub.Snapshot().Stopping })
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := first.hub.Stop(ctx); !errors.Is(err, ws.PolicyConflict) {
			t.Fatal("policy conflict was not terminal", err)
		}
	})
	t.Run("changed_channels_wait_for_stored_state", func(t *testing.T) {
		channel := ws.Public[RoomOwner]("kept", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		added := ws.Public[RoomOwner]("added", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		before, after := registry(t, ws.Register(channel)), registry(t, ws.Register(channel), ws.Register(added))
		cluster := config("changed")
		cluster.ConnectionTTL = 600 * time.Millisecond
		cluster.OperationTimeout = 300 * time.Millisecond
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		starting := func() *ws.Hub {
			hub, err := ws.NewDistributed(after, nil, localConfig(), b, cluster)
			must(t, err)
			return hub
		}
		previous := serve(t, before, nil, b, cluster)
		previous.dial(t, false).subscribe(t, "live", channel.ID(), room("1"), nil)
		// A connection of the previous release keeps renewing its state, so the conflict stays.
		refused := starting()
		if err := refused.Start(ctx); !errors.Is(err, ws.PolicyConflict) {
			t.Fatal("a hub started beside a live hub of another policy", err)
		}
		if err := refused.Stop(ctx); !errors.Is(err, ws.PolicyConflict) {
			t.Fatal("the final conflict was not reported", err)
		}
		// A stop during the wait ends it and reports no fault.
		stopped := starting()
		wait, finish := context.WithTimeout(ctx, 100*time.Millisecond)
		defer finish()
		if err := stopped.Start(wait); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("start did not wait for the stored state", err)
		}
		must(t, stopped.Stop(ctx))
		// Nobody renews the state of a stopped release, so the next one starts by itself.
		must(t, previous.hub.Stop(ctx))
		serve(t, after, nil, b, cluster).dial(t, false).subscribe(t, "next", added.ID(), room("1"), nil)
	})
	t.Run("changed_channels_start_after_a_stop", func(t *testing.T) {
		channel := ws.Public[RoomOwner]("kept", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		added := ws.Public[RoomOwner]("added", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		cluster := config("replaced")
		cluster.ConnectionTTL = 30 * time.Second // serve waits three seconds for a start.
		previous := serve(t, registry(t, ws.Register(channel)), nil, b, cluster)
		previous.dial(t, false).subscribe(t, "live", channel.ID(), room("1"), nil)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		must(t, previous.hub.Stop(ctx))
		serve(t, registry(t, ws.Register(channel), ws.Register(added)), nil, b, cluster).dial(t, false).subscribe(t, "next", added.ID(), room("1"), nil)
	})
	t.Run("a_start_survives_a_publisher_of_another_policy", func(t *testing.T) {
		channel := ws.Public[RoomOwner]("kept", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		added := ws.Public[RoomOwner]("added", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		cluster := config("taken")
		worker, err := ws.NewPublisher(registry(t, ws.Register(channel)), localConfig(), b, cluster)
		must(t, err)
		t.Cleanup(func() { must(t, worker.Close(context.Background())) })
		id, err := model.NewIDAt[ws.Connection](time.Now())
		must(t, err)
		// Nobody listens yet when the hub subscribes, so a worker of the previous release takes the namespace back.
		backend := &beforeSubscribeBackend{ClusterBackend: b, call: sync.OnceFunc(func() {
			if err := ws.DisconnectConnection(t.Context(), worker, id); err != nil {
				t.Error(err)
			}
		})}
		serve(t, registry(t, ws.Register(channel), ws.Register(added)), nil, backend, cluster).dial(t, false).subscribe(t, "next", added.ID(), room("1"), nil)
	})
	t.Run("backend_callback_cannot_wait_for_its_hub", func(t *testing.T) {
		channel := ws.Public[RoomOwner]("cycle", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		backend := &selfWaitBackend{ClusterBackend: b, result: make(chan error, 1)}
		server := serve(t, registry(t, ws.Register(channel)), nil, backend, config("cycle"))
		backend.hub = server.hub
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		peer, err := client.Dial(ctx, "ws"+strings.TrimPrefix(server.http.URL, "http"), http.Header{"Origin": []string{server.http.URL}}, 64<<10)
		if peer != nil {
			peer.Close()
		}
		if err == nil {
			t.Fatal("failed admission upgraded")
		}
		select {
		case err := <-backend.result:
			if !errors.Is(err, fault.Cycle) {
				t.Fatal("backend self-wait was not rejected", err)
			}
		case <-ctx.Done():
			t.Fatal("backend waited on its own connection")
		}
		// A failed operation rejects only its upgrade; the hub keeps running and
		// its owned work still drains on Stop.
		eventually(t, func() bool { return server.hub.Snapshot().Connections == 0 })
		if server.hub.Snapshot().Stopping {
			t.Fatal("per-operation failure stopped the hub")
		}
		if err := server.hub.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case <-server.hub.Done():
		case <-ctx.Done():
			t.Fatal("self-wait failure retained owned work")
		}
	})

	t.Run("stream_cleanup_cannot_wait_for_its_hub", func(t *testing.T) {
		channel := ws.Public[RoomOwner]("cleanup", ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
		backend := &cleanupWaitBackend{ClusterBackend: b, result: make(chan error, 1)}
		server := serve(t, registry(t, ws.Register(channel)), nil, backend, config("cleanup"))
		backend.hub = server.hub
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := server.hub.Stop(ctx); !errors.Is(err, fault.Cycle) {
			t.Fatal("cleanup self-wait did not return cycle", err)
		}
		select {
		case err := <-backend.result:
			if !errors.Is(err, fault.Cycle) {
				t.Fatal("cleanup callback lacked owned context", err)
			}
		case <-ctx.Done():
			t.Fatal("cleanup waited for itself")
		}
		select {
		case <-server.hub.Done():
		case <-ctx.Done():
			t.Fatal("cleanup retained live bridge")
		}
	})

}

// beforeSubscribeBackend runs call between the check and the subscription of a hub.
type beforeSubscribeBackend struct {
	ws.ClusterBackend
	call func()
}

func (b *beforeSubscribeBackend) Subscribe(ctx context.Context, channels []pubsub.Channel, limits pubsub.Limits) (pubsub.Stream, error) {
	b.call()
	return b.ClusterBackend.Subscribe(ctx, channels, limits)
}

type selfWaitBackend struct {
	ws.ClusterBackend
	hub    *ws.Hub
	result chan error
}

func (b *selfWaitBackend) WebSocketOpen(ctx context.Context, k ws.ClusterKey, instance ws.InstanceID, id ws.ConnectionID) error {
	err := b.hub.Stop(ctx)
	b.result <- err
	return err
}
func (b *historyBarrier) Subscribe(ctx context.Context, channels []pubsub.Channel, limits pubsub.Limits) (pubsub.Stream, error) {
	stream, err := b.ClusterBackend.Subscribe(ctx, channels, limits)
	if err != nil {
		return nil, err
	}
	return &observedStream{Stream: stream, observed: b.observed}, nil
}

type observedStream struct {
	pubsub.Stream
	observed chan struct{}
	reads    int
}

func (s *observedStream) Next(ctx context.Context) (pubsub.Message, error) {
	s.reads++
	if s.reads == 2 {
		close(s.observed)
	}
	return s.Stream.Next(ctx)
}

type duplicateBackend struct{ ws.ClusterBackend }

func (b duplicateBackend) Publish(ctx context.Context, ch pubsub.Channel, data []byte) (uint64, error) {
	n, err := b.ClusterBackend.Publish(ctx, ch, data)
	if err != nil {
		return n, err
	}
	_, err = b.ClusterBackend.Publish(ctx, ch, data)
	return n, err
}

type historyBarrier struct {
	ws.ClusterBackend
	entered, release, observed chan struct{}
	once                       sync.Once
	enter                      sync.Once
}

func (b *historyBarrier) unblock() { b.once.Do(func() { close(b.release) }) }
func (b *historyBarrier) WebSocketHistory(ctx context.Context, k ws.ClusterKey, r ws.HistoryRequest) (ws.HistoryResult, error) {
	b.enter.Do(func() { close(b.entered) })
	select {
	case <-b.release:
		return b.ClusterBackend.WebSocketHistory(ctx, k, r)
	case <-ctx.Done():
		return ws.HistoryResult{}, ctx.Err()
	}
}

// gapBackend interrupts only its first stream, like a transient disconnect.
type gapBackend struct {
	ws.ClusterBackend
	fail          chan struct{}
	subscriptions atomic.Int32
}

func (b *gapBackend) Subscribe(ctx context.Context, channels []pubsub.Channel, limits pubsub.Limits) (pubsub.Stream, error) {
	s, err := b.ClusterBackend.Subscribe(ctx, channels, limits)
	if err != nil || b.subscriptions.Add(1) > 1 {
		return s, err
	}
	return &gapStream{Stream: s, fail: b.fail}, nil
}

// flakyJoinBackend fails a bounded number of joins with a transient error or a
// policy conflict, then behaves normally.
type flakyJoinBackend struct {
	ws.ClusterBackend
	failures atomic.Int32
	conflict bool
}

func (b *flakyJoinBackend) WebSocketJoin(ctx context.Context, k ws.ClusterKey, instance ws.InstanceID, id ws.ConnectionID, membership ws.ClusterMembership) (ws.PresenceSnapshot, error) {
	if b.failures.Add(-1) >= 0 {
		if b.conflict {
			return ws.PresenceSnapshot{}, ws.PolicyConflict
		}
		return ws.PresenceSnapshot{}, safeerror.NewFault(fault.Timeout, "simulated authority latency spike")
	}
	return b.ClusterBackend.WebSocketJoin(ctx, k, instance, id, membership)
}

type gapStream struct {
	pubsub.Stream
	fail <-chan struct{}
}

func (s *gapStream) Next(ctx context.Context) (pubsub.Message, error) {
	read, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-s.fail:
			cancel()
		case <-stop:
		case <-read.Done():
		}
	}()
	return s.Stream.Next(read)
}

type cleanupWaitBackend struct {
	ws.ClusterBackend
	hub    *ws.Hub
	result chan error
}

func (b *cleanupWaitBackend) Subscribe(ctx context.Context, channels []pubsub.Channel, limits pubsub.Limits) (pubsub.Stream, error) {
	stream, err := b.ClusterBackend.Subscribe(ctx, channels, limits)
	if err != nil {
		return nil, err
	}
	return &cleanupWaitStream{Stream: stream, backend: b}, nil
}

type cleanupWaitStream struct {
	pubsub.Stream
	backend *cleanupWaitBackend
}

func (s *cleanupWaitStream) Close(ctx context.Context) error {
	err := s.backend.hub.Stop(ctx)
	s.backend.result <- err
	return safeerror.Join("operation failed", err, s.Stream.Close(ctx))
}

func suffixedConfig(namespace keyspace.Namespace) func(string) ws.ClusterConfig {
	return func(suffix string) ws.ClusterConfig {
		n := namespace
		n.Environment += "-" + suffix
		return ws.DefaultClusterConfig(n)
	}
}

// Levers are the backend-specific controls the history cases cannot take
// through the public API. A backend supplies both; neither restarts, flushes or
// reconfigures anything shared.
type Levers struct {
	// Rotate makes the namespace's incarnation change the way a script-cache load
	// does: every scope of the key's namespace reads as absent and the next append
	// starts a new epoch.
	Rotate func(t *testing.T, key ws.ClusterKey)
	// Age makes the retained history of scope older than ttl, the policy TTL of its
	// channel. A fake sets the deadlines in the past; a real server waits.
	Age func(t *testing.T, key ws.ClusterKey, scope ws.Scope, ttl time.Duration)
}

// RunHistory runs the retained-history and resume cases against any backend.
// Every case has its own namespace and channel names, so a backend that keeps one
// state for the whole run (the fake) and one that scopes keys by namespace (Redis)
// see the same case alike. The cases use Run's helpers; the backend needs no
// presence quotas or lease expiry.
func RunHistory(t *testing.T, b ws.ClusterBackend, namespace keyspace.Namespace, levers Levers) {
	if levers.Rotate == nil || levers.Age == nil {
		t.Fatal("history cases need both levers")
	}
	config := suffixedConfig(namespace)
	newCase := func(t *testing.T, name string, replay ws.ReplayConfig, mutate func(*ws.ClusterConfig)) *historyCase {
		return newHistoryCase(t, b, config(name), levers, name, replay, true, mutate)
	}
	t.Run("history_resume_on_the_other_instance", func(t *testing.T) {
		hc := newCase(t, "resume", defaultHistory, nil)
		first, second, standalone := hc.serve(), hc.serve(), hc.publisher()
		p := first.dial(t, false)
		p.subscribe(t, "a", hc.orders.ID(), room("1"), &zero)
		e1 := hc.publish(standalone, 1, "one")
		p.expectEvent(t, e1, false)
		e2 := hc.publish(second.hub, 1, "two")
		p.expectEvent(t, e2, false)
		p.close()
		eventually(t, func() bool { return first.hub.Snapshot().Connections == 0 })
		// Missed while disconnected: one event through a standalone publisher, one
		// through the other instance. The client resumes on the other instance.
		e3, e4 := hc.publish(standalone, 1, "three"), hc.publish(second.hub, 1, "four")
		q := second.dial(t, false)
		answer := q.resume(t, "r", hc.orders.ID(), room("1"), e2)
		if answer.Status != ws.SubscriptionResumed || answer.Head != e4 {
			t.Fatal("resume was not proven on the other instance", answer.Status, answer.Head)
		}
		q.expectEvent(t, e3, true)
		q.expectEvent(t, e4, true)
		e5 := hc.publish(first.hub, 1, "live")
		q.expectEvent(t, e5, false)
		q.barrier(t, hc.orders.ID(), room("1")) // no duplicate or resync is queued
		if s := second.hub.Snapshot(); s.Resumed != 1 || s.ResumeReplayed != 2 || s.Resyncs.Total() != 0 {
			t.Fatal("resume counters differ from the outcome", s.Resumed, s.ResumeReplayed, s.Resyncs)
		}
	})
	t.Run("history_every_resync_reason_reachable_through_the_public_api", func(t *testing.T) {
		hc := newCase(t, "reasons", defaultHistory, nil)
		first, second := hc.serve(), hc.serve()
		e1, e2 := hc.publish(first.hub, 1, "one"), hc.publish(first.hub, 1, "two")
		if got := hc.probe(second, hc.orders.ID(), room("1"), newMessageID(t)); got.answer.Status != ws.SubscriptionResync || got.answer.Head != e2 || len(got.events) != 0 {
			t.Fatal("an unknown id must answer resync with the scope's head and no replay", got.answer.Status, got.answer.Head)
		}
		if got := hc.probe(second, hc.orders.ID(), room("2"), e1); got.answer.Status != ws.SubscriptionResync || !got.answer.Head.IsZero() {
			t.Fatal("a position of another room must answer resync", got.answer.Status)
		}
		if got := hc.probe(second, hc.plain.ID(), room("1"), e1); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("a channel without history never proves a position", got.answer.Status)
		}
		broadcast := hc.broadcast(first.hub, "all")
		if got := hc.probe(second, hc.orders.ID(), room("1"), e2); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("a broadcast after the position must answer resync", got.answer.Status)
		}
		if got := hc.probe(second, hc.orders.ID(), nil, broadcast); got.answer.Status != ws.SubscriptionResumed {
			t.Fatal("a whole-channel resume ignores broadcasts of its own", got.answer.Status)
		}
		s := second.hub.Snapshot()
		if s.Resumed != 1 || s.Resyncs.NotRetained != 2 || s.Resyncs.NoHistory != 1 || s.Resyncs.Broadcast != 1 || s.Resyncs.Total() != 4 {
			t.Fatal("reason counters differ from the outcomes", s.Resumed, s.Resyncs)
		}
	})
	t.Run("history_replay_over_the_connection_budget_answers_resync_and_keeps_the_connection", func(t *testing.T) {
		// The replay count always fits the outbound queue (construction checks it), so
		// the budget that a replay can exceed is the queued bytes: every hub of the
		// case queues at most 8 KiB per connection, and 40 frames are about 18 KiB.
		hc := newCase(t, "budget", ws.ReplayConfig{Messages: 40, Bytes: 32 << 10, TTL: time.Minute}, nil)
		hc.local.MaxFrameBytes, hc.local.MaxQueuedBytes, hc.local.Payload.Bytes, hc.local.MaxPresenceMembers = 8192, 8192, 2048, 4
		first, second := hc.serve(), hc.serve()
		var ids []ws.MessageID
		for i := range 40 {
			ids = append(ids, hc.publish(first.hub, 1, strings.Repeat("p", 300)+fmt.Sprint(i)))
		}
		q := second.dial(t, false)
		if answer := q.resume(t, "big", hc.orders.ID(), room("1"), ids[0]); answer.Status != ws.SubscriptionResync {
			t.Fatal("a replay over the budget must answer resync", answer.Status)
		}
		live := hc.publish(first.hub, 1, "live")
		q.expectEvent(t, live, false) // the subscription exists, live from now, and nothing was replayed
		if s := second.hub.Snapshot(); s.Resyncs.Budget != 1 || s.Resyncs.Total() != 1 || s.Connections != 1 || s.SlowConsumers != 0 {
			t.Fatal("the budget resync disconnected or was miscounted", s)
		}
	})
	t.Run("history_concurrent_publishers_keep_one_order_for_every_subscriber", func(t *testing.T) {
		hc := newCase(t, "order", ws.ReplayConfig{Messages: 48, Bytes: 64 << 10, TTL: time.Minute}, nil)
		first, second, third := hc.serve(), hc.serve(), hc.serve()
		sources := []ws.PublisherSource{first.hub, second.hub, hc.publisher(), hc.publisher()}
		a, c := first.dial(t, false), second.dial(t, false)
		a.subscribe(t, "a", hc.orders.ID(), room("1"), &zero)
		c.subscribe(t, "c", hc.orders.ID(), room("1"), &zero)
		const each = 6
		var wg sync.WaitGroup
		for _, source := range sources {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range each {
					if _, err := ws.Publish(t.Context(), source, hc.orders, int64(1), hc.out, Payload{"x"}); err != nil {
						t.Error(err)
						return
					}
				}
			}()
		}
		wg.Wait()
		hc.settleAll() // the third hub follows the same stream: the probe below must not meet a late envelope
		collect := func(p *peer) []ws.MessageID {
			var ids []ws.MessageID
			for range len(sources) * each {
				ids = append(ids, p.next(t, ws.EventResponse).MessageID)
			}
			return ids
		}
		got := [][]ws.MessageID{collect(a), collect(c)}
		if !slices.Equal(got[0], got[1]) {
			t.Fatal("two subscribers saw different orders")
		}
		// That one order is the order the history keeps: a resume from the first
		// event replays the rest in it.
		replayed := hc.probe(third, hc.orders.ID(), room("1"), got[0][0])
		if replayed.answer.Status != ws.SubscriptionResumed || !slices.Equal(replayed.ids(), got[0][1:]) {
			t.Fatal("the retained history is not in the order subscribers saw", replayed.answer.Status)
		}
		a.barrier(t, hc.orders.ID(), room("1"))
		c.barrier(t, hc.orders.ID(), room("1"))
		if first.hub.Snapshot().Resyncs.Total()+second.hub.Snapshot().Resyncs.Total() != 0 {
			t.Fatal("concurrent publishers caused a resync")
		}
	})
	t.Run("history_trimming_by_count_answers_resync_and_never_trims_another_room", func(t *testing.T) {
		hc := newCase(t, "trimcount", ws.ReplayConfig{Messages: 3, Bytes: 16 << 10, TTL: time.Minute}, nil)
		first, second := hc.serve(), hc.serve()
		var e []ws.MessageID
		for i := range 5 {
			e = append(e, hc.publish(first.hub, 1, fmt.Sprint("event-", i)))
		}
		for i, want := range []bool{false, false, true} { // e0 and e1 were trimmed, e2 is retained
			got := hc.probe(second, hc.orders.ID(), room("1"), e[i])
			if (got.answer.Status == ws.SubscriptionResumed) != want {
				t.Fatalf("position e%d: status %s", i, got.answer.Status)
			}
			if want && !slices.Equal(got.ids(), e[3:]) {
				t.Fatal("count trim replayed the wrong events")
			}
		}
		var other []ws.MessageID
		for i := range 6 { // traffic in room 2 trims room 2 only
			other = append(other, hc.publish(first.hub, 2, fmt.Sprint("other-", i)))
		}
		if got := hc.probe(second, hc.orders.ID(), room("1"), e[2]); got.answer.Status != ws.SubscriptionResumed || !slices.Equal(got.ids(), e[3:]) {
			t.Fatal("another room's traffic evicted this room's history", got.answer.Status)
		}
		if got := hc.probe(second, hc.orders.ID(), room("2"), other[0]); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("room 2 did not trim by count", got.answer.Status)
		}
	})
	t.Run("history_trimming_by_bytes_answers_resync", func(t *testing.T) {
		// A frame is about 570 bytes: two fit in 1500 bytes and three do not, while
		// the count bound of 8 never applies.
		hc := newCase(t, "trimbytes", ws.ReplayConfig{Messages: 8, Bytes: 1500, TTL: time.Minute}, nil)
		first, second := hc.serve(), hc.serve()
		var e []ws.MessageID
		for range 4 {
			e = append(e, hc.publish(first.hub, 1, strings.Repeat("b", 400)))
		}
		if got := hc.probe(second, hc.orders.ID(), room("1"), e[1]); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("the byte budget kept three frames", got.answer.Status)
		}
		if got := hc.probe(second, hc.orders.ID(), room("1"), e[2]); got.answer.Status != ws.SubscriptionResumed || !slices.Equal(got.ids(), e[3:]) {
			t.Fatal("byte trim kept the wrong events", got.answer.Status)
		}
	})
	t.Run("history_trimming_by_time_and_an_idle_scope_answer_resync_and_the_next_event_is_live", func(t *testing.T) {
		ttl := time.Second // the shortest a real server is asked to wait for
		hc := newCase(t, "trimtime", ws.ReplayConfig{Messages: 8, Bytes: 16 << 10, TTL: ttl}, nil)
		first, second := hc.serve(), hc.serve()
		p := first.dial(t, false)
		p.subscribe(t, "live", hc.orders.ID(), room("1"), &zero)
		e1, e2 := hc.publish(second.hub, 1, "one"), hc.publish(second.hub, 1, "two")
		p.expectEvent(t, e1, false)
		p.expectEvent(t, e2, false)
		hc.levers.Age(t, hc.key(), hc.scope("1"), ttl)
		if got := hc.probe(second, hc.orders.ID(), room("1"), e2); got.answer.Status != ws.SubscriptionResync || !got.answer.Head.IsZero() {
			t.Fatal("a scope whose entries expired retains nothing", got.answer.Status, got.answer.Head)
		}
		e3 := hc.publish(second.hub, 1, "after the idle period")
		p.expectEvent(t, e3, false)
		p.barrier(t, hc.orders.ID(), room("1")) // the cold-start frame gave no resync
		if first.hub.Snapshot().Resyncs.Total() != 0 {
			t.Fatal("the first event after an idle period resynced a live subscriber")
		}
		if got := hc.probe(second, hc.orders.ID(), room("1"), e3); got.answer.Status != ws.SubscriptionResumed || len(got.events) != 0 {
			t.Fatal("the next append did not restore resume", got.answer.Status)
		}
	})
	t.Run("history_scope_cap_evicts_a_whole_scope_and_a_broadcast_watermark_outlives_it", func(t *testing.T) {
		capped := func(c *ws.ClusterConfig) { c.MaxHistoryScopes = 2 }
		hc := newCase(t, "cap", defaultHistory, capped)
		first, second := hc.serve(), hc.serve()
		r1 := hc.publish(first.hub, 1, "one")
		tick()
		r2 := hc.publish(first.hub, 2, "two")
		tick()
		r3 := hc.publish(first.hub, 3, "three")
		for _, c := range []struct {
			room     string
			position ws.MessageID
			want     ws.SubscriptionStatus
		}{{"1", r1, ws.SubscriptionResync}, {"2", r2, ws.SubscriptionResumed}, {"3", r3, ws.SubscriptionResumed}} {
			if got := hc.probe(second, hc.orders.ID(), room(c.room), c.position); got.answer.Status != c.want {
				t.Fatalf("room %s after the cap: status %s, want %s", c.room, got.answer.Status, c.want)
			}
		}
		if first.hub.Snapshot().HistoryEvictions != 1 {
			t.Fatal("the publishing process did not count the eviction")
		}

		// The whole-channel scope is the oldest scope when a third scope arrives and
		// is evicted whole; the broadcast it carried still blocks a room resume
		// from before it, because the watermark does not live in the scope.
		whole := newCase(t, "capwhole", defaultHistory, capped)
		first, second = whole.serve(), whole.serve()
		e1 := whole.publish(first.hub, 1, "one")
		tick()
		broadcast := whole.broadcast(first.hub, "all")
		tick()
		e1b := whole.publish(first.hub, 1, "refresh the room's scope")
		tick()
		whole.publish(first.hub, 2, "evicts the whole-channel scope")
		if first.hub.Snapshot().HistoryEvictions != 1 {
			t.Fatal("the whole-channel scope was not the one evicted")
		}
		if got := whole.probe(second, whole.orders.ID(), nil, broadcast); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("an evicted whole-channel scope resumed", got.answer.Status)
		}
		if got := whole.probe(second, whole.orders.ID(), room("1"), e1); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("a room resume from before a broadcast was accepted once the broadcast's scope was evicted", got.answer.Status)
		}
		if got := whole.probe(second, whole.orders.ID(), room("1"), e1b); got.answer.Status != ws.SubscriptionResumed {
			t.Fatal("a room resume from after the broadcast was refused", got.answer.Status)
		}
	})
	t.Run("history_a_broadcast_after_a_room_position_blocks_room_resume_until_a_newer_room_event", func(t *testing.T) {
		hc := newCase(t, "broadcast", defaultHistory, nil)
		first, second := hc.serve(), hc.serve()
		hc.publish(first.hub, 1, "one")
		e2 := hc.publish(first.hub, 1, "two")
		broadcast := hc.broadcast(first.hub, "all")
		if got := hc.probe(second, hc.orders.ID(), room("1"), e2); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("a broadcast after the position was not a resync", got.answer.Status)
		}
		if got := hc.probe(second, hc.orders.ID(), nil, broadcast); got.answer.Status != ws.SubscriptionResumed {
			t.Fatal("the whole-channel position at the broadcast was refused", got.answer.Status)
		}
		e3 := hc.publish(first.hub, 1, "three")
		if got := hc.probe(second, hc.orders.ID(), room("1"), e3); got.answer.Status != ws.SubscriptionResumed {
			t.Fatal("a newer room event did not restore resume", got.answer.Status)
		}
		if got := hc.probe(second, hc.orders.ID(), room("1"), e2); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("an older position stayed behind the broadcast and resumed", got.answer.Status)
		}
		if second.hub.Snapshot().Resyncs.Broadcast != 2 {
			t.Fatal("broadcast resyncs were miscounted", second.hub.Snapshot().Resyncs)
		}
	})
	t.Run("history_a_client_that_leaves_mid_replay_resumes_from_its_last_processed_event", func(t *testing.T) {
		// A replay larger than the connection's queue is answered resync (see the
		// budget case) instead of disconnecting the consumer, so the slow consumer
		// of this case is one that leaves after processing part of a replay.
		hc := newCase(t, "partial", defaultHistory, nil)
		first, second := hc.serve(), hc.serve()
		e := []ws.MessageID{hc.publish(first.hub, 1, "0")}
		for i := 1; i < 6; i++ {
			e = append(e, hc.publish(first.hub, 1, fmt.Sprint(i)))
		}
		p := second.dial(t, false)
		if answer := p.resume(t, "r", hc.orders.ID(), room("1"), e[0]); answer.Status != ws.SubscriptionResumed {
			t.Fatal("first resume", answer.Status)
		}
		p.expectEvent(t, e[1], true)
		p.expectEvent(t, e[2], true) // processed; the rest of the replay is still in flight
		p.close()
		eventually(t, func() bool { return second.hub.Snapshot().Connections == 0 })
		q := first.dial(t, false)
		if answer := q.resume(t, "again", hc.orders.ID(), room("1"), e[2]); answer.Status != ws.SubscriptionResumed {
			t.Fatal("resume from the last processed event", answer.Status)
		}
		for _, id := range e[3:] {
			q.expectEvent(t, id, true) // no gap, no duplicate
		}
		q.barrier(t, hc.orders.ID(), room("1"))
	})
	t.Run("history_subscribe_racing_a_publish_delivers_it_once", func(t *testing.T) {
		hc := newCase(t, "race", defaultHistory, nil)
		blocked := &raceBackend{ClusterBackend: hc.rec, entered: make(chan struct{}), release: make(chan struct{})}
		defer blocked.unblock()
		first, second := hc.serveWith(blocked), hc.serve()
		p := second.dial(t, false)
		p.subscribe(t, "a", hc.orders.ID(), room("1"), &zero)
		e1 := hc.publish(second.hub, 1, "one")
		p.expectEvent(t, e1, false)
		p.close()
		eventually(t, func() bool { return second.hub.Snapshot().Connections == 0 })
		// The resume's history read is held while an event is published and reaches
		// the first hub's stream as a pending frame.
		q := first.dial(t, false)
		position := e1
		q.send(t, ws.Request{Action: ws.Subscribe, ID: "r", Channel: hc.orders.ID(), Room: room("1"), Resume: &position})
		select {
		case <-blocked.entered:
		case <-time.After(4 * time.Second):
			t.Fatal("the history read was not requested")
		}
		before := blocked.returned.Load()
		e2 := hc.publish(second.hub, 1, "during the read")
		blocked.settleStream(t, before)
		blocked.unblock()
		if answer := q.next(t, ws.Subscribed); answer.Status != ws.SubscriptionResumed {
			t.Fatal("a subscribe racing a publish must resume", answer.Status)
		}
		q.expectEvent(t, e2, true)
		e3 := hc.publish(second.hub, 1, "live")
		q.expectEvent(t, e3, false)
		q.barrier(t, hc.orders.ID(), room("1")) // no duplicate of e2, no resync
		if first.hub.Snapshot().Resyncs.Total() != 0 {
			t.Fatal("the race produced a resync")
		}
	})
	t.Run("history_a_cancelled_publisher_never_diverges_history_from_publication", func(t *testing.T) {
		hc := newCase(t, "cancel", ws.ReplayConfig{Messages: 48, Bytes: 64 << 10, TTL: time.Minute}, nil)
		cancelling := &cancelBackend{ClusterBackend: hc.rec}
		publishing, watching := hc.serveWith(cancelling), hc.serve()
		p := watching.dial(t, false)
		p.subscribe(t, "w", hc.orders.ID(), room("1"), &zero)
		base := hc.publish(watching.hub, 1, "base")
		p.expectEvent(t, base, false)
		type attempt struct {
			text string
			err  error
		}
		var attempts []attempt
		for i := range 24 {
			ctx, cancel := context.WithCancel(t.Context())
			mode := cancelMode(i % 4)
			cancelling.arm(mode, time.Duration(i)*40*time.Microsecond, cancel)
			if mode == cancelBeforeTheCall {
				cancel()
			}
			text := fmt.Sprint("attempt-", i)
			_, err := ws.Publish(ctx, publishing.hub, hc.orders, int64(1), hc.out, Payload{text})
			cancel()
			attempts = append(attempts, attempt{text, err})
		}
		// The stream is a FIFO: once this event arrives, every earlier publication
		// that ran has arrived.
		last := hc.publish(watching.hub, 1, "last")
		received := map[string]bool{}
		for {
			frame := p.next(t, ws.EventResponse)
			var payload Payload
			must(t, json.Unmarshal(frame.Payload, &payload))
			received[payload.Text] = true
			if frame.MessageID == last {
				break
			}
		}
		retained := map[string]bool{}
		got := hc.probe(watching, hc.orders.ID(), room("1"), base)
		if got.answer.Status != ws.SubscriptionResumed {
			t.Fatal("the history did not resume after cancelled publications", got.answer.Status)
		}
		for _, frame := range got.events {
			var payload Payload
			must(t, json.Unmarshal(frame.Payload, &payload))
			retained[payload.Text] = true
		}
		for _, a := range attempts {
			switch {
			case received[a.text] != retained[a.text]:
				t.Fatalf("%s: delivered=%v but retained=%v (error %v)", a.text, received[a.text], retained[a.text], a.err)
			case a.err == nil && !retained[a.text]:
				t.Fatalf("%s: a publication that reported success is missing", a.text)
			case a.err != nil && ws.NotPublished(a.err) && retained[a.text]:
				t.Fatalf("%s: a publication reported as not published exists", a.text)
			}
		}
		if len(received) != len(retained) {
			t.Fatal("an event is delivered or retained that no attempt published", len(received), len(retained))
		}
	})
	t.Run("history_stream_loss_closes_sockets_and_a_resume_receives_the_missed_events", func(t *testing.T) {
		hc := newCase(t, "lossclose", defaultHistory, nil)
		gap := &gapBackend{ClusterBackend: hc.rec, fail: make(chan struct{})}
		first, other := hc.serveWith(gap), hc.serve()
		p := first.dial(t, false)
		p.subscribe(t, "a", hc.orders.ID(), room("1"), &zero)
		e1 := hc.publish(other.hub, 1, "one")
		p.expectEvent(t, e1, false)
		close(gap.fail)
		select {
		case <-p.done:
		case <-time.After(4 * time.Second):
			t.Fatal("the gapped socket stayed open")
		}
		e2 := hc.publish(other.hub, 1, "published around the gap")
		eventually(t, func() bool { s := first.hub.Snapshot(); return s.Streaming && !s.Degraded && s.Resubscriptions == 1 })
		q := first.dial(t, false)
		if answer := q.resume(t, "r", hc.orders.ID(), room("1"), e1); answer.Status != ws.SubscriptionResumed || answer.Head != e2 {
			t.Fatal("resume after the loss was not proven", answer.Status, answer.Head)
		}
		q.expectEvent(t, e2, true)
		e3 := hc.publish(other.hub, 1, "after")
		q.expectEvent(t, e3, false)
		q.barrier(t, hc.orders.ID(), room("1"))
	})
	t.Run("history_stream_loss_with_retained_connections_pushes_resync_when_restored", func(t *testing.T) {
		hc := newCase(t, "lossretain", defaultHistory, func(c *ws.ClusterConfig) { c.RetainConnectionsOnGap = true })
		gap := &gapBackend{ClusterBackend: hc.rec, fail: make(chan struct{})}
		first, other := hc.serveWith(gap), hc.serve()
		p := first.dial(t, false)
		p.subscribe(t, "a", hc.orders.ID(), room("1"), &zero)
		p.expectEvent(t, hc.publish(other.hub, 1, "one"), false)
		close(gap.fail)
		eventually(t, func() bool { s := first.hub.Snapshot(); return s.Streaming && !s.Degraded && s.Resubscriptions == 1 })
		p.next(t, ws.ResyncResponse) // pushed when the stream is back, not when it broke
		e2 := hc.publish(other.hub, 1, "after")
		p.expectEvent(t, e2, false) // the chain anchors at its next frame: no second resync
		p.barrier(t, hc.orders.ID(), room("1"))
		if s := first.hub.Snapshot(); s.Resyncs.StreamGap != 1 || s.Resyncs.Total() != 1 || s.Connections != 1 {
			t.Fatal("retained connections: the restore was not one stream-gap resync", s.Resyncs)
		}
	})
	t.Run("history_rotation_of_the_epoch_gives_one_live_resync_and_every_old_position_resyncs", func(t *testing.T) {
		hc := newCase(t, "rotation", defaultHistory, nil)
		first, second := hc.serve(), hc.serve()
		p := first.dial(t, false)
		p.subscribe(t, "a", hc.orders.ID(), room("1"), &zero)
		e1 := hc.publish(second.hub, 1, "one")
		p.expectEvent(t, e1, false)
		broadcast := hc.broadcast(second.hub, "all")
		p.expectEvent(t, broadcast, false)
		hc.levers.Rotate(t, hc.key())
		e2 := hc.publish(second.hub, 1, "two")
		p.next(t, ws.ResyncResponse) // the incarnation changed on a healthy stream
		p.expectEvent(t, e2, false)
		e3 := hc.publish(second.hub, 1, "three")
		p.expectEvent(t, e3, false)
		p.barrier(t, hc.orders.ID(), room("1"))
		if first.hub.Snapshot().Resyncs.LiveGap != 1 {
			t.Fatal("the rotation was not exactly one live resync", first.hub.Snapshot().Resyncs)
		}
		if got := hc.probe(second, hc.orders.ID(), room("1"), e1); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("a position of the old epoch resumed", got.answer.Status)
		}
		if got := hc.probe(second, hc.orders.ID(), nil, broadcast); got.answer.Status != ws.SubscriptionResync {
			t.Fatal("a whole-channel position of the old epoch resumed", got.answer.Status)
		}
		if got := hc.probe(second, hc.orders.ID(), room("1"), e2); got.answer.Status != ws.SubscriptionResumed || !slices.Equal(got.ids(), []ws.MessageID{e3}) {
			t.Fatal("the new epoch does not resume", got.answer.Status)
		}
	})
	t.Run("history_a_dropped_envelope_gives_one_resync_and_the_history_still_holds_the_event", func(t *testing.T) {
		hc := newCase(t, "dropped", defaultHistory, nil)
		dropping := &dropBackend{ClusterBackend: hc.rec}
		first := hc.serveWith(dropping)
		p := first.dial(t, false)
		p.subscribe(t, "a", hc.orders.ID(), room("1"), &zero)
		e1 := hc.publish(first.hub, 1, "one")
		p.expectEvent(t, e1, false)
		dropping.arm(1)
		lost := hc.publish(first.hub, 1, "lost on the stream")
		e3 := hc.publish(first.hub, 1, "three")
		p.next(t, ws.ResyncResponse)
		p.expectEvent(t, e3, false)
		p.barrier(t, hc.orders.ID(), room("1"))
		if first.hub.Snapshot().Resyncs.LiveGap != 1 {
			t.Fatal("a lost frame was not exactly one live-gap resync", first.hub.Snapshot().Resyncs)
		}
		got := hc.probe(first, hc.orders.ID(), room("1"), e1)
		if got.answer.Status != ws.SubscriptionResumed || !slices.Equal(got.ids(), []ws.MessageID{lost, e3}) {
			t.Fatal("the event lost on the stream is not in the history", got.answer.Status)
		}
	})
	t.Run("history_an_application_without_history_behaves_as_before", func(t *testing.T) {
		hc := newHistoryCase(t, b, config("nohistory"), levers, "nohistory", ws.ReplayConfig{}, false, nil)
		duplicating := duplicateBackend{hc.rec}
		first, second := hc.serveWith(duplicating), hc.serveWith(duplicating)
		p := first.dial(t, false)
		if answer := p.subscribe(t, "a", hc.plain.ID(), room("1"), &zero); answer.Status != ws.SubscriptionFresh || !answer.Head.IsZero() {
			t.Fatal("a channel without history starts fresh and has no head", answer.Status, answer.Head)
		}
		id, err := ws.Publish(t.Context(), second.hub, hc.plain, int64(1), hc.plainOut, Payload{"one"})
		must(t, err)
		p.expectEvent(t, id, false)
		// The envelope is delivered twice by the duplicating backend: an ordering
		// barrier shows the second copy is suppressed.
		all, err := ws.Broadcast(t.Context(), second.hub, hc.plain, hc.plainOut, Payload{"all"})
		must(t, err)
		p.expectEvent(t, all, false)
		q := second.dial(t, false)
		if answer := q.resume(t, "r", hc.plain.ID(), room("1"), id); answer.Status != ws.SubscriptionResync || !answer.Head.IsZero() {
			t.Fatal("a resume on a channel without history must answer resync", answer.Status)
		}
		if publishes, reads := hc.rec.history(); publishes != 0 || reads != 0 {
			t.Fatal("an application without history used the history calls", publishes, reads)
		}
		if second.hub.Snapshot().Resyncs.NoHistory != 1 {
			t.Fatal("the no-history resync was not counted", second.hub.Snapshot().Resyncs)
		}
	})
}

var defaultHistory = ws.ReplayConfig{Messages: 8, Bytes: 16 << 10, TTL: time.Minute}

// tick separates two appends by more than the millisecond resolution in which a
// real server orders scopes by expiry. It is the only wall-time wait outside Age.
func tick() { time.Sleep(3 * time.Millisecond) }

// historyCase is one case's channels, registry and cluster configuration over
// the backend under test.
type historyCase struct {
	t        *testing.T
	levers   Levers
	rec      *recordingBackend
	registry *ws.Registry
	cluster  ws.ClusterConfig
	local    ws.Config // every hub of the case has these bounds
	orders   ws.Channel[RoomOwner, int64, ws.Anonymous]
	plain    ws.Channel[RoomOwner, int64, ws.Anonymous]
	out      ws.Outgoing[RoomOwner, Payload]
	plainOut ws.Outgoing[RoomOwner, Payload]
	served   []*server // every hub the case started; publish and broadcast wait for each
}

// newHistoryCase names its channels after the case, so cases never share scopes.
func newHistoryCase(t *testing.T, b ws.ClusterBackend, cluster ws.ClusterConfig, levers Levers, name string, replay ws.ReplayConfig, withHistory bool, mutate func(*ws.ClusterConfig)) *historyCase {
	t.Helper()
	hc := &historyCase{t: t, levers: levers, rec: &recordingBackend{ClusterBackend: b}, cluster: cluster, local: localConfig()}
	hc.orders = ws.Public[RoomOwner](ws.ChannelID("orders"+name), ws.DefineRooms(foundryhttp.IntegerPath[int64]())).WithReplay(replay)
	hc.plain = ws.Public[RoomOwner](ws.ChannelID("plain"+name), ws.DefineRooms(foundryhttp.IntegerPath[int64]()))
	hc.out = ws.DefineOutgoing(hc.orders, "updated", textContract[Payload]())
	hc.plainOut = ws.DefineOutgoing(hc.plain, "updated", textContract[Payload]())
	if withHistory {
		hc.registry = registry(t, ws.Register(hc.orders, hc.out.Registration()), ws.Register(hc.plain, hc.plainOut.Registration()))
	} else {
		hc.registry = registry(t, ws.Register(hc.plain, hc.plainOut.Registration()))
	}
	if mutate != nil {
		mutate(&hc.cluster)
	}
	return hc
}

func (hc *historyCase) serveWith(b ws.ClusterBackend) *server {
	s := serveLocal(hc.t, hc.registry, nil, b, hc.cluster, hc.local)
	hc.served = append(hc.served, s)
	return s
}
func (hc *historyCase) serve() *server { return hc.serveWith(hc.rec) }

// publisher is a standalone process that publishes and serves nobody.
func (hc *historyCase) publisher() *ws.Publisher {
	hc.t.Helper()
	p, err := ws.NewPublisher(hc.registry, localConfig(), hc.rec, hc.cluster)
	must(hc.t, err)
	hc.t.Cleanup(func() { must(hc.t, p.Close(context.Background())) })
	return p
}

// publish publishes a room event and returns once every hub of the case has
// processed its envelope (settleAll), so no case races an envelope still on its
// way to a hub. A case that needs an envelope to be late publishes with
// ws.Publish directly and says so.
func (hc *historyCase) publish(source ws.PublisherSource, roomID int64, text string) ws.MessageID {
	hc.t.Helper()
	id, err := ws.Publish(hc.t.Context(), source, hc.orders, roomID, hc.out, Payload{text})
	must(hc.t, err)
	hc.settleAll()
	return id
}

func (hc *historyCase) broadcast(source ws.PublisherSource, text string) ws.MessageID {
	hc.t.Helper()
	id, err := ws.Broadcast(hc.t.Context(), source, hc.orders, hc.out, Payload{text})
	must(hc.t, err)
	hc.settleAll()
	return id
}

func (hc *historyCase) scope(roomID string) ws.Scope {
	return ws.Scope{Channel: hc.orders.ID(), Room: roomID, HasRoom: true}
}

// key is the cluster key the hubs of this case announced to the backend.
func (hc *historyCase) key() ws.ClusterKey { return hc.rec.clusterKey(hc.t) }

// settleAll settles every hub of the case that can still receive from the
// stream: one that lost its stream or is stopping is skipped, since nothing more
// reaches it.
func (hc *historyCase) settleAll() {
	hc.t.Helper()
	for _, s := range hc.served {
		if snapshot := s.hub.Snapshot(); snapshot.Streaming && !snapshot.Stopping {
			hc.settle(s)
		}
	}
}

// settle returns once hub s has processed every fan-out envelope published
// before the call. A real authority offers nothing to count, so it uses the
// stream's order: a live event of a channel without history that a throwaway
// subscriber receives was preceded by every earlier envelope, because the stream
// is a FIFO. An earlier settle's event, published through another hub of the
// case, can still be on its way to this hub and reach the subscriber first: it
// is read past, and only the subscriber's own event ends the wait. The throwaway
// connection is gone again before settle returns, so the hub's counters of
// connections stay as they were. It costs one websocket connection, one
// subscribe (a cluster join), one pub/sub publish and one close per hub.
func (hc *historyCase) settle(s *server) {
	hc.t.Helper()
	before := s.hub.Snapshot().Connections
	p := s.dial(hc.t, false)
	p.subscribe(hc.t, "settle", hc.plain.ID(), room("9"), &zero)
	id, err := ws.Publish(hc.t.Context(), s.hub, hc.plain, int64(9), hc.plainOut, Payload{"settle"})
	must(hc.t, err)
	for {
		frame := p.next(hc.t, ws.EventResponse)
		if frame.Replayed {
			hc.t.Fatalf("settle received replayed event %s", frame.MessageID)
		}
		if frame.MessageID == id {
			break
		}
	}
	p.close()
	eventually(hc.t, func() bool { return s.hub.Snapshot().Connections == before })
}

// probed is the answer of a resume and every event replayed after it.
type probed struct {
	answer ws.Response
	events []ws.Response
}

func (p probed) ids() []ws.MessageID {
	ids := make([]ws.MessageID, len(p.events))
	for i, event := range p.events {
		ids[i] = event.MessageID
	}
	return ids
}

// probe resumes on a connection of its own and returns the answer with the
// replayed events, in a quiet moment: it ends the subscription to read them all.
func (hc *historyCase) probe(s *server, channel ws.ChannelID, roomID *string, position ws.MessageID) probed {
	hc.t.Helper()
	p := s.dial(hc.t, false)
	result := probed{answer: p.resume(hc.t, "probe", channel, roomID, position)}
	p.send(hc.t, ws.Request{Action: ws.Unsubscribe, ID: "probe-end", Channel: channel, Room: roomID})
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for {
		select {
		case frame := <-p.frames:
			switch frame.Type {
			case ws.EventResponse:
				if !frame.Replayed {
					hc.t.Fatal("a probe received a live event")
				}
				result.events = append(result.events, frame)
			case ws.Unsubscribed:
				return result
			default:
				hc.t.Fatalf("a probe received %s", frame.Type)
			}
		case <-p.done:
			hc.t.Fatal("the probe's connection closed")
		case <-timer.C:
			hc.t.Fatal("the probe's frames did not end")
		}
	}
}

// recordingBackend remembers the cluster key the hubs announce and counts the
// history calls.
type recordingBackend struct {
	ws.ClusterBackend
	mu               sync.Mutex
	latest           ws.ClusterKey
	announced        bool
	publishes, reads int
}

func (r *recordingBackend) WebSocketCheck(ctx context.Context, key ws.ClusterKey) error {
	r.mu.Lock()
	r.latest, r.announced = key, true
	r.mu.Unlock()
	return r.ClusterBackend.WebSocketCheck(ctx, key)
}

func (r *recordingBackend) WebSocketPublish(ctx context.Context, key ws.ClusterKey, request ws.PublishRequest) (ws.PublishResult, error) {
	r.mu.Lock()
	r.publishes++
	r.mu.Unlock()
	return r.ClusterBackend.WebSocketPublish(ctx, key, request)
}

func (r *recordingBackend) WebSocketHistory(ctx context.Context, key ws.ClusterKey, request ws.HistoryRequest) (ws.HistoryResult, error) {
	r.mu.Lock()
	r.reads++
	r.mu.Unlock()
	return r.ClusterBackend.WebSocketHistory(ctx, key, request)
}

func (r *recordingBackend) history() (publishes, reads int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.publishes, r.reads
}

func (r *recordingBackend) clusterKey(t *testing.T) ws.ClusterKey {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.announced {
		t.Fatal("no hub announced a cluster key yet")
	}
	return r.latest
}

// raceBackend holds the first history read of its hub, and counts the
// fan-out messages that hub's stream has returned and finished processing.
type raceBackend struct {
	ws.ClusterBackend
	entered, release chan struct{}
	enter, once      sync.Once
	returned, asked  atomic.Int64
}

func (b *raceBackend) unblock() { b.once.Do(func() { close(b.release) }) }

func (b *raceBackend) WebSocketHistory(ctx context.Context, k ws.ClusterKey, r ws.HistoryRequest) (ws.HistoryResult, error) {
	b.enter.Do(func() { close(b.entered) })
	select {
	case <-b.release:
		return b.ClusterBackend.WebSocketHistory(ctx, k, r)
	case <-ctx.Done():
		return ws.HistoryResult{}, ctx.Err()
	}
}

func (b *raceBackend) Subscribe(ctx context.Context, channels []pubsub.Channel, limits pubsub.Limits) (pubsub.Stream, error) {
	stream, err := b.ClusterBackend.Subscribe(ctx, channels, limits)
	if err != nil {
		return nil, err
	}
	return &countedStream{Stream: stream, backend: b}, nil
}

type countedStream struct {
	pubsub.Stream
	backend *raceBackend
}

func (s *countedStream) Next(ctx context.Context) (pubsub.Message, error) {
	s.backend.asked.Add(1)
	message, err := s.Stream.Next(ctx)
	if err == nil {
		s.backend.returned.Add(1)
	}
	return message, err
}

// settleStream returns once the hub's receive loop has processed the envelope
// of the publication the test just made: the loop asks for the next message only
// after it finished the previous one, so asked > returned means every returned
// message is processed, and the publication's message is one of them.
func (b *raceBackend) settleStream(t *testing.T, before int64) {
	t.Helper()
	eventually(t, func() bool { return b.returned.Load() > before && b.asked.Load() > b.returned.Load() })
}

type cancelMode int

const (
	cancelBeforeTheCall cancelMode = iota
	cancelEnteringTheAuthority
	cancelWhileItRuns
	cancelAfterItReturned
)

// cancelBackend cancels the caller's context at the armed point of the history
// publication.
type cancelBackend struct {
	ws.ClusterBackend
	mu     sync.Mutex
	mode   cancelMode
	delay  time.Duration
	cancel context.CancelFunc
}

func (c *cancelBackend) arm(mode cancelMode, delay time.Duration, cancel context.CancelFunc) {
	c.mu.Lock()
	c.mode, c.delay, c.cancel = mode, delay, cancel
	c.mu.Unlock()
}

func (c *cancelBackend) WebSocketPublish(ctx context.Context, key ws.ClusterKey, request ws.PublishRequest) (ws.PublishResult, error) {
	c.mu.Lock()
	mode, delay, cancel := c.mode, c.delay, c.cancel
	c.mu.Unlock()
	switch mode {
	case cancelEnteringTheAuthority:
		cancel()
	case cancelWhileItRuns:
		timer := time.AfterFunc(delay, cancel)
		defer timer.Stop()
	}
	result, err := c.ClusterBackend.WebSocketPublish(ctx, key, request)
	if mode == cancelAfterItReturned {
		cancel()
	}
	return result, err
}

// dropBackend makes its hub's stream lose the next armed messages, like frames
// lost on a healthy connection.
type dropBackend struct {
	ws.ClusterBackend
	drop atomic.Int32
}

func (b *dropBackend) arm(n int32) { b.drop.Store(n) }

func (b *dropBackend) Subscribe(ctx context.Context, channels []pubsub.Channel, limits pubsub.Limits) (pubsub.Stream, error) {
	stream, err := b.ClusterBackend.Subscribe(ctx, channels, limits)
	if err != nil {
		return nil, err
	}
	return &dropStream{Stream: stream, backend: b}, nil
}

type dropStream struct {
	pubsub.Stream
	backend *dropBackend
}

func (s *dropStream) Next(ctx context.Context) (pubsub.Message, error) {
	for {
		message, err := s.Stream.Next(ctx)
		if err != nil {
			return message, err
		}
		if n := s.backend.drop.Load(); n > 0 && s.backend.drop.CompareAndSwap(n, n-1) {
			continue
		}
		return message, nil
	}
}
