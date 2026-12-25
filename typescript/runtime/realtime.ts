import { ContractError, JSONNumber, WireCodec, checkAbort, immutable, integerPattern, object, ownInput, parseWire, reject, runtimePolicy, semanticID, textBytes, urlValue, uuidPattern, writeWire } from "./runtime.js";
import type { CallOptions, CodecOptions, JSONLimits, RealtimeChannel, RealtimeEvent, RuntimeDocument } from "./runtime.js";
/** Supply an already-open connection which negotiated the exported subprotocol. */
export interface RealtimeTransport {
  readonly protocol: string;
  send(text: string): void | Promise<void>;
  listen(receive: (text: string | Uint8Array) => void, closed: () => void): () => void;
  close(): void;
}
/** Event and presence payloads decode tolerantly unless strictEvents is set; published payloads stay strict. */
export interface RealtimeOptions extends CodecOptions { readonly onError?: (error: Error) => void; readonly strictEvents?: boolean }
declare const resumePositionBrand: unique symbol;
/** A compile-time brand: the id of an event the application processed, as handed out by a handle. */
export type RealtimeResumePosition = string & { readonly [resumePositionBrand]: true };
declare const syncTokenBrand: unique symbol;
/** Taken before a load, handed back to synced(): proves no unsync cause happened in between. */
export interface RealtimeSyncToken { readonly [syncTokenBrand]: true }
export type RealtimeSubscriptionStatus = "fresh" | "resumed" | "resync";
export type RealtimeUnsyncedReason = "fresh" | "resync" | "live_resync" | "handler_failed" | "overflow";
/** Subscribe options of a channel without history: neither replay nor resume exists there. */
export interface SubscribeOptions { readonly signal?: AbortSignal }
export type RealtimeResumableSubscribeOptions =
  | { readonly replay?: number; readonly resume?: never; readonly signal?: AbortSignal }
  | { readonly resume: RealtimeResumePosition; readonly replay?: never; readonly signal?: AbortSignal };
export interface PublishOptions { readonly signal?: AbortSignal; readonly onAccepted?: () => void }
/**
 * `replayed` is true for an event the server replayed after a subscribe. A replayed event may already be
 * reflected in what the application holds: after a resubscribe, or for a broadcast this client first
 * received through another room. Handlers of a channel with history must be idempotent.
 */
export interface EventInfo { readonly messageID: string; readonly replayed: boolean; readonly room?: string }
/** Event info on a channel with history: `signal` aborts at every unsync cause and at close. */
export interface RealtimeResumableEventInfo extends EventInfo { readonly signal: AbortSignal }
/**
 * Handlers of a channel with history return a promise that covers all of their work: the position moves
 * past the event only when that promise settles, so work left outside it can be lost on a resume. A
 * handler runs once per event, one event at a time, only while the handle is synced. It must be
 * idempotent (a replayed event may already be reflected, see EventInfo.replayed) and should pass
 * `info.signal` to the work it starts. Register every handler before `subscribe`: an event that arrives
 * with no handler registered counts as processed and moves the position.
 */
export type RealtimeResumableEventHandler<P> = (payload: P, info: RealtimeResumableEventInfo) => Promise<void>;
export interface PresenceMember<T> { readonly id: string; readonly data: T; readonly connections: number }
export interface PresenceChange<T> { readonly kind: "joined" | "left" | "updated"; readonly member: PresenceMember<T> }
export interface RealtimeSubscribeResult<T = never> { readonly status: "fresh"; readonly members: readonly PresenceMember<T>[] }
export interface RealtimeResumableSubscribeResult<T = never> {
  readonly status: RealtimeSubscriptionStatus; readonly head: string | undefined; readonly members: readonly PresenceMember<T>[];
}
/** Bounds a wait for handlers in flight; `timeout` in ms, default 30000 (`settle_timeout` when it elapses). */
export interface RealtimeSettleOptions { readonly signal?: AbortSignal; readonly timeout?: number }
/**
 * The state of a channel with history that the runtime owns. A position is offered only while synced.
 * Register every handler (`on.*`, `onUnsynced`) before `subscribe`: an event with no handler registered
 * moves the position. The load that follows `syncToken` must reflect at least the `head` the server
 * answered, or a later resume can skip an event the load missed.
 */
