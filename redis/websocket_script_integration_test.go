package redis

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	driver "github.com/redis/go-redis/v9"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/pubsub"
	"github.com/weiloon1234/Foundry-Go/secret"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

// These tests run the history script on a real Redis (7 or newer) and skip
// without FOUNDRY_TEST_REDIS_ADDR; FOUNDRY_TEST_REDIS_REQUIRED=1 makes a missing
// endpoint a failure. Every key a test creates lives under its own random
// namespace, which the shared cleanup removes after a passing test. No test
// flushes, restarts or reconfigures the server, and none deletes a key it did
// not create. Tests that need a restricted ACL user create and remove it through
// the connection FOUNDRY_TEST_REDIS_USER names and skip when that connection may
// not manage ACL users.

var (
	historyLimits  = ws.ClusterLimits{Connections: 8, ConnectionsPerSubject: 2, Subscriptions: 4, PresenceMembers: 4, MemberBytes: 64, FrameBytes: 8192, ConnectionTTL: 10 * time.Second, Retention: time.Minute}
	historyPolicy3 = ws.ReplayConfig{Messages: 3, Bytes: 4096, TTL: 30 * time.Second}
	room1          = ws.Scope{Channel: "orders", Room: "1", HasRoom: true}
	room2          = ws.Scope{Channel: "orders", Room: "2", HasRoom: true}
	room3          = ws.Scope{Channel: "orders", Room: "3", HasRoom: true}
	wholeOrders    = ws.Scope{Channel: "orders"}
)

type historyFixture struct {
	t         *testing.T
	config    Config
	client    *Client
	backend   *WebSocketBackend
	key       ws.ClusterKey
	track     func(string)
	prefix    string
	namespace string
}

func newHistoryFixture(t *testing.T, history bool) *historyFixture {
	t.Helper()
	client, namespace, track := integrationAddresses(t, nil, ws.KeyFeature)
	backend, err := NewWebSocketBackend(client)
	websocketOK(t, err)
	key, err := ws.NewClusterKey(namespace, strings.Repeat("a", 64), historyLimits, history)
	websocketOK(t, err)
	track(key.String() + ":metadata")
	return &historyFixture{t: t, config: integrationConfig(t), client: client, backend: backend, key: key, track: track,
		prefix: "foundry:websocket:v1:" + namespace.Application + ":" + namespace.Environment + ":", namespace: namespace.Application + ":" + namespace.Environment}
}

func (f *historyFixture) name(suffix string) string { return f.key.String() + ":" + suffix }
func (f *historyFixture) scopeKey(scope ws.Scope, part string) string {
	return f.name("scope:" + scope.Hash() + ":" + part)
}
func (f *historyFixture) index(channel string) string { return f.name("scopes:" + channel) }

// publish appends one event with the given payload and replay policy.
func (f *historyFixture) publish(scope ws.Scope, policy ws.ReplayConfig, payload string) (ws.MessageID, ws.PublishResult, ws.PublishRequest) {
	f.t.Helper()
	request := publishRequestWith(f.t, f.key, scope, payload)
	request.Policy = policy
	result, err := f.backend.WebSocketPublish(f.t.Context(), f.key, request)
	websocketOK(f.t, err)
	return request.MessageID, result, request
}

func (f *historyFixture) read(scope ws.Scope, policy ws.ReplayConfig, count int, resume ws.MessageID) ws.HistoryResult {
	f.t.Helper()
	result, err := f.backend.WebSocketHistory(f.t.Context(), f.key, ws.HistoryRequest{Scope: scope, Policy: policy, Count: count, Resume: resume})
	websocketOK(f.t, err)
	return result
}

func ids(entries []ws.HistoryEntry) []ws.MessageID {
	out := make([]ws.MessageID, len(entries))
	for i, entry := range entries {
		out[i] = entry.MessageID
	}
	return out
}

func sameIDs(got []ws.MessageID, want ...ws.MessageID) bool { return slices.Equal(got, want) }

func unknownID(t *testing.T) ws.MessageID { return websocketID[ws.Publication](t) }

// snapshot is every key under the fixture's namespace with its type and content.
func (f *historyFixture) snapshot() map[string]string {
	f.t.Helper()
	ctx := f.t.Context()
	out := map[string]string{}
	var cursor uint64
	for {
		keys, next, err := driverOf(f.client).Scan(ctx, cursor, f.prefix+"*", 200).Result()
		websocketOK(f.t, err)
		for _, key := range keys {
			kind := driverOf(f.client).Type(ctx, key).Val()
			switch kind {
			case "hash":
				out[key] = "hash " + fmt.Sprint(driverOf(f.client).HGetAll(ctx, key).Val())
			case "zset":
				out[key] = "zset " + fmt.Sprint(driverOf(f.client).ZRangeWithScores(ctx, key, 0, -1).Val())
			case "string":
				out[key] = "string " + driverOf(f.client).Get(ctx, key).Val()
			default:
				out[key] = kind
			}
		}
		if cursor = next; cursor == 0 {
			return out
		}
	}
}

func (f *historyFixture) epoch() string {
	return driverOf(f.client).HGet(f.t.Context(), f.name("epoch"), "id").Val()
}

// rawStatus runs the history script on a text of its own (a variant, so that
// the production digest is never loaded without its rotation) with arguments the
// Go side would never send, and returns the script's status.
func (f *historyFixture) rawStatus(prefix string, request ws.PublishRequest, change func(*websocketRequest, []any)) int64 {
	f.t.Helper()
	program := newWebSocketProgram(f.key.String(), true, "raw-"+rand.Text())
	bounds, err := websocketBounds(f.key.Limits())
	websocketOK(f.t, err)
	wire := appendRequest(request)
	args := []any{f.key.String(), f.key.Policy(), string(bounds), "", "1"}
	args = append(args, publishArguments(f.key, request, strings.Repeat("c", 32))...)
	change(&wire, args)
	data, err := json.Marshal(wire)
	websocketOK(f.t, err)
	args[3] = string(data)
	reply, err := driverOf(f.client).Eval(f.t.Context(), prefix+program.source, []string{f.name("metadata"), f.name("connections")}, args...).Slice()
	websocketOK(f.t, err)
	status, _ := reply[0].(int64)
	return status
}

func nextMessage(t *testing.T, stream pubsub.Stream) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	message, err := stream.Next(ctx)
	websocketOK(t, err)
	return message.Data
}

