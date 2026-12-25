package typescript

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weiloon1234/Foundry-Go/contract"
	"github.com/weiloon1234/Foundry-Go/contract/manifest"
	foundryhttp "github.com/weiloon1234/Foundry-Go/http"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

// realtimeScenarios drives the generated handle and followRealtime over an
// in-memory transport. It is appended to the generated module.
//
//go:embed testdata/realtime_runtime.ts
var realtimeScenarios string

// realtimeManifest declares "updates", a channel with history and an optional
// room, and "chat", a channel without history. The dedup and subscription bounds
// are 4 so the scenarios reach them with a handful of frames, rooms and handlers.
func realtimeManifest(t *testing.T) *manifest.Manifest {
	t.Helper()
	updates := websocket.Public[struct{}]("updates", websocket.DefineRooms(foundryhttp.StringPath[string]())).WithReplay(websocket.ReplayConfig{Messages: 8, Bytes: 8192, TTL: time.Minute})
	chat := websocket.Public[struct{}]("chat", websocket.DefineRooms(foundryhttp.StringPath[string]()))
	registry, err := websocket.NewRegistry(
		websocket.Register(updates, websocket.DefineOutgoing(updates, "updated", contract.StringJSON[string]()).Registration()),
		websocket.Register(chat, websocket.DefineOutgoing(chat, "said", contract.StringJSON[string]()).Registration()),
	)
	if err != nil {
		t.Fatal(err)
	}
	config := websocket.DefaultConfig()
	config.DeduplicationEntries, config.MaxSubscriptions = 4, 4
	description, err := websocket.DescribeClient(registry, config)
	if err != nil {
		t.Fatal(err)
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{Realtime: &description})
	if err != nil {
		t.Fatal(err)
	}
	return source
}

