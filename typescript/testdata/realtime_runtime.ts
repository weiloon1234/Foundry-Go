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
function t_position(n: number): RealtimeResumePosition {
  return t_id(n) as RealtimeResumePosition;
}
async function t_flush(): Promise<void> {
  for (let i = 0; i < 30; i++) await Promise.resolve();
}
async function t_until(condition: () => boolean, what: string, tries = 20000): Promise<void> {
  for (let i = 0; i < tries; i++) {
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
  failListen = false;
  private receiver: ((text: string) => void) | undefined;
  private closer: (() => void) | undefined;
  send(text: string): void {
    const frame = JSON.parse(text) as t_Frame;
    this.sent.push(frame);
    this.respond?.(frame);
  }
  listen(receive: (text: string | Uint8Array) => void, closed: () => void): () => void {
    if (this.failListen) throw new Error("listen failed");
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
function t_unsubscribe(wire: t_Wire, handle: t_Updates): Promise<void> {
  const result = handle.unsubscribe();
  const frame = t_at(wire.sent.filter(sent => sent.action === "unsubscribe"), wire.sent.filter(sent => sent.action === "unsubscribe").length - 1);
  wire.push({ type: "unsubscribed", id: frame.id, ...t_scope(frame) });
  return result;
}
// Resolves the code a promise settles with; "resolved" for a value. A promise that stays pending fails the scenario.
async function t_settlesWith(work: Promise<unknown>, what: string): Promise<string> {
  let code: string | undefined;
  work.then(() => { code = "resolved"; }, (error: unknown) => { code = t_code(error); });
  await t_until(() => code !== undefined, what + " settles", 1500);
  return code ?? "";
}
async function t_closedCode(realtime: Realtime): Promise<string> {
  let code: string | undefined;
  realtime.closed.then(error => { code = error.code; });
  await t_until(() => code !== undefined, "closed resolves", 1500);
  return code ?? "";
}
function t_resync(wire: t_Wire, room: string | undefined): void {
  wire.push({ type: "resync", channel: "updates", ...(room === undefined ? {} : { room }) });
}

function t_open(): { wire: t_Wire; realtime: Realtime; errors: string[] } {
  const wire = new t_Wire(), errors: string[] = [];
  const realtime = createRealtime(wire, { onError: error => { errors.push(t_code(error)); } });
  return { wire, realtime, errors };
}
async function t_subscribe(wire: t_Wire, handle: t_Updates, status: RealtimeSubscriptionStatus, head?: string, options?: RealtimeResumableSubscribeOptions): Promise<RealtimeResumableSubscribeResult> {
  const result = handle.subscribe(options);
  t_answer(wire, wire.lastSubscribe(), status, head);
  return result;
}
async function t_sync(handle: t_Updates): Promise<void> {
  handle.synced(await handle.syncToken());
}
function t_reasons(handle: t_Updates): RealtimeUnsyncedReason[] {
  const reasons: RealtimeUnsyncedReason[] = [];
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
  t_check(t_throws(() => room.synced({} as RealtimeSyncToken)) === "not_subscribed", "synced before an answer");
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
  // The value Math.random returns while installed (1 makes the full-jitter delay equal to the delay itself).
  pinned = 1;
  // Timers asking for at most this many ms really wait 1 ms; the recorded value stays what was asked for.
  compressBelow = 0;
  install(): void {
    Reflect.set(globalThis, "setTimeout", (callback: () => void, ms?: number) => {
      const handle: unknown = t_realSetTimeout(() => { this.live.delete(handle); this.fired.add(handle); callback(); }, (ms ?? 0) <= this.compressBelow ? 1 : ms);
      this.created.push({ ms: ms ?? 0, handle }); this.live.add(handle);
      return handle;
    });
    Reflect.set(globalThis, "clearTimeout", (handle: never) => { this.live.delete(handle); t_realClearTimeout(handle); });
    // Full jitter is random in [0, delay]; pinning it makes the delay itself observable.
    Reflect.set(Math, "random", () => this.pinned);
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
  brokenListen: (index: number) => boolean = () => false;
  open = async (signal: AbortSignal): Promise<Realtime> => {
    const index = this.opens++;
    this.signals.push(signal);
    const mode = this.plan(index);
    if (mode === "fail") throw new Error("open " + index);
    const make = (): Realtime => {
      const wire = new t_Wire();
      wire.failListen = this.brokenListen(index);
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
  apply?: (id: string, info: RealtimeResumableEventInfo) => Promise<void>;
  timeouts?: { connect?: number; subscribe?: number; load?: number; settle?: number; stable?: number };
  backoff?: { base?: number; max?: number };
  maxReloads?: number;
  silent?: boolean;
  // Replaces the recording observer; its return value is the application's own.
  onError?: (error: Error) => void;
}
// Counts the abort listeners that are registered on a signal and not yet removed or fired.
function t_spyListeners(signal: AbortSignal): () => number {
  const live = new Set<EventListener>(), wrapped = new Map<EventListener, EventListener>();
  const add = signal.addEventListener.bind(signal), remove = signal.removeEventListener.bind(signal);
  Reflect.set(signal, "addEventListener", (type: string, listener: EventListener, options?: AddEventListenerOptions) => {
    const once: EventListener = event => { live.delete(listener); listener(event); };
    wrapped.set(listener, once); live.add(listener); add(type, once, options);
  });
  Reflect.set(signal, "removeEventListener", (type: string, listener: EventListener, options?: EventListenerOptions) => {
    live.delete(listener); remove(type, wrapped.get(listener) ?? listener, options);
  });
  return () => live.size;
}
interface t_Run {
  readonly errors: string[];
  // How many loads had started when each error was reported.
  readonly loadsAtError: number[];
  readonly listeners: () => number;
  readonly applied: string[];
  readonly loadSignals: AbortSignal[];
  readonly stop: AbortController;
  handle: t_Updates | undefined;
  loads: number;
  done: Promise<void>;
}
function t_start(net: t_Net, settings: t_RunSettings = {}): t_Run {
  const stop = new AbortController();
  const run: t_Run = { errors: [], loadsAtError: [], listeners: t_spyListeners(stop.signal), applied: [], loadSignals: [], stop, handle: undefined, loads: 0, done: Promise.resolve() };
  run.done = followRealtime<Realtime, t_Updates>({
    signal: run.stop.signal,
    open: signal => net.open(signal),
    channel: realtime => { const handle = realtime.channels.updates("r"); run.handle = handle; return handle; },
    attach: handle => {
      handle.on.updated(async (_payload, info) => {
        run.applied.push(info.messageID);
        await settings.apply?.(info.messageID, info);
      });
    },
    load: async signal => {
      run.loads++; run.loadSignals.push(signal);
      await settings.load?.(run, signal);
    },
    ...(settings.onError !== undefined ? { onError: settings.onError } : settings.silent === true ? {} : { onError: (error: Error) => { run.errors.push(t_code(error)); run.loadsAtError.push(run.loads); } }),
    ...(settings.timeouts === undefined ? {} : { timeouts: settings.timeouts }),
    ...(settings.backoff === undefined ? {} : { backoff: settings.backoff }),
    ...(settings.maxReloads === undefined ? {} : { maxReloads: settings.maxReloads }),
  });
  return run;
}
const t_fast = { backoff: { base: 1, max: 4 } };
// A load that runs until its signal aborts, the way a load that honours its signal behaves.
function t_untilAborted(signal: AbortSignal): Promise<void> {
  return new Promise<void>(resolve => { signal.addEventListener("abort", () => { resolve(); }, { once: true }); });
}

// Runs a follower scenario with spied timers; afterwards no timer is pending and
// every socket that was opened has been closed.
interface t_Stage { readonly net: t_Net; readonly run: t_Run; readonly after?: () => Promise<void> }
async function t_following(scenario: (timers: t_Timers) => Promise<t_Stage>): Promise<void> {
  const timers = new t_Timers();
  timers.install();
  try {
    const { net, run, after } = await scenario(timers);
    let finished = false, failure: unknown;
    run.done.then(() => { finished = true; }, (error: unknown) => { finished = true; failure = error; });
    run.stop.abort();
    await t_until(() => finished, "the follower settles after an abort", 1500);
    t_check(failure === undefined, "the follower rejected: " + t_code(failure));
    if (after) await after();
    t_check(timers.outstanding() === 0, "timers pending after the follower settled: " + timers.outstanding());
    t_check(net.allClosed(), "a socket was left open");
    t_check(run.listeners() === 0, "abort listeners left on the follower's signal: " + run.listeners());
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
    t_check(run.errors.join() === "open 0,open 1,unavailable", "each failure was reported once and the follower's own close was not: " + run.errors.join());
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
    const run = t_start(net, { ...t_fast, load: (_run, signal) => t_untilAborted(signal) });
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
    const run = t_start(net, { ...t_fast, timeouts: { load: 3 }, load: (run, signal) => run.loads === 1 ? t_untilAborted(signal) : Promise.resolve() });
    await t_until(() => run.errors.includes("load_timeout"), "load timeout");
    await t_until(() => run.loads === 2 && run.handle?.isSynced === true, "the next attempt loads and syncs");
    t_check(net.wire(0).closeCalls > 0, "the socket of the timed-out load was closed");
    return { net, run };
  });
}

// Audit 3 claim 9. followRealtime "Settles when the signal aborts." A load that
// aborts the caller's signal synchronously, before it returns a pending promise,
// must still end the attempt and close its socket without waiting for that load.
async function t_followerSettlesWhenALoadAbortsTheParentSignalSynchronously(): Promise<void> {
  const timers = new t_Timers(), gate = t_gate();
  timers.install();
  try {
    const net = new t_Net();
    const run = t_start(net, { ...t_fast, load: async current => { current.stop.abort(); await gate.promise; } });
    let finished = false;
    run.done.then(() => { finished = true; }, () => { finished = true; });
    await t_until(() => run.loads === 1, "the load started");
    await t_until(() => finished, "the follower settles after its signal aborted inside load, while the load is still pending", 300);
    t_check(net.allClosed(), "a socket was left open");
  } finally { gate.release(); await t_flush(); timers.restore(); }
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
    let finished = false;
    run.done.then(() => { finished = true; }, () => { finished = true; });
    run.stop.abort();
    await t_until(() => finished, "the follower settles at once when its signal aborts mid-wait", 1500);
    t_check(timers.outstanding() === 0, "no timer outlives the follower");
    t_check(run.listeners() === 0, "no listener outlives the follower: " + run.listeners());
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
    const net = new t_Net();
    let hold = false;
    const run = t_start(net, { ...t_fast, load: async (_run, signal) => { if (hold) await t_untilAborted(signal); } });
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

// ---- fix round: loads, options, observer, handle edges -----------------------------

async function t_anAbandonedLoadFinishesBeforeTheNextLoadStarts(): Promise<void> {
  await t_following(async timers => {
    const net = new t_Net(), late = t_gate(), log: string[] = [];
    // Load 2 ignores its signal and resolves late; load 3 is fast. Load 3 must not start before load 2 wrote.
    const run = t_start(net, { ...t_fast, timeouts: { settle: 88888 }, load: async current => {
      log.push("start " + current.loads);
      if (current.loads === 2) { await late.promise; log.push("write 2"); }
    } });
    const wire = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced after the first load");
    t_resync(wire, "r");
    await t_until(() => run.loads === 2, "the second load started");
    const stale = t_at(run.loadSignals, 1);
    t_resync(wire, "r");
    t_check(stale.aborted, "the second load was abandoned");
    await t_until(() => timers.created.some(timer => timer.ms === 88888), "the follower waits for the abandoned load");
    t_check(run.loads === 2 && run.handle?.isSynced === false, "no newer load while the older one may still write: " + log.join());
    late.release();
    await t_until(() => run.loads === 3 && run.handle?.isSynced === true, "the third load ran and synced");
    t_check(log.join() === "start 1,start 2,write 2,start 3", "the late write precedes the newer load: " + log.join());
    return { net, run };
  });
}

async function t_anAbandonedLoadThatNeverSettlesStallsTheFollowerAndIsReported(): Promise<void> {
  await t_following(async () => {
    const net = new t_Net(), stuck = t_gate();
    const run = t_start(net, { ...t_fast, timeouts: { settle: 3 }, load: async current => { if (current.loads === 2) await stuck.promise; } });
    const wire = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    t_resync(wire, "r");
    await t_until(() => run.loads === 2, "the load that will hang");
    t_resync(wire, "r");
    await t_until(() => run.errors.filter(code => code === "settle_timeout").length >= 2, "each try reports settle_timeout: " + run.errors.join());
    t_check(run.loads === 2 && net.opens === 1, "no load and no connection while the older load may still write: " + run.loads + "/" + net.opens);
    stuck.release();
    await t_until(() => net.opens === 2 && run.loads === 3 && run.handle?.isSynced === true, "the follower continues once the load settled");
    return { net, run };
  });
}

async function t_followerOptionsAreValidatedAtOnce(): Promise<void> {
  const refused: readonly (readonly [string, t_RunSettings, string])[] = [
    ["backoff base 0", { backoff: { base: 0 } }, "backoff"],
    ["backoff max below base", { backoff: { base: 10, max: 5 } }, "backoff"],
    ["backoff max 0", { backoff: { base: 1, max: 0 } }, "backoff"],
    ["stable 0", { timeouts: { stable: 0 } }, "timeout"],
    ["connect 0", { timeouts: { connect: 0 } }, "timeout"],
    ["subscribe 0", { timeouts: { subscribe: 0 } }, "timeout"],
    ["load 0", { timeouts: { load: 0 } }, "timeout"],
    ["settle 0", { timeouts: { settle: 0 } }, "timeout"],
    ["a timeout that is not an integer", { timeouts: { load: 1.5 } }, "timeout"],
    ["maxReloads 0", { maxReloads: 0 }, "max_reloads"],
    ["maxReloads negative", { maxReloads: -1 }, "max_reloads"],
  ];
  for (const [name, settings, code] of refused) {
    const net = new t_Net(), run = t_start(net, settings);
    let result: string | undefined; run.done.then(() => { result = "resolved"; }, (error: unknown) => { result = t_code(error); });
    await t_flush();
    const seen = result; // before any cleanup: the rejection must come at once
    run.stop.abort();
    await t_until(() => result !== undefined, name + ": the follower ends after an abort", 1500);
    t_check(seen === code && net.opens === 0, name + ": rejects at once with " + code + ", got " + String(seen) + " after " + net.opens + " opens");
  }
  // The smallest valid values start the loop.
  const net = new t_Net(), run = t_start(net, { backoff: { base: 1, max: 1 }, maxReloads: 1, timeouts: { connect: 1000, subscribe: 1000, load: 1000, settle: 1000, stable: 1 } });
  await t_until(() => run.handle?.isSynced === true, "the smallest valid values run");
  run.stop.abort(); await run.done;
}

async function t_followerReportsWhyEveryAttemptEnded(): Promise<void> {
  // A transport whose listen throws, then a healthy one.
  await t_following(async () => {
    const net = new t_Net(); net.brokenListen = index => index === 0;
    const run = t_start(net, t_fast);
    await t_until(() => run.handle?.isSynced === true && net.opens === 2, "the second attempt syncs");
    t_check(run.errors.join() === "listen_failed", "a transport that cannot listen is reported: " + run.errors.join());
    return { net, run };
  });
  // The server closes the connection, then a protocol violation closes the next one.
  await t_following(async () => {
    const net = new t_Net(), run = t_start(net, t_fast);
    const first = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    first.drop();
    const second = await net.connected(1);
    await t_until(() => run.handle?.isSynced === true, "synced again (resumed: no reload)");
    t_check(run.errors.join() === "closed", "a closing connection is reported once: " + run.errors.join());
    second.push({ type: "bogus" });
    await t_until(() => net.opens === 3, "the follower reconnects");
    t_check(run.errors.join() === "closed,malformed", "the close reason of a protocol violation: " + run.errors.join());
    return { net, run };
  });
  // An overflow ends the attempt with its own error.
  await t_following(async () => {
    const net = new t_Net();
    let hold = false;
    const run = t_start(net, { ...t_fast, load: async (_run, signal) => { if (hold) await t_untilAborted(signal); } });
    const wire = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    hold = true; t_resync(wire, "r");
    await t_until(() => run.loads === 2, "the reload started");
    for (let i = 1; i <= 5; i++) t_event(wire, "r", t_id(i));
    await t_until(() => run.errors.includes("overflow"), "overflow reported: " + run.errors.join());
    return { net, run };
  });
  // Without an observer the loop behaves the same.
  await t_following(async () => {
    const net = new t_Net(); net.plan = index => index < 2 ? "fail" : "ok";
    const run = t_start(net, { ...t_fast, silent: true });
    await t_until(() => run.handle?.isSynced === true, "synced without an observer");
    t_check(run.errors.length === 0 && net.opens === 3, "no observer, same loop");
    return { net, run };
  });
}

async function t_anErrorWithoutAnIdDoesNotEndTheReplayWindow(): Promise<void> {
  const { wire, realtime, errors } = t_open(), room = realtime.channels.updates("r"), seen = t_record(room);
  let reason: string | undefined; realtime.closed.then(error => { reason = error.code; });
  const result = room.subscribe({ resume: t_position(5) });
  t_answer(wire, wire.lastSubscribe(), "resumed", t_id(9));
  wire.push({ type: "error", code: "rate_limited" });
  t_event(wire, "r", t_id(6), true); t_event(wire, "r", t_id(7), true);
  await result; await t_flush();
  t_check(reason === undefined && seen.join() === t_id(6) + "," + t_id(7), "the replay continues after an uncorrelated error: " + String(reason) + " " + seen.join());
  t_check(errors.includes("rate_limited"), "and the error is reported");

  // An error that answers an operation does end the window.
  const other = t_open(), again = other.realtime.channels.updates("r"), second = other.realtime.channels.updates("x");
  const pending = second.subscribe().catch((error: unknown) => t_code(error));
  const secondFrame = other.wire.lastSubscribe();
  const answered = again.subscribe({ resume: t_position(5) });
  t_answer(other.wire, other.wire.lastSubscribe(), "resumed", t_id(9));
  other.wire.push({ type: "error", id: secondFrame.id, ...t_scope(secondFrame), code: "rate_limited" });
  await answered;
  t_check(await pending === "rate_limited", "the error rejected the other subscribe");
  t_event(other.wire, "r", t_id(6), true);
  t_check(await t_closedCode(other.realtime) === "protocol", "a replayed frame after an answering error is outside any window");
}

async function t_aFailedSubscribeLeavesNoPosition(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r");
  await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
  await t_unsubscribe(wire, room);
  t_check(room.position === t_id(5), "after unsubscribe the position stays as it was");
  const result = room.subscribe({ resume: t_position(5) }).catch((error: unknown) => t_code(error));
  const frame = wire.lastSubscribe();
  wire.push({ type: "error", id: frame.id, ...t_scope(frame), code: "rate_limited" });
  t_check(await result === "rate_limited", "the second subscribe failed");
  t_check(room.position === undefined && !room.isSynced, "a handle that is not subscribed offers no position: " + String(room.position));
  t_check(await t_rejects(() => room.syncToken()) === "not_subscribed", "and no token");
}

async function t_closeSettlesPendingSyncTokenAndSettledWaitsAtOnce(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), signals: AbortSignal[] = [];
  room.on.updated((_payload, info) => { signals.push(info.signal); return new Promise<void>(() => {}); });
  await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
  t_event(wire, "r", t_id(1));
  await t_flush();
  const token = room.syncToken({ timeout: 2_000_000 }), settled = room.settled({ timeout: 2_000_000 });
  await t_flush();
  const tokenCode = t_settlesWith(token, "syncToken"), settledCode = t_settlesWith(settled, "settled");
  realtime.close();
  t_check(t_at(signals, 0).aborted, "closing aborts the signal of the handler in flight");
  t_check(await tokenCode === "closed", "a pending syncToken rejects with closed");
  t_check(await settledCode === "closed", "a pending settled rejects with closed");
}

// ---- fix round: tests for rules that had none ---------------------------------

async function t_theBackoffWaitIsJitteredWithinItsDelay(): Promise<void> {
  for (const random of [0.25, 0.75]) {
    const timers = new t_Timers();
    timers.pinned = random; timers.compressBelow = 5000; timers.install();
    try {
      const net = new t_Net(); net.plan = () => "fail";
      const run = t_start(net, { backoff: { base: 1000, max: 4000 } });
      await t_until(() => timers.waits(5000).length >= 3, "three backoff waits");
      run.stop.abort(); await run.done;
      const waits = timers.waits(5000).slice(0, 3);
      t_check(waits.join() === [1000, 2000, 4000].map(delay => Math.round(random * delay)).join(), "random " + random + ": the wait is random times the delay: " + waits.join());
      t_check(timers.outstanding() === 0, "no timer left");
    } finally { timers.restore(); }
  }
}

async function t_anAbortFromTheCallerEndsEveryKindOfWait(): Promise<void> {
  // Connect: open never settles; what it returns late is closed.
  await t_following(async () => {
    const net = new t_Net(); net.plan = () => "hang";
    const run = t_start(net, t_fast);
    await t_until(() => net.opens === 1, "open is waiting");
    return { net, run, after: async () => {
      t_check(t_at(net.signals, 0).aborted && net.opens === 1, "the signal handed to open was aborted and nothing reconnects");
      net.late.forEach(release => release());
      await t_until(() => net.wires.length === 1 && net.wire(0).closeCalls > 0, "the realtime that open returns late is closed");
    } };
  });
  // Subscribe: the server never answers.
  await t_following(async () => {
    const net = new t_Net(); net.reply = () => {};
    const run = t_start(net, t_fast);
    await net.connected(0);
    return { net, run, after: async () => { t_check(net.opens === 1 && net.wire(0).closeCalls > 0, "the silent socket was closed"); } };
  });
  // Load: never settles.
  await t_following(async () => {
    const net = new t_Net();
    const run = t_start(net, { ...t_fast, load: (_run, signal) => t_untilAborted(signal) });
    await t_until(() => run.loads === 1, "the load started");
    return { net, run, after: async () => { t_check(t_at(run.loadSignals, 0).aborted && net.wire(0).closeCalls > 0, "the load was abandoned and the socket closed"); } };
  });
  // The settle wait for the handlers of an earlier attempt.
  await t_following(async timers => {
    const net = new t_Net(), hang = t_gate();
    const run = t_start(net, { ...t_fast, timeouts: { settle: 77777 }, apply: () => hang.promise });
    const first = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    t_event(first, "r", t_id(1));
    await t_until(() => run.applied.length === 1, "the handler hangs");
    first.drop();
    await t_until(() => timers.created.some(timer => timer.ms === 77777), "the follower waits for the earlier handler");
    return { net, run, after: async () => { t_check(net.opens === 1, "no connection after the abort"); } };
  });
  // The syncToken wait for a handler of the current attempt.
  await t_following(async timers => {
    const net = new t_Net(), hang = t_gate();
    const run = t_start(net, { ...t_fast, timeouts: { settle: 66666 }, apply: () => hang.promise });
    const wire = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    t_event(wire, "r", t_id(1));
    await t_until(() => run.applied.length === 1, "the handler hangs");
    t_resync(wire, "r");
    await t_until(() => timers.created.some(timer => timer.ms === 66666), "syncToken waits for the handler");
    return { net, run, after: async () => { t_check(run.loads === 1 && net.wire(0).closeCalls > 0, "no second load, socket closed"); } };
  });
  // The spacing pause between reloads.
  await t_following(async timers => {
    const net = new t_Net();
    const run = t_start(net, { backoff: { base: 80000, max: 80000 } });
    const wire = await net.connected(0);
    await t_until(() => run.handle?.isSynced === true, "synced");
    t_resync(wire, "r");
    await t_until(() => timers.created.some(timer => timer.ms === 80000), "the spacing pause started");
    return { net, run, after: async () => { t_check(run.loads === 1, "no reload after the abort"); } };
  });
  // The follower's listeners do not pile up over attempts.
  await t_following(async () => {
    const net = new t_Net(); net.plan = index => index < 3 ? "fail" : "ok";
    const run = t_start(net, t_fast);
    await t_until(() => run.handle?.isSynced === true, "synced on the fourth attempt");
    t_check(run.listeners() === 1, "only the running attempt listens: " + run.listeners());
    return { net, run };
  });
}

async function t_theSyncedDrainIsSafeAgainstItsHandlers(): Promise<void> {
  const ids = (list: readonly number[]): string => list.map(t_id).join();
  // A handler that asks for a token while the backlog drains.
  {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), seen: string[] = [], tokens: Promise<RealtimeSyncToken>[] = [];
    room.on.updated(async (_payload, info) => { seen.push(info.messageID); if (info.messageID === t_id(1)) tokens.push(room.syncToken()); });
    await t_subscribe(wire, room, "fresh", t_id(7));
    t_event(wire, "r", t_id(1)); t_event(wire, "r", t_id(2));
    room.synced(await room.syncToken());
    await t_flush();
    t_check(seen.join() === ids([1, 2]) && room.position === t_id(2), "the drain continued: " + seen.join());
    t_check(t_len(tokens) === 1, "the handler asked for one token");
    const token = await t_at(tokens, 0);
    t_check(t_throws(() => room.synced(token)) === "", "a token taken during the drain is valid: no cause happened after it");
  }
  // A handler that throws synchronously during the drain.
  {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), reasons = t_reasons(room), seen: string[] = [];
    room.on.updated((_payload, info) => { seen.push(info.messageID); if (info.messageID === t_id(1)) throw new Error("boom"); return Promise.resolve(); });
    await t_subscribe(wire, room, "fresh", t_id(7));
    t_event(wire, "r", t_id(1)); t_event(wire, "r", t_id(2));
    const token = await room.syncToken();
    room.synced(token);
    await t_flush();
    t_check(seen.join() === ids([1]) && !room.isSynced && reasons.join() === "fresh,handler_failed", "the failure unsynced the handle and held the rest: " + seen.join() + " " + reasons.join());
    await t_sync(room);
    await t_flush();
    t_check(seen.join() === ids([1, 2]) && room.position === t_id(2), "the held event runs after the next sync: " + seen.join());
  }
  // A handler that unsubscribes while the backlog drains: the rest is discarded.
  {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), seen: string[] = [];
    wire.respond = frame => { if (frame.action === "unsubscribe") wire.push({ type: "unsubscribed", id: frame.id, ...t_scope(frame) }); };
    room.on.updated(async (_payload, info) => { seen.push(info.messageID); if (info.messageID === t_id(1)) void room.unsubscribe(); });
    await t_subscribe(wire, room, "fresh", t_id(7));
    t_event(wire, "r", t_id(1)); t_event(wire, "r", t_id(2));
    room.synced(await room.syncToken());
    await t_flush();
    t_check(seen.join() === ids([1]) && !room.isSynced, "events after the unsubscribe are discarded: " + seen.join());
    t_check(room.position === t_id(7), "the position is the one before the event whose handler unsubscribed: " + String(room.position));
    t_check(await t_rejects(() => room.syncToken()) === "not_subscribed", "no token after the unsubscribe");
  }
  // A frame that arrives while a handler runs keeps its place in the queue.
  {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), seen: string[] = [];
    room.on.updated(async (_payload, info) => { seen.push(info.messageID); if (info.messageID === t_id(1)) t_event(wire, "r", t_id(3)); });
    await t_subscribe(wire, room, "fresh", t_id(7));
    t_event(wire, "r", t_id(1)); t_event(wire, "r", t_id(2));
    room.synced(await room.syncToken());
    await t_flush();
    t_check(seen.join() === ids([1, 2, 3]) && room.position === t_id(3), "the frame of the drain is applied after the held ones: " + seen.join());
  }
}

async function t_unsubscribeWhileSyncedFreezesThePositionAndDiscardsTheInbox(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gate = t_gate(), seen: string[] = [], signals: AbortSignal[] = [];
  room.on.updated(async (_payload, info) => { seen.push(info.messageID); if (info.messageID === t_id(2)) { signals.push(info.signal); await gate.promise; } });
  await t_subscribe(wire, room, "fresh", t_id(7));
  await t_sync(room);
  t_event(wire, "r", t_id(1)); await t_flush();
  t_event(wire, "r", t_id(2)); t_event(wire, "r", t_id(3)); await t_flush();
  t_check(room.position === t_id(1) && seen.join() === [1, 2].map(t_id).join(), "event 2 runs, event 3 waits");
  t_check(!t_at(signals, 0).aborted, "the handler in flight is running");
  await t_unsubscribe(wire, room);
  t_check(t_at(signals, 0).aborted, "the unsubscribe aborts the signal of the handler in flight");
  t_check(!room.isSynced && room.position === t_id(1), "the position is frozen at the last completed event: " + String(room.position));
  t_check(await t_rejects(() => room.syncToken()) === "not_subscribed", "no token");
  gate.release(); await t_flush();
  t_check(seen.join() === [1, 2].map(t_id).join() && room.position === t_id(1), "the inbox was discarded and the late completion moves nothing: " + seen.join() + " " + String(room.position));
}

async function t_aLateHandlerFailureAfterTheHandleEndedReportsNothingAndChangesNothing(): Promise<void> {
  // After an unsubscribe.
  {
    const { wire, realtime, errors } = t_open(), room = realtime.channels.updates("r"), gate = t_gate();
    room.on.updated(async () => { await gate.promise; });
    const reasons = t_reasons(room);
    await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
    t_event(wire, "r", t_id(1)); await t_flush();
    await t_unsubscribe(wire, room);
    gate.fail(); await t_flush();
    t_check(reasons.length === 0 && errors.includes("callback_failed"), "no unsync report for an ended handle, the failure itself is reported: " + reasons.join());
    t_check(!room.isSynced && await t_rejects(() => room.syncToken()) === "not_subscribed" && room.position === t_id(5), "the handle stays ended");
  }
  // While a new subscribe waits for its answer.
  {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gate = t_gate(), reasons = t_reasons(room);
    room.on.updated(async () => { await gate.promise; });
    await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
    t_event(wire, "r", t_id(1)); await t_flush();
    await t_unsubscribe(wire, room);
    const result = room.subscribe({ resume: t_position(5) });
    gate.fail(); await t_flush();
    t_check(reasons.length === 0 && !room.isSynced, "a late failure does not unsync a handle that is not subscribed yet");
    t_answer(wire, wire.lastSubscribe(), "fresh", t_id(9));
    await result;
    t_check(reasons.join() === "fresh", "the answer is the only report: " + reasons.join());
  }
}

async function t_anEventWithoutAHandlerAdvancesThePosition(): Promise<void> {
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r");
  await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
  t_event(wire, "r", t_id(1));
  t_check(room.position === t_id(1), "an own-scope event nobody handles counts as processed: " + String(room.position));
  t_event(wire, undefined, t_id(2));
  t_check(room.position === t_id(1), "a broadcast does not move a room position");
  const late: string[] = [];
  room.on.updated(async (_payload, info) => { late.push(info.messageID); });
  t_event(wire, "r", t_id(3)); await t_flush();
  t_check(late.join() === t_id(3) && room.position === t_id(3), "a handler registered later sees only later events");
}

async function t_afterUnstableTheNextAttemptHasOneFreeLoad(): Promise<void> {
  await t_following(async () => {
    const net = new t_Net(), maxReloads = 2;
    const run = t_start(net, {
      backoff: { base: 1, max: 2 }, maxReloads, timeouts: { stable: 90005 },
      apply: async () => { throw new Error("poison"); },
      load: async current => { t_event(t_at(net.wires, net.wires.length - 1), "r", t_id(current.loads)); },
    });
    await t_until(() => run.errors.filter(code => code === "unstable").length >= 2, "two unstable ends");
    const at = run.errors.map((code, index) => code === "unstable" ? run.loadsAtError[index] : undefined).filter(loads => loads !== undefined).slice(0, 2);
    t_check(at.join() === [1 + maxReloads, 1 + maxReloads + 1].join(), "attempt 1 loads once and reloads maxReloads times; attempt 2 gets one free load and ends at its first reload: " + at.join());
    return { net, run };
  });
}

async function t_theSeenSetForgetsTheOldestIdAtItsBound(): Promise<void> {
  // limits.deduplication_entries is 4.
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), seen = t_record(room);
  await t_subscribe(wire, room, "fresh", t_id(7));
  await t_sync(room);
  for (let i = 1; i <= 5; i++) { t_event(wire, "r", t_id(i)); await t_flush(); }
  t_event(wire, "r", t_id(2)); await t_flush();
  t_check(t_len(seen) === 5, "an id still in the set is suppressed: " + seen.join());
  t_event(wire, "r", t_id(1)); await t_flush();
  t_check(seen.length === 6 && seen[5] === t_id(1), "the oldest id was forgotten, so its repeat is delivered: " + seen.join());
}

