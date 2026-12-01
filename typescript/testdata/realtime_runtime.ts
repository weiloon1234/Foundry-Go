// Scenarios of typescript/realtime_runtime_test.go. This text is appended to the
// generated module (the runtime is inlined there), so every name below is a
// module-scope name of that module: all of them start with t_. The transport is
// in memory: no server, no sockets; timing is never asserted, only counts and
// order. The manifest has two channels: "updates" (history, optional room) and
// "chat" (no history).

type t_Frame = Record<string, unknown>;
type t_Updates = ReturnType<Realtime["channels"]["updates"]>;
type t_Chat = ReturnType<Realtime["channels"]["chat"]>;

const t_realSetTimeout = globalThis.setTimeout.bind(globalThis);
const t_realClearTimeout = globalThis.clearTimeout.bind(globalThis);

function t_check(condition: unknown, message: string): asserts condition {
  if (!condition) throw new Error(message);
}
function t_at<T>(items: readonly T[], index: number): T {
  const item = items[index];
  t_check(item !== undefined, "missing item " + index);
  return item;
}
// Reads a length through a call, so an earlier assertion cannot narrow it to a literal.
function t_len(items: readonly unknown[]): number {
  return items.length;
}
function t_code(error: unknown): string {
  return error instanceof RealtimeError ? error.code : error instanceof Error ? error.message : String(error);
}
function t_id(n: number): string {
  return "00000000-0000-7000-8000-" + n.toString(16).padStart(12, "0");
}
const t_zero = "00000000-0000-0000-0000-000000000000";
function t_position(n: number): ResumePosition {
  return t_id(n) as ResumePosition;
}
async function t_flush(): Promise<void> {
  for (let i = 0; i < 30; i++) await Promise.resolve();
}
async function t_until(condition: () => boolean, what: string): Promise<void> {
  for (let i = 0; i < 20000; i++) {
    if (condition()) return;
    await new Promise<void>(resolve => t_realSetTimeout(resolve, 1));
  }
  throw new Error("never happened: " + what);
}
async function t_rejects(work: () => Promise<unknown>): Promise<string> {
  try { await work(); } catch (error) { return t_code(error); }
  return "";
}
function t_throws(work: () => void): string {
  try { work(); } catch (error) { return t_code(error); }
  return "";
}

interface t_Gate { readonly promise: Promise<void>; release(): void; fail(): void }
function t_gate(): t_Gate {
  let release: () => void = () => {}, fail: () => void = () => {};
  const promise = new Promise<void>((resolve, reject) => { release = resolve; fail = () => reject(new Error("handler failed")); });
  return { promise, release, fail };
}

class t_Wire implements RealtimeTransport {
  readonly protocol = realtimeSubprotocol;
  readonly sent: t_Frame[] = [];
  closeCalls = 0;
  respond: ((frame: t_Frame) => void) | undefined;
  private receiver: ((text: string) => void) | undefined;
  private closer: (() => void) | undefined;
  send(text: string): void {
    const frame = JSON.parse(text) as t_Frame;
    this.sent.push(frame);
    this.respond?.(frame);
  }
  listen(receive: (text: string | Uint8Array) => void, closed: () => void): () => void {
    this.receiver = receive; this.closer = closed;
    return () => { this.receiver = undefined; this.closer = undefined; };
  }
  close(): void { this.closeCalls++; }
  push(frame: t_Frame): void { this.receiver?.(JSON.stringify({ v: 2, ...frame })); }
  drop(): void { this.closer?.(); }
  subscribes(): t_Frame[] { return this.sent.filter(frame => frame.action === "subscribe"); }
  lastSubscribe(): t_Frame { return t_at(this.subscribes(), this.subscribes().length - 1); }
}

function t_scope(frame: t_Frame): t_Frame {
  return { channel: frame.channel, ...(frame.room === undefined ? {} : { room: frame.room }) };
}
function t_answer(wire: t_Wire, frame: t_Frame, status: string, head?: string): void {
  wire.push({ type: "subscribed", id: frame.id, ...t_scope(frame), status, ...(head === undefined ? {} : { head }) });
}
function t_event(wire: t_Wire, room: string | undefined, id: string, replayed = false): void {
  wire.push({ type: "event", channel: "updates", ...(room === undefined ? {} : { room }), event: "updated", message_id: id, payload: id, ...(replayed ? { replayed: true } : {}) });
}
function t_resync(wire: t_Wire, room: string | undefined): void {
  wire.push({ type: "resync", channel: "updates", ...(room === undefined ? {} : { room }) });
}

function t_open(): { wire: t_Wire; realtime: Realtime; errors: string[] } {
  const wire = new t_Wire(), errors: string[] = [];
  const realtime = createRealtime(wire, { onError: error => { errors.push(t_code(error)); } });
  return { wire, realtime, errors };
}
async function t_subscribe(wire: t_Wire, handle: t_Updates, status: SubscriptionStatus, head?: string, options?: ResumableSubscribeOptions): Promise<ResumableSubscribeResult> {
  const result = handle.subscribe(options);
  t_answer(wire, wire.lastSubscribe(), status, head);
  return result;
}
async function t_sync(handle: t_Updates): Promise<void> {
  handle.synced(await handle.syncToken());
}
function t_reasons(handle: t_Updates): UnsyncedReason[] {
  const reasons: UnsyncedReason[] = [];
  handle.onUnsynced(reason => { reasons.push(reason); });
  return reasons;
}
// Records the ids a handle's handlers received, completing at once.
function t_record(handle: t_Updates): string[] {
  const seen: string[] = [];
  handle.on.updated(async (_payload, info) => { seen.push(info.messageID); });
  return seen;
}

// ---- handle: positions, sync generation, state machine ----------------------

