package redis

import (
	"context"
	"crypto/rand"
	"strconv"
	"sync"
	"testing"
	"time"

	driver "github.com/redis/go-redis/v9"
	"github.com/weiloon1234/Foundry-Go/internal/websockettest"
	"github.com/weiloon1234/Foundry-Go/model"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

func TestRedisWebSocketDistributedRuntime(t *testing.T) {
	client, namespace, track := integrationAddresses(t, nil, ws.KeyFeature)
	backend, err := NewWebSocketBackend(client)
	if err != nil {
		t.Fatal(err)
	}
	websockettest.Run(t, trackedWebSocketBackend{ClusterBackend: backend, track: track}, namespace)
}

// TestRedisWebSocketHistoryRuntime runs the shared history suite against a real
// server. Rotation uses the script-cache technique of the load tests: a second
// backend whose program has a digest the server has not seen loads it through the
// rotating transaction, so nothing is restarted or flushed. Ageing a scope waits
// for its policy TTL (the suite's cases use one second), which is the only real
// wait the suite asks of a server. It needs no ACL privilege beyond the
// application's own commands.
func TestRedisWebSocketHistoryRuntime(t *testing.T) {
	client, namespace, track := integrationAddresses(t, nil, ws.KeyFeature)
	backend, err := NewWebSocketBackend(client)
	if err != nil {
		t.Fatal(err)
	}
	// why: every case loads a new script text (random namespace, variant texts) into the server's script cache; a shared
	// server may evict other texts (a spurious rotation for their namespaces), so this is not run against production.
	websockettest.RunHistory(t, trackedWebSocketBackend{ClusterBackend: backend, track: track}, namespace, websockettest.Levers{
		Rotate: func(t *testing.T, key ws.ClusterKey) {
			t.Helper()
			variant, err := NewWebSocketBackend(client)
			websocketOK(t, err)
			installVariant(variant, key.String(), key.History(), "rotate-"+rand.Text())
			websocketOK(t, variant.WebSocketCheck(t.Context(), key))
		},
		Age: func(t *testing.T, _ ws.ClusterKey, _ ws.Scope, ttl time.Duration) {
			t.Helper()
			time.Sleep(ttl + 300*time.Millisecond)
		},
	})
}

// Policy checks can create metadata even when no connection is admitted.
type trackedWebSocketBackend struct {
	ws.ClusterBackend
	track func(string)
}

func (b trackedWebSocketBackend) WebSocketCheck(ctx context.Context, key ws.ClusterKey) error {
	b.track(key.String())
	return b.ClusterBackend.WebSocketCheck(ctx, key)
}

// publishCapped appends one event of scope under a cap of two scopes per channel.
func (f *historyFixture) publishCapped(scope ws.Scope) (ws.MessageID, ws.PublishResult) {
	f.t.Helper()
	request := publishRequest(f.t, f.key, scope)
	request.Policy, request.MaxScopes = historyPolicy3, 2
	result, err := f.backend.WebSocketPublish(f.t.Context(), f.key, request)
	websocketOK(f.t, err)
	return request.MessageID, result
}

// A scope key that Redis expires by its own TTL, while the other three keys of
// the scope are still there, makes the scope invalid: it reads as absent and the
// next append repairs it. The test shortens the TTL of one key it created; the
// server does the expiring.
func TestRedisWebSocketScopeWithOneExpiredKeyReadsAsAbsentAndIsRepaired(t *testing.T) {
	for _, part := range []string{"order", "deadlines", "data", "info"} {
		t.Run(part, func(t *testing.T) {
			f := newHistoryFixture(t, true)
			ctx := t.Context()
			one, _, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
			f.publish(room1, historyPolicy3, `{"n":2}`)
			websocketOK(t, driverOf(f.client).PExpire(ctx, f.scopeKey(room1, part), 50*time.Millisecond).Err())
			until := time.Now().Add(5 * time.Second)
			for driverOf(f.client).Exists(ctx, f.scopeKey(room1, part)).Val() != 0 {
				if time.Now().After(until) {
					t.Fatal("the key did not expire")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained {
				t.Fatalf("a scope with one expired key resumed: %+v", got)
			}
			if fresh := f.read(room1, historyPolicy3, 3, ws.MessageID{}); len(fresh.Entries) != 0 || !fresh.Head.IsZero() {
				t.Fatalf("a scope with one expired key answered from its other keys: %+v", fresh)
			}
			three, result, _ := f.publish(room1, historyPolicy3, `{"n":3}`)
			if !result.Repaired || result.PrevRevision != 0 {
				t.Fatalf("the append did not repair the scope: %+v", result)
			}
			if got := f.read(room1, historyPolicy3, 0, three); got.Verdict != ws.ResumeAccepted || len(got.Entries) != 0 {
				t.Fatalf("the repaired scope does not resume: %+v", got)
			}
		})
	}
}

// Appends racing within one millisecond keep distinct, gap-free revisions, and
// the deadlines follow the revision order, which is what makes the expired set a
// prefix.
func TestRedisWebSocketConcurrentAppendsKeepRevisionAndDeadlineOrder(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	policy := ws.ReplayConfig{Messages: 64, Bytes: 64 << 10, TTL: time.Minute / 2}
	const writers, each = 8, 8
	var requests []ws.PublishRequest
	for range writers * each {
		request := publishRequest(t, f.key, room1)
		request.Policy = policy
		requests = append(requests, request)
	}
	revisions := make([]uint64, len(requests))
	errs := make([]error, len(requests))
	// why: concurrent first calls each load the script and rotate the epoch, and an append between
	// two rotations is by design not retained; one call loads it before the writers start.
	websocketOK(t, f.backend.WebSocketCheck(ctx, f.key))
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w * each; i < (w+1)*each; i++ {
				result, err := f.backend.WebSocketPublish(ctx, f.key, requests[i])
				revisions[i], errs[i] = result.Revision, err
			}
		}()
	}
	wg.Wait()
	seen := map[uint64]bool{}
	var low, high uint64
	for i, err := range errs {
		websocketOK(t, err)
		if seen[revisions[i]] {
			t.Fatal("two appends were assigned one revision")
		}
		seen[revisions[i]] = true
		if low == 0 || revisions[i] < low {
			low = revisions[i]
		}
		high = max(high, revisions[i])
	}
	if high-low+1 != uint64(len(requests)) {
		t.Fatalf("revisions are not gap-free: %d..%d for %d appends", low, high, len(requests))
	}
	members, err := driverOf(f.client).ZRangeWithScores(ctx, f.scopeKey(room1, "order"), 0, -1).Result()
	websocketOK(t, err)
	if len(members) != len(requests) {
		t.Fatalf("the scope retains %d of %d appends", len(members), len(requests))
	}
	var previous float64
	var order []ws.MessageID
	shared := 0
	for i, member := range members {
		id := member.Member.(string)
		deadline, err := driverOf(f.client).ZScore(ctx, f.scopeKey(room1, "deadlines"), id).Result()
		websocketOK(t, err)
		if i > 0 && deadline < previous {
			t.Fatal("deadlines decrease along the revision order")
		}
		if i > 0 && deadline == previous {
			shared++
		}
		previous = deadline
		parsed, err := model.ParseID[ws.Publication](id)
		websocketOK(t, err)
		order = append(order, parsed)
	}
	t.Logf("%d of %d neighbouring appends shared a millisecond deadline", shared, len(members)-1)
	if got := f.read(room1, policy, 0, order[0]); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), order[1:]...) {
		t.Fatalf("a resume does not replay the revision order: %+v", got.Verdict)
	}
}