func TestRedisWebSocketScriptAppendsAndPublishesInOneStep(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	stream, err := f.client.Subscribe(ctx, []pubsub.Channel{f.key.Topic()}, pubsub.DefaultLimits())
	websocketOK(t, err)
	t.Cleanup(func() { _ = stream.Close(context.Background()) })
	published := func(scope ws.Scope) (ws.MessageID, ws.PublishResult) {
		id, result, request := f.publish(scope, historyPolicy3, `{"n":1}`)
		// The subscriber receives exactly the head and the filled tail.
		if got, want := nextMessage(t, stream), request.Envelope.Fill(result.Epoch, result.Revision, result.PrevRevision); !bytes.Equal(got, want) {
			t.Fatalf("the published envelope is not the filled template:\n%s\n%s", got, want)
		}
		return id, result
	}
	one, r1 := published(room1)
	two, r2 := published(room1)
	broadcast, r3 := published(wholeOrders)
	if r1.PrevRevision != 0 || r2.PrevRevision != r1.Revision || r3.PrevRevision != 0 || !(r1.Revision < r2.Revision && r2.Revision < r3.Revision) || r1.Epoch != r2.Epoch || r2.Epoch != r3.Epoch {
		t.Fatalf("positions: %+v %+v %+v", r1, r2, r3)
	}
	if driverOf(f.client).HGet(ctx, f.name("epoch"), "id").Val() != r1.Epoch || driverOf(f.client).HGet(ctx, f.name("epoch"), "b:orders").Val() != strconv.FormatUint(r3.Revision, 10) || driverOf(f.client).HLen(ctx, f.name("epoch")).Val() != 2 {
		t.Fatal("the epoch hash holds the id and the whole-channel watermark")
	}
	if driverOf(f.client).HLen(ctx, f.name("metadata")).Val() != 5 || driverOf(f.client).HGet(ctx, f.name("metadata"), "layout").Val() != "2" {
		t.Fatal("namespace metadata is not layout 2")
	}
	if driverOf(f.client).ZCard(ctx, f.scopeKey(room1, "order")).Val() != 2 || driverOf(f.client).ZCard(ctx, f.scopeKey(room1, "deadlines")).Val() != 2 || driverOf(f.client).HLen(ctx, f.scopeKey(room1, "data")).Val() != 2 || driverOf(f.client).HLen(ctx, f.scopeKey(room1, "info")).Val() != 4 {
		t.Fatal("a scope keeps four keys with equal counts")
	}
	if settings := driverOf(f.client).HGet(ctx, f.scopeKey(room1, "info"), "settings").Val(); settings != "3:4096:30000" {
		t.Fatal("scope settings", settings)
	}
	fresh := f.read(room1, historyPolicy3, 3, ws.MessageID{})
	if !sameIDs(ids(fresh.Entries), one, two, broadcast) || fresh.Head != two || fresh.ScopeRevision != r2.Revision || fresh.WholeRevision != r3.Revision || fresh.Verdict != ws.ResumeNotRequested || fresh.Epoch != r1.Epoch {
		t.Fatalf("a fresh room read merges the room and the channel scope: %+v", fresh)
	}
	if none := f.read(room1, historyPolicy3, 0, ws.MessageID{}); len(none.Entries) != 0 || none.Head != two {
		t.Fatal("replay 0 returns the head and no entries")
	}
	whole := f.read(wholeOrders, historyPolicy3, 3, ws.MessageID{})
	if !sameIDs(ids(whole.Entries), broadcast) || whole.Head != broadcast || whole.ScopeRevision != r3.Revision || whole.WholeRevision != r3.Revision {
		t.Fatalf("whole-channel read: %+v", whole)
	}
	other := f.read(room2, historyPolicy3, 3, ws.MessageID{})
	if !sameIDs(ids(other.Entries), broadcast) || !other.Head.IsZero() || other.ScopeRevision != 0 || other.WholeRevision != r3.Revision {
		t.Fatalf("a quiet room still sees the broadcast: %+v", other)
	}
}

func TestRedisWebSocketResumeAnswersEachVerdict(t *testing.T) {
	f := newHistoryFixture(t, true)
	one, _, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
	two, _, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
	if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), two) || got.Head != two {
		t.Fatalf("resume from the first event: %+v", got)
	}
	if got := f.read(room1, historyPolicy3, 0, two); got.Verdict != ws.ResumeAccepted || len(got.Entries) != 0 || got.Head != two {
		t.Fatalf("resume from the newest event: %+v", got)
	}
	if got := f.read(room1, historyPolicy3, 0, unknownID(t)); got.Verdict != ws.ResumeNotRetained || len(got.Entries) != 0 || got.Head != two {
		t.Fatalf("an unknown position: %+v", got)
	}
	for _, scope := range []ws.Scope{room2, wholeOrders} {
		if got := f.read(scope, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained || !got.Head.IsZero() {
			t.Fatalf("a position of another scope is not retained here (no oracle across scopes): %+v", got)
		}
	}
	broadcast, rb, _ := f.publishWhole(historyPolicy3)
	if got := f.read(room1, historyPolicy3, 0, two); got.Verdict != ws.ResumeAfterBroadcast || len(got.Entries) != 0 {
		t.Fatalf("a broadcast after the position: %+v", got)
	}
	if got := f.read(wholeOrders, historyPolicy3, 0, broadcast); got.Verdict != ws.ResumeAccepted || got.Head != broadcast || got.ScopeRevision != rb.Revision {
		t.Fatalf("a whole-channel resume ignores broadcasts: %+v", got)
	}
	three, _, _ := f.publish(room1, historyPolicy3, `{"n":3}`)
	if got := f.read(room1, historyPolicy3, 0, three); got.Verdict != ws.ResumeAccepted || got.Head != three {
		t.Fatalf("a newer room event restores resume: %+v", got)
	}
	if got := f.read(room1, historyPolicy3, 0, two); got.Verdict != ws.ResumeAfterBroadcast {
		t.Fatalf("an older position stays behind the broadcast: %+v", got)
	}
}

func (f *historyFixture) publishWhole(policy ws.ReplayConfig) (ws.MessageID, ws.PublishResult, ws.PublishRequest) {
	return f.publish(wholeOrders, policy, `{"broadcast":true}`)
}

func TestRedisWebSocketTrimsEachScopeOnItsOwnAndByDeadline(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	e := make([]ws.MessageID, 5)
	for i := range 4 {
		e[i], _, _ = f.publish(room1, historyPolicy3, fmt.Sprintf(`{"n":%d}`, i))
	}
	// Count trim: the first event left; the rest still resume in order.
	if got := f.read(room1, historyPolicy3, 0, e[0]); got.Verdict != ws.ResumeNotRetained {
		t.Fatal("a trimmed position resumed", got)
	}
	if got := f.read(room1, historyPolicy3, 0, e[1]); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), e[2], e[3]) {
		t.Fatalf("count trim: %+v", got)
	}
	// Room isolation: traffic in another room never evicts this room's events.
	for range 6 {
		f.publish(room2, historyPolicy3, `{"other":true}`)
	}
	if got := f.read(room1, historyPolicy3, 0, e[1]); got.Verdict != ws.ResumeAccepted || len(got.Entries) != 2 {
		t.Fatalf("another room evicted this room's history: %+v", got)
	}
	// Expiry by deadline: the oldest entry's deadline passes (a test-owned key).
	websocketOK(t, driverOf(f.client).ZAdd(ctx, f.scopeKey(room1, "deadlines"), driver.Z{Score: 1, Member: e[1].String()}).Err())
	if got := f.read(room1, historyPolicy3, 0, e[1]); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("an expired position resumed: %+v", got)
	}
	if got := f.read(room1, historyPolicy3, 0, e[2]); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), e[3]) {
		t.Fatalf("entries after the expired prefix: %+v", got)
	}
	if fresh := f.read(room1, historyPolicy3, 3, ws.MessageID{}); !sameIDs(ids(fresh.Entries), e[2], e[3]) {
		t.Fatalf("a fresh read returned an expired entry: %+v", fresh)
	}
	e[4], _, _ = f.publish(room1, historyPolicy3, `{"n":4}`)
	if driverOf(f.client).ZScore(ctx, f.scopeKey(room1, "order"), e[1].String()).Err() == nil || driverOf(f.client).ZCard(ctx, f.scopeKey(room1, "order")).Val() != 3 {
		t.Fatal("an append did not prune the expired prefix")
	}
	// Every entry expired: the scope retains nothing.
	for _, id := range e[2:] {
		websocketOK(t, driverOf(f.client).ZAdd(ctx, f.scopeKey(room1, "deadlines"), driver.Z{Score: 1, Member: id.String()}).Err())
	}
	if got := f.read(room1, historyPolicy3, 0, e[4]); got.Verdict != ws.ResumeNotRetained || !got.Head.IsZero() {
		t.Fatalf("a scope whose entries all expired retains nothing: %+v", got)
	}
}