async function t_freshIsUnsyncedUntilTheTokenIsSynced(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), reasons = t_reasons(room);
  t_check(room.position === undefined && !room.isSynced, "a new handle offers no position");
  t_check(t_throws(() => room.synced({} as SyncToken)) === "not_subscribed", "synced before an answer");
  t_check(await t_rejects(() => room.syncToken()) === "not_subscribed", "syncToken before an answer");
  const result = await t_subscribe(wire, room, "fresh", t_id(7), { replay: 0 });
  t_check(result.status === "fresh" && result.head === t_id(7), "result carries status and head");
  t_check(wire.lastSubscribe().replay === 0 && wire.lastSubscribe().resume === undefined, "replay 0 was sent");
  t_check(!room.isSynced && room.position === undefined, "unsynced after fresh");
  t_check(reasons.join() === "fresh", "one report: " + reasons.join());
  const token = await room.syncToken();
  t_check(room.position === undefined, "head is not a position before synced(token)");
  room.synced(token);
  t_check(room.isSynced && room.position === t_id(7), "head becomes the position only through synced(token)");
}

async function t_resyncAnswerWithoutHeadHasNoPosition(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), reasons = t_reasons(room), seen = t_record(room);
  const result = await t_subscribe(wire, room, "resync");
  t_check(result.status === "resync" && result.head === undefined, "resync answer without head");
  t_check(reasons.join() === "resync" && !room.isSynced && room.position === undefined, "unsynced after resync");
  await t_sync(room);
  t_check(room.isSynced && room.position === undefined, "synced, but no head and nothing processed: no position");
  t_event(wire, "r", t_id(1));
  await t_flush();
  t_check(room.position === t_id(1) && seen.join() === t_id(1), "the first processed event becomes the position");
}

async function t_liveResyncUnsyncsAndReportsEveryTime(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), reasons = t_reasons(room);
  await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
  t_check(wire.lastSubscribe().resume === t_id(5) && wire.lastSubscribe().replay === undefined, "resume was sent alone");
  t_check(room.isSynced && room.position === t_id(5), "P1: after resumed the position is the id that was sent");
  t_resync(wire, "r");
  t_check(!room.isSynced && room.position === undefined, "a live resync unsyncs");
  t_resync(wire, "r");
  t_check(reasons.join() === "live_resync,live_resync", "reported also while already unsynced: " + reasons.join());
  await t_sync(room);
  t_check(room.position === t_id(5), "an older position stays safe after the reload");
}

async function t_handlerFailureUnsyncsAndDropsItsEvent(): Promise<void> {
  for (const mode of ["rejects", "throws"]) {
    const { wire, realtime, errors } = t_open(), room = realtime.channels.updates("r"), reasons = t_reasons(room);
    const calls: string[] = [];
    room.on.updated((_payload, info) => {
      calls.push(info.messageID);
      if (mode === "throws") throw new Error("synchronous failure");
      return Promise.reject(new Error("rejected"));
    });
    await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
    t_event(wire, "r", t_id(1));
    await t_flush();
    t_check(!room.isSynced && room.position === undefined, mode + ": unsynced after a handler failure");
    t_check(reasons.join() === "handler_failed" && errors.includes("callback_failed"), mode + ": reported: " + reasons.join());
    await t_sync(room);
    t_check(calls.join() === t_id(1) && room.position === t_id(5), mode + ": the failed event is dropped, the older position stays");
  }
}

async function t_overflowDiscardsTheInboxAndUnsyncs(): Promise<void> {
  // limits.deduplication_entries is 4 in this manifest.
  const first = t_open(), unsynced = first.realtime.channels.updates("r"), reasons = t_reasons(unsynced), seen = t_record(unsynced);
  await t_subscribe(first.wire, unsynced, "fresh", t_id(7));
  for (let i = 1; i <= 4; i++) t_event(first.wire, "r", t_id(i));
  t_check(reasons.join() === "fresh", "four held events fit");
  t_event(first.wire, "r", t_id(5));
  t_check(reasons.join() === "fresh,overflow", "the fifth overflows: " + reasons.join());
  await t_sync(unsynced);
  await t_flush();
  t_check(seen.length === 0 && unsynced.position === t_id(7), "the discarded inbox is never delivered");

  const second = t_open(), synced = second.realtime.channels.updates("r"), gate = t_gate(), overflow = t_reasons(synced);
  let aborted = false;
  synced.on.updated(async (_payload, info) => { info.signal.addEventListener("abort", () => { aborted = true; }); await gate.promise; });
  await t_subscribe(second.wire, synced, "resumed", t_id(9), { resume: t_position(5) });
  t_event(second.wire, "r", t_id(1));
  for (let i = 2; i <= 5; i++) t_event(second.wire, "r", t_id(i));
  t_check(overflow.length === 0 && synced.isSynced, "a backlog of four behind a slow handler fits");
  t_event(second.wire, "r", t_id(6));
  t_check(overflow.join() === "overflow" && !synced.isSynced && synced.position === undefined, "the synced backlog overflows at the bound");
  t_check(aborted, "the handler in flight is aborted by the overflow");
  gate.release();
}

async function t_eventsAreHeldUntilSyncedThenAppliedInOrderOneAtATime(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gates = [t_gate(), t_gate()], started: string[] = [];
  room.on.updated(async (_payload, info) => { started.push(info.messageID); await t_at(gates, started.length - 1).promise; });
  await t_subscribe(wire, room, "fresh", t_id(7));
  t_event(wire, "r", t_id(1)); t_event(wire, "r", t_id(2));
  await t_flush();
  t_check(started.length === 0, "nothing is applied while unsynced");
  const token = await room.syncToken();
  room.synced(token);
  t_check(started.join() === t_id(1), "the first held event starts at synced(token)");
  await t_flush();
  t_check(t_len(started) === 1, "the second event waits for the first handler");
  t_at(gates, 0).release();
  await t_flush();
  t_check(started.join() === t_id(1) + "," + t_id(2), "held events are applied in order");
  t_at(gates, 1).release();
  await t_flush();
  t_check(room.position === t_id(2), "both completed");
}