async function t_framesWithAnUnknownMemberOrABadFlagCloseTheEngine(): Promise<void> {
  const cases: readonly (readonly [string, (wire: t_Wire, room: t_Updates) => void])[] = [
    ["event with an unknown member", wire => t_event2(wire, { extra: 1 })],
    ["event with a non-boolean replayed", wire => t_event2(wire, { replayed: "yes" })],
    ["resync with an unknown member", wire => wire.push({ type: "resync", channel: "updates", room: "r", extra: 1 })],
  ];
  for (const [name, send] of cases) {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), seen = t_record(room);
    await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
    send(wire, room);
    t_check(await t_closedCode(realtime) === "malformed" && seen.length === 0, name + ": the engine closes with malformed");
  }
  const { wire, realtime } = t_open(), room = realtime.channels.updates("r");
  const pending = room.subscribe({ replay: 0 }).catch((error: unknown) => t_code(error));
  const frame = wire.lastSubscribe();
  wire.push({ type: "subscribed", id: frame.id, ...t_scope(frame), status: "fresh", extra: 1 });
  t_check(await t_closedCode(realtime) === "malformed" && await pending === "malformed", "subscribed with an unknown member: closes, the subscribe rejects");
}
function t_event2(wire: t_Wire, extra: t_Frame): void {
  wire.push({ type: "event", channel: "updates", room: "r", event: "updated", message_id: t_id(1), payload: "x", ...extra });
}