export interface RealtimeResumableHandle {
  subscribe(options?: RealtimeResumableSubscribeOptions): Promise<RealtimeResumableSubscribeResult<unknown>>;
  /** The last event this handle fully processed, only while synced (and kept as it was after unsubscribe or close); otherwise undefined. */
  readonly position: RealtimeResumePosition | undefined;
  readonly isSynced: boolean;
  /** Waits for the handlers in flight, then returns the token for `synced`. Rejects with `settle_timeout` when a handler ignores its signal, and with `closed` when the connection stops meanwhile. */
  syncToken(options?: RealtimeSettleOptions): Promise<RealtimeSyncToken>;
  settled(options?: RealtimeSettleOptions): Promise<void>;
  /** Declares the loaded state current: throws `stale_sync` when an unsync cause happened after the token was taken. */
  synced(token: RealtimeSyncToken): void;
  onUnsynced(handler: (reason: RealtimeUnsyncedReason) => void): () => void;
}
export class RealtimeError extends Error {
  constructor(readonly code: string) { super("Realtime operation failed"); this.name = "RealtimeError"; }
}
interface RealtimeRequestSettings { readonly replay?: number; readonly resume?: string; readonly signal?: AbortSignal; readonly onAccepted?: () => void }
type RealtimeEngineInfo = EventInfo & { readonly signal?: AbortSignal };
interface RealtimeQueuedEvent { readonly name: string; readonly payload: unknown; readonly messageID: string; readonly replayed: boolean; readonly room: string | undefined; readonly own: boolean }
// The sync state of a channel with history (one per RoomState). mode: "new"
// while a subscribe is unanswered, "ended" after unsubscribe, close or a failed
// subscribe; "synced" and "unsynced" while subscribed.
interface RealtimeHistoryState {
  mode: "new" | "synced" | "unsynced" | "ended"; generation: number;
  base: string | undefined; lastCompleted: string | undefined; frozen: string | undefined;
  readonly inbox: RealtimeQueuedEvent[]; flight: number; controller: AbortController | undefined; pumping: boolean;
  readonly listeners: Set<(reason: RealtimeUnsyncedReason) => void>; readonly waiters: Set<(error?: RealtimeError) => void>;
}
interface RoomState {
  readonly channel: RealtimeChannel; readonly room?: string; readonly key: string;
  phase: "idle" | "subscribing" | "subscribed" | "unsubscribing" | "disposed";
  readonly handlers: Map<string, Set<(payload: unknown, info: RealtimeEngineInfo) => unknown>>;
  readonly presence: Set<(change: PresenceChange<unknown>) => void>;
  // Ids of the frames this state has seen; cleared on every subscribe of the state.
  readonly seen: Set<string>;
  readonly history?: RealtimeHistoryState;
}
interface RealtimeAnswer { readonly members: readonly PresenceMember<unknown>[]; readonly status: RealtimeSubscriptionStatus | undefined; readonly head: string | undefined }
interface PendingOperation {
  readonly state: RoomState; readonly action: string; readonly event?: RealtimeEvent; readonly accepted?: () => void; readonly resume: string | undefined;
  wasAccepted: boolean; readonly resolve: (answer: RealtimeAnswer) => void; readonly reject: (error: Error) => void; readonly cleanup: () => void;
}
const zeroUUID = /^0{8}-0{4}-0{4}-0{4}-0{12}$/;
function timeoutMs(value = 30_000): number {
  if (!Number.isSafeInteger(value) || value < 0 || value > 2_147_483_647) throw new RealtimeError("timeout");
  return value;
}
function wireInteger(value: unknown): number {
  if (!(value instanceof JSONNumber) || !integerPattern.test(value.text)) reject("", "protocol");
  const number = Number(value.text); if (!Number.isSafeInteger(number)) reject("", "protocol"); return number;
}
function createRealtimeEngine(document: RuntimeDocument, transport: RealtimeTransport, options: RealtimeOptions) {
  const description = document.realtime;
  if (!description || transport.protocol !== description.protocol.subprotocol) { closeQuietly(transport); reject("", "protocol"); }
  const { protocol, limits } = description, responses = protocol.responses, actions = protocol.actions, codec = new WireCodec(document.types);
  // A node requires at least one wire byte. This also admits bounded presence
  // snapshots whose several payloads share one larger frame budget.
  const frameLimits: JSONLimits = { ...limits.payload, Bytes: limits.frame_bytes, Depth: runtimePolicy.maxDepth, Nodes: limits.frame_bytes, Steps: limits.frame_bytes * 2, Issues: 1 };
  const states = new Map<string, RoomState>(), pending = new Map<string, PendingOperation>(), tokens = new WeakMap<object, { readonly state: RoomState; readonly generation: number }>();
  let sequence = 0, stopped = false, detach: (() => void) | undefined, replayTarget: RoomState | undefined, resolveClosed: (error: RealtimeError) => void = () => {};
  const closed = new Promise<RealtimeError>(resolve => { resolveClosed = resolve; });
  // The server processes one frame at a time from a bounded inbound queue and
  // rate-limits every frame; stay within both instead of provoking disconnects.
  const inFlight = Math.max(1, Math.min(limits.subscriptions, limits.inbound_queue));
  const rate = { capacity: limits.message_rate.requests, perMs: limits.message_rate.requests / limits.message_rate.window_ms, tokens: limits.message_rate.requests, last: Date.now() };
  const takeToken = (): boolean => {
    const now = Date.now(), elapsed = Math.max(0, now - rate.last);
    rate.tokens = Math.min(rate.capacity, rate.tokens + elapsed * rate.perMs); rate.last = now;
    if (rate.tokens < 1) return false; rate.tokens -= 1; return true;
  };
  const notify = (error: Error): void => tell(options.onError, error);
  const invoke = (callback: () => void): void => {
    try { void Promise.resolve(callback()).catch(() => notify(new RealtimeError("callback_failed"))); }
    catch { notify(new RealtimeError("callback_failed")); }
  };
  // A handler that has not started does not start once the client is closed or the handle has ended.
  const receiving = (state: RoomState): boolean => state.phase === "subscribed" || state.phase === "unsubscribing";
  const deliver = <T>(state: RoomState, listeners: ReadonlySet<T> | undefined, callback: (listener: T) => void): void => {
    // Registration changes during a callback apply to subsequent frames. A
    // live Set iterator could repeatedly visit a removed and re-added listener.
    for (const listener of [...(listeners ?? [])]) {
      if (stopped || !receiving(state)) return;
      if (listeners?.has(listener)) invoke(() => callback(listener));
    }
  };
  const historyOf = (state: RoomState): RealtimeHistoryState => state.history ?? reject("", "invalid_state");
  // Every cause of "unsynced" advances the generation and aborts the signal of
  // every handler in flight; a handler still running belongs to the generation
  // that just ended.
  const advance = (history: RealtimeHistoryState): void => {
    history.generation++;
    const controller = history.controller; history.controller = undefined;
    controller?.abort();
  };
  const unsync = (state: RoomState, reason: RealtimeUnsyncedReason): void => {
    const history = historyOf(state);
    advance(history);
    if (history.mode !== "synced" && history.mode !== "unsynced") return; // not subscribed: tokens die, nothing to report
    history.mode = "unsynced";
    if (reason === "overflow") history.inbox.length = 0;
    for (const listener of [...history.listeners]) invoke(() => listener(reason));
  };
  const wakeSettled = (history: RealtimeHistoryState, error?: RealtimeError): void => { for (const wake of [...history.waiters]) wake(error); };
  // A close, an unsubscribe and a failed subscribe pass their reason: waits for handlers that are pending then reject with it instead of running to their timeout.
  const endHistory = (state: RoomState, error?: RealtimeError): void => {
    const history = state.history; if (!history) return;
    // P4 at this moment; readable afterwards.
    history.frozen = history.mode === "synced" ? history.lastCompleted ?? history.base : undefined;
    history.mode = "ended"; history.inbox.length = 0; advance(history);
    if (error) wakeSettled(history, error);
  };
  const unsubscribed = (history: RealtimeHistoryState): boolean => history.mode === "new" || history.mode === "ended";
  const settled = (state: RoomState, settings: RealtimeSettleOptions = {}): Promise<void> => {
    const history = historyOf(state);
    return new Promise<void>((resolve, rejectPromise) => {
      try { checkAbort(settings.signal); } catch (error) { rejectPromise(error); return; }
      if (history.flight === 0) { resolve(); return; }
      let bound: number; try { bound = timeoutMs(settings.timeout); } catch (error) { rejectPromise(error); return; }
      const done = (): void => { clearTimeout(timer); settings.signal?.removeEventListener("abort", abort); history.waiters.delete(wake); };
      const wake = (error?: RealtimeError): void => { done(); if (error) rejectPromise(error); else resolve(); };
      const abort = (): void => { done(); rejectPromise(settings.signal?.reason ?? new DOMException("Request aborted", "AbortError")); };
      const timer = setTimeout(() => { done(); rejectPromise(new RealtimeError("settle_timeout")); }, bound);
      history.waiters.add(wake); settings.signal?.addEventListener("abort", abort, { once: true });
    });
  };
  const startEvent = (state: RoomState, history: RealtimeHistoryState, item: RealtimeQueuedEvent): void => {
    const handlers = [...(state.handlers.get(item.name) ?? [])];
    if (!handlers.length) { if (item.own) history.lastCompleted = item.messageID; return; }
    const generation = history.generation;
    const signal = (history.controller ??= new AbortController()).signal;
    const info: RealtimeResumableEventInfo = Object.freeze({ messageID: item.messageID, replayed: item.replayed, ...(item.room === undefined ? {} : { room: item.room }), signal });
    let remaining = 0, failed = false, skipped = false;
    const finishHandler = (error: boolean): void => {
      history.flight--; remaining--;
      if (error) {
        failed = true; notify(new RealtimeError("callback_failed"));
        // A late failure of an abandoned handler advances the generation too.
        unsync(state, "handler_failed");
      } else if (remaining === 0 && !failed && !skipped && generation === history.generation && item.own) history.lastCompleted = item.messageID;
      if (history.flight === 0) wakeSettled(history);
      pump(state);
    };
    // Handlers start one by one: once the handle has ended (close, unsubscribe, failed subscribe) the rest are
    // skipped, and an event with a skipped handler never moves the position.
    for (const handler of handlers) {
      if (history.mode === "ended") { skipped = true; break; }
      remaining++; history.flight++;
      let result: Promise<unknown>;
      try { result = Promise.resolve(handler(item.payload, info)); } catch (error) { result = Promise.reject(error); }
      result.then(() => finishHandler(false), () => finishHandler(true));
    }
  };
  // One event at a time, and only while synced: the next event starts after
  // every handler of the previous one settled.
  const pump = (state: RoomState): void => {
    const history = state.history; if (!history || history.pumping) return;
    history.pumping = true;
    try {
      while (history.mode === "synced" && history.flight === 0 && history.inbox.length) startEvent(state, history, history.inbox.shift()!);
    } finally { history.pumping = false; }
  };
  const enqueue = (state: RoomState, item: RealtimeQueuedEvent): void => {
    const history = historyOf(state);
    if (history.inbox.length >= limits.deduplication_entries) { unsync(state, "overflow"); return; }
    history.inbox.push(item); pump(state);
  };
  const close = (error = new RealtimeError("closed")): void => {
    if (stopped) return; stopped = true;
    try { detach?.(); } catch { /* Continue owned cleanup. */ }
    for (const operation of pending.values()) { operation.cleanup(); operation.reject(error); }
    pending.clear(); replayTarget = undefined;
    for (const state of states.values()) { state.phase = "disposed"; state.handlers.clear(); state.presence.clear(); state.seen.clear(); endHistory(state, error); } states.clear();
    closeQuietly(transport);
    resolveClosed(error);
  };
  const finish = (id: string, operation: PendingOperation, error?: Error, answer: RealtimeAnswer = { members: [], status: undefined, head: undefined }): void => {
    pending.delete(id); operation.cleanup();
    if (operation.action === actions.subscribe) { operation.state.phase = error ? "idle" : "subscribed"; if (error && operation.state.history) { operation.state.history.mode = "ended"; operation.state.history.frozen = undefined; wakeSettled(operation.state.history, new RealtimeError("not_subscribed")); } }
    if (operation.action === actions.unsubscribe) { operation.state.phase = error ? "subscribed" : "idle"; if (!error) endHistory(operation.state, new RealtimeError("not_subscribed")); }
    if (error) operation.reject(error); else operation.resolve(answer);
  };
  const request = (state: RoomState, action: string, event?: RealtimeEvent, payload?: unknown, settings: RealtimeRequestSettings = {}): Promise<RealtimeAnswer> => {
    checkAbort(settings.signal);
    if (stopped || state.phase === "disposed") return Promise.reject(new RealtimeError("closed"));
    if (pending.size >= inFlight || sequence === Number.MAX_SAFE_INTEGER) return Promise.reject(new RealtimeError("capacity_exceeded"));
    if (action === actions.subscribe && state.phase !== "idle" || action !== actions.subscribe && state.phase !== "subscribed") return Promise.reject(new RealtimeError("invalid_state"));
    if (!takeToken()) return Promise.reject(new RealtimeError("rate_limited"));
    const frame: Record<string, unknown> = { v: new JSONNumber(String(protocol.version)), action, id: "r" + ++sequence, channel: state.channel.id, ...(state.room === undefined ? {} : { room: state.room }) };
    if (event) {
      if (event.direction !== "client_to_server") reject("", "wrong_direction");
      frame.event = event.id; frame.payload = parseWire(codec.encode(event.payload, payload, limits.payload), limits.payload);
      if (settings.onAccepted && !event.accepted_acknowledgement) reject("", "accepted_not_declared");
    }
    let resume: string | undefined;
    if (settings.replay !== undefined || settings.resume !== undefined) {
      // Neither exists on a channel without history, and a position replaces replay.
      if (action !== actions.subscribe || !state.history || settings.replay !== undefined && settings.resume !== undefined) reject("", "replay");
      if (settings.resume !== undefined) {
        if (typeof settings.resume !== "string" || !uuidPattern.test(settings.resume) || zeroUUID.test(settings.resume)) reject("", "resume");
        resume = settings.resume.toLowerCase(); frame.resume = resume;
      } else {
        if (!Number.isInteger(settings.replay) || settings.replay! < 0 || settings.replay! > Math.min(state.channel.replay.messages, protocol.max_replay_messages)) reject("", "replay");
        frame.replay = new JSONNumber(String(settings.replay));
      }
    }
    const text = writeWire(frame, frameLimits), id = frame.id as string;
    if (action === actions.subscribe) {
      state.phase = "subscribing"; state.seen.clear();
      const history = state.history; if (history) { history.mode = "new"; history.inbox.length = 0; }
    }
    if (action === actions.unsubscribe) state.phase = "unsubscribing";
    return new Promise((resolve, rejectPromise) => {
      const abort = (): void => { const error = new RealtimeError("aborted"); close(error); };
      const timer = setTimeout(() => { const error = new RealtimeError("operation_timed_out"); notify(error); close(error); }, limits.operation_ms);
      const cleanup = (): void => { clearTimeout(timer); settings.signal?.removeEventListener("abort", abort); };
      pending.set(id, { state, action, resume, ...(event ? { event } : {}), ...(settings.onAccepted ? { accepted: settings.onAccepted } : {}), wasAccepted: false, resolve, reject: rejectPromise, cleanup });
      settings.signal?.addEventListener("abort", abort, { once: true });
      if (settings.signal?.aborted) { abort(); return; }
      try { Promise.resolve(transport.send(text)).catch(() => { const error = new RealtimeError("send_failed"); notify(error); close(error); }); }
      catch { const error = new RealtimeError("send_failed"); notify(error); close(error); }
    });
  };
  const member = (value: unknown, channel: RealtimeChannel, leaving = false): PresenceMember<unknown> => {
    const record = ownInput(value, ["id", "data", "connections"], "");
    if (!channel.presence || typeof record.id !== "string" || !/^[a-f0-9]{64}$/.test(record.id) || !Object.hasOwn(record, "data")) reject("", "presence");
    const connections = wireInteger(record.connections); if (connections < (leaving ? 0 : 1)) reject("", "presence");
    const payloadLimits = { ...limits.payload, Bytes: limits.member_bytes };
    const data = codec.decode(channel.presence, writeWire(record.data, payloadLimits), payloadLimits, options.strictEvents !== true);
    return immutable({ id: record.id, data, connections });
  };
  const receive = (input: string | Uint8Array): void => {
    if (stopped) return;
    try {
      const frame = object(parseWire(input, frameLimits));
      if (wireInteger(frame.v) !== protocol.version || typeof frame.type !== "string") reject("", "protocol");
      const type = frame.type;
      const common = ["v", "type", "id", "channel", "room"];
      const allowed = type === responses.error ? [...common, "code"] : type === responses.event ? ["v", "type", "channel", "room", "event", "message_id", "payload", "replayed"] : type === responses.subscribed ? [...common, "members", "status", "head"] : type === responses.resync ? ["v", "type", "channel", "room"] : [responses.presence_joined, responses.presence_left, responses.presence_updated].includes(type) ? ["v", "type", "channel", "room", "member"] : common;
      ownInput(frame, allowed, "");
      if (frame.room !== undefined && (typeof frame.room !== "string" || !frame.room || textBytes(frame.room) > protocol.max_room_bytes || /[\x00-\x1f\x7f-\x9f]/.test(frame.room))) reject("", "room");
      // The answer and its replay arrive contiguously: a replay window ends at the next answer or at an
      // error that answers an operation. An error without an id (for example rate_limited) answers none.
      if (type === responses.subscribed || type === responses.unsubscribed || type === responses.error && frame.id !== undefined) replayTarget = undefined;
      if (type === responses.error) {
        if (typeof frame.code !== "string" || !protocol.codes.includes(frame.code)) reject("", "protocol");
        const error = new RealtimeError(frame.code);
        // An uncorrelated error (for example a rate-limited or undecodable frame)
        // affects no pending operation; only a protocol mismatch is fatal.
        if (frame.id === undefined) { notify(error); if (frame.code === "unsupported_version") close(error); return; }
        if (!semanticID(frame.id)) reject("", "protocol"); const operation = pending.get(frame.id);
        if (!operation) reject("", "correlation");
        // Admission errors may precede channel binding. Other errors retain scope.
        if (frame.channel !== undefined && frame.channel !== operation.state.channel.id || frame.room !== undefined && frame.room !== operation.state.room) reject("", "correlation");
        finish(frame.id, operation, error); return;
      }
      if ([responses.subscribed, responses.unsubscribed, responses.acknowledged, responses.accepted].includes(type)) {
        if (!semanticID(frame.id)) reject("", "correlation"); const operation = pending.get(frame.id);
        if (!operation || frame.channel !== operation.state.channel.id || frame.room !== operation.state.room) reject("", "correlation");
        if (type === responses.accepted) {
          if (operation.action !== actions.message || !operation.event?.accepted_acknowledgement || operation.wasAccepted) reject("", "acknowledgement");
          operation.wasAccepted = true; if (operation.accepted) invoke(operation.accepted); return;
        }
        const expected = operation.action === actions.subscribe ? responses.subscribed : operation.action === actions.unsubscribe ? responses.unsubscribed : responses.acknowledged;
        if (type !== expected) reject("", "acknowledgement");
        const members: PresenceMember<unknown>[] = [];
        if (frame.members !== undefined) {
          if (!Array.isArray(frame.members) || frame.members.length > limits.presence_members || !operation.state.channel.presence) reject("", "presence");
          const ids = new Set<string>(); for (const value of frame.members) { const decoded = member(value, operation.state.channel); if (ids.has(decoded.id)) reject("", "presence"); ids.add(decoded.id); members.push(decoded); }
        }
        if (type === responses.subscribed) {
          const state = operation.state, history = state.history;
          if (typeof frame.status !== "string" || !protocol.subscription_statuses.includes(frame.status)) reject("", "protocol");
          const status = frame.status as RealtimeSubscriptionStatus;
          let head: string | undefined;
          if (frame.head !== undefined) {
            if (!history || typeof frame.head !== "string" || !uuidPattern.test(frame.head) || zeroUUID.test(frame.head)) reject("", "protocol");
            head = frame.head.toLowerCase();
          }
          // Only a resume can be answered "resumed"; a channel without history is always "fresh".
          if (!history && status !== "fresh" || status === "resumed" && operation.resume === undefined) reject("", "protocol");
          if (history) {
            // P1: after "resumed" the position is the id that was sent; head is ignored.
            // P2: after "fresh" or "resync" the handle is unsynced and head is only its base.
            if (status === "resumed") { history.mode = "synced"; history.lastCompleted = operation.resume; history.base = operation.resume; }
            else { history.lastCompleted = undefined; history.base = head; history.mode = "unsynced"; unsync(state, status); }
          }
          replayTarget = state;
          finish(frame.id, operation, undefined, { members: immutable(members), status, head }); return;
        }
        finish(frame.id, operation, undefined, { members: immutable(members), status: undefined, head: undefined }); return;
      }
      const channel = description.channels.find(channel => channel.id === frame.channel);
      if (!channel) reject("", "channel");
      const subscribedPhase = (state: RoomState): boolean => state.channel.id === channel.id && (state.phase === "subscribed" || state.phase === "unsubscribing");
      const targets = [...states.values()].filter(state => subscribedPhase(state) && (frame.room === undefined || state.room === frame.room));
      if (!targets.length) reject("", "not_subscribed");
      if (type === responses.resync) {
        // The hub lost continuity on a history channel: every affected handle must reload.
        if (channel.replay.messages === 0) reject("", "protocol");
        for (const target of targets) unsync(target, "live_resync");
        return;
      }
      if (type === responses.event) {
        const event = channel.events.find(event => event.id === frame.event);
        if (!event || event.direction !== "server_to_client" || typeof frame.message_id !== "string" || !uuidPattern.test(frame.message_id) || zeroUUID.test(frame.message_id) || frame.replayed !== undefined && typeof frame.replayed !== "boolean" || !Object.hasOwn(frame, "payload")) reject("", "event");
        const payload = immutable(codec.decode(event.payload, writeWire(frame.payload, limits.payload), limits.payload, options.strictEvents !== true));
        const messageID = frame.message_id.toLowerCase(), replayed = frame.replayed === true, room = typeof frame.room === "string" ? frame.room : undefined;
        // A replay answers one handle: the one whose "subscribed" arrived last. It is never routed by room alone.
        let recipients = targets;
        if (replayed) {
          const target = replayTarget;
          if (!target || !subscribedPhase(target) || room !== undefined && target.room !== room) {
            const error = new RealtimeError("protocol"); notify(error); close(error); return;
          }
          recipients = [target];
        } else replayTarget = undefined;
        for (const target of recipients) {
          if (target.seen.has(messageID)) continue;
          if (target.seen.size >= limits.deduplication_entries) target.seen.delete(target.seen.values().next().value!);
          target.seen.add(messageID);
          if (target.history) { enqueue(target, { name: event.name, payload, messageID, replayed, room, own: room === target.room }); continue; }
          const info: EventInfo = Object.freeze({ messageID, replayed, ...(room === undefined ? {} : { room }) });
          deliver(target, target.handlers.get(event.name), handler => handler(payload, info));
        }
        return;
      }
      const kind = type === responses.presence_joined ? "joined" : type === responses.presence_left ? "left" : type === responses.presence_updated ? "updated" : undefined;
      if (!kind) reject("", "protocol"); const decoded = member(frame.member, channel, kind === "left");
      const change: PresenceChange<unknown> = Object.freeze({ kind, member: decoded });
      for (const target of targets) if (target.room === frame.room) deliver(target, target.presence, handler => handler(change));
    } catch (error) { const failure = error instanceof ContractError ? error : new RealtimeError("malformed"); notify(failure); close(new RealtimeError("malformed")); }
  };
  try { detach = transport.listen(receive, () => close(new RealtimeError("closed"))); if (stopped) detach(); }
  catch { close(new RealtimeError("listen_failed")); }
  return {
    close, closed,
    room(name: string, input: unknown) {
      if (stopped) throw new RealtimeError("closed");
      const channel = description.channels.find(channel => channel.name === name); if (!channel) reject("", "channel");
      if (input === undefined && channel.owned_rooms) reject("", "room");
      const room = input === undefined ? undefined : urlValue(codec, channel.room, input, limits.payload, options);
      if (room !== undefined && (!room || textBytes(room) > protocol.max_room_bytes || /[\x00-\x1f\x7f-\x9f]/.test(room))) reject("", "room");
      const key = JSON.stringify([channel.id, room ?? null]);
      let state = states.get(key);
      if (!state) {
        if (states.size >= limits.subscriptions) throw new RealtimeError("capacity_exceeded");
        const history: RealtimeHistoryState | undefined = channel.replay.messages > 0 ? { mode: "new", generation: 0, base: undefined, lastCompleted: undefined, frozen: undefined, inbox: [], flight: 0, controller: undefined, pumping: false, listeners: new Set(), waiters: new Set() } : undefined;
        state = { channel, ...(room === undefined ? {} : { room }), key, phase: "idle", handlers: new Map(), presence: new Set(), seen: new Set(), ...(history ? { history } : {}) }; states.set(key, state);
      }
      const selected = state;
      const running = (): RealtimeHistoryState => { const history = historyOf(selected); if (selected.phase === "disposed") throw new RealtimeError("closed"); return history; };
      return {
        key,
        async subscribe(settings: RealtimeRequestSettings = {}) {
          const answer = await request(selected, actions.subscribe, undefined, undefined, settings);
          return selected.history ? immutable({ status: answer.status, head: answer.head, members: answer.members }) : immutable({ status: "fresh" as const, members: answer.members });
        },
        async unsubscribe(settings: CallOptions = {}): Promise<void> { await request(selected, actions.unsubscribe, undefined, undefined, settings); },
        async publish(name: string, payload: unknown, settings: PublishOptions = {}): Promise<void> { const event = channel.events.find(event => event.name === name); if (!event) reject("", "event"); await request(selected, actions.message, event, payload, settings); },
        on(name: string, handler: (payload: unknown, info: RealtimeEngineInfo) => unknown): () => void {
          if (selected.phase === "disposed") throw new RealtimeError("closed");
          const event = channel.events.find(event => event.name === name); if (!event || event.direction !== "server_to_client") reject("", "event");
          let callbacks = selected.handlers.get(name); if (!callbacks) { callbacks = new Set(); selected.handlers.set(name, callbacks); }
          if (callbacks.size >= limits.subscriptions) throw new RealtimeError("capacity_exceeded"); callbacks.add(handler); return () => { callbacks!.delete(handler); };
        },
        onPresence(handler: (change: PresenceChange<unknown>) => void): () => void { if (!channel.presence) reject("", "presence"); if (selected.phase === "disposed") throw new RealtimeError("closed"); if (selected.presence.size >= limits.subscriptions) throw new RealtimeError("capacity_exceeded"); selected.presence.add(handler); return () => { selected.presence.delete(handler); }; },
        dispose(): void { if (selected.phase !== "idle") throw new RealtimeError("unsubscribe_first"); selected.phase = "disposed"; selected.handlers.clear(); selected.presence.clear(); states.delete(key); },
        // The handle of a channel with history (P4): a position only while synced.
        get position(): RealtimeResumePosition | undefined {
          const history = selected.history; if (!history) return undefined;
          return (selected.phase === "disposed" || history.mode === "ended" ? history.frozen : history.mode === "synced" ? history.lastCompleted ?? history.base : undefined) as RealtimeResumePosition | undefined;
        },
        get isSynced(): boolean { return selected.history?.mode === "synced"; },
        async syncToken(settings: RealtimeSettleOptions = {}): Promise<RealtimeSyncToken> {
          const history = running(); if (unsubscribed(history)) throw new RealtimeError("not_subscribed");
          await settled(selected, settings);
          if (selected.phase === "disposed") throw new RealtimeError("closed");
          if (unsubscribed(history)) throw new RealtimeError("not_subscribed");
          const token = Object.freeze({}) as RealtimeSyncToken; tokens.set(token, { state: selected, generation: history.generation }); return token;
        },
        settled(settings: RealtimeSettleOptions = {}): Promise<void> { return settled(selected, settings); },
        synced(token: RealtimeSyncToken): void {
          const history = running(); if (unsubscribed(history)) throw new RealtimeError("not_subscribed");
          const issued = tokens.get(token);
          if (!issued || issued.state !== selected || issued.generation !== history.generation) throw new RealtimeError("stale_sync");
          if (history.mode === "unsynced") { history.mode = "synced"; pump(selected); }
        },
        onUnsynced(handler: (reason: RealtimeUnsyncedReason) => void): () => void { const history = running(); history.listeners.add(handler); return () => { history.listeners.delete(handler); }; },
      };
    },
  };
}
// The room behind a generated handle: two handles of one channel and room carry the same key.
const sharedRealtimeRoom = /* @__PURE__ */ Symbol("room");
// What an observer throws cannot retain protocol state, prevent cleanup or stop a loop.
function tell(onError: ((error: Error) => void) | undefined, error: unknown): void {
  try { void Promise.resolve(onError?.(error instanceof Error ? error : new RealtimeError("failed"))).catch(() => {}); }
  catch { /* A faulty observer changes nothing. */ }
}
function closeQuietly(connection: { close(): void }): void {
  try { connection.close(); } catch { /* Already closed. */ }
}
// The browser part of the generated openRealtimeSocket.
async function openRealtimeTransport(input: string, protocols: string[], signal?: AbortSignal): Promise<RealtimeTransport> {
  signal?.throwIfAborted();
  const page = globalThis.location; let url: URL;
  try { url = new URL(input, page?.href); } catch { throw new RealtimeError("url"); }
  // The protocols carry the ticket, a credential: it goes to the page's own origin only.
  if (!/^https?:$/.test(url.protocol) || url.origin !== page?.origin || url.username || url.password) throw new RealtimeError("url");
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
  const socket = new globalThis.WebSocket(url, protocols);
  socket.binaryType = "arraybuffer";
  await new Promise<void>((resolve, rejectPromise) => {
    const detach = (): void => { signal?.removeEventListener("abort", aborted); socket.removeEventListener("open", opened); socket.removeEventListener("error", failed); socket.removeEventListener("close", failed); };
    const opened = (): void => { detach(); resolve(); };
    const failed = (): void => { detach(); socket.close(); rejectPromise(new RealtimeError("connect_failed")); };
    const aborted = (): void => { detach(); socket.close(); rejectPromise(signal?.reason); };
    socket.addEventListener("open", opened); socket.addEventListener("error", failed); socket.addEventListener("close", failed);
    signal?.addEventListener("abort", aborted, { once: true });
  });
  return {
    protocol: socket.protocol,
    send: text => socket.send(text),
    close: () => socket.close(),
    listen(receive, closed) {
      // A socket that closed since it opened reports it now: its event is gone.
      if (socket.readyState !== socket.OPEN) { closed(); return () => {}; }
      const message = (event: MessageEvent<string | ArrayBuffer>): void => receive(typeof event.data === "string" ? event.data : new Uint8Array(event.data));
      socket.addEventListener("message", message); socket.addEventListener("close", closed);
      return () => { socket.removeEventListener("message", message); socket.removeEventListener("close", closed); };
    },
  };
}
export { createRealtimeEngine, openRealtimeTransport, sharedRealtimeRoom };