async function t_positionAdvancesOnlyPastCompletedOwnScopeEvents(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), whole = realtime.channels.updates();
  const gate = t_gate(), failing = new Set<string>();
  room.on.updated(async (_payload, info) => {
    if (info.messageID === t_id(1)) await gate.promise;
    if (failing.has(info.messageID)) throw new Error("poison");
  });
  const wholeSeen = t_record(whole);
  await t_subscribe(wire, room, "fresh", t_id(7));
  await t_sync(room);
  t_event(wire, "r", t_id(1));
  await t_flush();
  t_check(room.position === t_id(7), "the position does not move while the handler runs");
  gate.release();
  await t_flush();
  t_check(room.position === t_id(1), "it moves when every handler settled");
  t_event(wire, undefined, t_id(2)); // a broadcast: the room handle processes it, but its position stays
  await t_flush();
  t_check(room.position === t_id(1), "a broadcast never becomes a room position");
  t_event(wire, "r", t_id(3));
  await t_flush();
  t_check(room.position === t_id(3), "the next own-scope event becomes the position");
  failing.add(t_id(4));
  t_event(wire, "r", t_id(4));
  await t_flush();
  t_check(!room.isSynced && room.position === undefined, "a failed event leaves the handle unsynced");
  await t_sync(room);
  t_check(room.position === t_id(3), "never past a failed event: " + String(room.position));
  // A whole-channel handle owns the broadcasts.
  await t_subscribe(wire, whole, "fresh", t_id(8));
  await t_sync(whole);
  t_event(wire, undefined, t_id(5));
  await t_flush();
  t_check(whole.position === t_id(5) && wholeSeen.join() === t_id(5), "a whole-channel handle advances on a broadcast");
}

async function t_resumedKeepsTheSentIdUntilAHandlerCompletes(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gates = [t_gate(), t_gate()], started: string[] = [];
  room.on.updated(async (_payload, info) => { started.push(info.messageID); await t_at(gates, started.length - 1).promise; });
  const pending = t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
  await pending;
  t_event(wire, "r", t_id(6), true); t_event(wire, "r", t_id(7), true);
  await t_flush();
  t_check(started.join() === t_id(6) && room.position === t_id(5), "the replay is being handled; the position is the id that was sent");
  const closed = realtime.closed;
  wire.drop();
  t_check((await closed).code === "closed", "closed resolves with the reason");
  t_check(room.position === t_id(5), "after close, before any handler completed: the sent id, not head " + String(room.position));
  gates.forEach(gate => gate.release());
  await t_flush();
  t_check(room.position === t_id(5), "a handler completing after close moves nothing");

  const next = t_open(), again = next.realtime.channels.updates("r"), done = t_record(again);
  await t_subscribe(next.wire, again, "resumed", t_id(9), { resume: t_position(5) });
  t_event(next.wire, "r", t_id(6), true);
  await t_flush();
  t_check(again.position === t_id(6) && done.join() === t_id(6), "a completed replayed event moves the position");
}

async function t_aSyncTokenFailsAfterEveryCauseThatFollowsIt(): Promise<void> {
  // A live resync between syncToken() and synced().
  const a = t_open(), liveRoom = a.realtime.channels.updates("r");
  await t_subscribe(a.wire, liveRoom, "fresh", t_id(7));
  const liveToken = await liveRoom.syncToken();
  t_resync(a.wire, "r");
  t_check(t_throws(() => liveRoom.synced(liveToken)) === "stale_sync", "live resync makes the token stale");
  await t_sync(liveRoom);

  // A handler failure after the token (the next event starts as soon as a handle is synced).
  const b = t_open(), failRoom = b.realtime.channels.updates("r");
  failRoom.on.updated(async () => { throw new Error("poison"); });
  await t_subscribe(b.wire, failRoom, "resumed", t_id(9), { resume: t_position(5) });
  const failToken = await failRoom.syncToken();
  t_event(b.wire, "r", t_id(1));
  await t_flush();
  t_check(t_throws(() => failRoom.synced(failToken)) === "stale_sync", "handler failure makes the token stale");

  // An overflow after the token.
  const c = t_open(), overflowRoom = c.realtime.channels.updates("r");
  await t_subscribe(c.wire, overflowRoom, "fresh", t_id(7));
  const overflowToken = await overflowRoom.syncToken();
  for (let i = 1; i <= 5; i++) t_event(c.wire, "r", t_id(i));
  t_check(t_throws(() => overflowRoom.synced(overflowToken)) === "stale_sync", "overflow makes the token stale");

  // A token of another handle, and one taken before an unsubscribe.
  const other = c.realtime.channels.updates("other");
  t_check(t_throws(() => other.synced(overflowToken)) === "not_subscribed", "another handle that is not subscribed");
  const unsub = overflowRoom.unsubscribe();
  const unsubFrame = t_at(c.wire.sent.filter(frame => frame.action === "unsubscribe"), 0);
  c.wire.push({ type: "unsubscribed", id: unsubFrame.id, ...t_scope(unsubFrame) });
  await unsub;
  t_check(t_throws(() => overflowRoom.synced(overflowToken)) === "not_subscribed", "after unsubscribe");
  t_check(overflowRoom.position === undefined, "an unsynced handle that unsubscribed has no position");
}

