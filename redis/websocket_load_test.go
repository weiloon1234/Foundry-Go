package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	driver "github.com/redis/go-redis/v9"
	"github.com/weiloon1234/Foundry-Go/fault"
	ws "github.com/weiloon1234/Foundry-Go/websocket"
)

// scriptedRedis is a client hook that answers every command from a script and
// reaches no server: it records the commands in the order they were sent, with
// their arguments, so a test can assert exactly what the adapter sent.
type scriptedRedis struct {
	mu       sync.Mutex
	commands []string
	calls    [][]any
	reply    func(name string, calls int) (any, error)
}

func (h *scriptedRedis) DialHook(next driver.DialHook) driver.DialHook { return next }
func (h *scriptedRedis) ProcessPipelineHook(next driver.ProcessPipelineHook) driver.ProcessPipelineHook {
	return next
}
func (h *scriptedRedis) ProcessHook(driver.ProcessHook) driver.ProcessHook {
	return func(_ context.Context, command driver.Cmder) error {
		args := command.Args()
		name := strings.ToLower(fmt.Sprint(args[0]))
		h.mu.Lock()
		h.commands = append(h.commands, name)
		h.calls = append(h.calls, slices.Clone(args))
		calls := len(h.commands)
		h.mu.Unlock()
		value, err := h.reply(name, calls)
		if err != nil {
			return err
		}
		command.(*driver.Cmd).SetVal(value)
		return nil
	}
}

// scriptedBackend builds a WebSocketBackend whose client is the hook above.
func scriptedBackend(t *testing.T, reply func(name string, calls int) (any, error)) (*WebSocketBackend, *scriptedRedis) {
	t.Helper()
	config := DefaultConfig()
	config.Host, config.TLS = "localhost", DisableTLS
	client, err := Prepare(config)
	if err != nil {
		t.Fatal(err)
	}
	client.raw = driver.NewClient(driverOptions(config))
	hook := &scriptedRedis{reply: reply}
	driverOf(client).AddHook(hook)
	client.ready.Store(true)
	t.Cleanup(func() { _ = client.Close(context.Background()) })
	backend, err := NewWebSocketBackend(client)
	if err != nil {
		t.Fatal(err)
	}
	return backend, hook
}

const scriptedEpoch = "0123456789abcdef0123456789abcdef"

var (
	scriptedPublishReply = `{"epoch":"` + scriptedEpoch + `","rev":5,"prev_rev":4,"evicted":0,"repaired":true}`
	noscript             = scriptReplyError("NOSCRIPT No matching script. Please use EVAL.")
	refused              = scriptReplyError("NOPERM this user has no permissions to run the command")
	transport            = fmt.Errorf("connection reset: %w", io.ErrUnexpectedEOF)
)

// loadScript answers a load sequence: each field overrides the default answer
// of its command. A nil override keeps the default.
type loadScript struct {
	evalsha, multi, del, eval, exec func() (any, error)
}

func (s loadScript) reply(name string, _ int) (any, error) {
	pick := func(custom func() (any, error), fallback any) (any, error) {
		if custom != nil {
			return custom()
		}
		return fallback, nil
	}
	switch name {
	case "evalsha":
		return pick(s.evalsha, nil)
	case "multi":
		return pick(s.multi, "OK")
	case "del", "eval":
		custom := s.del
		if name == "eval" {
			custom = s.eval
		}
		return pick(custom, "QUEUED")
	case "exec":
		return pick(s.exec, []any{int64(1), []any{int64(0), scriptedPublishReply}})
	case "discard":
		return "OK", nil
	}
	return nil, fmt.Errorf("unexpected command %s", name)
}

func answer(value any) func() (any, error)  { return func() (any, error) { return value, nil } }
func failure(err error) func() (any, error) { return func() (any, error) { return nil, err } }