/**
 * Settings of followRealtime. Every wait is bounded by these; times are in milliseconds and are validated
 * when followRealtime is called: every timeout and `backoff.base` at least 1, `backoff.max` at least
 * `backoff.base`, `maxReloads` at least 1; a violation rejects at once with a RealtimeError.
 */
export interface RealtimeFollowOptions<R extends { close(): void; readonly closed: Promise<unknown> }, H extends RealtimeResumableHandle> {
  /**
   * Ticket, socket and createRealtime: the application's part. When it rejects with an error that carries
   * `retryAfterSeconds` (an APIError of a 429 or 503), the next attempt waits at least that long, or a minute
   * when it names more: maintenance can announce hours and end sooner.
   */
  readonly open: (signal: AbortSignal) => Promise<R>;
  /** The handle of the channel with history, for example realtime => realtime.channels.updates(roomID). */
  readonly channel: (realtime: R) => H;
  /**
   * Register on.* and onPresence handlers (and onUnsynced observers). It runs before subscribe, as every
   * handler must be registered before then, and receives the handle without subscribe, unsubscribe,
   * synced, syncToken, settled and dispose: the follower owns those. Handlers must be idempotent (a
   * replayed event may already be reflected) and return a promise that covers all of their work.
   */
  readonly attach: (handle: Omit<H, "subscribe" | "unsubscribe" | "synced" | "syncToken" | "settled" | "dispose">) => void;
  /**
   * The HTTP read the events are hints for. It must reflect at least the state the server had when it
   * answered the subscribe (the head), and it must stop when its signal aborts: the signal aborts when
   * the load is abandoned (an unsync cause, its timeout, a closing socket, the end of the attempt). A load
   * that ignores the signal is waited for (up to `timeouts.settle`, then `settle_timeout`) before the next
   * load or connection starts, so it can never write after a newer load, but it stalls the follower.
   */
  readonly load: (signal: AbortSignal) => Promise<void>;
  /**
   * Receives every error that ends an attempt, so the loop never retries without the application being
   * able to see why: a failed open, subscribe or load, a timeout (`connect_timeout`, `subscribe_timeout`,
   * `load_timeout`, `settle_timeout`), `unstable`, `overflow`, and the reason a connection stopped
   * (`closed`, or the protocol or transport code such as `malformed` and `listen_failed`). The follower's
   * own closing at the end of an attempt, and an abort of `signal`, are not reported. An error of the
   * application (open, load, attach) is passed on unchanged; every other one is a RealtimeError with a code.
   */
  readonly onError?: (error: Error) => void;
  /** Defaults: connect 15000, subscribe 15000, load 30000, settle 30000, stable 10000. */
  readonly timeouts?: { readonly connect?: number; readonly subscribe?: number; readonly load?: number; readonly settle?: number; readonly stable?: number };
  /** Defaults: base 250, max the larger of 30000 and `base`. The wait that an error names comes on top, see `open`. */
  readonly backoff?: { readonly base?: number; readonly max?: number };
  /** Consecutive unsync-induced loads without stable time before an attempt ends; default 5. */
  readonly maxReloads?: number;
  readonly signal: AbortSignal;
}
// One wait: true when the time elapsed, false when the signal aborted. Its
// timer is cleared on every path.
function waitFor(ms: number, signal: AbortSignal): Promise<boolean> {
  return new Promise<boolean>(resolve => {
    if (signal.aborted) { resolve(false); return; }
    const done = (elapsed: boolean): void => { clearTimeout(timer); signal.removeEventListener("abort", abort); resolve(elapsed); };
    const abort = (): void => done(false);
    const timer = setTimeout(() => done(true), ms);
    signal.addEventListener("abort", abort, { once: true });
  });
}
// Runs work under a time bound and a parent signal. A work promise that
// settles after the bound or the abort has been lost is handed to late.
function boundedWork<T>(work: (signal: AbortSignal) => Promise<T>, ms: number, parent: AbortSignal, code: string, late?: (value: T) => void): Promise<T> {
  return new Promise<T>((resolve, rejectPromise) => {
    const controller = new AbortController(); let over = false;
    const end = (): void => { over = true; clearTimeout(timer); parent.removeEventListener("abort", abort); controller.abort(); };
    const abort = (): void => { if (over) return; end(); rejectPromise(parent.reason ?? new DOMException("Request aborted", "AbortError")); };
    const timer = setTimeout(() => { if (over) return; end(); rejectPromise(new RealtimeError(code)); }, ms);
    if (parent.aborted) { abort(); return; }
    parent.addEventListener("abort", abort, { once: true });
    let started: Promise<T>; try { started = work(controller.signal); } catch (error) { started = Promise.reject(error); }
    started.then(
      value => { if (over) { late?.(value); return; } over = true; clearTimeout(timer); parent.removeEventListener("abort", abort); resolve(value); },
      error => { if (over) return; over = true; clearTimeout(timer); parent.removeEventListener("abort", abort); rejectPromise(error); },
    );
  });
}
// A zero wait would make a loop spin: every wait is at least one millisecond.
function positiveMs(value: number | undefined, fallback: number, code: string): number {
  const ms = timeoutMs(value ?? fallback); if (ms < 1) throw new RealtimeError(code); return ms;
}
function backoffBounds(settings: { readonly base?: number; readonly max?: number } | undefined, base: number, max: number): { readonly base: number; readonly max: number } {
  const first = positiveMs(settings?.base, base, "backoff"), last = positiveMs(settings?.max, Math.max(max, first), "backoff");
  if (last < first) throw new RealtimeError("backoff");
  return { base: first, max: last };
}
// The application's own code can throw any error, so an APIError is read by its members.
function errorNumber(error: unknown, name: "status" | "retryAfterSeconds"): number {
  const value: unknown = error instanceof Error ? Reflect.get(error, name) : undefined;
  return typeof value === "number" && value > 0 ? value : 0;
}
// The waits of one loop: full jitter, then double up to the maximum. What the server
// asked for comes first, up to a minute, because maintenance can announce hours and end
// sooner. The jitter still spreads those who were told the same.
function retryDelay({ base, max }: { readonly base: number; readonly max: number }) {
  let delay = base;
  return {
    reset(): void { delay = base; },
    next(error?: unknown): number {
      const ms = Math.min(errorNumber(error, "retryAfterSeconds"), 60) * 1000 + Math.round(Math.random() * delay); delay = Math.min(delay * 2, max);
      return Math.min(ms, 2_147_483_647);
    },
  };
}
/**
 * Owns the reconnect loop of one channel with history: connect, subscribe with
 * the safe position, load while events wait, close on every path. The
 * application supplies connect and load. Settles when the signal aborts.
 */