async function t_aReplayedFrameForAnotherRoomThanItsTargetClosesTheEngine(): Promise<void> {
  const { wire, realtime } = t_open(), target = realtime.channels.updates("r"), other = realtime.channels.updates("x");
  const seenTarget = t_record(target), seenOther = t_record(other);
  await t_subscribe(wire, other, "fresh", t_id(8)); await t_sync(other);
  const result = target.subscribe({ resume: t_position(5) });
  t_answer(wire, wire.lastSubscribe(), "resumed", t_id(9));
  t_event(wire, "x", t_id(1), true);
  await result;
  t_check(await t_closedCode(realtime) === "protocol", "the replay answers one handle: a frame of another room is a violation");
  t_check(seenTarget.length === 0 && seenOther.length === 0, "and is delivered to nobody");
}

async function t_theClosedPromiseResolvesOnceWithTheFirstReason(): Promise<void> {
  const first = t_open();
  first.realtime.close();
  first.wire.push({ type: "bogus" });
  t_check(await t_closedCode(first.realtime) === "closed", "an application close resolves with closed, and a later violation changes nothing");
  t_check(first.wire.closeCalls === 1, "the transport was closed once");
  const peer = t_open();
  peer.wire.drop();
  t_check(await t_closedCode(peer.realtime) === "closed", "a closing transport resolves with closed");
  const bad = t_open();
  bad.wire.push({ type: "bogus" });
  t_check(await t_closedCode(bad.realtime) === "malformed", "a violation resolves with malformed");
  const aborting = t_open(), controller = new AbortController(), room = aborting.realtime.channels.updates("r");
  void room.subscribe({ replay: 0, signal: controller.signal }).catch(() => {});
  controller.abort();
  t_check(await t_closedCode(aborting.realtime) === "aborted", "an aborted request resolves with aborted");
  const wire = new t_Wire(); wire.failListen = true;
  t_check(await t_closedCode(createRealtime(wire, {})) === "listen_failed", "a transport that cannot listen resolves with listen_failed");
}