async function t_syncTokenWaitsForHandlersAndTheirWriteCannotLandAfterTheLoad(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gate = t_gate(), log: string[] = [];
  room.on.updated(async (_payload, info) => {
    info.signal.addEventListener("abort", () => { log.push("abort"); });
    await gate.promise;
    log.push("write");
  });
  const reasons = t_reasons(room);
  await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
  t_event(wire, "r", t_id(1));
  await t_flush();
  const token = room.syncToken().then(value => { log.push("token"); return value; });
  await t_flush();
  t_check(log.length === 0, "syncToken waits for the handler in flight");
  t_resync(wire, "r");
  await t_flush();
  t_check(log.join() === "abort", "the unsync cause aborts the handler's signal, and the token still waits: " + log.join());
  gate.release();
  const value = await token;
  t_check(log.join() === "abort,write,token", "the late write happens before the token: " + log.join());
  room.synced(value);
  t_check(reasons.join() === "live_resync" && room.position === t_id(5), "a late success of an abandoned generation is ignored: " + String(room.position));
}

async function t_aHandlerThatNeverSettlesTimesTheWaitOut(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r");
  room.on.updated(() => new Promise<void>(() => {}));
  await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
  t_event(wire, "r", t_id(1));
  await t_flush();
  t_check(await t_rejects(() => room.syncToken({ timeout: 3 })) === "settle_timeout", "syncToken times out");
  t_check(await t_rejects(() => room.settled({ timeout: 3 })) === "settle_timeout", "settled times out");
  const controller = new AbortController(), pending = room.settled({ signal: controller.signal, timeout: 100000 }).catch((error: unknown) => error);
  controller.abort();
  const error = await pending;
  t_check(error instanceof DOMException && error.name === "AbortError", "an abort rejects the wait");
}

async function t_lateFailureOfAnAbandonedHandlerAdvancesTheGeneration(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gate = t_gate(), reasons = t_reasons(room);
  room.on.updated(async () => { await gate.promise; });
  await t_subscribe(wire, room, "fresh", t_id(7));
  const first = await room.syncToken();
  room.synced(first);
  t_event(wire, "r", t_id(1));
  await t_flush();
  t_resync(wire, "r");
  gate.fail();
  await t_flush();
  t_check(reasons.join() === "fresh,live_resync,handler_failed", "the late failure is its own cause: " + reasons.join());
  t_check(t_throws(() => room.synced(first)) === "stale_sync", "an older token stays stale");
  await t_sync(room);
  t_check(room.position === t_id(7), "nothing completed");
}

// ---- routing of frames ---------------------------------------------------------

async function t_replayReachesOnlyTheHandleThatAskedForIt(): Promise<void> {
  const { wire, realtime, errors } = t_open(), whole = realtime.channels.updates(), room = realtime.channels.updates("r");
  const wholeSeen = t_record(whole), roomSeen = t_record(room);
  await t_subscribe(wire, whole, "fresh", t_id(8)); await t_sync(whole);
  await t_subscribe(wire, room, "fresh", t_id(7)); await t_sync(room);
  t_event(wire, undefined, t_id(1)); // one broadcast reaches both handles once each
  t_event(wire, "r", t_id(2));
  await t_flush();
  t_check(wholeSeen.join() === t_id(1) && roomSeen.join() === t_id(1) + "," + t_id(2), "live routing: " + wholeSeen.join() + " / " + roomSeen.join());
  t_event(wire, undefined, t_id(1)); // the same broadcast again: each state applies it once
  await t_flush();
  t_check(wholeSeen.length === 1 && roomSeen.length === 2, "duplicates are suppressed per handle");

  // W unsubscribes and resubscribes with resume: its replay reaches W alone.
  const leave = whole.unsubscribe();
  const leaveFrame = t_at(wire.sent.filter(frame => frame.action === "unsubscribe"), 0);
  wire.push({ type: "unsubscribed", id: leaveFrame.id, ...t_scope(leaveFrame) });
  await leave;
  const result = whole.subscribe({ resume: t_position(1) });
  t_answer(wire, wire.lastSubscribe(), "resumed", t_id(3));
  t_event(wire, undefined, t_id(1), true); // a broadcast W has seen before, replayed
  t_event(wire, undefined, t_id(3), true);
  await result;
  await t_flush();
  t_check(wholeSeen.join() === [1, 1, 3].map(t_id).join(), "the resubscribed handle is replayed to: " + wholeSeen.join());
  t_check(roomSeen.length === 2, "the room handle does not run twice: " + roomSeen.join());

  // The room's own replay carries broadcasts: they reach the room handle only.
  const leaveRoom = room.unsubscribe();
  const roomLeave = t_at(wire.sent.filter(frame => frame.action === "unsubscribe"), 1);
  wire.push({ type: "unsubscribed", id: roomLeave.id, ...t_scope(roomLeave) });
  await leaveRoom;
  const roomResult = room.subscribe({ resume: t_position(2) });
  t_answer(wire, wire.lastSubscribe(), "resumed", t_id(4));
  t_event(wire, undefined, t_id(3), true); t_event(wire, "r", t_id(4), true);
  await roomResult;
  await t_flush();
  t_check(roomSeen.join() === [1, 2, 3, 4].map(t_id).join() && t_len(wholeSeen) === 3, "a room replay never reaches the whole-channel handle");

  // A replayed frame outside any replay window is a protocol error.
  t_event(wire, "r", t_id(5));
  t_event(wire, "r", t_id(6), true);
  t_check((await realtime.closed).code === "protocol" && errors.includes("protocol"), "replayed frame outside a window closes with protocol");
  t_check(t_len(roomSeen) === 5, "and was not delivered: " + roomSeen.join());
}