func renderedRealtime(t *testing.T, extra string) []byte {
	t.Helper()
	output, err := Render(realtimeManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	return append(output, []byte("\n"+extra)...)
}

// TestRealtimeHandleAndFollowerRunAgainstAFakeTransport runs the handle state
// machine (positions, sync generation, token, inbox, routing), followRealtime,
// shareRealtime and openRealtimeSocket under Node against a scripted transport
// and a fake WebSocket; no server, no sockets. Skipped, not
// failed, when FOUNDRY_TEST_NODE and FOUNDRY_TEST_TYPESCRIPT are unset.
func TestRealtimeHandleAndFollowerRunAgainstAFakeTransport(t *testing.T) {
	node, compiler := os.Getenv("FOUNDRY_TEST_NODE"), os.Getenv("FOUNDRY_TEST_TYPESCRIPT")
	if node == "" || compiler == "" {
		t.Skip("set FOUNDRY_TEST_NODE and FOUNDRY_TEST_TYPESCRIPT")
	}
	runReleaseTypeScriptFiles(t, node, compiler, map[string][]byte{"input.ts": renderedRealtime(t, realtimeScenarios)}, `await sdk.t_runScenarios();`)
}

// realtimeTypeCases are wrong calls of the generated client. Each sits on one
// line of the appended source, ends in "// @fail <name>" and must produce
// exactly the listed compiler error on that line and no other line may fail.
const realtimeTypeCases = `
type t_U = ReturnType<Realtime["channels"]["updates"]>;
type t_C = ReturnType<Realtime["channels"]["chat"]>;
declare const t_rt: Realtime;
declare const t_u: t_U;
declare const t_c: t_C;
declare const t_position: RealtimeResumePosition;
declare const t_signal: AbortSignal;
declare const t_live: RealtimeShare<Realtime>;
declare const t_presence: t_C & { onPresence(handler: () => void): () => void };
export async function t_controls(): Promise<void> {
  const a: RealtimeResumableSubscribeResult = await t_u.subscribe({ resume: t_position });
  const b: RealtimeResumableSubscribeResult = await t_u.subscribe({ replay: 0, signal: t_signal });
  const c: RealtimeSubscribeResult = await t_c.subscribe({ signal: t_signal });
  const d: RealtimeResumableHandle = t_u;
  const e: RealtimeResumePosition | undefined = t_u.position;
  const f: RealtimeSyncToken = await t_u.syncToken();
  t_u.synced(f); t_u.onUnsynced(reason => { const r: RealtimeUnsyncedReason = reason; void r; });
  t_u.on.updated(async (payload, info) => { const s: AbortSignal = info.signal; void s; void payload; });
  t_c.on.said((payload, info) => { const i: EventInfo = info; void i; void payload; });
  void followRealtime<Realtime, t_U>({ open: async () => t_rt, channel: realtime => realtime.channels.updates(), attach: handle => { handle.on.updated(async () => {}); void handle.position; handle.onUnsynced(() => {}); }, load: async () => {}, signal: t_signal });
  const closed: Promise<RealtimeError> = t_rt.closed;
  const stop: () => void = shareRealtime<Realtime>({ open: async () => t_rt }).follow({ channel: realtime => realtime.channels.chat("a"), attach: handle => { handle.on.said(payload => { const text: string = payload; void text; }); }, onSubscribed: () => {} });
  void [a, b, c, d, e, closed, stop];
}
export async function t_wrong(): Promise<void> {
  await t_c.subscribe({ replay: 1 }); // @fail replay-on-a-channel-without-history
  await t_c.subscribe({ resume: t_position }); // @fail resume-on-a-channel-without-history
  void t_c.position; // @fail position-on-a-channel-without-history
  await t_c.syncToken(); // @fail syncToken-on-a-channel-without-history
  t_c.synced(await t_u.syncToken()); // @fail synced-on-a-channel-without-history
  t_c.onUnsynced(() => {}); // @fail onUnsynced-on-a-channel-without-history
  await t_u.subscribe({ replay: 1, resume: t_position }); // @fail replay-together-with-resume
  await t_u.subscribe({ resume: "plain string" }); // @fail a-plain-string-is-no-position
  void followRealtime<Realtime, t_C>({ open: async () => t_rt, channel: realtime => realtime.channels.chat(), attach: () => {}, load: async () => {}, signal: t_signal }); // @fail followRealtime-needs-a-channel-with-history
  void followRealtime<Realtime, t_U>({ open: async () => t_rt, channel: realtime => realtime.channels.updates(), attach: handle => { void handle.subscribe(); }, load: async () => {}, signal: t_signal }); // @fail attach-offers-no-subscribe
  void followRealtime<Realtime, t_U>({ open: async () => t_rt, channel: realtime => realtime.channels.updates(), attach: handle => { handle.unsubscribe(); }, load: async () => {}, signal: t_signal }); // @fail attach-offers-no-unsubscribe
  void followRealtime<Realtime, t_U>({ open: async () => t_rt, channel: realtime => realtime.channels.updates(), attach: handle => { handle.synced(undefined as unknown as RealtimeSyncToken); }, load: async () => {}, signal: t_signal }); // @fail attach-offers-no-synced
  t_live.follow({ channel: realtime => realtime.channels.updates(), attach: () => {}, onSubscribed: () => {} }); // @fail shareRealtime-needs-a-channel-without-history
  t_live.follow({ channel: () => t_presence, attach: () => {}, onSubscribed: () => {} }); // @fail shareRealtime-refuses-a-presence-channel
  t_live.follow({ channel: realtime => realtime.channels.chat(), attach: handle => { void handle.subscribe(); }, onSubscribed: () => {} }); // @fail a-follower-of-a-share-is-offered-no-subscribe
  t_u.on.updated(() => {}); // @fail a-void-handler-on-a-channel-with-history
  t_u.on.updated((payload) => { void payload; }); // @fail a-handler-returning-nothing-on-a-channel-with-history
  const wrongToken: RealtimeSyncToken = {}; // @fail a-sync-token-cannot-be-forged
}
`

// realtimeTypeErrors are the compiler errors each wrong call must produce.
var realtimeTypeErrors = map[string]string{
	"replay-on-a-channel-without-history":                   "TS2353",
	"resume-on-a-channel-without-history":                   "TS2353",
	"position-on-a-channel-without-history":                 "TS2339",
	"syncToken-on-a-channel-without-history":                "TS2339",
	"synced-on-a-channel-without-history":                   "TS2339",
	"onUnsynced-on-a-channel-without-history":               "TS2339",
	"replay-together-with-resume":                           "TS2322",
	"a-plain-string-is-no-position":                         "TS2322",
	"followRealtime-needs-a-channel-with-history":           "TS2740",
	"attach-offers-no-subscribe":                            "TS2339",
	"attach-offers-no-unsubscribe":                          "TS2339",
	"attach-offers-no-synced":                               "TS2551",
	"shareRealtime-needs-a-channel-without-history":         "TS2375",
	"shareRealtime-refuses-a-presence-channel":              "TS2322",
	"a-follower-of-a-share-is-offered-no-subscribe":         "TS2339",
	"a-void-handler-on-a-channel-with-history":              "TS2345",
	"a-handler-returning-nothing-on-a-channel-with-history": "TS2345",
	"a-sync-token-cannot-be-forged":                         "TS2741",
}

var compilerError = regexp.MustCompile(`input\.ts\((\d+),\d+\): error (TS\d+)`)

// TestRealtimeTypesRefuseWhatTheDesignForbids compiles the generated client
// with wrong calls: history-only members on a channel without history, replay
// together with resume, a forged position, a follower over the wrong kind of
// channel and a handler of a channel with history that returns no promise.
func TestRealtimeTypesRefuseWhatTheDesignForbids(t *testing.T) {
	node, compiler := os.Getenv("FOUNDRY_TEST_NODE"), os.Getenv("FOUNDRY_TEST_TYPESCRIPT")
	if node == "" || compiler == "" {
		t.Skip("set FOUNDRY_TEST_NODE and FOUNDRY_TEST_TYPESCRIPT")
	}
	source := renderedRealtime(t, realtimeTypeCases)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "input.ts"), source, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"type":"module"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, compiler, "--target", "ES2022", "--module", "NodeNext", "--moduleResolution", "NodeNext", "--lib", "ES2022,DOM,DOM.Iterable", "--strict", "--exactOptionalPropertyTypes", "--noUncheckedIndexedAccess", "--noEmit", "--pretty", "false", filepath.Join(dir, "input.ts"))
	command.WaitDelay = time.Second
	output, _ := command.CombinedOutput()

	lines := strings.Split(string(source), "\n")
	marks := make(map[int]string)
	for i, line := range lines {
		if _, name, ok := strings.Cut(line, "// @fail "); ok {
			marks[i+1] = strings.TrimSpace(name)
		}
	}
	if len(marks) != len(realtimeTypeErrors) {
		t.Fatalf("%d marked cases, %d expectations", len(marks), len(realtimeTypeErrors))
	}
	got := make(map[string][]string)
	for _, match := range compilerError.FindAllStringSubmatch(string(output), -1) {
		line, _ := strconv.Atoi(match[1])
		name, marked := marks[line]
		if !marked {
			t.Errorf("unexpected compiler error %s at line %d: %s", match[2], line, strings.TrimSpace(lines[line-1]))
			continue
		}
		got[name] = append(got[name], match[2])
	}
	for _, name := range marks {
		want := realtimeTypeErrors[name]
		if len(got[name]) != 1 || got[name][0] != want {
			t.Errorf("%s: compiler errors %v, want exactly %s", name, got[name], want)
		}
	}
	if t.Failed() {
		text := string(output)
		if len(text) > 4000 {
			text = text[:4000]
		}
		t.Log(fmt.Sprintf("compiler output:\n%s", text))
	}
}