func TestRedisWebSocketTrimsByBytes(t *testing.T) {
	f := newHistoryFixture(t, true)
	scope := ws.Scope{Channel: "audit", Room: "1", HasRoom: true}
	sample := publishRequestWith(t, f.key, scope, `{"n":1}`)
	policy := ws.ReplayConfig{Messages: 5, Bytes: 2*len(sample.Frame) + len(sample.Frame)/2, TTL: time.Minute / 2}
	var e [3]ws.MessageID
	for i := range e {
		e[i], _, _ = f.publish(scope, policy, `{"n":1}`)
	}
	if got := f.read(scope, policy, 0, e[0]); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("the byte budget kept three frames: %+v", got)
	}
	if got := f.read(scope, policy, 0, e[1]); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), e[2]) {
		t.Fatalf("byte trim: %+v", got)
	}
}

func TestRedisWebSocketRefusalsWriteNothing(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	f.publish(room1, historyPolicy3, `{"n":1}`)
	fresh := publishRequestWith(t, f.key, room1, `{"n":2}`)
	fresh.Policy = historyPolicy3
	denyPublish := "local real_redis=redis\nlocal redis=setmetatable({acl_check_cmd=function(command,...) if command=='PUBLISH' then return false end return real_redis.acl_check_cmd(command,...) end},{__index=real_redis})\n"
	noPermissionCheck := "local real_redis=redis\nlocal redis=setmetatable({acl_check_cmd=false},{__index=real_redis})\n"
	args := func(index int, value any) func(*websocketRequest, []any) {
		return func(_ *websocketRequest, a []any) { a[index] = value }
	}
	tests := []struct {
		name   string
		prefix string
		change func(*websocketRequest, []any)
		status int64
	}{
		{"a topic of another namespace", "", args(5, "foundry:pubsub:v1:other:env:x"), -1},
		{"a topic that is not a topic", "", args(5, "x"), -1},
		{"a candidate epoch that is not hexadecimal", "", args(6, "not-hex"), -1},
		{"a candidate epoch of zeros", "", args(6, strings.Repeat("0", 32)), -1},
		{"a tail with two verbs", "", args(8, `,"e":"%s","r":%s}`), -1},
		{"a tail with another verb", "", args(8, `,"e":"%s","r":%s,"p":%d}`), -1},
		{"a head that is not an object", "", args(7, "x"), -1},
		{"an empty head", "", args(7, ""), -1},
		{"a scope cap of zero", "", args(9, "0"), -1},
		{"a scope cap above its bound", "", args(9, "262145"), -1},
		{"a scope cap that is not a number", "", args(9, "many"), -1},
		{"a message that is not a UUID", "", func(r *websocketRequest, _ []any) { r.Message = "not-a-uuid" }, -1},
		{"an empty frame", "", func(r *websocketRequest, _ []any) { r.Frame = "" }, -1},
		{"a frame over the replay bytes", "", func(r *websocketRequest, _ []any) { r.Frame = strings.Repeat("x", historyPolicy3.Bytes+1) }, -1},
		{"a replay retention over the cluster's", "", func(r *websocketRequest, _ []any) { r.ReplayTTL = 2 * historyLimits.Retention.Milliseconds() }, -1},
		{"a gate that is neither 0 nor 1", "", args(4, "2"), -1},
		{"a denied PUBLISH", denyPublish, func(*websocketRequest, []any) {}, -7},
		{"a server without permission checks", noPermissionCheck, func(*websocketRequest, []any) {}, -7},
	}
	before := f.snapshot()
	for _, test := range tests {
		if status := f.rawStatus(test.prefix, fresh, test.change); status != test.status {
			t.Fatalf("%s: status %d, want %d", test.name, status, test.status)
		}
		if after := f.snapshot(); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Fatalf("%s: a refused call wrote", test.name)
		}
	}
	// Revision headroom and a wrong-typed metadata are refused before any write too.
	websocketOK(t, driverOf(f.client).HSet(ctx, f.name("metadata"), "revision", "9007199254740991").Err())
	before = f.snapshot()
	if status := f.rawStatus("", fresh, func(*websocketRequest, []any) {}); status != -5 {
		t.Fatalf("no revision headroom: status %d", status)
	}
	websocketOK(t, driverOf(f.client).Del(ctx, f.name("metadata")).Err())
	websocketOK(t, driverOf(f.client).Set(ctx, f.name("metadata"), "not a hash", 0).Err())
	before = f.snapshot()
	if status := f.rawStatus("", fresh, func(*websocketRequest, []any) {}); status != -1 {
		t.Fatalf("wrong-typed metadata: status %d", status)
	}
	if fmt.Sprint(f.snapshot()) != fmt.Sprint(before) {
		t.Fatal("a refusal on wrong-typed metadata wrote")
	}
}