async function t_framesOfAChannelWithoutHistoryAreValidated(): Promise<void> {
  const { wire, realtime } = t_open(), chat: t_Chat = realtime.channels.chat("r"), said: string[] = [];
  chat.on.said((payload, info) => { said.push(payload + ":" + info.replayed); });
  const result = chat.subscribe();
  const frame = wire.lastSubscribe();
  wire.push({ type: "subscribed", id: frame.id, ...t_scope(frame), status: "fresh" });
  const value = await result;
  t_check(value.status === "fresh" && value.members.length === 0 && !("head" in value), "chat subscribe result");
  wire.push({ type: "event", channel: "chat", room: "r", event: "said", message_id: t_id(1), payload: "hi" });
  t_check(said.join() === "hi:false", "events are delivered at once");
  wire.push({ type: "resync", channel: "chat", room: "r" });
  t_check((await realtime.closed).code === "malformed", "a resync frame on a channel without history is a protocol violation");

  const badAnswers: readonly (readonly [string, t_Frame])[] = [
    ["status missing", {}], ["unknown status", { status: "later" }], ["resumed without a resume", { status: "resumed" }],
    ["head not a uuid", { status: "fresh", head: "x" }], ["head on a channel without history", { status: "fresh", head: t_id(1) }],
  ];
  for (const [name, extra] of badAnswers) {
    const bad = t_open(), channel = bad.realtime.channels.chat("r");
    const pending = channel.subscribe().catch((error: unknown) => t_code(error));
    const sent = bad.wire.lastSubscribe();
    bad.wire.push({ type: "subscribed", id: sent.id, ...t_scope(sent), ...extra });
    t_check((await bad.realtime.closed).code === "malformed" && await pending === "malformed", name + ": the engine closes and the subscribe rejects");
  }
  const badHistoryAnswers: readonly (readonly [string, t_Frame])[] = [
    ["zero head", { status: "fresh", head: t_zero }], ["resumed after a replay request", { status: "resumed", head: t_id(1) }],
  ];
  for (const [name, extra] of badHistoryAnswers) {
    const bad = t_open(), room = bad.realtime.channels.updates("r");
    const pending = room.subscribe({ replay: 0 }).catch((error: unknown) => t_code(error));
    const sent = bad.wire.lastSubscribe();
    bad.wire.push({ type: "subscribed", id: sent.id, ...t_scope(sent), ...extra });
    t_check((await bad.realtime.closed).code === "malformed" && await pending === "malformed", name + ": the engine closes and the subscribe rejects");
  }
}

async function t_runtimeRefusesWhatTheTypesRefuse(): Promise<void> {
  const { realtime } = t_open(), chat = realtime.channels.chat("r"), room = realtime.channels.updates("r");
  const loose = (handle: unknown, options: unknown): Promise<unknown> => (handle as { subscribe(options: unknown): Promise<unknown> }).subscribe(options);
  t_check(await t_rejects(() => loose(chat, { replay: 0 })) !== "", "replay on a channel without history");
  t_check(await t_rejects(() => loose(chat, { resume: t_id(1) })) !== "", "resume on a channel without history");
  t_check(await t_rejects(() => loose(room, { replay: 1, resume: t_position(1) })) !== "", "replay together with resume");
  t_check(await t_rejects(() => loose(room, { resume: "not-a-uuid" })) !== "", "a position must be a uuid");
  t_check(await t_rejects(() => loose(room, { resume: t_zero })) !== "", "the zero uuid is no position");
  t_check(await t_rejects(() => loose(room, { replay: 9 })) !== "", "replay beyond the channel's bound");
}

// ---- followRealtime ------------------------------------------------------------

class t_Timers {
  readonly created: { readonly ms: number; readonly handle: unknown }[] = [];
  readonly fired = new Set<unknown>();
  private readonly live = new Set<unknown>();
  private random = Math.random;
  install(): void {
    Reflect.set(globalThis, "setTimeout", (callback: () => void, ms?: number) => {
      const handle: unknown = t_realSetTimeout(() => { this.live.delete(handle); this.fired.add(handle); callback(); }, ms);
      this.created.push({ ms: ms ?? 0, handle }); this.live.add(handle);
      return handle;
    });
    Reflect.set(globalThis, "clearTimeout", (handle: never) => { this.live.delete(handle); t_realClearTimeout(handle); });
    // Full jitter is random in [0, delay]; pinning it makes the delay itself observable.
    Reflect.set(Math, "random", () => 1);
  }
  restore(): void {
    Reflect.set(globalThis, "setTimeout", t_realSetTimeout);
    Reflect.set(globalThis, "clearTimeout", t_realClearTimeout);
    Reflect.set(Math, "random", this.random);
  }
  outstanding(): number { return this.live.size; }
  // Timers whose delay is below a bound, in creation order: the spacing and backoff waits.
  waits(below: number): number[] { return this.created.filter(timer => timer.ms < below).map(timer => timer.ms); }
  didFire(ms: number): boolean { return this.created.some(timer => timer.ms === ms && this.fired.has(timer.handle)); }
}

class t_Net {
  readonly wires: t_Wire[] = [];
  readonly signals: AbortSignal[] = [];
  readonly opened = new Map<number, t_Wire>();
  readonly late: (() => void)[] = [];
  opens = 0;
  plan: (index: number) => "ok" | "fail" | "hang" = () => "ok";
  reply: (wire: t_Wire, frame: t_Frame, index: number) => void = (wire, frame) => {
    const resume = frame.resume;
    if (typeof resume === "string") t_answer(wire, frame, "resumed", resume);
    else t_answer(wire, frame, "fresh", t_id(1000));
  };
  open = async (signal: AbortSignal): Promise<Realtime> => {
    const index = this.opens++;
    this.signals.push(signal);
    const mode = this.plan(index);
    if (mode === "fail") throw new Error("open " + index);
    const make = (): Realtime => {
      const wire = new t_Wire();
      wire.respond = frame => { this.reply(wire, frame, index); };
      this.wires.push(wire); this.opened.set(index, wire);
      return createRealtime(wire, {});
    };
    if (mode === "hang") return new Promise<Realtime>(resolve => { this.late.push(() => resolve(make())); });
    return make();
  };
  wire(index: number): t_Wire {
    const wire = this.opened.get(index);
    t_check(wire !== undefined, "no connection " + index);
    return wire;
  }
  async connected(index: number): Promise<t_Wire> {
    await t_until(() => (this.opened.get(index)?.subscribes().length ?? 0) > 0, "connection " + index + " subscribed");
    return this.wire(index);
  }
  allClosed(): boolean { return this.wires.every(wire => wire.closeCalls > 0); }
}