// publishRequest builds a valid history publication for the scope.
func publishRequest(t *testing.T, key ws.ClusterKey, scope ws.Scope) ws.PublishRequest {
	t.Helper()
	return publishRequestWith(t, key, scope, `{"n":1}`)
}

// publishRequestWith builds a valid history publication with the given payload.
func publishRequestWith(t *testing.T, key ws.ClusterKey, scope ws.Scope, payload string) ws.PublishRequest {
	t.Helper()
	id := websocketID[ws.Publication](t)
	var room *string
	if scope.HasRoom {
		room = &scope.Room
	}
	frame, err := json.Marshal(ws.Response{Version: ws.ProtocolVersion, Type: ws.EventResponse, Channel: scope.Channel, Room: room, Event: "updated", MessageID: id, Payload: json.RawMessage(payload)})
	if err != nil {
		t.Fatal(err)
	}
	head := `{"v":1,"policy":"` + key.Policy() + `","instance":"i","kind":"publication","frame":"AAAA"`
	return ws.PublishRequest{
		Scope: scope, Policy: ws.ReplayConfig{Messages: 4, Bytes: 4096, TTL: time.Second}, MessageID: id, Frame: frame, MaxScopes: 7,
		Envelope: ws.EnvelopeTemplate{Head: head, Tail: `,"epoch":"%s","rev":%s,"prev_rev":%s}`},
	}
}

var ordersScope = ws.Scope{Channel: "orders"}

func TestEveryOutcomeOfTheScriptLoadTransaction(t *testing.T) {
	const (
		definite = "a definite refusal: nothing ran"
		unknown  = "an unknown outcome"
		success  = "the script's reply"
	)
	script := []string{"evalsha", "multi", "del", "eval", "exec"}
	tests := []struct {
		name     string
		script   loadScript
		commands []string
		outcome  string
	}{
		{"MULTI refused", loadScript{evalsha: failure(noscript), multi: failure(refused)}, []string{"evalsha", "multi"}, definite},
		{"DEL refused at queue time", loadScript{evalsha: failure(noscript), del: failure(refused)}, []string{"evalsha", "multi", "del", "discard"}, definite},
		{"EVAL refused at queue time", loadScript{evalsha: failure(noscript), eval: failure(refused)}, []string{"evalsha", "multi", "del", "eval", "discard"}, definite},
		{"EXEC answers EXECABORT", loadScript{evalsha: failure(noscript), exec: failure(scriptReplyError("EXECABORT Transaction discarded because of previous errors."))}, script, definite},
		{"EXEC answers nil", loadScript{evalsha: failure(noscript), exec: failure(driver.Nil)}, script, definite},
		{"EXEC executed", loadScript{evalsha: failure(noscript)}, script, success},
		{"EXEC executed, the script's reply is an error element", loadScript{evalsha: failure(noscript), exec: answer([]any{int64(1), scriptReplyError("OOM command not allowed when used memory > 'maxmemory'.")})}, script, unknown},
		{"EXEC executed, the DEL's element is an error element", loadScript{evalsha: failure(noscript), exec: answer([]any{scriptReplyError("NOPERM no permissions to run the 'del' command"), []any{int64(0), scriptedPublishReply}})}, script, unknown},
		{"EXEC executed with an unexpected shape", loadScript{evalsha: failure(noscript), exec: answer([]any{int64(1)})}, script, unknown},
		{"transport error answering MULTI", loadScript{evalsha: failure(noscript), multi: failure(transport)}, []string{"evalsha", "multi"}, unknown},
		{"transport error before EXEC is written", loadScript{evalsha: failure(noscript), del: failure(transport)}, []string{"evalsha", "multi", "del"}, unknown},
		{"EVAL transport error before EXEC is written", loadScript{evalsha: failure(noscript), eval: failure(transport)}, []string{"evalsha", "multi", "del", "eval"}, unknown},
		{"EXEC written and its reply lost", loadScript{evalsha: failure(noscript), exec: failure(transport)}, script, unknown},
		{"a cached text is the answer", loadScript{evalsha: answer([]any{int64(0), scriptedPublishReply})}, []string{"evalsha"}, success},
		{"a script error is final, no load", loadScript{evalsha: failure(scriptReplyError("ERR user_script:1: Script attempted to access a non existing key"))}, []string{"evalsha"}, unknown},
		{"READONLY is final, no load", loadScript{evalsha: failure(scriptReplyError("READONLY You can't write against a read only replica."))}, []string{"evalsha"}, unknown},
		{"a timeout is final, no load", loadScript{evalsha: failure(context.DeadlineExceeded)}, []string{"evalsha"}, unknown},
		{"MISCONF is final, no load", loadScript{evalsha: failure(scriptReplyError("MISCONF Redis is configured to save RDB snapshots"))}, []string{"evalsha"}, unknown},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			backend, hook := scriptedBackend(t, test.script.reply)
			key := programKey(t, true)
			result, err := backend.WebSocketPublish(t.Context(), key, publishRequest(t, key, ordersScope))
			if !slices.Equal(hook.commands, test.commands) {
				t.Fatalf("sent %v, want %v", hook.commands, test.commands)
			}
			switch test.outcome {
			case success:
				if err != nil || result.Epoch != scriptedEpoch || result.Revision != 5 || result.PrevRevision != 4 || !result.Repaired {
					t.Fatalf("the script's reply did not come back: %+v %v", result, err)
				}
			case definite:
				if err == nil || !ws.NotPublished(err) || !errors.Is(err, fault.Conflict) {
					t.Fatalf("not a definite refusal: %v", err)
				}
			case unknown:
				if err == nil || ws.NotPublished(err) {
					t.Fatalf("an unknown outcome was reported as not published or as success: %v", err)
				}
			}
		})
	}
}