// formerRealtimeNames are the names v0.59.0 first gave the realtime runtime
// without a prefix; an application may own any of them.
var formerRealtimeNames = []string{"FollowOptions", "ResumableEventHandler", "ResumableEventInfo", "ResumableHandle", "ResumableSubscribeOptions", "ResumableSubscribeResult", "ResumePosition", "SettleOptions", "SubscribeResult", "SubscriptionStatus", "SyncToken", "UnsyncedReason"}

// TestApplicationTypesKeepTheNamesTheRealtimeRuntimeOnceTook declares
// application schemas named like each former unprefixed realtime export and
// requires the generated client to keep them unchanged, compile with the
// runtime and still type a channel with history.
func TestApplicationTypesKeepTheNamesTheRealtimeRuntimeOnceTook(t *testing.T) {
	registry, err := websocket.NewRegistry(func() websocket.Registration {
		updates := websocket.Public[struct{}]("updates", websocket.DefineRooms(foundryhttp.StringPath[string]())).WithReplay(websocket.ReplayConfig{Messages: 8, Bytes: 8192, TTL: time.Minute})
		return websocket.Register(updates, websocket.DefineOutgoing(updates, "updated", contract.StringJSON[string]()).Registration())
	}())
	if err != nil {
		t.Fatal(err)
	}
	description, err := websocket.DescribeClient(registry, websocket.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	holder := contract.Type{ID: "app/billing.Holder", Kind: contract.ObjectKind}
	types := []contract.Type{holder}
	for _, name := range formerRealtimeNames {
		id := contract.TypeID("app/billing." + name)
		types = append(types, contract.Type{ID: id, Kind: contract.StringKind})
		types[0].Properties = append(types[0].Properties, contract.Property{Name: strings.ToLower(name), Type: id, Required: true})
	}
	source, err := manifest.Build(t.Context(), manifest.Sources{Realtime: &description, Schemas: []contract.Schema{{Root: "app/billing.Holder", Types: types}}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range formerRealtimeNames {
		for _, want := range []string{"export type " + name + " = string;", `readonly "app/billing.` + name + `": ` + name + ";"} {
			if !strings.Contains(string(output), want) {
				t.Errorf("application type %s lost its own name: missing %q", name, want)
			}
		}
		if strings.Contains(string(output), "_"+name+" ") {
			t.Errorf("application type %s was qualified", name)
		}
	}
	const usage = `
type t_U = ReturnType<Realtime["channels"]["updates"]>;
export async function t_application(u: t_U, status: SubscriptionStatus, token: SyncToken, result: SubscribeResult, follow: FollowOptions): Promise<void> {
  const answer: RealtimeResumableSubscribeResult = await u.subscribe();
  const runtimeStatus: RealtimeSubscriptionStatus = answer.status;
  const handle: RealtimeResumableHandle = u;
  const runtimeToken: RealtimeSyncToken = await handle.syncToken();
  void [status, token, result, follow, runtimeStatus, runtimeToken];
}
`
	node, compiler := os.Getenv("FOUNDRY_TEST_NODE"), os.Getenv("FOUNDRY_TEST_TYPESCRIPT")
	if node == "" || compiler == "" {
		t.Skip("set FOUNDRY_TEST_NODE and FOUNDRY_TEST_TYPESCRIPT to compile the generated client")
	}
	runReleaseTypeScriptFiles(t, node, compiler, map[string][]byte{"input.ts": append(output, []byte("\n"+usage)...)}, `assert.equal(typeof sdk.t_application, "function");`)
}