interface t_RunSettings {
  load?: (run: t_Run, signal: AbortSignal) => Promise<void>;
  apply?: (id: string, info: ResumableEventInfo) => Promise<void>;
  timeouts?: { connect?: number; subscribe?: number; load?: number; settle?: number; stable?: number };
  backoff?: { base?: number; max?: number };
  maxReloads?: number;
}
interface t_Run {
  readonly errors: string[];
  readonly applied: string[];
  readonly loadSignals: AbortSignal[];
  readonly stop: AbortController;
  handle: t_Updates | undefined;
  loads: number;
  done: Promise<void>;
}
function t_start(net: t_Net, settings: t_RunSettings = {}): t_Run {
  const run: t_Run = { errors: [], applied: [], loadSignals: [], stop: new AbortController(), handle: undefined, loads: 0, done: Promise.resolve() };
  run.done = followRealtime<Realtime, t_Updates>({
    signal: run.stop.signal,
    open: signal => net.open(signal),
    channel: realtime => realtime.channels.updates("r"),
    attach: handle => {
      run.handle = handle;
      handle.on.updated(async (_payload, info) => {
        run.applied.push(info.messageID);
        await settings.apply?.(info.messageID, info);
      });
    },
    load: async signal => {
      run.loads++; run.loadSignals.push(signal);
      await settings.load?.(run, signal);
    },
    onError: error => { run.errors.push(t_code(error)); },
    ...(settings.timeouts === undefined ? {} : { timeouts: settings.timeouts }),
    ...(settings.backoff === undefined ? {} : { backoff: settings.backoff }),
    ...(settings.maxReloads === undefined ? {} : { maxReloads: settings.maxReloads }),
  });
  return run;
}
const t_fast = { backoff: { base: 1, max: 4 } };

// Runs a follower scenario with spied timers; afterwards no timer is pending and
// every socket that was opened has been closed.
async function t_following(scenario: (timers: t_Timers) => Promise<{ net: t_Net; run: t_Run }>): Promise<void> {
  const timers = new t_Timers();
  timers.install();
  try {
    const { net, run } = await scenario(timers);
    run.stop.abort();
    await run.done;
    t_check(timers.outstanding() === 0, "timers pending after the follower settled: " + timers.outstanding());
    t_check(net.allClosed(), "a socket was left open");
  } finally { timers.restore(); }
}

async function t_followerSurvivesAFailedTicketConnectAndSubscribe(): Promise<void> {
  await t_following(async () => {
    const net = new t_Net();
    net.plan = index => index < 2 ? "fail" : "ok";
    net.reply = (wire, frame, index) => {
      if (index === 2) wire.push({ type: "error", id: frame.id, ...t_scope(frame), code: "unavailable" });
      else t_answer(wire, frame, "fresh", t_id(1000));
    };
    const run = t_start(net, t_fast);
    await t_until(() => run.loads === 1, "the first load after three failures");
    await t_until(() => run.handle?.isSynced === true, "synced");
    t_check(run.errors.slice(0, 3).join() === "open 0,open 1,unavailable", "each failure was reported: " + run.errors.join());
    t_check(net.opens === 4, "one open per attempt: " + net.opens);
    t_check(net.wire(2).closeCalls > 0, "the socket of the failed subscribe was closed");
    return { net, run };
  });
}

async function t_followerResumesAfterAMidStreamCloseAndReceivesOnlyTheMissedEvents(): Promise<void> {
  await t_following(async () => {
    const net = new t_Net();
    net.reply = (wire, frame) => {
      const resume = frame.resume;
      if (typeof resume === "string") { t_answer(wire, frame, "resumed", t_id(9)); t_event(wire, "r", t_id(2), true); }
      else t_answer(wire, frame, "fresh", t_id(1000));
    };
    const run = t_start(net, t_fast);
    const first = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true && run.loads === 1, "synced");
    t_check(first.lastSubscribe().replay === 0 && first.lastSubscribe().resume === undefined, "a fresh start sends replay 0");
    t_event(first, "r", t_id(1));
    await t_until(() => run.handle?.position === t_id(1), "the event was applied");
    first.drop();
    const second = await net.connected(1);
    t_check(second.lastSubscribe().resume === t_id(1) && second.lastSubscribe().replay === undefined, "the reconnect resumes from the last completed event");
    await t_until(() => run.applied.length === 2, "the missed event");
    t_check(run.applied.join() === t_id(1) + "," + t_id(2) && run.loads === 1, "only the missed events arrive and no reload ran");
    return { net, run };
  });
}

async function t_followerReloadsAfterALiveResyncWithANewToken(): Promise<void> {
  await t_following(async () => {
    const net = new t_Net(), gate = t_gate();
    let hold = false;
    const run = t_start(net, { ...t_fast, load: async () => { if (hold) await gate.promise; } });
    const wire = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced after the first load");
    t_check(run.loads === 1, "one load");
    hold = true;
    t_resync(wire, "r");
    await t_until(() => run.loads === 2, "a reload after the live resync");
    // An event during the load waits: the load never races the handler.
    t_event(wire, "r", t_id(1));
    await t_flush();
    t_check(run.applied.length === 0 && run.handle?.isSynced === false, "the event is held while the load runs");
    // A second live resync abandons the load in progress: its result is never accepted.
    const stale = t_at(run.loadSignals, 1);
    t_resync(wire, "r");
    t_check(stale.aborted, "the hung load was abandoned");
    gate.release();
    await t_until(() => run.loads === 3, "the load restarts after the second resync");
    await t_until(() => run.handle?.isSynced === true, "synced after the restarted load");
    t_check(run.applied.join() === t_id(1), "the held event was applied after the load: " + run.applied.join());
    return { net, run };
  });
}