// A room position older than a broadcast does not survive an epoch rotation by
// accident: the old scope reads as absent, the whole-channel position is gone,
// the watermark died with the epoch hash, and the new epoch resumes normally.
func TestRedisWebSocketRoomResumeAcrossARotationThatHadABroadcast(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	one, _, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
	broadcast, _, _ := f.publishWhole(historyPolicy3)
	if driverOf(f.client).HExists(ctx, f.name("epoch"), "b:orders").Val() != true {
		t.Fatal("the broadcast left no watermark")
	}
	websocketOK(t, f.variantBackend(true).WebSocketCheck(ctx, f.key))
	if driverOf(f.client).Exists(ctx, f.name("epoch")).Val() != 0 {
		t.Fatal("the load did not rotate")
	}
	if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("a room position of the old epoch: %+v", got)
	}
	if got := f.read(wholeOrders, historyPolicy3, 0, broadcast); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("a whole-channel position of the old epoch: %+v", got)
	}
	two, _, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
	if driverOf(f.client).HExists(ctx, f.name("epoch"), "b:orders").Val() {
		t.Fatal("a watermark of the old epoch survived the rotation")
	}
	if got := f.read(room1, historyPolicy3, 0, two); got.Verdict != ws.ResumeAccepted {
		t.Fatalf("the new epoch must resume a room position: %+v", got)
	}
	if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("the old position stays unretained after the repair: %+v", got)
	}
}