export async function followRealtime<R extends { close(): void; readonly closed: Promise<unknown> }, H extends RealtimeResumableHandle>(settings: RealtimeFollowOptions<R, H>): Promise<void> {
  const timeouts = { connect: positiveMs(settings.timeouts?.connect, 15_000, "timeout"), subscribe: positiveMs(settings.timeouts?.subscribe, 15_000, "timeout"), load: positiveMs(settings.timeouts?.load, 30_000, "timeout"), settle: positiveMs(settings.timeouts?.settle, 30_000, "timeout"), stable: positiveMs(settings.timeouts?.stable, 10_000, "timeout") };
  const delay = retryDelay(backoffBounds(settings.backoff, 250, 30_000)), maxReloads = settings.maxReloads ?? 5;
  if (!Number.isSafeInteger(maxReloads) || maxReloads < 1) throw new RealtimeError("max_reloads");
  const { signal } = settings;
  // Held across attempts; only the stable timer resets delay and reloads.
  let position: RealtimeResumePosition | undefined, reloads = 0, previous: H | undefined, outstanding: Promise<void> | undefined, failure: unknown;
  // Reconnects and reloads share one delay.
  const pause = (error?: unknown): Promise<boolean> => waitFor(delay.next(error), signal);
  const attempt = async (): Promise<void> => {
    const scope = new AbortController(), stop = (): void => scope.abort();
    signal.addEventListener("abort", stop, { once: true }); if (signal.aborted) stop();
    let realtime: R | undefined, handle: H | undefined, subscribed = false, ended = false, overflowed = false, closedByPeer = false, failed = false;
    // The error that ends the attempt: reported once, the first cause wins.
    const fail = (error: unknown): void => { if (failed) return; failed = true; failure = error; if (!signal.aborted) tell(settings.onError, error); };
    let removeUnsynced: (() => void) | undefined, stableTimer: ReturnType<typeof setTimeout> | undefined, abandonLoad: (() => void) | undefined, wake: (() => void) | undefined;
    const changed = (): void => { const resolve = wake; wake = undefined; resolve?.(); };
    const untilChanged = (): Promise<void> => new Promise<void>(resolve => { wake = resolve; });
    const disarmStable = (): void => { if (stableTimer !== undefined) clearTimeout(stableTimer); stableTimer = undefined; };
    const armStable = (): void => {
      if (stableTimer !== undefined) return;
      stableTimer = setTimeout(() => { stableTimer = undefined; if (!ended) { delay.reset(); reloads = 0; } }, timeouts.stable);
    };
    scope.signal.addEventListener("abort", () => { abandonLoad?.(); changed(); }, { once: true });
    const live = (): boolean => !scope.signal.aborted && !closedByPeer && !overflowed;
    // A load that was abandoned may still be running and writing: nothing newer starts until it settled.
    const loadSettled = async (): Promise<boolean> => {
      const running = outstanding; if (!running) return true;
      try { await boundedWork(() => running, timeouts.settle, scope.signal, "settle_timeout"); return true; }
      catch (error) { if (!scope.signal.aborted) fail(error); return false; }
    };
    try {
      // 2. No connection and no load start while a handler of an earlier attempt can still write.
      if (previous) {
        try { await previous.settled({ signal: scope.signal, timeout: timeouts.settle }); }
        catch (error) { if (!scope.signal.aborted) fail(error); return; }
      }
      if (!await loadSettled()) return;
      try { realtime = await boundedWork(open => settings.open(open), timeouts.connect, scope.signal, "connect_timeout", closeQuietly); }
      catch (error) { fail(error); return; }
      const opened = realtime;
      // The reason a connection stopped is the attempt's error; the follower's own close (ended) is not.
      opened.closed.then(reason => { if (ended) return; closedByPeer = true; fail(reason instanceof Error ? reason : new RealtimeError("closed")); abandonLoad?.(); changed(); });
      // A connection that stopped before open returned (a transport whose listen failed) reports its reason first.
      await Promise.resolve();
      if (!live()) return;
      // 3. Bind before subscribing, so no cause is missed.
      handle = settings.channel(opened); const bound = handle;
      settings.attach(bound as Parameters<typeof settings.attach>[0]);
      removeUnsynced = bound.onUnsynced(reason => { if (reason === "overflow") { overflowed = true; fail(new RealtimeError("overflow")); } disarmStable(); abandonLoad?.(); changed(); });
      // 4. A fresh start sends replay 0: the load, not a replay, is the source of truth.
      try { await boundedWork(() => bound.subscribe(position === undefined ? { replay: 0 } : { resume: position }), timeouts.subscribe, scope.signal, "subscribe_timeout"); }
      catch (error) { if (!closedByPeer) fail(error); return; }
      subscribed = true;
      // 5. Sync loop.
      let loaded = false;
      while (live()) {
        if (bound.isSynced) {
          armStable();
          await untilChanged(); continue;
        }
        // The handle is unsynced. Spacing: reloads are spaced like reconnects.
        if (loaded) {
          reloads++;
          if (reloads > maxReloads) { fail(new RealtimeError("unstable")); return; }
          if (!await pause() || !live()) return;
        }
        if (!await loadSettled() || !live()) return;
        let token: RealtimeSyncToken;
        try { token = await bound.syncToken({ signal: scope.signal, timeout: timeouts.settle }); }
        catch (error) { if (live()) fail(error); return; }
        if (!live()) return;
        loaded = true;
        // The load is abandoned by the attempt, its timeout, the closing socket and the next unsync cause.
        const loadScope = new AbortController(); let timedOut = false;
        abandonLoad = () => loadScope.abort();
        const loadTimer = setTimeout(() => { timedOut = true; loadScope.abort(); }, timeouts.load);
        let outcome: Error | undefined;
        try {
          let work: Promise<void>; try { work = settings.load(loadScope.signal); } catch (error) { work = Promise.reject(error); }
          const running = work.then(() => {}, () => {}); outstanding = running;
          void running.then(() => { if (outstanding === running) outstanding = undefined; });
          outcome = await new Promise<Error | undefined>(resolve => {
            loadScope.signal.addEventListener("abort", () => resolve(undefined), { once: true });
            if (loadScope.signal.aborted) resolve(undefined);
            work.then(() => resolve(undefined), error => resolve(error instanceof Error ? error : new RealtimeError("load_failed")));
          });
        } finally { clearTimeout(loadTimer); abandonLoad = undefined; }
        const abandoned = loadScope.signal.aborted;
        loadScope.abort();
        if (timedOut) { fail(new RealtimeError("load_timeout")); return; }
        if (!live()) return;
        if (abandoned) continue; // an unsync cause during the load: load again
        if (outcome) { fail(outcome); return; }
        try { bound.synced(token); }
        catch (error) {
          if (error instanceof RealtimeError && error.code === "stale_sync") continue;
          fail(error); return;
        }
        armStable();
      }
    } catch (error) {
      fail(error);
    } finally {
      // 6. End of the attempt, every path.
      ended = true; disarmStable(); removeUnsynced?.();
      if (handle) { if (subscribed) position = handle.position; previous = handle; }
      if (realtime) closeQuietly(realtime);
      scope.abort(); signal.removeEventListener("abort", stop);
    }
  };
  while (!signal.aborted) {
    failure = undefined;
    await attempt();
    // 7. Backoff, abortable.
    if (signal.aborted || !await pause(failure)) return;
  }
}