// ---- no handler starts after the client closed or the handle ended -----------------

function t_ackUnsubscribe(wire: t_Wire): void {
  wire.respond = frame => { if (frame.action === "unsubscribe") wire.push({ type: "unsubscribed", id: frame.id, ...t_scope(frame) }); };
}

async function t_noHandlerStartsAfterTheClientClosedOrTheHandleEnded(): Promise<void> {
  // A first handler that closes the client: the second handler of the same event is never called.
  {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gate = t_gate(), calls: string[] = [], signals: AbortSignal[] = [], waits: Promise<string>[] = [];
    room.on.updated((_payload, info) => { calls.push("first"); signals.push(info.signal); waits.push(t_settlesWith(room.settled({ timeout: 2_000_000 }), "settled")); realtime.close(); return gate.promise; });
    room.on.updated(async () => { calls.push("second"); });
    await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
    t_event(wire, "r", t_id(1)); await t_flush();
    t_check(calls.join() === "first" && t_at(signals, 0).aborted, "the second handler is not started after the first closed the client: " + calls.join());
    t_check(await t_at(waits, 0) === "closed", "a settled that waited for the handler in flight rejects with closed");
    gate.release(); await t_flush();
    t_check(await t_settlesWith(room.settled(), "settled after the first handler ended") === "resolved", "nothing is left in flight");
    t_check(calls.join() === "first" && room.position === t_id(5), "no later start, and the position did not advance: " + calls.join() + " " + String(room.position));
  }
  // A first handler that unsubscribes its handle (the answer arrives at once).
  {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gate = t_gate(), calls: string[] = [];
    t_ackUnsubscribe(wire);
    room.on.updated(() => { calls.push("first"); void room.unsubscribe(); return gate.promise; });
    room.on.updated(async () => { calls.push("second"); });
    await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
    t_event(wire, "r", t_id(1)); await t_flush();
    t_check(calls.join() === "first" && !room.isSynced, "the second handler is not started after the first unsubscribed: " + calls.join());
    gate.release(); await t_flush();
    t_check(await t_settlesWith(room.settled(), "settled") === "resolved", "nothing is left in flight");
    t_check(calls.join() === "first" && room.position === t_id(5), "no later start, and the position did not advance: " + calls.join() + " " + String(room.position));
  }
  // The same for a channel without history.
  {
    const { wire, realtime } = t_open(), chat: t_Chat = realtime.channels.chat("r"), calls: string[] = [];
    t_ackUnsubscribe(wire);
    chat.on.said(() => { calls.push("first"); void chat.unsubscribe(); });
    chat.on.said(() => { calls.push("second"); });
    const result = chat.subscribe();
    t_answer(wire, wire.lastSubscribe(), "fresh");
    await result;
    wire.push({ type: "event", channel: "chat", room: "r", event: "said", message_id: t_id(1), payload: "hi" });
    t_check(calls.join() === "first", "a handler of a channel without history does not start after the first unsubscribed: " + calls.join());
  }
  {
    const { wire, realtime } = t_open(), chat: t_Chat = realtime.channels.chat("r"), calls: string[] = [];
    chat.on.said(() => { calls.push("first"); realtime.close(); });
    chat.on.said(() => { calls.push("second"); });
    const result = chat.subscribe();
    t_answer(wire, wire.lastSubscribe(), "fresh");
    await result;
    wire.push({ type: "event", channel: "chat", room: "r", event: "said", message_id: t_id(1), payload: "hi" });
    t_check(calls.join() === "first", "a handler of a channel without history does not start after the client closed: " + calls.join());
  }
  // An event drained from the inbox after synced: the first handler closes, then unsubscribes.
  for (const ending of ["close", "unsubscribe"]) {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gate = t_gate(), calls: string[] = [];
    t_ackUnsubscribe(wire);
    room.on.updated((_payload, info) => { calls.push("first" + info.messageID.slice(-1)); if (ending === "close") realtime.close(); else void room.unsubscribe(); return gate.promise; });
    room.on.updated(async (_payload, info) => { calls.push("second" + info.messageID.slice(-1)); });
    await t_subscribe(wire, room, "fresh", t_id(7));
    t_event(wire, "r", t_id(1)); t_event(wire, "r", t_id(2));
    t_check(t_len(calls) === 0, "events wait for synced");
    room.synced(await room.syncToken());
    await t_flush();
    t_check(calls.join() === "first1", ending + ": the drained event starts no handler after the end: " + calls.join());
    gate.release(); await t_flush();
    t_check(await t_settlesWith(room.settled(), "settled") === "resolved" && calls.join() === "first1" && room.position === t_id(7), ending + ": nothing left in flight, nothing more started, position kept: " + calls.join() + " " + String(room.position));
  }
}