func TestRedisWebSocketRepairsDamagedScopeStateAndNeverRefusesIt(t *testing.T) {
	ctx := t.Context()
	t.Run("a wrong-typed data key", func(t *testing.T) {
		f := newHistoryFixture(t, true)
		one, _, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
		websocketOK(t, driverOf(f.client).Del(ctx, f.scopeKey(room1, "data")).Err())
		websocketOK(t, driverOf(f.client).Set(ctx, f.scopeKey(room1, "data"), "x", 0).Err())
		two, result, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
		if !result.Repaired || result.PrevRevision != 0 {
			t.Fatalf("a damaged scope is repaired and restarts its chain: %+v", result)
		}
		if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained || got.Head != two {
			t.Fatalf("the repaired scope holds only the new event: %+v", got)
		}
	})
	t.Run("a wrong-typed cap index", func(t *testing.T) {
		f := newHistoryFixture(t, true)
		one, _, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
		websocketOK(t, driverOf(f.client).Del(ctx, f.index("orders")).Err())
		websocketOK(t, driverOf(f.client).Set(ctx, f.index("orders"), "x", 0).Err())
		two, result, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
		if result.Repaired || result.PrevRevision == 0 {
			t.Fatalf("a damaged index leaves the scope alone: %+v", result)
		}
		if driverOf(f.client).Type(ctx, f.index("orders")).Val() != "zset" {
			t.Fatal("the index was not rebuilt")
		}
		if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), two) {
			t.Fatalf("the scope survived an index repair: %+v", got)
		}
	})
	t.Run("a wrong-typed epoch hash", func(t *testing.T) {
		f := newHistoryFixture(t, true)
		one, first, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
		websocketOK(t, driverOf(f.client).Del(ctx, f.name("epoch")).Err())
		websocketOK(t, driverOf(f.client).Set(ctx, f.name("epoch"), "x", 0).Err())
		_, second, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
		if second.Epoch == first.Epoch || !second.Repaired {
			t.Fatalf("a damaged epoch hash is replaced by a new epoch, and the old scope read as invalid: %+v %+v", first, second)
		}
		if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained {
			t.Fatal("a position of an earlier epoch resumed", got)
		}
	})
	for _, part := range []string{"order", "deadlines", "data", "info"} {
		t.Run("a deleted "+part+" key", func(t *testing.T) {
			f := newHistoryFixture(t, true)
			one, _, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
			f.publish(room1, historyPolicy3, `{"n":2}`)
			websocketOK(t, driverOf(f.client).Del(ctx, f.scopeKey(room1, part)).Err())
			if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained || !got.Head.IsZero() {
				t.Fatalf("a scope missing a key is read as absent: %+v", got)
			}
			if got := f.read(room1, historyPolicy3, 3, ws.MessageID{}); len(got.Entries) != 0 {
				t.Fatalf("a fresh read of an invalid scope returned entries: %+v", got)
			}
			three, result, _ := f.publish(room1, historyPolicy3, `{"n":3}`)
			if !result.Repaired {
				t.Fatalf("the next append repairs the scope: %+v", result)
			}
			if got := f.read(room1, historyPolicy3, 0, three); got.Verdict != ws.ResumeAccepted {
				t.Fatalf("the repaired scope resumes: %+v", got)
			}
		})
	}
	t.Run("a scope of another epoch", func(t *testing.T) {
		f := newHistoryFixture(t, true)
		one, _, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
		websocketOK(t, driverOf(f.client).HSet(ctx, f.scopeKey(room1, "info"), "epoch", strings.Repeat("e", 32)).Err())
		if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained {
			t.Fatalf("a scope of another epoch is absent: %+v", got)
		}
		if _, result, _ := f.publish(room1, historyPolicy3, `{"n":2}`); !result.Repaired {
			t.Fatalf("a scope of another epoch is repaired by the next append: %+v", result)
		}
	})
	t.Run("order and data disagree with equal counts", func(t *testing.T) {
		f := newHistoryFixture(t, true)
		one, _, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
		two, _, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
		websocketOK(t, driverOf(f.client).HDel(ctx, f.scopeKey(room1, "data"), two.String()).Err())
		websocketOK(t, driverOf(f.client).HSet(ctx, f.scopeKey(room1, "data"), "bogus", "x").Err())
		if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained || len(got.Entries) != 0 || !got.Head.IsZero() {
			t.Fatalf("a scope whose order and data disagree is invalid, never encoded: %+v", got)
		}
		if got := f.read(room1, historyPolicy3, 3, ws.MessageID{}); got.Verdict != ws.ResumeNotRequested || len(got.Entries) != 0 {
			t.Fatalf("a fresh read of a disagreeing scope: %+v", got)
		}
	})
}

func TestRedisWebSocketRefusesAnIdTheScopeRetainsAndChangesNothing(t *testing.T) {
	f := newHistoryFixture(t, true)
	_, _, request := f.publish(room1, historyPolicy3, `{"n":1}`)
	before := f.snapshot()
	_, err := f.backend.WebSocketPublish(t.Context(), f.key, request)
	if err == nil || !ws.NotPublished(err) || !errors.Is(err, fault.Conflict) {
		t.Fatalf("a duplicate id is a definite refusal: %v", err)
	}
	if fmt.Sprint(f.snapshot()) != fmt.Sprint(before) {
		t.Fatal("a duplicate append wrote")
	}
}

func TestRedisWebSocketCreatingMetadataRotatesTheEpoch(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	one, first, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
	// The metadata alone is lost: the revision counter would restart.
	websocketOK(t, driverOf(f.client).Del(ctx, f.name("metadata")).Err())
	read := f.read(room1, historyPolicy3, 0, ws.MessageID{})
	if read.Epoch != "" || !read.Head.IsZero() {
		t.Fatalf("a read that creates metadata answers from no epoch: %+v", read)
	}
	if driverOf(f.client).Exists(ctx, f.name("epoch")).Val() != 0 || driverOf(f.client).HLen(ctx, f.name("metadata")).Val() != 5 {
		t.Fatal("creating metadata removes the epoch hash and writes layout 2")
	}
	_, second, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
	if second.Epoch == first.Epoch {
		t.Fatal("the append after the rotation reused the old epoch")
	}
	if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("a position of the old epoch resumed: %+v", got)
	}
	// An append that creates the metadata publishes under a new epoch.
	websocketOK(t, driverOf(f.client).Del(ctx, f.name("metadata")).Err())
	_, third, _ := f.publish(room1, historyPolicy3, `{"n":3}`)
	if third.Epoch == second.Epoch || f.epoch() != third.Epoch {
		t.Fatalf("an append creating metadata rotates first: %+v %+v", second, third)
	}
	// Losing the epoch hash alone: every scope reads as absent.
	websocketOK(t, driverOf(f.client).Del(ctx, f.name("epoch")).Err())
	if got := f.read(room1, historyPolicy3, 0, unknownID(t)); got.Epoch != "" || got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("without an epoch nothing is retained: %+v", got)
	}
	if got := f.read(wholeOrders, historyPolicy3, 0, unknownID(t)); got.Epoch != "" {
		t.Fatalf("without an epoch nothing is retained: %+v", got)
	}
}

func TestRedisWebSocketLayout2RefusesLayout1MetadataWithoutWriting(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	bounds, err := websocketBounds(f.key.Limits())
	websocketOK(t, err)
	websocketOK(t, driverOf(f.client).HSet(ctx, f.name("metadata"), "policy", f.key.Policy(), "limits", string(bounds), "time", strconv.FormatInt(time.Now().UnixMilli(), 10), "revision", "0").Err())
	websocketOK(t, driverOf(f.client).PExpire(ctx, f.name("metadata"), time.Minute).Err())
	before := f.snapshot()
	err = f.backend.WebSocketCheck(ctx, f.key)
	if !errors.Is(err, ws.PolicyConflict) || !strings.Contains(err.Error(), "another layout") {
		t.Fatalf("layout-1 metadata is a policy conflict that names the layout: %v", err)
	}
	_, err = f.backend.WebSocketPublish(ctx, f.key, publishRequest(t, f.key, room1))
	if !errors.Is(err, ws.PolicyConflict) || !ws.NotPublished(err) {
		t.Fatalf("a publish against layout 1 is a definite refusal: %v", err)
	}
	if fmt.Sprint(f.snapshot()) != fmt.Sprint(before) {
		t.Fatal("a layout refusal wrote")
	}
}