/** A channel that shareRealtime can follow: it has neither history nor presence. */
export interface RealtimeLiveHandle {
  subscribe(options?: SubscribeOptions): Promise<RealtimeSubscribeResult>;
  unsubscribe(options?: CallOptions): Promise<void>;
  dispose(): void;
  readonly on: object;
  /** A channel with history has a position to resume from: use followRealtime. */
  readonly position?: never;
  /** The member list of a presence channel belongs to one subscribe answer: subscribe on a connection of your own. */
  readonly onPresence?: never;
}
/** One part of a page that follows one channel or room over the shared connection. */
export interface RealtimeFollower<R, H extends RealtimeLiveHandle> {
  /**
   * The handle to follow, for example realtime => realtime.channels.orders(). Several followers may choose the
   * same one, with at most `limits.subscriptions` (64 by default) handlers for one event of a room. So follow
   * once for a list, not once for each of its rows.
   */
  readonly channel: (realtime: R) => H;
  /**
   * Registers the on.* handlers. It runs before every subscribe, so also after a reconnect, and receives the
   * handle without subscribe, unsubscribe and dispose: the shared connection owns those. A handler never
   * runs after the follower stopped, was refused, or after the session changed.
   */
  readonly attach: (handle: Omit<H, "subscribe" | "unsubscribe" | "dispose">) => void;
  /**
   * Runs once the channel is subscribed: the first time and after every reconnect. Read the state by HTTP
   * here, because the channel keeps no history and the events of the gap are lost. An event that arrives
   * after the subscribe reaches its handler, even when this function has not run yet.
   */
  readonly onSubscribed: () => void;
  /**
   * Runs once when the server refuses the channel (`forbidden`) or the person (401 or 403 of `open`,
   * `unauthenticated`). The follower has ended and does not ask again: call `follow` again when the person
   * may have gained access.
   */
  readonly onDenied?: () => void;
}
/** Settings of shareRealtime. Times are in milliseconds and validated when it is called, as for followRealtime. */
export interface RealtimeShareOptions<R extends { close(): void; readonly closed: Promise<unknown> }> {
  /**
   * Ticket, socket and createRealtime: the application's part. When it rejects with an error that carries
   * `retryAfterSeconds` (an APIError of a 429 or 503), the next attempt waits at least that long, or a minute
   * when it names more: maintenance can announce hours and end sooner.
   */
  readonly open: (signal: AbortSignal) => Promise<R>;
  /**
   * The portal's token session. The connection belongs to one sign-in: it ends when the session's version
   * changes, opens again for the followers of the next sign-in, and waits while signed out.
   */
  readonly session?: { status(): string; version(): number; subscribe(listener: () => void): () => void };
  /**
   * Receives every error: a failed `open` or subscribe, `connect_timeout`, the reason a connection stopped,
   * and what a handler, `attach` or `onSubscribed` threw. An error that it throws itself is ignored.
   */
  readonly onError?: (error: Error) => void;
  /**
   * Defaults: connect 15000, idle 5000, stable 60000. `idle` is how long the connection stays open after its
   * last follower stopped, so that a page change keeps it. `stable` is how long it must stay open before the
   * backoff starts again at `base`.
   */
  readonly timeouts?: { readonly connect?: number; readonly idle?: number; readonly stable?: number };
  /**
   * A retry waits a random time: at first at most `base`, then at most twice as long each time, never more
   * than `max`. The wait that an error names comes on top, see `open`. Defaults: base 10000, max the larger of
   * 60000 and `base`, so that the tabs of a restarted server do not return in one moment.
   */
  readonly backoff?: { readonly base?: number; readonly max?: number };
}
/** A connection that several parts of a page share: see shareRealtime. */
export interface RealtimeShare<R> {
  /** Follows one channel until the returned function is called. */
  follow<H extends RealtimeLiveHandle>(follower: RealtimeFollower<R, H>): () => void;
}
/**
 * Owns one connection for the channels without history of a page. It opens with the first follower,
 * subscribes each channel or room once however many follow it, and closes a short time after the last
 * follower stopped. It reconnects by itself, and every follower then reads its state in `onSubscribed`.
 * Create it once for a page, outside its components. A channel with history has followRealtime.
 */