// Collects the promise rejections that nobody handled (Node reports them after the microtasks drain).
function t_watchUnhandled(): { readonly seen: unknown[]; stop(): void } {
  const host = Reflect.get(globalThis, "process") as { on(event: string, listener: (reason: unknown) => void): void; off(event: string, listener: (reason: unknown) => void): void };
  const seen: unknown[] = [], listener = (reason: unknown): void => { seen.push(reason); };
  host.on("unhandledRejection", listener);
  return { seen, stop: () => { host.off("unhandledRejection", listener); } };
}

async function t_followerKeepsRunningWhenTheObserverThrowsOrRejects(): Promise<void> {
  const unhandled = t_watchUnhandled();
  try {
    const rejecting = (_error: Error): Promise<never> => Promise.reject(new Error("observer rejects"));
    const throwing = (_error: Error): void => { throw new Error("observer throws"); };
    for (const [kind, onError] of [["rejects", rejecting], ["throws", throwing]] as const) {
      let calls = 0;
      await t_following(async () => {
        const net = new t_Net(); net.brokenListen = index => index < 2;
        const run = t_start(net, { ...t_fast, onError: error => { calls++; return onError(error); } });
        await t_until(() => run.handle?.isSynced === true && net.opens === 3 && calls >= 2, kind + ": the follower keeps running after the observer failed: " + calls);
        await new Promise<void>(resolve => t_realSetTimeout(resolve, 20));
        t_check(unhandled.seen.length === 0, kind + ": an observer's failure is left unhandled: " + String(unhandled.seen.length));
        return { net, run };
      });
    }
  } finally { unhandled.stop(); }
}