async function t_followerAbandonsALoadThatNeverSettlesWhenTheSocketCloses(): Promise<void> {
  await t_following(async () => {
    const net = new t_Net();
    const run = t_start(net, { ...t_fast, load: () => new Promise<void>(() => {}) });
    const first = await net.connected(0);
    await t_until(() => run.loads === 1, "the load started");
    t_check(!t_at(run.loadSignals, 0).aborted, "the load is running");
    first.drop();
    await t_until(() => t_at(run.loadSignals, 0).aborted, "the load was abandoned");
    await t_until(() => net.opens === 2, "the follower reconnects");
    t_check(first.closeCalls > 0, "the closed socket was closed");
    return { net, run };
  });
}

async function t_followerHonoursTheConnectSubscribeAndLoadTimeouts(): Promise<void> {
  await t_following(async () => {
    // Connect: open never settles; the realtime it returns late is closed at once.
    const net = new t_Net();
    net.plan = index => index === 0 ? "hang" : "ok";
    const run = t_start(net, { ...t_fast, timeouts: { connect: 3 } });
    await t_until(() => run.errors.includes("connect_timeout"), "connect timeout");
    t_check(t_at(net.signals, 0).aborted, "the signal handed to open was aborted");
    net.late.forEach(release => release());
    await t_until(() => net.wires.length > 0 && net.wire(0).closeCalls > 0, "the late realtime is closed");
    await t_until(() => run.loads === 1, "the next attempt connects");
    return { net, run };
  });
  await t_following(async () => {
    // Subscribe: the server never answers.
    const net = new t_Net();
    net.reply = (wire, frame, index) => { if (index > 0) t_answer(wire, frame, "fresh", t_id(1000)); };
    const run = t_start(net, { ...t_fast, timeouts: { subscribe: 3 } });
    await t_until(() => run.errors.includes("subscribe_timeout"), "subscribe timeout");
    await t_until(() => net.opens >= 2 && run.loads === 1, "the next attempt subscribes");
    t_check(net.wire(0).closeCalls > 0, "the silent socket was closed");
    return { net, run };
  });
  await t_following(async () => {
    // Load: never settles; the attempt ends and a new one starts.
    const net = new t_Net();
    const run = t_start(net, { ...t_fast, timeouts: { load: 3 }, load: run => run.loads === 1 ? new Promise<void>(() => {}) : Promise.resolve() });
    await t_until(() => run.errors.includes("load_timeout"), "load timeout");
    await t_until(() => run.loads === 2 && run.handle?.isSynced === true, "the next attempt loads and syncs");
    t_check(net.wire(0).closeCalls > 0, "the socket of the timed-out load was closed");
    return { net, run };
  });
}

async function t_aHandlerThatThrowsOnEveryEventCostsAtMostMaxReloadsSpacedLoads(): Promise<void> {
  await t_following(async timers => {
    const net = new t_Net(), maxReloads = 2;
    // Every load queues one event for the handler, which fails on it.
    const run = t_start(net, {
      backoff: { base: 2, max: 64 }, maxReloads, timeouts: { connect: 90001, subscribe: 90002, load: 90003, settle: 90004, stable: 90005 },
      apply: async () => { throw new Error("poison"); },
      load: async current => { t_event(net.wire(0), "r", t_id(current.loads)); },
    });
    await t_until(() => run.errors.includes("unstable"), "unstable");
    t_check(run.loads === 1 + maxReloads, "one load and at most maxReloads reloads in the attempt: " + run.loads);
    await t_until(() => net.opens === 2, "a reconnect follows");
    // Reload spacing 2 and 4 (the delay doubles), then the reconnect backoff continues the same sequence.
    t_check(timers.waits(65).slice(0, 3).join() === "2,4,8", "reloads are spaced and the backoff continues: " + timers.waits(65).join());
    return { net, run };
  });
}

async function t_theBackoffIsAbortable(): Promise<void> {
  const timers = new t_Timers();
  timers.install();
  try {
    const net = new t_Net();
    net.plan = () => "fail";
    const run = t_start(net, { backoff: { base: 1_000_000, max: 2_000_000 } });
    await t_until(() => timers.created.some(timer => timer.ms === 1_000_000), "the backoff wait started");
    run.stop.abort();
    await run.done;
    t_check(timers.outstanding() === 0, "no timer outlives the follower");
  } finally { timers.restore(); }
}

async function t_theDelayIsKeptWhenTheServerClosesAtOnceAndResetAfterStableTime(): Promise<void> {
  await t_following(async timers => {
    const net = new t_Net();
    // The first three connections close right after the subscribed answer; the fourth stays.
    net.reply = (wire, frame, index) => {
      t_answer(wire, frame, "fresh", t_id(1000));
      if (index < 3) wire.drop();
    };
    const run = t_start(net, { backoff: { base: 3, max: 24 }, timeouts: { connect: 90001, subscribe: 90002, load: 90003, settle: 90004, stable: 50 } });
    await t_until(() => net.opens === 4 && run.handle?.isSynced === true, "the fourth connection is synced");
    t_check(timers.waits(25).join() === "3,6,12", "a server that closes at once never resets the delay: " + timers.waits(25).join());
    await t_until(() => timers.didFire(50), "the stable timer fired");
    net.wire(3).drop();
    await t_until(() => timers.waits(25).length === 4, "the next backoff wait");
    t_check(timers.waits(25).join() === "3,6,12,3", "stable time resets the delay: " + timers.waits(25).join());
    return { net, run };
  });
}