func TestRedisWebSocketLayout1NamesLayout2MetadataWithoutWriting(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	f.publish(room1, historyPolicy3, `{"n":1}`)
	key, err := ws.NewClusterKey(f.key.Namespace(), f.key.Policy(), f.key.Limits(), false)
	websocketOK(t, err)
	before := f.snapshot()
	err = f.backend.WebSocketCheck(ctx, key)
	if !errors.Is(err, ws.PolicyConflict) || !strings.Contains(err.Error(), "another layout") {
		t.Fatalf("layout-2 metadata is a policy conflict that names the layout: %v", err)
	}
	if fmt.Sprint(f.snapshot()) != fmt.Sprint(before) {
		t.Fatal("a layout refusal wrote")
	}
}

func TestRedisWebSocketLowerConnectionLimitIsAPolicyConflict(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	f.publish(room1, historyPolicy3, `{"n":1}`)
	f.track(f.name("connections"))
	stored := make([]driver.Z, historyLimits.Connections+1)
	for i := range stored {
		stored[i] = driver.Z{Score: float64(time.Now().Add(time.Minute).UnixMilli()), Member: unknownID(t).String()}
	}
	websocketOK(t, driverOf(f.client).ZAdd(ctx, f.name("connections"), stored[:2]...).Err())
	lower := f.key.Limits()
	lower.Connections, lower.ConnectionsPerSubject = 1, 1
	key, err := ws.NewClusterKey(f.key.Namespace(), f.key.Policy(), lower, true)
	websocketOK(t, err)
	if err = f.backend.WebSocketCheck(ctx, key); !errors.Is(err, ws.PolicyConflict) {
		t.Fatalf("connections stored under a higher limit are a policy conflict: %v", err)
	}
	websocketOK(t, f.backend.WebSocketCheck(ctx, f.key))
	websocketOK(t, driverOf(f.client).ZAdd(ctx, f.name("connections"), stored...).Err())
	if err = f.backend.WebSocketCheck(ctx, f.key); err == nil || errors.Is(err, ws.PolicyConflict) {
		t.Fatalf("more connections than the stored limit is corrupt state: %v", err)
	}
}

// A release that changes the channels takes the namespace over as soon as nobody uses the old policy.
// The stored state would live for a minute, so only a replacement can end the conflict here.
func TestRedisWebSocketReplacesAnUnusedPolicy(t *testing.T) {
	f := newHistoryFixture(t, false)
	ctx := t.Context()
	next, err := ws.NewClusterKey(f.key.Namespace(), strings.Repeat("b", 64), f.key.Limits(), false)
	websocketOK(t, err)
	conflict := func(state string) {
		t.Helper()
		if err := f.backend.WebSocketCheck(ctx, next); !errors.Is(err, ws.PolicyConflict) {
			t.Fatalf("replaced the policy of %s: %v", state, err)
		}
	}
	instance, id := websocketID[ws.Instance](t), websocketID[ws.Connection](t)
	websocketOK(t, f.backend.WebSocketCheck(ctx, f.key))
	stream, err := f.backend.Subscribe(ctx, []pubsub.Channel{f.key.Topic()}, pubsub.Limits{Messages: 16, Bytes: 1 << 20, PayloadBytes: 1 << 16, Channels: 1})
	websocketOK(t, err)
	conflict("a hub without connections")
	websocketOK(t, f.backend.WebSocketOpen(ctx, f.key, instance, id))
	websocketOK(t, stream.Close(ctx))
	<-stream.Done()
	conflict("a connection")
	if err := f.backend.WebSocketOpen(ctx, next, instance, id); !errors.Is(err, ws.PolicyConflict) {
		t.Fatal("a connection replaced the policy", err)
	}
	// The process ended without closing its connection, and the lease is over.
	lapsed := driver.Z{Score: float64(time.Now().Add(-time.Second).UnixMilli()), Member: id.String()}
	websocketOK(t, driverOf(f.client).ZAdd(ctx, f.name("connections"), lapsed).Err())
	// Redis notices the closed subscription a moment later.
	for started := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		if err = f.backend.WebSocketCheck(ctx, next); err == nil {
			break
		}
		if !errors.Is(err, ws.PolicyConflict) || time.Since(started) > 10*time.Second {
			t.Fatal("an unused policy was not replaced", err)
		}
	}
	if err := f.backend.WebSocketOpen(ctx, f.key, instance, id); !errors.Is(err, ws.PolicyConflict) {
		t.Fatal("the replaced policy opened a connection", err)
	}
	websocketOK(t, f.backend.WebSocketOpen(ctx, next, instance, websocketID[ws.Connection](t)))
}

// Retained events belong to the policy that wrote them, so a namespace with history waits for their expiry.
func TestRedisWebSocketKeepsAnUnusedPolicyWithHistory(t *testing.T) {
	f := newHistoryFixture(t, true)
	next, err := ws.NewClusterKey(f.key.Namespace(), strings.Repeat("b", 64), f.key.Limits(), true)
	websocketOK(t, err)
	websocketOK(t, f.backend.WebSocketCheck(t.Context(), f.key))
	before := f.snapshot()
	if err := f.backend.WebSocketCheck(t.Context(), next); !errors.Is(err, ws.PolicyConflict) {
		t.Fatal("the policy of a namespace with history was replaced", err)
	}
	if fmt.Sprint(f.snapshot()) != fmt.Sprint(before) {
		t.Fatal("a policy conflict wrote")
	}
}

func TestRedisWebSocketScopeCapEvictsWholeScopes(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	publish := func(scope ws.Scope) ws.PublishResult {
		request := publishRequest(t, f.key, scope)
		request.Policy, request.MaxScopes = historyPolicy3, 2
		result, err := f.backend.WebSocketPublish(ctx, f.key, request)
		websocketOK(t, err)
		return result
	}
	first := f.firstEvent(room1)
	publish(room2)
	if again := publish(room2); again.Evicted != 0 {
		t.Fatal("a scope already indexed is never evicted for itself")
	}
	// Deterministic expiry order of the index, whatever the clock resolution:
	// the first room's scope expires first.
	now := time.Now()
	websocketOK(t, driverOf(f.client).ZAdd(ctx, f.index("orders"), driver.Z{Score: float64(now.Add(time.Hour).UnixMilli()), Member: room1.Hash()}, driver.Z{Score: float64(now.Add(2 * time.Hour).UnixMilli()), Member: room2.Hash()}).Err())
	if third := publish(room3); third.Evicted != 1 {
		t.Fatalf("the cap evicts one scope: %+v", third)
	}
	if driverOf(f.client).Exists(ctx, f.scopeKey(room1, "order"), f.scopeKey(room1, "deadlines"), f.scopeKey(room1, "data"), f.scopeKey(room1, "info")).Val() != 0 || driverOf(f.client).ZCard(ctx, f.index("orders")).Val() != 2 || driverOf(f.client).ZScore(ctx, f.index("orders"), room1.Hash()).Err() == nil {
		t.Fatal("the scope that expires first was not removed whole")
	}
	if got := f.read(room1, historyPolicy3, 0, first); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("an evicted scope resyncs: %+v", got)
	}
}

// firstEvent publishes one event with a cap of two scopes.
func (f *historyFixture) firstEvent(scope ws.Scope) ws.MessageID {
	request := publishRequest(f.t, f.key, scope)
	request.Policy, request.MaxScopes = historyPolicy3, 2
	_, err := f.backend.WebSocketPublish(f.t.Context(), f.key, request)
	websocketOK(f.t, err)
	return request.MessageID
}