export function shareRealtime<R extends { close(): void; readonly closed: Promise<unknown> }>(settings: RealtimeShareOptions<R>): RealtimeShare<R> {
  // One channel or room of an open connection: its users share one subscription.
  interface Room { readonly handle: RealtimeLiveHandle; users: number; subscription: Promise<unknown> | undefined; leaving: Promise<void> | undefined }
  interface Member { readonly follower: RealtimeFollower<R, RealtimeLiveHandle>; scope: AbortController | undefined; stopped: boolean }
  interface Connection { readonly realtime: R; readonly rooms: Map<unknown, Room>; readonly scopes: Set<AbortController> }
  // The loop that connects and reconnects for one sign-in. It ends for good when stop aborts.
  interface Loop { readonly stop: AbortController; readonly version: number | undefined; connection: Connection | undefined }
  const connect = positiveMs(settings.timeouts?.connect, 15_000, "timeout"), idle = positiveMs(settings.timeouts?.idle, 5_000, "timeout"), stable = positiveMs(settings.timeouts?.stable, 60_000, "timeout");
  const backoff = backoffBounds(settings.backoff, 10_000, 60_000), { session } = settings, members = new Set<Member>();
  let active: Loop | undefined, unwatch: (() => void) | undefined, idleTimer: ReturnType<typeof setTimeout> | undefined;
  const report = (error: unknown): void => tell(settings.onError, error);
  const call = (work: () => unknown): void => { try { void Promise.resolve(work()).catch(report); } catch (error) { report(error); } };
  const halt = (): void => { const loop = active; active = undefined; loop?.stop.abort(); };
  const refresh = (): void => {
    const version = session?.version(), signedOut = session?.status() === "signed-out";
    if (active && (active.version !== version || signedOut)) halt();
    if (!active && !signedOut && members.size !== 0) { active = { stop: new AbortController(), version, connection: undefined }; void run(active); }
  };
  // Another tab can change the session without an event here, so every use asks for it.
  const isCurrent = (loop: Loop): boolean => { refresh(); return active === loop; };
  const drop = (member: Member): void => {
    if (!members.delete(member)) return;
    member.scope?.abort();
    if (members.size === 0) idleTimer = setTimeout(() => { halt(); unwatch?.(); unwatch = undefined; }, idle);
  };
  const deny = (refused: readonly Member[]): void => {
    const ended = refused.filter(member => members.has(member));
    ended.forEach(drop);
    // One of these calls can stop the next follower.
    for (const member of ended) if (!member.stopped) call(() => member.follower.onDenied?.());
  };
  const denyAll = (): void => { halt(); deny([...members]); };
  const leave = async (loop: Loop, connection: Connection, key: unknown, room: Room): Promise<void> => {
    const unused = (): boolean => room.users === 0 && loop.connection === connection;
    // A leave that still waits for its answer finishes the room if nobody has joined by then.
    room.users--; if (room.leaving !== undefined || !unused()) return;
    if (room.subscription !== undefined) {
      // A refused unsubscribe keeps the subscription for the next follower of the room.
      room.leaving = room.handle.unsubscribe().then(() => { room.subscription = undefined; }, () => {});
      await room.leaving; room.leaving = undefined;
      if (!unused() || room.subscription !== undefined) return;
    }
    connection.rooms.delete(key);
    try { room.handle.dispose(); } catch { /* The connection closed meanwhile. */ }
  };
  const join = async (loop: Loop, connection: Connection, member: Member): Promise<void> => {
    const { follower } = member, delay = retryDelay(backoff), scope = new AbortController(), { signal } = scope;
    member.scope = scope; connection.scopes.add(scope);
    const stopped = new Promise<void>(resolve => { signal.addEventListener("abort", () => { connection.scopes.delete(scope); resolve(); }, { once: true }); });
    // Another follower can stop this one before it has joined.
    const following = (): boolean => members.has(member) && !signal.aborted && isCurrent(loop);
    while (following()) {
      const listening: (() => void)[] = []; let release: (() => void) | undefined, failure: unknown;
      try {
        const handle = follower.channel(connection.realtime), key: unknown = Reflect.get(handle, sharedRealtimeRoom) ?? handle;
        const room: Room = connection.rooms.get(key) ?? { handle, users: 0, subscription: undefined, leaving: undefined };
        connection.rooms.set(key, room); room.users++; release = () => { void leave(loop, connection, key, room); };
        const on = Object.entries(handle.on as Record<string, (handler: (...event: unknown[]) => void) => () => void>).map(([name, listen]) => [name, (handler: (...event: unknown[]) => unknown) => {
          const off = listen((...event) => { if (following()) call(() => handler(...event)); });
          listening.push(off); return off;
        }]);
        if (following()) follower.attach({ ...handle, on: Object.fromEntries(on) as object });
        await room.leaving;
        if (!signal.aborted) {
          // A follower that stops meanwhile waits for the answer too: only then can the room be left.
          const answer = room.subscription ??= room.handle.subscribe();
          try { await answer; } catch (error) { if (room.subscription === answer) room.subscription = undefined; throw error; }
          if (following()) call(() => follower.onSubscribed());
        }
        await stopped;
      } catch (error) { failure = error; } finally { for (const off of listening) off(); release?.(); }
      if (!following()) return;
      report(failure);
      // onError can sign out or in: the refusal then belongs to the earlier sign-in.
      if (!isCurrent(loop)) return;
      const code = failure instanceof RealtimeError ? failure.code : "";
      if (code === "unauthenticated") denyAll(); else if (code === "forbidden") deny([member]); else await waitFor(delay.next(failure), signal);
    }
  };
  // Serves the followers until the connection stops, and returns the reason.
  const serve = async (loop: Loop, realtime: R, resetDelay: () => void): Promise<unknown> => {
    const { signal } = loop.stop, connection: Connection = { realtime, rooms: new Map(), scopes: new Set() }, close = (): void => closeQuietly(realtime);
    let over = false;
    const closed = realtime.closed.then(reason => { over = true; loop.connection = undefined; for (const scope of connection.scopes) scope.abort(); return reason; });
    const timer = setTimeout(resetDelay, stable);
    signal.addEventListener("abort", close, { once: true }); if (signal.aborted) close();
    try {
      // A connection that stopped before open returned (a transport whose listen failed) serves nobody.
      await Promise.resolve();
      if (!over) { loop.connection = connection; for (const member of [...members]) void join(loop, connection, member); }
      return await closed;
    } finally { clearTimeout(timer); signal.removeEventListener("abort", close); }
  };
  const run = async (loop: Loop): Promise<void> => {
    const { signal } = loop.stop, delay = retryDelay(backoff);
    while (!signal.aborted) {
      let failure: unknown;
      try { failure = await serve(loop, await boundedWork(open => settings.open(open), connect, signal, "connect_timeout", closeQuietly), delay.reset); }
      catch (error) { failure = error; }
      if (!isCurrent(loop)) return;
      report(failure);
      if (!isCurrent(loop)) return;
      const status = errorNumber(failure, "status");
      if (status === 401 || status === 403) denyAll(); else await waitFor(delay.next(failure), signal);
    }
  };
  return Object.freeze({
    follow<H extends RealtimeLiveHandle>(follower: RealtimeFollower<R, H>): () => void {
      const member: Member = { follower: follower as unknown as Member["follower"], scope: undefined, stopped: false };
      members.add(member); clearTimeout(idleTimer);
      unwatch ??= session?.subscribe(refresh);
      refresh();
      if (active?.connection) void join(active, active.connection, member);
      return () => { member.stopped = true; drop(member); };
    },
  });
}