async function t_followerNeverSendsAPositionFromAnUnsyncedHandle(): Promise<void> {
  // A reload that fails after a live resync: the handle is unsynced when the attempt ends.
  await t_following(async () => {
    const net = new t_Net();
    const run = t_start(net, { ...t_fast, load: async current => { if (current.loads === 2) throw new Error("load failed"); } });
    const first = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    t_event(first, "r", t_id(1));
    await t_until(() => run.handle?.position === t_id(1), "a position exists");
    t_resync(first, "r");
    await t_until(() => run.errors.includes("load failed"), "the reload failed");
    const second = await net.connected(1);
    t_check(second.lastSubscribe().resume === undefined && second.lastSubscribe().replay === 0, "a fresh start, not the position of an unsynced handle: " + JSON.stringify(second.lastSubscribe()));
    return { net, run };
  });
  // A position from an earlier attempt is not kept when a later attempt ends unsynced.
  await t_following(async () => {
    const net = new t_Net();
    const run = t_start(net, { ...t_fast, load: async current => { if (current.loads === 2) throw new Error("load failed"); } });
    const first = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    t_event(first, "r", t_id(1));
    await t_until(() => run.handle?.position === t_id(1), "a position exists");
    first.drop();
    const second = await net.connected(1);
    t_check(second.lastSubscribe().resume === t_id(1), "the synced position is resumed");
    t_resync(second, "r");
    await t_until(() => run.errors.includes("load failed"), "the reload failed");
    const third = await net.connected(2);
    t_check(third.lastSubscribe().resume === undefined && third.lastSubscribe().replay === 0, "the older position is not reused: " + JSON.stringify(third.lastSubscribe()));
    return { net, run };
  });
  // An overflow ends the attempt and the next one starts fresh.
  await t_following(async () => {
    const net = new t_Net(), gate = t_gate();
    let hold = false;
    const run = t_start(net, { ...t_fast, load: async () => { if (hold) await gate.promise; } });
    const first = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    t_event(first, "r", t_id(1));
    await t_until(() => run.handle?.position === t_id(1), "a position exists");
    hold = true;
    t_resync(first, "r");
    await t_until(() => run.loads === 2, "the reload started");
    for (let i = 2; i <= 6; i++) t_event(first, "r", t_id(i));
    const second = await net.connected(1);
    t_check(second.lastSubscribe().resume === undefined && second.lastSubscribe().replay === 0, "an overflow reconnects fresh: " + JSON.stringify(second.lastSubscribe()));
    gate.release();
    return { net, run };
  });
}

async function t_followerWaitsForHandlersOfAnEarlierAttemptBeforeConnecting(): Promise<void> {
  await t_following(async () => {
    const net = new t_Net(), hang = t_gate();
    const run = t_start(net, { backoff: { base: 1, max: 2 }, timeouts: { settle: 3 }, apply: () => hang.promise });
    const first = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    t_event(first, "r", t_id(1));
    await t_until(() => run.applied.length === 1, "the handler started and hangs");
    first.drop();
    await t_until(() => run.errors.filter(code => code === "settle_timeout").length >= 2, "each try reports settle_timeout");
    t_check(net.opens === 1 && run.loads === 1, "no connection and no load while the earlier handler is in flight");
    hang.release();
    await t_until(() => net.opens === 2, "connects once the handler settled");
    return { net, run };
  });
}

export const t_scenarios: Readonly<Record<string, () => Promise<void>>> = {
  t_freshIsUnsyncedUntilTheTokenIsSynced,
  t_resyncAnswerWithoutHeadHasNoPosition,
  t_liveResyncUnsyncsAndReportsEveryTime,
  t_handlerFailureUnsyncsAndDropsItsEvent,
  t_overflowDiscardsTheInboxAndUnsyncs,
  t_eventsAreHeldUntilSyncedThenAppliedInOrderOneAtATime,
  t_positionAdvancesOnlyPastCompletedOwnScopeEvents,
  t_resumedKeepsTheSentIdUntilAHandlerCompletes,
  t_aSyncTokenFailsAfterEveryCauseThatFollowsIt,
  t_syncTokenWaitsForHandlersAndTheirWriteCannotLandAfterTheLoad,
  t_aHandlerThatNeverSettlesTimesTheWaitOut,
  t_lateFailureOfAnAbandonedHandlerAdvancesTheGeneration,
  t_replayReachesOnlyTheHandleThatAskedForIt,
  t_framesOfAChannelWithoutHistoryAreValidated,
  t_runtimeRefusesWhatTheTypesRefuse,
  t_followerSurvivesAFailedTicketConnectAndSubscribe,
  t_followerResumesAfterAMidStreamCloseAndReceivesOnlyTheMissedEvents,
  t_followerReloadsAfterALiveResyncWithANewToken,
  t_followerAbandonsALoadThatNeverSettlesWhenTheSocketCloses,
  t_followerHonoursTheConnectSubscribeAndLoadTimeouts,
  t_aHandlerThatThrowsOnEveryEventCostsAtMostMaxReloadsSpacedLoads,
  t_theBackoffIsAbortable,
  t_theDelayIsKeptWhenTheServerClosesAtOnceAndResetAfterStableTime,
  t_followerNeverSendsAPositionFromAnUnsyncedHandle,
  t_followerWaitsForHandlersOfAnEarlierAttemptBeforeConnecting,
};

// Runs the named scenarios (all when none is named) one after the other and
// throws one error that lists every failure.
export async function t_runScenarios(names: readonly string[] = []): Promise<void> {
  const failures: string[] = [];
  for (const [name, run] of Object.entries(t_scenarios)) {
    if (names.length !== 0 && !names.includes(name)) continue;
    try { await run(); console.log("ok " + name); }
    catch (error) { failures.push("FAIL " + name + ": " + (error instanceof Error ? error.message : String(error))); }
  }
  if (failures.length !== 0) throw new Error(failures.join("\n"));
}