func TestRedisWebSocketScopeMemoryStaysWithinTheEstimate(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	scope := ws.Scope{Channel: "audit", Room: "1", HasRoom: true}
	policy := ws.ReplayConfig{Messages: 8, Bytes: 32 << 10, TTL: time.Minute / 2}
	payload := `{"text":"` + strings.Repeat("x", 3700) + `"}`
	for range policy.Messages {
		f.publish(scope, policy, payload)
	}
	var total int64
	for _, key := range []string{f.scopeKey(scope, "order"), f.scopeKey(scope, "deadlines"), f.scopeKey(scope, "data"), f.scopeKey(scope, "info"), f.index("audit")} {
		usage, err := driverOf(f.client).MemoryUsage(ctx, key, 0).Result()
		websocketOK(t, err)
		total += usage
	}
	estimate := int64(policy.Bytes) + 512*int64(policy.Messages) + 1024 // clusterScopeBytes, the formula the budget validation uses
	t.Logf("a full scope uses %d bytes of Redis memory; the estimate is %d", total, estimate)
	if total > estimate {
		t.Fatalf("the scope estimate under-counts: %d > %d", total, estimate)
	}
}

func TestRedisWebSocketCostDoesNotGrowWithTheReplayCount(t *testing.T) {
	if os.Getenv("FOUNDRY_TEST_REDIS_COMMANDSTATS") != "1" {
		t.Skip("set FOUNDRY_TEST_REDIS_COMMANDSTATS=1 on a quiet server: commandstats are server-wide")
	}
	f := newHistoryFixture(t, true)
	cost := func(run func()) int64 {
		before := commandCalls(t, driverOf(f.client))
		run()
		after := commandCalls(t, driverOf(f.client))
		var delta int64
		for name, calls := range after {
			if name != "info" {
				delta += calls - before[name]
			}
		}
		return delta
	}
	measure := func(channel string, messages, preload int) (int64, int64) {
		scope := ws.Scope{Channel: ws.ChannelID(channel), Room: "1", HasRoom: true}
		policy := ws.ReplayConfig{Messages: messages, Bytes: 1 << 20, TTL: time.Minute / 2}
		first, _, _ := f.publish(scope, policy, `{"n":1}`)
		for range preload - 1 {
			f.publish(scope, policy, `{"n":1}`)
		}
		appendCost := cost(func() { f.publish(scope, policy, `{"n":1}`) })
		resumeCost := cost(func() { f.read(scope, policy, 0, first) })
		return appendCost, resumeCost
	}
	smallAppend, smallResume := measure("small", 8, 5)
	largeAppend, largeResume := measure("large", 1024, 200)
	t.Logf("append %d vs %d commands, resume %d vs %d commands", smallAppend, largeAppend, smallResume, largeResume)
	if smallAppend != largeAppend || smallResume != largeResume {
		t.Fatal("the commands of a call depend on the replay count")
	}
}

func TestRedisWebSocketRecordsTheServerFactsTheDesignNeeds(t *testing.T) {
	f := newHistoryFixture(t, true)
	info, err := driverOf(f.client).Info(t.Context(), "server", "memory", "stats").Result()
	websocketOK(t, err)
	var major int
	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "redis_version:"):
			_, err := fmt.Sscanf(line, "redis_version:%d.", &major)
			websocketOK(t, err)
			t.Log(line)
		case strings.HasPrefix(line, "number_of_cached_scripts:"), strings.HasPrefix(line, "used_memory_scripts:"), strings.HasPrefix(line, "used_memory_scripts_eval:"), strings.HasPrefix(line, "evicted_scripts:"):
			t.Log(line)
		}
	}
	if major < 7 {
		t.Fatal("history namespaces need Redis 7 (redis.acl_check_cmd)")
	}
}

// recordingRedis observes commands and their outcomes without answering them.
type recordingRedis struct {
	mu   sync.Mutex
	seen []observedCommand
}
type observedCommand struct {
	name string
	err  error
}

func (h *recordingRedis) DialHook(next driver.DialHook) driver.DialHook { return next }
func (h *recordingRedis) ProcessPipelineHook(next driver.ProcessPipelineHook) driver.ProcessPipelineHook {
	return next
}
func (h *recordingRedis) ProcessHook(next driver.ProcessHook) driver.ProcessHook {
	return func(ctx context.Context, command driver.Cmder) error {
		err := next(ctx, command)
		h.mu.Lock()
		h.seen = append(h.seen, observedCommand{command.Name(), err})
		h.mu.Unlock()
		return err
	}
}
func (h *recordingRedis) names() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.seen))
	for i, command := range h.seen {
		out[i] = command.name
	}
	return out
}
func (h *recordingRedis) reset() {
	h.mu.Lock()
	h.seen = nil
	h.mu.Unlock()
}
func (h *recordingRedis) noscripts() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	count := 0
	for _, command := range h.seen {
		if command.name == "evalsha" && scriptMissing(command.err) {
			count++
		}
	}
	return count
}
func count(names []string, name string) int {
	n := 0
	for _, candidate := range names {
		if candidate == name {
			n++
		}
	}
	return n
}

// variantBackend is a second backend on the fixture's client whose program has a
// digest that no server has seen.
func (f *historyFixture) variantBackend(history bool) *WebSocketBackend {
	f.t.Helper()
	backend, err := NewWebSocketBackend(f.client)
	websocketOK(f.t, err)
	installVariant(backend, f.key.String(), history, "case-"+rand.Text())
	return backend
}

func TestRedisWebSocketLoadRotatesTheEpochOncePerNewText(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	one, first, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
	two, _, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
	if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), two) {
		t.Fatalf("before the rotation: %+v", got)
	}
	recorder := &recordingRedis{}
	driverOf(f.client).AddHook(recorder)
	other := f.variantBackend(true)
	// (b) The first call of a backend whose digest is new meets NOSCRIPT and
	// loads through the transaction, which removes the epoch hash.
	websocketOK(t, other.WebSocketCheck(ctx, f.key))
	if names := recorder.names(); !slices.Equal(names, []string{"evalsha", "multi", "del", "eval", "exec"}) || recorder.noscripts() != 1 {
		t.Fatalf("a new text is loaded by one transaction after one NOSCRIPT: %v", names)
	}
	if driverOf(f.client).Exists(ctx, f.name("epoch")).Val() != 0 {
		t.Fatal("the load did not rotate the epoch")
	}
	if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeNotRetained {
		t.Fatalf("after the rotation the old position must resync: %+v", got)
	}
	_, third, _ := f.publish(room1, historyPolicy3, `{"n":3}`)
	if third.Epoch == first.Epoch {
		t.Fatal("the next append carries the old epoch")
	}
	// (c) Neither the second call of the new text nor any call of the old one rotates.
	recorder.reset()
	four, fourth := func() (ws.MessageID, ws.PublishResult) {
		request := publishRequest(t, f.key, room1)
		request.Policy = historyPolicy3
		result, err := other.WebSocketPublish(ctx, f.key, request)
		websocketOK(t, err)
		return request.MessageID, result
	}()
	five, _, _ := f.publish(room1, historyPolicy3, `{"n":5}`)
	if got := f.read(room1, historyPolicy3, 0, four); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), five) || f.epoch() != third.Epoch || fourth.Epoch != third.Epoch {
		t.Fatalf("a cached text must not rotate: %+v", got)
	}
	if names := recorder.names(); count(names, "multi")+count(names, "del")+count(names, "exec") != 0 || recorder.noscripts() != 0 {
		t.Fatalf("calls of cached texts sent a load: %v", names)
	}
}