async function t_unsubscribeAndAFailedSubscribeSettlePendingWaits(): Promise<void> {
  // An unsubscribe: a syncToken and a settled that wait for the handler in flight end at once.
  {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gate = t_gate();
    t_ackUnsubscribe(wire);
    room.on.updated(() => gate.promise);
    await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
    t_event(wire, "r", t_id(1)); await t_flush();
    const token = t_settlesWith(room.syncToken({ timeout: 2_000_000 }), "the syncToken"), wait = t_settlesWith(room.settled({ timeout: 2_000_000 }), "the settled");
    await t_flush();
    void room.unsubscribe();
    t_check(await token === "not_subscribed" && await wait === "not_subscribed", "an unsubscribe rejects the pending waits with not_subscribed");
    gate.release(); await t_flush();
  }
  // A failed subscribe after an unsubscribe while the old handler is still in flight.
  {
    const { wire, realtime } = t_open(), room = realtime.channels.updates("r"), gate = t_gate();
    t_ackUnsubscribe(wire);
    room.on.updated(() => gate.promise);
    await t_subscribe(wire, room, "resumed", t_id(9), { resume: t_position(5) });
    t_event(wire, "r", t_id(1)); await t_flush();
    await room.unsubscribe();
    const failed = t_settlesWith(room.subscribe(), "the subscribe");
    const frame = wire.lastSubscribe();
    const wait = t_settlesWith(room.settled({ timeout: 2_000_000 }), "the settled");
    await t_flush();
    wire.push({ type: "error", id: frame.id, ...t_scope(frame), code: "unavailable" });
    t_check(await failed === "unavailable" && await wait === "not_subscribed", "a failed subscribe rejects the pending wait with not_subscribed");
    gate.release(); await t_flush();
  }
}