func TestLoadRefusalIsNotMarkedNotPublishedForAnOperationThatAppendsNothing(t *testing.T) {
	backend, hook := scriptedBackend(t, loadScript{evalsha: failure(noscript), multi: failure(refused)}.reply)
	err := backend.WebSocketCheck(t.Context(), programKey(t, true))
	if err == nil || !errors.Is(err, fault.Conflict) || ws.NotPublished(err) {
		t.Fatalf("a refused load of a check is a plain refusal: %v", err)
	}
	if !slices.Equal(hook.commands, []string{"evalsha", "multi"}) {
		t.Fatal(hook.commands)
	}
}

func TestTheLoadingEvalCarriesTheArgumentsOfTheEvalshaAndItsDigestMatches(t *testing.T) {
	backend, hook := scriptedBackend(t, loadScript{evalsha: failure(noscript)}.reply)
	key := programKey(t, true)
	if _, err := backend.WebSocketPublish(t.Context(), key, publishRequest(t, key, ordersScope)); err != nil {
		t.Fatal(err)
	}
	sha, eval := hook.calls[0], hook.calls[3]
	if sha[0] != "evalsha" || eval[0] != "eval" || !slices.Equal(sha[2:], eval[2:]) {
		t.Fatalf("the load must resend the same keys and arguments: %v vs %v", sha[2:], eval[2:])
	}
	source := eval[1].(string)
	if sha[1] != scriptDigest(source) || sha[1] != backend.program(key.String(), true).digest {
		t.Fatal("the digest EVALSHA asks for is not the digest of the text EVAL loads")
	}
	if !strings.HasPrefix(source, "-- foundry websocket namespace "+key.String()+" history=1\n") {
		t.Fatal("the loaded text lacks its header")
	}
	if hook.calls[1][0] != "multi" || hook.calls[2][0] != "del" || hook.calls[2][1] != key.String()+":epoch" {
		t.Fatalf("the rotation is not the DEL of the namespace's epoch: %v", hook.calls[2])
	}
}