func TestRedisWebSocketNamespacesAndGatesNeverShareACachedText(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	// A second namespace on the same server.
	second := newHistoryFixture(t, true)
	_, firstEpoch, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
	second.publish(room1, historyPolicy3, `{"n":1}`)
	recorder := &recordingRedis{}
	driverOf(second.client).AddHook(recorder)
	// The second namespace's first call of a new text gets its own NOSCRIPT and
	// rotates only its own epoch.
	websocketOK(t, second.variantBackend(true).WebSocketCheck(ctx, second.key))
	if recorder.noscripts() != 1 || driverOf(second.client).Exists(ctx, second.name("epoch")).Val() != 0 || second.epoch() != "" {
		t.Fatalf("the second namespace's load did not rotate it: %v", recorder.names())
	}
	if f.epoch() != firstEpoch.Epoch {
		t.Fatal("another namespace's load removed this namespace's epoch")
	}
	// The gate: a gate-off text of the same base may be cached without letting a
	// gate-on text skip its NOSCRIPT.
	recorder = &recordingRedis{}
	driverOf(f.client).AddHook(recorder)
	if err := f.variantBackend(false).WebSocketCheck(ctx, f.keyWithGate(false)); err == nil {
		t.Fatal("a gate-off program must refuse layout-2 metadata")
	}
	if names := recorder.names(); !slices.Equal(names, []string{"evalsha", "eval"}) {
		t.Fatalf("a gate-off text is loaded by a plain EVAL: %v", names)
	}
	if f.epoch() != firstEpoch.Epoch {
		t.Fatal("a gate-off call touched the epoch")
	}
	recorder.reset()
	websocketOK(t, f.variantBackend(true).WebSocketCheck(ctx, f.key))
	if recorder.noscripts() != 1 {
		t.Fatalf("a cached gate-off text let the gate-on text skip NOSCRIPT: %v", recorder.names())
	}
}

func (f *historyFixture) keyWithGate(history bool) ws.ClusterKey {
	key, err := ws.NewClusterKey(f.key.Namespace(), f.key.Policy(), f.key.Limits(), history)
	websocketOK(f.t, err)
	return key
}

// restrictedUser is a client of a fresh ACL user created and removed through the
// fixture's connection.
type restrictedUser struct {
	name     string
	admin    *driver.Client
	client   *Client
	backend  *WebSocketBackend
	recorder *recordingRedis
}

// restricted creates a user holding the deploy tooling's command list minus the
// dropped commands, the fixture's key prefix and, optionally, the namespace's
// pub/sub prefix.
func (f *historyFixture) restricted(drop []string, channels bool) *restrictedUser {
	t := f.t
	t.Helper()
	admin := driver.NewClient(driverOptions(f.config))
	t.Cleanup(func() { _ = admin.Close() })
	name, password := "foundry-ws-"+rand.Text(), rand.Text()
	rules := []string{"reset", "on", ">" + password, "resetkeys", "resetchannels", "-@all", "~" + f.prefix + "*"}
	if channels {
		rules = append(rules, "&foundry:pubsub:v1:"+f.namespace+":*")
	}
	for command := range deployRedisCommands(t) {
		if !slices.Contains(drop, command) {
			rules = append(rules, "+"+command)
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = admin.ACLDelUser(ctx, name).Err()
	})
	if err := admin.ACLSetUser(t.Context(), name, rules...).Err(); err != nil {
		if strings.Contains(err.Error(), "NOPERM") {
			t.Skip("the test connection may not manage ACL users")
		}
		t.Fatal(err)
	}
	config := f.config
	config.User, config.Password = name, secret.New(password)
	client, err := Open(t.Context(), config)
	websocketOK(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Close(ctx)
	})
	backend, err := NewWebSocketBackend(client)
	websocketOK(t, err)
	recorder := &recordingRedis{}
	driverOf(client).AddHook(recorder)
	return &restrictedUser{name: name, admin: admin, client: client, backend: backend, recorder: recorder}
}

func TestRedisWebSocketRefusedLoadCachesNothingAndRotatesNothing(t *testing.T) {
	for _, denied := range []string{"del", "multi", "eval"} {
		t.Run("a user without "+denied, func(t *testing.T) {
			f := newHistoryFixture(t, true)
			ctx := t.Context()
			one, baseline, _ := f.publish(room1, historyPolicy3, `{"n":1}`)
			two, _, _ := f.publish(room1, historyPolicy3, `{"n":2}`)
			user := f.restricted([]string{denied}, true)
			installVariant(user.backend, f.key.String(), true, "refused-"+rand.Text())
			request := publishRequestWith(t, f.key, room1, `{"n":3}`)
			request.Policy = historyPolicy3
			_, err := user.backend.WebSocketPublish(ctx, f.key, request)
			if err == nil || !ws.NotPublished(err) || !errors.Is(err, fault.Conflict) {
				t.Fatalf("a refused load is a definite refusal: %v", err)
			}
			want := map[string][]string{
				"multi": {"evalsha", "multi"},
				"del":   {"evalsha", "multi", "del", "discard"},
				"eval":  {"evalsha", "multi", "del", "eval", "discard"},
			}[denied]
			if names := user.recorder.names(); !slices.Equal(names, want) {
				t.Fatalf("sent %v, want %v", names, want)
			}
			if f.epoch() != baseline.Epoch {
				t.Fatal("a refused load rotated the epoch")
			}
			if got := f.read(room1, historyPolicy3, 0, one); got.Verdict != ws.ResumeAccepted || !sameIDs(ids(got.Entries), two) {
				t.Fatalf("a refused load changed what resumes: %+v", got)
			}
			// No desynchronised connection went back to the pool.
			websocketOK(t, user.client.Ping(ctx))
			// Granting the command again: the same text still meets NOSCRIPT (the
			// refused load cached nothing), loads, and rotates exactly once.
			websocketOK(t, user.admin.ACLSetUser(ctx, user.name, "+"+denied).Err())
			user.recorder.reset()
			websocketOK(t, user.backend.WebSocketCheck(ctx, f.key))
			if user.recorder.noscripts() != 1 || driverOf(f.client).Exists(ctx, f.name("epoch")).Val() != 0 {
				t.Fatalf("the granted load did not meet NOSCRIPT and rotate: %v", user.recorder.names())
			}
			user.recorder.reset()
			websocketOK(t, user.backend.WebSocketCheck(ctx, f.key))
			if names := user.recorder.names(); !slices.Equal(names, []string{"evalsha"}) {
				t.Fatalf("the second call must not load again: %v", names)
			}
		})
	}
}