async function t_followerBackoffMaxDefaultsToAtLeastBase(): Promise<void> {
  await t_following(async timers => {
    const net = new t_Net(); net.brokenListen = index => index === 0;
    const run = t_start(net, { backoff: { base: 60_000 } });
    await t_until(() => timers.created.some(timer => timer.ms === 60_000), "the first backoff wait is the base: " + run.errors.join());
    t_check(!run.errors.includes("backoff"), "a base above the default max is valid: " + run.errors.join());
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
  t_followerSettlesWhenALoadAbortsTheParentSignalSynchronously,
  t_aHandlerThatThrowsOnEveryEventCostsAtMostMaxReloadsSpacedLoads,
  t_theBackoffIsAbortable,
  t_theDelayIsKeptWhenTheServerClosesAtOnceAndResetAfterStableTime,
  t_followerNeverSendsAPositionFromAnUnsyncedHandle,
  t_followerWaitsForHandlersOfAnEarlierAttemptBeforeConnecting,
  t_anAbandonedLoadFinishesBeforeTheNextLoadStarts,
  t_anAbandonedLoadThatNeverSettlesStallsTheFollowerAndIsReported,
  t_followerOptionsAreValidatedAtOnce,
  t_followerReportsWhyEveryAttemptEnded,
  t_anErrorWithoutAnIdDoesNotEndTheReplayWindow,
  t_aFailedSubscribeLeavesNoPosition,
  t_closeSettlesPendingSyncTokenAndSettledWaitsAtOnce,
  t_theBackoffWaitIsJitteredWithinItsDelay,
  t_anAbortFromTheCallerEndsEveryKindOfWait,
  t_theSyncedDrainIsSafeAgainstItsHandlers,
  t_unsubscribeWhileSyncedFreezesThePositionAndDiscardsTheInbox,
  t_aLateHandlerFailureAfterTheHandleEndedReportsNothingAndChangesNothing,
  t_anEventWithoutAHandlerAdvancesThePosition,
  t_afterUnstableTheNextAttemptHasOneFreeLoad,
  t_theSeenSetForgetsTheOldestIdAtItsBound,
  t_framesWithAnUnknownMemberOrABadFlagCloseTheEngine,
  t_aReplayedFrameForAnotherRoomThanItsTargetClosesTheEngine,
  t_theClosedPromiseResolvesOnceWithTheFirstReason,
  t_noHandlerStartsAfterTheClientClosedOrTheHandleEnded,
  t_followerKeepsRunningWhenTheObserverThrowsOrRejects,
  t_unsubscribeAndAFailedSubscribeSettlePendingWaits,
  t_followerBackoffMaxDefaultsToAtLeastBase,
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