func TestANamespaceWithoutHistoryLoadsByAPlainEvalThatRotatesNothing(t *testing.T) {
	backend, hook := scriptedBackend(t, loadScript{evalsha: failure(noscript), eval: answer([]any{int64(0)})}.reply)
	key := programKey(t, false)
	if err := backend.WebSocketCheck(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(hook.commands, []string{"evalsha", "eval"}) {
		t.Fatalf("the gate-off load is a plain EVAL: %v", hook.commands)
	}
	if got := hook.calls[1][1].(string); !strings.HasPrefix(got, "-- foundry websocket namespace "+key.String()+" history=0\n") || len(hook.calls[1]) != 3+2+6 {
		t.Fatalf("the check of a namespace without history sends the gate and the topic: %v", hook.calls[1][2:])
	}
}

func TestPublishArgumentsAreSentInTheDocumentedOrder(t *testing.T) {
	backend, hook := scriptedBackend(t, loadScript{evalsha: answer([]any{int64(0), scriptedPublishReply})}.reply)
	key := programKey(t, true)
	request := publishRequest(t, key, ws.Scope{Channel: "orders", Room: "7", HasRoom: true})
	if _, err := backend.WebSocketPublish(t.Context(), key, request); err != nil {
		t.Fatal(err)
	}
	call := hook.calls[0]
	if call[2] != 2 || call[3] != key.String()+":metadata" || call[4] != key.String()+":connections" {
		t.Fatalf("keys: %v", call[2:5])
	}
	args := call[5:]
	if len(args) != 10 || args[0] != key.String() || args[1] != key.Policy() || args[4] != "1" || args[5] != key.Topic().String() || args[7] != request.Envelope.Head || args[8] != request.Envelope.Tail || args[9] != "7" {
		t.Fatalf("arguments: %v", args)
	}
	candidate, _ := args[6].(string)
	if len(candidate) != 32 || strings.Trim(candidate, "0123456789abcdef") != "" || strings.Trim(candidate, "0") == "" {
		t.Fatalf("candidate epoch %q", candidate)
	}
	var limits map[string]any
	var wire websocketRequest
	if err := json.Unmarshal([]byte(args[2].(string)), &limits); err != nil || limits["frame_bytes"] != float64(8192) || limits["retention"] != float64(2000) {
		t.Fatalf("limits: %v %v", args[2], err)
	}
	if err := json.Unmarshal([]byte(args[3].(string)), &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Op != "append" || wire.Scope != request.Scope.Hash() || !wire.HasRoom || wire.Channel != "orders" || wire.Message != request.MessageID.String() || wire.Frame != string(request.Frame) || wire.ReplayMessages != 4 || wire.ReplayBytes != 4096 || wire.ReplayTTL != 1000 {
		t.Fatalf("request: %+v", wire)
	}
	// Check carries the topic; every other operation only the gate.
	hook.calls = nil
	if err := backend.WebSocketCheck(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if args := hook.calls[0][5:]; len(args) != 6 || args[4] != "1" || args[5] != key.Topic().String() {
		t.Fatalf("check arguments: %v", args)
	}
}

func TestHistoryArgumentsCarryTheScopeTheWholeChannelScopeAndThePosition(t *testing.T) {
	reply := `{"epoch":"","verdict":0,"head":"","scope_rev":0,"whole_rev":0,"entries":[]}`
	backend, hook := scriptedBackend(t, loadScript{evalsha: answer([]any{int64(0), reply})}.reply)
	key := programKey(t, true)
	position := websocketID[ws.Publication](t)
	scope := ws.Scope{Channel: "orders", Room: "7", HasRoom: true}
	result, err := backend.WebSocketHistory(t.Context(), key, ws.HistoryRequest{Scope: scope, Policy: ws.ReplayConfig{Messages: 4, Bytes: 4096, TTL: time.Second}, Resume: position})
	if err == nil {
		t.Fatalf("a resume answered with verdict 0 was accepted: %+v", result)
	}
	var wire websocketRequest
	args := hook.calls[0][5:]
	if len(args) != 5 || args[4] != "1" {
		t.Fatalf("a history call sends the gate and no publish arguments: %v", args)
	}
	if err := json.Unmarshal([]byte(args[3].(string)), &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Op != "history" || wire.Scope != scope.Hash() || wire.WholeScope != (ws.Scope{Channel: "orders"}).Hash() || !wire.HasRoom || wire.Resume != position.String() || wire.Count != 0 {
		t.Fatalf("request: %+v", wire)
	}
}

func TestPublishRefusesBeforeAnyCommandWhenTheRequestCannotBeServed(t *testing.T) {
	key := programKey(t, true)
	valid := func(t *testing.T) ws.PublishRequest { return publishRequest(t, key, ordersScope) }
	tests := []struct {
		name   string
		key    ws.ClusterKey
		change func(*ws.PublishRequest)
	}{
		{"a namespace without history", programKey(t, false), func(*ws.PublishRequest) {}},
		{"a frame over the replay bytes", key, func(r *ws.PublishRequest) { r.Policy.Bytes = len(r.Frame) - 1 }},
		{"a retention over the cluster's", key, func(r *ws.PublishRequest) { r.Policy.TTL = time.Hour }},
		{"no replay policy", key, func(r *ws.PublishRequest) { r.Policy = ws.ReplayConfig{} }},
		{"a frame of another message", key, func(r *ws.PublishRequest) { r.MessageID = websocketID[ws.Publication](t) }},
		{"a scope of another channel", key, func(r *ws.PublishRequest) { r.Scope = ws.Scope{Channel: "other"} }},
		{"a scope cap of zero", key, func(r *ws.PublishRequest) { r.MaxScopes = 0 }},
		{"a template without three verbs", key, func(r *ws.PublishRequest) { r.Envelope.Tail = `,"epoch":"%s","rev":%s}` }},
		{"a template with another verb", key, func(r *ws.PublishRequest) { r.Envelope.Tail = `,"epoch":"%s","rev":%s,"prev_rev":%d}` }},
		{"an envelope that cannot be published", key, func(r *ws.PublishRequest) { r.Envelope.Head = "{" + strings.Repeat("x", 2<<20) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			backend, hook := scriptedBackend(t, loadScript{}.reply)
			request := valid(t)
			test.change(&request)
			if _, err := backend.WebSocketPublish(t.Context(), test.key, request); err == nil || !ws.NotPublished(err) {
				t.Fatalf("not refused as not published: %v", err)
			}
			if len(hook.commands) != 0 {
				t.Fatalf("a refused request sent %v", hook.commands)
			}
		})
	}
}

func TestEveryRefusingStatusIsMappedAndAppendWrapsThemAsNotPublished(t *testing.T) {
	for _, test := range []struct {
		status int64
		is     error
	}{{-1, fault.Invalid}, {-2, ws.PolicyConflict}, {-5, fault.Conflict}, {-7, fault.Conflict}, {-8, fault.Conflict}, {-9, ws.PolicyConflict}} {
		err := websocketStatus(test.status)
		if !errors.Is(err, test.is) {
			t.Fatalf("status %d is %v", test.status, err)
		}
		if wrapped := refusal("append", err); !ws.NotPublished(wrapped) || !errors.Is(wrapped, test.is) {
			t.Fatalf("status %d lost its identity or its not-published mark when append wrapped it", test.status)
		}
		if ws.NotPublished(refusal("history", err)) {
			t.Fatalf("status %d marked a read as not published", test.status)
		}
	}
	if err := websocketStatus(-9); !strings.Contains(err.Error(), "another layout") || !errors.Is(err, ws.PolicyConflict) {
		t.Fatalf("the layout refusal names itself and is a policy conflict: %v", err)
	}
	if err := websocketStatus(-2); strings.Contains(err.Error(), "layout") {
		t.Fatal("a policy conflict must not claim a layout")
	}
	if err := websocketStatus(-42); errors.Is(err, fault.Conflict) || !errors.Is(err, fault.Internal) {
		t.Fatalf("an unknown status is an internal fault: %v", err)
	}
}

func TestPublishRepliesAreCheckedAndAnUnclassifiedErrorReplyIsAnUnknownOutcome(t *testing.T) {
	for _, reply := range []string{
		`{"epoch":"` + strings.Repeat("0", 32) + `","rev":2,"prev_rev":1,"evicted":0,"repaired":false}`,
		`{"epoch":"` + scriptedEpoch + `","rev":0,"prev_rev":0,"evicted":0,"repaired":false}`,
		`{"epoch":"` + scriptedEpoch + `","rev":3,"prev_rev":3,"evicted":0,"repaired":false}`,
		`{"epoch":"` + scriptedEpoch + `","rev":3,"prev_rev":2,"evicted":2,"repaired":false}`,
		`{"epoch":"` + scriptedEpoch + `","rev":9007199254740992,"prev_rev":2,"evicted":0,"repaired":false}`,
	} {
		backend, _ := scriptedBackend(t, loadScript{evalsha: answer([]any{int64(0), reply})}.reply)
		key := programKey(t, true)
		if _, err := backend.WebSocketPublish(t.Context(), key, publishRequest(t, key, ordersScope)); err == nil || ws.NotPublished(err) {
			t.Fatalf("an invalid position was accepted or reported as not published: %s: %v", reply, err)
		}
	}
	// OOM and every other error reply of a started script are unknown outcomes.
	backend, _ := scriptedBackend(t, loadScript{evalsha: failure(scriptReplyError("OOM command not allowed when used memory > 'maxmemory'."))}.reply)
	key := programKey(t, true)
	if _, err := backend.WebSocketPublish(t.Context(), key, publishRequest(t, key, ordersScope)); err == nil || ws.NotPublished(err) {
		t.Fatalf("an OOM reply must be an unknown outcome: %v", err)
	}
}

func TestHistoryAnswersAreValidatedAgainstTheirRequest(t *testing.T) {
	key := programKey(t, true)
	policy := ws.ReplayConfig{Messages: 2, Bytes: 4096, TTL: time.Second}
	one, two := websocketID[ws.Publication](t), websocketID[ws.Publication](t)
	entry := func(id ws.MessageID, rev uint64) string {
		return fmt.Sprintf(`{"id":"%s","rev":%d,"frame":"{}"}`, id, rev)
	}
	reply := func(epoch string, verdict int, head ws.MessageID, scopeRev, wholeRev uint64, entries ...string) string {
		headText := ""
		if !head.IsZero() {
			headText = head.String()
		}
		return fmt.Sprintf(`{"epoch":"%s","verdict":%d,"head":"%s","scope_rev":%d,"whole_rev":%d,"entries":[%s]}`, epoch, verdict, headText, scopeRev, wholeRev, strings.Join(entries, ","))
	}
	scope := ws.Scope{Channel: "orders"}
	fresh, resume := ws.HistoryRequest{Scope: scope, Policy: policy, Count: 2}, ws.HistoryRequest{Scope: scope, Policy: policy, Resume: one}
	room := ws.HistoryRequest{Scope: ws.Scope{Channel: "orders", Room: "7", HasRoom: true}, Policy: policy, Count: 2}
	valid := []struct {
		request ws.HistoryRequest
		reply   string
	}{
		{fresh, reply("", 0, ws.MessageID{}, 0, 0)},
		{fresh, reply(scriptedEpoch, 0, ws.MessageID{}, 0, 0)},
		{fresh, reply(scriptedEpoch, 0, two, 5, 5, entry(one, 4), entry(two, 5))},
		{resume, reply(scriptedEpoch, 1, two, 5, 5, entry(two, 5))},
		{resume, reply(scriptedEpoch, 2, ws.MessageID{}, 0, 0)},
		{resume, reply(scriptedEpoch, 3, two, 5, 5)},
		{room, reply(scriptedEpoch, 0, one, 4, 9, entry(one, 4), entry(two, 9))},
		{room, reply(scriptedEpoch, 0, ws.MessageID{}, 0, 9, entry(two, 9))},
	}
	for i, test := range valid {
		var wire websocketReply
		if err := json.Unmarshal([]byte(test.reply), &wire); err != nil {
			t.Fatal(err)
		}
		if _, err := historyResult(key, test.request, wire); err != nil {
			t.Fatalf("valid answer %d refused: %v", i, err)
		}
	}
	invalid := []struct {
		name    string
		request ws.HistoryRequest
		reply   string
	}{
		{"epoch of zeros", fresh, reply(strings.Repeat("0", 32), 0, ws.MessageID{}, 0, 0)},
		{"uppercase epoch", fresh, reply(strings.ToUpper(scriptedEpoch), 0, ws.MessageID{}, 0, 0)},
		{"no epoch but a head", fresh, reply("", 0, two, 5, 5)},
		{"no epoch but an entry", fresh, reply("", 0, ws.MessageID{}, 0, 0, entry(one, 1))},
		{"verdict out of range", fresh, reply(scriptedEpoch, 4, ws.MessageID{}, 0, 0)},
		{"a fresh read with a resume verdict", fresh, reply(scriptedEpoch, 2, ws.MessageID{}, 0, 0)},
		{"a resume with a fresh verdict", resume, reply(scriptedEpoch, 0, ws.MessageID{}, 0, 0)},
		{"a head without its revision", fresh, reply(scriptedEpoch, 0, two, 0, 0)},
		{"a revision without its head", fresh, reply(scriptedEpoch, 0, ws.MessageID{}, 5, 5)},
		{"a revision beyond 2^53-1", fresh, reply(scriptedEpoch, 0, two, 1<<53, 1<<53)},
		{"more entries than the count", fresh, reply(scriptedEpoch, 0, two, 3, 3, entry(one, 1), entry(two, 2), entry(one, 3))},
		{"entries not ascending", fresh, reply(scriptedEpoch, 0, two, 5, 5, entry(one, 5), entry(two, 5))},
		{"a zero revision", fresh, reply(scriptedEpoch, 0, two, 5, 5, entry(one, 0))},
		{"an id that is not canonical", fresh, strings.Replace(reply(scriptedEpoch, 0, two, 5, 5, entry(one, 1)), one.String(), strings.ToUpper(one.String()), 1)},
		{"a head that is not the newest entry", fresh, reply(scriptedEpoch, 0, one, 5, 5, entry(one, 4), entry(two, 5))},
		{"a scope revision that is not the newest entry's", fresh, reply(scriptedEpoch, 0, two, 6, 6, entry(one, 4), entry(two, 5))},
		{"an accepted resume whose head is not the newest entry", resume, reply(scriptedEpoch, 1, one, 5, 5, entry(two, 5))},
		{"an accepted resume whose revision is not the newest entry's", resume, reply(scriptedEpoch, 1, two, 6, 6, entry(two, 5))},
		{"an entry newer than both scope revisions", room, reply(scriptedEpoch, 0, one, 4, 8, entry(one, 4), entry(two, 9))},
		{"an empty frame", fresh, reply(scriptedEpoch, 0, two, 5, 5, strings.Replace(entry(one, 1), `"{}"`, `""`, 1))},
	}
	for _, test := range invalid {
		var wire websocketReply
		if err := json.Unmarshal([]byte(test.reply), &wire); err != nil {
			t.Fatal(test.name, err)
		}
		if _, err := historyResult(key, test.request, wire); err == nil {
			t.Fatalf("%s: an invalid answer was accepted", test.name)
		}
	}
}