func TestRedisWebSocketDeniedPublishRefusesCheckAndAppendBeforeAnyWrite(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	user := f.restricted(nil, false) // no channel grant: PUBLISH on the topic is denied
	err := user.backend.WebSocketCheck(ctx, f.key)
	if err == nil || !errors.Is(err, fault.Conflict) {
		t.Fatalf("a Redis user that cannot publish the topic fails the check: %v", err)
	}
	request := publishRequest(t, f.key, room1)
	request.Policy = historyPolicy3
	if _, err := user.backend.WebSocketPublish(ctx, f.key, request); err == nil || !ws.NotPublished(err) {
		t.Fatalf("a denied PUBLISH is a definite refusal: %v", err)
	}
	if snapshot := f.snapshot(); len(snapshot) != 0 {
		t.Fatalf("a denied PUBLISH wrote: %v", snapshot)
	}
}

// Redis answers a command that a script may not run with another code than a refused command.
func TestRedisWebSocketNamesAMissingPermission(t *testing.T) {
	for _, denied := range []string{"zadd", "evalsha"} {
		t.Run(denied, func(t *testing.T) {
			f := newHistoryFixture(t, false)
			user := f.restricted([]string{denied}, true)
			err := user.backend.WebSocketOpen(t.Context(), f.key, websocketID[ws.Instance](t), websocketID[ws.Connection](t))
			if !errors.Is(err, fault.Internal) || err.Error() != "internal: the Redis user lacks a permission" {
				t.Fatal(err)
			}
		})
	}
}

func TestRedisWebSocketMetadataCreatingCallWithoutDelIsARefusalBeforeAnyWrite(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	user := f.restricted([]string{"del"}, true)
	// The text is cached by the server before the user calls it (SCRIPT LOAD writes no key), so the user's
	// EVALSHA runs the script without a load that its missing DEL would refuse earlier.
	program := installVariant(user.backend, f.key.String(), true, "no-del-"+rand.Text())
	websocketOK(t, driverOf(f.client).ScriptLoad(ctx, program.source).Err())
	request := publishRequestWith(t, f.key, room1, `{"n":1}`)
	request.Policy = historyPolicy3
	_, err := user.backend.WebSocketPublish(ctx, f.key, request)
	if err == nil || !ws.NotPublished(err) || !errors.Is(err, fault.Conflict) {
		t.Fatalf("the permission refusal is a definite refusal, not a script error: %v", err)
	}
	if names := user.recorder.names(); !slices.Equal(names, []string{"evalsha"}) {
		t.Fatalf("sent %v, want the cached script alone", names)
	}
	if snapshot := f.snapshot(); len(snapshot) != 0 {
		t.Fatalf("the refused call wrote: %v", snapshot)
	}
	websocketOK(t, user.admin.ACLSetUser(ctx, user.name, "+del").Err())
	retry := publishRequestWith(t, f.key, room1, `{"n":2}`)
	retry.Policy = historyPolicy3
	if _, err := user.backend.WebSocketPublish(ctx, f.key, retry); err != nil {
		t.Fatalf("the next permitted call must work: %v", err)
	}
	if driverOf(f.client).Exists(ctx, f.name("metadata")).Val() != 1 {
		t.Fatal("the permitted call did not create the metadata")
	}
}

func TestRedisWebSocketNamespaceWithoutHistoryRunsTodaysScriptWithTheCurrentGrants(t *testing.T) {
	f := newHistoryFixture(t, false)
	ctx := t.Context()
	bounds, err := websocketBounds(f.key.Limits())
	websocketOK(t, err)
	// Metadata exactly as the previous release wrote it: four fields.
	websocketOK(t, driverOf(f.client).HSet(ctx, f.name("metadata"), "policy", f.key.Policy(), "limits", string(bounds), "time", strconv.FormatInt(time.Now().UnixMilli(), 10), "revision", "0").Err())
	websocketOK(t, driverOf(f.client).PExpire(ctx, f.name("metadata"), time.Minute).Err())
	user := f.restricted(nil, true)
	instance, connection := websocketID[ws.Instance](t), websocketID[ws.Connection](t)
	websocketOK(t, user.backend.WebSocketCheck(ctx, f.key))
	f.track(f.name("connection:" + connection.String()))
	websocketOK(t, user.backend.WebSocketOpen(ctx, f.key, instance, connection))
	_, err = user.backend.WebSocketJoin(ctx, f.key, instance, connection, ws.ClusterMembership{Scope: room1})
	websocketOK(t, err)
	websocketOK(t, user.backend.WebSocketTouch(ctx, f.key, instance, connection))
	_, err = user.backend.WebSocketMembers(ctx, f.key, room1)
	websocketOK(t, err)
	websocketOK(t, user.backend.WebSocketClose(ctx, f.key, instance, connection))
	if driverOf(f.client).HLen(ctx, f.name("metadata")).Val() != 4 || driverOf(f.client).HExists(ctx, f.name("metadata"), "layout").Val() {
		t.Fatal("the metadata of a namespace without history changed shape")
	}
	for key := range f.snapshot() {
		for _, forbidden := range []string{":epoch", ":scope:", ":scopes:"} {
			if strings.Contains(key, forbidden) {
				t.Fatalf("a namespace without history created %s", key)
			}
		}
	}
	names := user.recorder.names()
	if count(names, "multi")+count(names, "del")+count(names, "exec") != 0 || count(names, "eval") > 1 {
		t.Fatalf("the gate-off load is a plain EVAL; sent %v", names)
	}
}

func commandCalls(t *testing.T, raw *driver.Client) map[string]int64 {
	t.Helper()
	info, err := raw.Info(t.Context(), "commandstats").Result()
	websocketOK(t, err)
	out := map[string]int64{}
	for _, line := range strings.Split(info, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "cmdstat_")
		if !ok {
			continue
		}
		name, fields, _ := strings.Cut(rest, ":")
		for _, field := range strings.Split(fields, ",") {
			if value, ok := strings.CutPrefix(field, "calls="); ok {
				n, err := strconv.ParseInt(value, 10, 64)
				websocketOK(t, err)
				out[name] = n
			}
		}
	}
	return out
}

func TestRedisWebSocketRefusedLoadWithARefusedDiscardNeverLeavesAConnectionInsideMulti(t *testing.T) {
	f := newHistoryFixture(t, true)
	ctx := t.Context()
	user := f.restricted([]string{"del", "discard"}, true)
	installVariant(user.backend, f.key.String(), true, "no-discard-"+rand.Text())
	request := publishRequest(t, f.key, room1)
	request.Policy = historyPolicy3
	_, err := user.backend.WebSocketPublish(ctx, f.key, request)
	if err == nil || !ws.NotPublished(err) || !errors.Is(err, fault.Conflict) {
		t.Fatalf("a refused load is a definite refusal: %v", err)
	}
	if names := user.recorder.names(); !slices.Equal(names, []string{"evalsha", "multi", "del", "discard", "ping"}) {
		t.Fatalf("sent %v: after a refused DISCARD the adapter ends the connection with a PING on an expired deadline", names)
	}
	for i := 0; i <= int(f.config.MaxConnections); i++ {
		if reply, err := driverOf(user.client).Ping(ctx).Result(); err != nil || reply != "PONG" {
			t.Fatalf("call %d on the same client answered %q, %v", i, reply, err)
		}
	}
}