// The scope cap evicts the oldest scope whole. When that scope is the
// whole-channel scope, the broadcast it carried still blocks a room resume from
// before it, because the watermark lives in the epoch hash.
func TestRedisWebSocketRoomResumeAfterTheWholeChannelScopeWasEvictedByTheCap(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	first, _ := f.publishCapped(room1)
	broadcast, _ := f.publishCapped(wholeOrders)
	refreshed, _ := f.publishCapped(room1)
	// Deterministic eviction order whatever the clock resolution: the whole-channel
	// scope expires first.
	now := time.Now()
	websocketOK(t, driverOf(f.client).ZAdd(ctx, f.index("orders"),
		driver.Z{Score: float64(now.Add(time.Hour).UnixMilli()), Member: wholeOrders.Hash()},
		driver.Z{Score: float64(now.Add(2 * time.Hour).UnixMilli()), Member: room1.Hash()}).Err())
	if _, result := f.publishCapped(room2); result.Evicted != 1 {
		t.Fatalf("the cap evicts one scope: %+v", result)
	}
	if driverOf(f.client).Exists(ctx, f.scopeKey(wholeOrders, "order"), f.scopeKey(wholeOrders, "deadlines"), f.scopeKey(wholeOrders, "data"), f.scopeKey(wholeOrders, "info")).Val() != 0 {
		t.Fatal("the whole-channel scope was not evicted whole")
	}
	if got := f.read(wholeOrders, historyPolicy3, 0, broadcast); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("an evicted whole-channel scope resumed: %+v", got)
	}
	if got := f.read(room1, historyPolicy3, 0, first); got.Verdict != ws.ResumeAfterBroadcast {
		t.Fatalf("the watermark must outlive the evicted scope: %+v", got)
	}
	if got := f.read(room1, historyPolicy3, 0, refreshed); got.Verdict != ws.ResumeAccepted {
		t.Fatalf("a position after the broadcast resumes: %+v", got)
	}
}

// Backends whose program is one new text, called at once, may each load it; every
// load is one rotating transaction behind its own NOSCRIPT, nothing fails, and a
// call afterwards of either backend loads nothing.
func TestRedisWebSocketBackendsRacingToLoadANewTextAllSucceedAndRotateConsistently(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	one, first, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
	token := "race-" + rand.Text()
	backends := make([]*WebSocketBackend, 2)
	for i := range backends {
		backend, err := NewWebSocketBackend(f.client)
		websocketOK(t, err)
		installVariant(backend, f.key.String(), true, token)
		backends[i] = backend
	}
	recorder := &recordingRedis{}
	driverOf(f.client).AddHook(recorder)
	const callers = 8
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = backends[i%2].WebSocketCheck(ctx, f.key)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		websocketOK(t, err)
	}
	names := recorder.names()
	loads := count(names, "multi")
	if loads < 1 || loads > callers || count(names, "del") != loads || count(names, "eval") != loads || count(names, "exec") != loads || recorder.noscripts() != loads {
		t.Fatalf("every load is one NOSCRIPT and one transaction: %v", names)
	}
	if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("the old position must resync after the loads: %+v", got)
	}
	_, second, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
	if second.Epoch == first.Epoch {
		t.Fatal("the append after the loads carries the old epoch")
	}
	recorder.reset()
	for _, backend := range backends {
		websocketOK(t, backend.WebSocketCheck(ctx, f.key))
	}
	if names := recorder.names(); count(names, "multi")+count(names, "del")+count(names, "exec")+recorder.noscripts() != 0 {
		t.Fatalf("a call after the race loaded again: %v", names)
	}
	if f.epoch() != second.Epoch {
		t.Fatal("a cached call rotated the epoch")
	}
}

// Revisions are exact up to the largest integer a Lua number holds: the last
// appends below the bound are stored, replayed in order and resumed.
func TestRedisWebSocketRevisionsStayExactAtTheTopOfTheRange(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	f.publish(room2, historyPolicy3, `{"n":0}`) // creates metadata and the epoch
	websocketOK(t, driverOf(f.client).HSet(ctx, f.name("metadata"), "revision", strconv.FormatUint(9007199254740991-3, 10)).Err())
	one, r1, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
	two, r2, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
	three, r3, _ := f.publish(room1, historyPolicy3, `{"n":3}`)
	if r1.Revision != 9007199254740991-2 || r2.Revision != 9007199254740991-1 || r3.Revision != 9007199254740991 {
		t.Fatalf("revisions lost precision near 2^53: %d %d %d", r1.Revision, r2.Revision, r3.Revision)
	}
	if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), two, three) || got.ScopeRevision != r3.Revision {
		t.Fatalf("a resume at the top of the range: %+v", got)
	}
	if _, err := f.backend.WebSocketPublish(ctx, f.key, publishRequest(t, f.key, room1)); err == nil {
		t.Fatal("an append past the largest exact revision was accepted")
	}
	if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeAccepted || len(got.Entries) != 2 {
		t.Fatalf("the refused append changed the history: %+v", got)
	}
}
