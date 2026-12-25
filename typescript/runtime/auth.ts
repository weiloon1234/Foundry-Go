import { APIError } from "./runtime.js";
import type { HTTPRequest, HTTPResponse, HTTPTransport } from "./runtime.js";

/** A bearer access token held in memory only. */
export interface AccessToken {
  readonly value: string;
  /** Epoch milliseconds after which the server rejects it. */
  readonly expiresAt: number;
}

/** The result of exchanging the refresh cookie for a new access token. */
export type RefreshOutcome =
  | { readonly kind: "renewed"; readonly token: AccessToken }
  /** The server holds no valid refresh credential for this browser. */
  | { readonly kind: "signed-out" };

/** Runs work exclusively across the portal's tabs (the Web Locks API). */
export interface TabLock {
  /** Cancellation before acquisition rejects the wait and never runs work. */
  run<T>(name: string, work: () => Promise<T>, signal?: AbortSignal): Promise<T>;
}

/** Credential metadata shared under the portal's lock; never contains tokens. */
export interface SessionTransition {
  readonly revision: number;
  readonly identity: number;
  readonly status: "active" | "signed-out" | "uncertain";
  /** Set on an uncertain transition while a renewal has no answer: a later call may ask the server again. Without it, uncertain is final. */
  readonly renewal?: true;
}

/** Synchronous shared storage. Writes must be visible before releasing the lock. */
export interface SessionCoordination {
  read(): SessionTransition | null;
  write(transition: SessionTransition): void;
}

/** Credential coordination metadata cannot be read or published. */
export class SessionCoordinationError extends Error {
  constructor() {
    super("Session coordination is unavailable");
    this.name = "SessionCoordinationError";
  }
}

/** Messages between the portal's tabs (a BroadcastChannel). */
type SessionEvent =
  | { readonly type: "signed-in"; readonly token: AccessToken }
  | { readonly type: "token"; readonly token: AccessToken }
  | { readonly type: "signed-out" };

export type SessionMessage = SessionEvent & { readonly transition: SessionTransition };

export interface TabChannel {
  post(message: SessionMessage): void;
  /** Returns a function that stops listening and releases the channel. */
  listen(receive: (message: SessionMessage) => void): () => void;
}

/** "unknown" at first, and can be again after another tab's change, until settled. */
export type SessionStatus = "unknown" | "signed-in" | "signed-out";

export interface TokenSessionOptions {
  /** The portal's name; it names the lock and channel, so portals stay apart. */
  readonly name: string;
  /**
   * Resolves "signed-out" when the server rejects the refresh credential and
   * throws when there is no such answer (offline, refused by a limit, server
   * error). A thrown error reaches the caller of accessToken and keeps the
   * session; the next call asks again. Honor the signal to let queued
   * credential operations proceed after timeout or disposal.
   */
  readonly refresh: (signal: AbortSignal) => Promise<RefreshOutcome>;
  /** Maximum renewal wait, including lock acquisition (default 30 seconds). */
  readonly refreshTimeoutMs?: number;
  /** Defaults to localStorage in browsers, session-owned memory elsewhere. */
  readonly coordination?: SessionCoordination;
  /** Renew this long before expiry (default 30 seconds). */
  readonly marginMs?: number;
  readonly now?: () => number;
  /** Defaults to the Web Locks API, or in-tab serialization without it. */
  readonly lock?: TabLock;
  /** Defaults to a BroadcastChannel; null disables cross-tab messages. */
  readonly channel?: TabChannel | null;
}

export interface TokenSession {
  status(): SessionStatus;
  /** Changes on sign-in/out, including another tab; renewal keeps the version. */
  version(): number;
  subscribe(listener: (status: SessionStatus) => void): () => void;
  /**
   * A fresh access token, renewing it when needed (one renewal at a time across
   * tabs), or null when signed out. Rejects when the renewal got no answer or
   * timed out; the session stays and the next call tries again. Also rejects
   * with the reason of signal, and with a SessionCoordinationError, which ends
   * the session in this tab.
   */
  accessToken(signal?: AbortSignal): Promise<string | null>;
  /**
   * Serialize login/logout cookie writes with renewal across this portal's tabs.
   * Invalidates the previous identity before work; finish with signIn/signOut.
   */
  runCredentials<T>(work: () => Promise<T>): Promise<T>;
  /** Adopts the access token from a sign-in response and shares it with other tabs. */
  signIn(token: AccessToken): void;
  /** Reports a token the server rejected (401), so the next call renews it. */
  rejected(value: string): void;
  /** Ends the session in every tab. Revoke it on the server first. */
  signOut(): void;
  dispose(): void;
}

/** An access token from a response's `expires_in` (whole seconds remaining). */
export function accessTokenExpiring(
  value: string,
  expiresInSeconds: number,
  now: () => number = Date.now,
): AccessToken {
  return { value, expiresAt: now() + expiresInSeconds * 1000 };
}

export function createTokenSession(options: TokenSessionOptions): TokenSession {
  const now = options.now ?? Date.now;
  const marginMs = options.marginMs ?? 30_000;
  const refreshTimeoutMs = options.refreshTimeoutMs ?? 30_000;
  if (!Number.isSafeInteger(refreshTimeoutMs) || refreshTimeoutMs <= 0 || refreshTimeoutMs > 2_147_483_647)
    throw new TypeError("invalid refresh timeout");
  const lock = options.lock ?? webLock();
  const storage = options.coordination ?? sessionCoordination(options.name);
  const channel =
    options.channel === undefined
      ? broadcastChannel(`foundry.${options.name}.session`)
      : options.channel;
  const lockName = `foundry.${options.name}.refresh`;
  // Only a lock across tabs proves that no other tab's credential request is still out.
  const acrossTabs = options.lock !== undefined || globalThis.navigator?.locks !== undefined;
  const unanswered = (transition: SessionTransition | null) => transition?.status === "uncertain" && transition.renewal === true;
  const listeners = new Set<(status: SessionStatus) => void>();
  let token: AccessToken | null = null;
  let current: SessionStatus = "unknown";
  let version = 0;
  let disposed = false;
  let renewing: Promise<string | null> | null = null;
  let refreshController: AbortController | null = null;
  let identity = 0;
  let appliedRevision = 0;
  let publicationFailed = false;
  let coordinationError: SessionCoordinationError | null = null;

  const fresh = (candidate: AccessToken | null): candidate is AccessToken =>
    candidate !== null && candidate.expiresAt - marginMs > now();
  const setStatus = (next: SessionStatus, notify = false) => {
    if (next === current && !notify) return;
    current = next;
    for (const listener of [...listeners]) listener(next);
  };
  const failCoordination = (error: unknown) => {
    if (!publicationFailed) version++;
    publicationFailed = true;
    if (error instanceof SessionCoordinationError) coordinationError = error;
    token = null;
    setStatus("signed-out");
  };
  const coordination: SessionCoordination = {
    read() {
      try { return storage.read(); }
      catch {
        const error = new SessionCoordinationError();
        failCoordination(error);
        throw error;
      }
    },
    write(transition) {
      try { storage.write(transition); }
      catch {
        const error = new SessionCoordinationError();
        failCoordination(error);
        throw error;
      }
    },
  };
  const synchronize = () => {
    // A failed write can leave the old active record readable. Only a new
    // successful local publication can release this session's failure latch.
    if (publicationFailed) {
      if (coordinationError !== null) throw coordinationError;
      return null;
    }
    const transition = coordination.read();
    if (transition !== null && transition.identity !== identity) {
      identity = transition.identity;
      version++;
      token = null;
      // An uncertain record outside the lock may be a transition in progress;
      // renewal decides it under the lock.
      setStatus(transition.status === "signed-out" ? "signed-out" : "unknown");
    } else if ((transition?.status === "active" || unanswered(transition)) && current === "signed-out") {
      setStatus("unknown");
    }
    return transition;
  };
  const apply = (message: SessionMessage) => {
    const changedIdentity = message.transition.identity !== identity;
    if (changedIdentity) {
      identity = message.transition.identity;
      version++;
    }
    appliedRevision = message.transition.revision;
    if (message.type === "signed-out") {
      token = null;
      setStatus("signed-out");
    } else {
      token = message.token;
      setStatus("signed-in", changedIdentity || message.type === "signed-in");
    }
  };
  const advance = (status: SessionTransition["status"], changeIdentity: boolean, renewal = false) => {
    const previous = coordination.read();
    const revision = (previous?.revision ?? 0) + 1;
    const nextIdentity = (previous?.identity ?? 0) + (changeIdentity ? 1 : 0);
    if (!Number.isSafeInteger(revision) || !Number.isSafeInteger(nextIdentity))
      throw new TypeError("session transition overflow");
    const transition: SessionTransition = {
      revision, identity: nextIdentity, status, ...(renewal ? { renewal } : {}),
    };
    // Only metadata is persisted, before releasing the credential lock.
    coordination.write(transition);
    return transition;
  };
  const publish = (event: SessionEvent, uncertain = false) => {
    let transition: SessionTransition;
    try {
      transition = advance(
        uncertain ? "uncertain" : event.type === "signed-out" ? "signed-out" : "active",
        event.type !== "token",
      );
    } catch (error) {
      failCoordination(error);
      throw error;
    }
    publicationFailed = false;
    coordinationError = null;
    const message: SessionMessage = { ...event, transition };
    if (!disposed) {
      apply(message);
      channel?.post(message);
    }
  };

  const stopListening = channel?.listen((message) => {
    if (disposed || publicationFailed) return;
    let latest: SessionTransition | null;
    try { latest = coordination.read(); }
    catch (error) {
      if (error instanceof SessionCoordinationError) return;
      throw error;
    }
    if (latest === null || message.transition.revision !== latest.revision ||
        message.transition.identity !== latest.identity || message.transition.status !== latest.status ||
        message.transition.revision <= appliedRevision) return;
    apply(message);
  });

  const renew = (startedVersion: number, controller: AbortController) =>
    lock.run(lockName, async () => {
      const startedTransition = synchronize();
      if (disposed || controller.signal.aborted) return null;
      // Under the lock no transition is in progress, so a record that is not
      // active is final, whichever identity this renewal started with. The
      // exception is a renewal without an answer, which the server settles below.
      // Without Web Locks another tab's request may still be out; a renewal of
      // it leaves the mark only when it ended without an answer.
      if (startedTransition !== null && startedTransition.status !== "active" && !unanswered(startedTransition)) {
        token = null;
        setStatus("signed-out");
        return null;
      }
      if (startedVersion !== version || current === "signed-out") return null;
      if (fresh(token)) return token.value;
      // Record that a renewal is out before sending the rotating credential, so
      // that it also shows after a crash. An "active" record would claim that
      // the cookie is known to be unused.
      const pending = advance("uncertain", false, acrossTabs);
      let outcome: RefreshOutcome;
      try {
        outcome = await options.refresh(controller.signal);
        controller.signal.throwIfAborted();
      } catch (error) {
        // The server used the cookie or it did not. A later call asks again: an
        // unused cookie renews, and a used one is refused, which ends the session
        // in every tab. The credential is single-use, so nothing happens twice.
        if (!acrossTabs && coordination.read()?.revision === pending.revision) advance("uncertain", false, true);
        synchronize();
        if (disposed || startedVersion !== version) return null;
        throw error;
      }
      // A newer credential transition owns the tab now.
      synchronize();
      if (disposed || startedVersion !== version) return null;
      if (outcome.kind === "signed-out") {
        publish({ type: "signed-out" });
        return null;
      }
      publish({ type: "token", token: outcome.token });
      return outcome.token.value;
    }, controller.signal);

  return {
    status: () => current,
    version() {
      if (!disposed) {
        try { synchronize(); }
        catch (error) {
          if (!(error instanceof SessionCoordinationError)) throw error;
        }
      }
      return version;
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    accessToken(signal) {
      if (disposed) return Promise.resolve(null);
      try { synchronize(); }
      catch (error) { return Promise.reject(error); }
      // After synchronize(), whose listeners may abort this very signal.
      if (signal?.aborted) return Promise.reject(signal.reason);
      if (fresh(token)) return Promise.resolve(token.value);
      if (current === "signed-out") return Promise.resolve(null);
      if (renewing === null) {
        const controller = new AbortController();
        refreshController = controller;
        const timer = setTimeout(
          () => controller.abort(new DOMException("Refresh timed out", "TimeoutError")),
          refreshTimeoutMs,
        );
        // Ending the wait cancels a request that is still queued for the lock.
        // Granted work keeps the lock until it exits; the next renewal queues
        // behind it.
        renewing = waitForToken(renew(version, controller), controller.signal).catch(error => {
          if (disposed) return null;
          throw error;
        }).finally(() => {
          clearTimeout(timer);
          renewing = null;
          refreshController = null;
        });
      }
      return waitForToken(renewing, signal);
    },
    runCredentials: (work) => lock.run(lockName, async () => {
      publish({ type: "signed-out" }, true);
      return work();
    }),
    signIn(next) {
      if (disposed) return;
      publish({ type: "signed-in", token: next });
    },
    rejected(value) {
      if (token?.value === value) token = null;
    },
    signOut() {
      if (disposed) return;
      publish({ type: "signed-out" });
    },
    dispose() {
      if (disposed) return;
      disposed = true;
      refreshController?.abort(new DOMException("Session disposed", "AbortError"));
      version++;
      token = null;
      stopListening?.();
      listeners.clear();
    },
  };
}

function waitForToken(pending: Promise<string | null>, signal?: AbortSignal): Promise<string | null> {
  if (signal === undefined) return pending;
  if (signal.aborted) return Promise.reject(signal.reason);
  return new Promise((resolve, reject) => {
    const abort = () => { signal.removeEventListener("abort", abort); reject(signal.reason); };
    signal.addEventListener("abort", abort, { once: true });
    pending.then(
      value => { signal.removeEventListener("abort", abort); resolve(value); },
      error => { signal.removeEventListener("abort", abort); reject(error); },
    );
  });
}

function sessionCoordination(name: string): SessionCoordination {
  if (typeof window === "undefined") {
    let transition: SessionTransition | null = null;
    return { read: () => transition, write: next => { transition = next; } };
  }
  const key = `foundry.${name}.session.transition`;
  return {
    read() {
      const value = window.localStorage.getItem(key);
      if (value === null) return null;
      const transition: unknown = JSON.parse(value);
      if (!isSessionTransition(transition)) throw new SessionCoordinationError();
      return transition;
    },
    write: transition => window.localStorage.setItem(key, JSON.stringify(transition)),
  };
}

function isSessionTransition(value: unknown): value is SessionTransition {
  return typeof value === "object" && value !== null &&
    "revision" in value && typeof value.revision === "number" && Number.isSafeInteger(value.revision) && value.revision > 0 &&
    "identity" in value && typeof value.identity === "number" && Number.isSafeInteger(value.identity) && value.identity >= 0 && value.identity <= value.revision &&
    "status" in value && (value.status === "active" || value.status === "signed-out" || value.status === "uncertain");
}

function webLock(): TabLock {
  const locks = globalThis.navigator?.locks;
  if (locks === undefined) {
    // Without Web Locks, serialize within this tab only.
    const queue = new Set<() => void>();
    let active = false;
    const next = () => {
      if (active) return;
      queue.values().next().value?.();
    };
    return {
      run<T>(_name: string, work: () => Promise<T>, signal?: AbortSignal): Promise<T> {
        return new Promise((resolve, reject) => {
          if (signal?.aborted) { reject(signal.reason); return; }
          const abort = () => {
            queue.delete(start);
            signal?.removeEventListener("abort", abort);
            reject(signal?.reason);
          };
          const start = () => {
            queue.delete(start);
            signal?.removeEventListener("abort", abort);
            active = true;
            Promise.resolve().then(work).then(resolve, reject).finally(() => {
              active = false;
              next();
            });
          };
          signal?.addEventListener("abort", abort, { once: true });
          queue.add(start);
          next();
        });
      },
    };
  }
  return {
    run<T>(name: string, work: () => Promise<T>, signal?: AbortSignal): Promise<T> {
      // The DOM typing nests the callback's promise; the runtime flattens it.
      return locks.request(name, signal === undefined ? {} : { signal }, work) as Promise<T>;
    },
  };
}

function broadcastChannel(name: string): TabChannel | null {
  if (typeof BroadcastChannel === "undefined") return null;
  const channel = new BroadcastChannel(name);
  return {
    post: (message) => channel.postMessage(message),
    listen(receive) {
      const handle = (event: MessageEvent<unknown>) => {
        if (isSessionMessage(event.data)) receive(event.data);
      };
      channel.addEventListener("message", handle);
      return () => {
        channel.removeEventListener("message", handle);
        channel.close();
      };
    },
  };
}

/** Same-origin scripts can post to the channel; accept only well-formed messages. */
function isSessionMessage(data: unknown): data is SessionMessage {
  if (typeof data !== "object" || data === null) return false;
  const message = data;
  if (!("transition" in message) || !isSessionTransition(message.transition) || !("type" in message)) return false;
  if (message.type === "signed-out") return message.transition.status !== "active";
  if (message.type !== "token" && message.type !== "signed-in") return false;
  if (message.transition.status !== "active" || !("token" in message)) return false;
  const token = message.token;
  return (
    typeof token === "object" &&
    token !== null &&
    "value" in token && typeof token.value === "string" &&
    token.value !== "" &&
    "expiresAt" in token && typeof token.expiresAt === "number" &&
    Number.isFinite(token.expiresAt)
  );
}

/** A browser login or refresh response: the access token only. */
export interface IssuedAccess {
  readonly tokens: {
    readonly access_token: string;
    readonly expires_in: string;
  };
}

/** The access token of a browser login or refresh response. */
export function accessTokenFrom(
  issued: IssuedAccess,
  now: () => number = Date.now,
): AccessToken {
  const seconds = Number(issued.tokens.expires_in);
  if (!Number.isSafeInteger(seconds) || seconds < 0)
    throw new TypeError("invalid access token lifetime");
  return accessTokenExpiring(issued.tokens.access_token, seconds, now);
}

/**
 * Runs a refresh-cookie call for a token session. A 401 means the server holds
 * no valid refresh credential for this browser (signed out). Any other failure
 * is no answer: it is thrown, and the session asks again when it next needs a token.
 */
export async function cookieRefresh(
  call: () => Promise<IssuedAccess>,
  now: () => number = Date.now,
): Promise<RefreshOutcome> {
  try {
    return { kind: "renewed", token: accessTokenFrom(await call(), now) };
  } catch (error) {
    if (error instanceof APIError && error.status === 401)
      return { kind: "signed-out" };
    throw error;
  }
}

/**
 * Wraps the generated client's transport with the portal's bearer token. A
 * 401 with the guard's Bearer challenge can renew the token and resend the
 * request once if its body is replayable. A request carrying its own Authorization
 * header passes through untouched. Sign-in and refresh use the plain transport.
 */
export function authenticatedTransport(
  base: HTTPTransport,
  session: TokenSession,
): HTTPTransport {
  return async (request) => {
    if (hasAuthorization(request)) return base(request);
    const version = session.version();
    let token: string | null;
    try {
      token = await session.accessToken(request.signal);
    } catch (error) {
      // A page that needs no sign-in also loads while the session cannot renew.
      if (!request.anonymous || request.signal?.aborted) throw error;
      token = null;
    }
    const response = await base(withBearer(request, token));
    if (
      response.status !== 401 ||
      token === null ||
      !replayable(request) ||
      session.version() !== version ||
      !hasBearerChallenge(response.headers)
    ) {
      return response;
    }
    session.rejected(token);
    let renewed: string | null;
    try {
      renewed = await session.accessToken(request.signal);
    } catch (error) {
      await response.close();
      throw error;
    }
    if (renewed === null || renewed === token || session.version() !== version)
      return response;
    await response.close();
    return base(withBearer(request, renewed));
  };
}

function hasBearerChallenge(headers: HTTPResponse["headers"]): boolean {
  return Object.entries(headers).some(
    ([name, value]) => name.toLowerCase() === "www-authenticate" && hasBareBearer(value),
  );
}

function hasBareBearer(value: string): boolean {
  // Commas separate both challenges and parameters. A token followed by
  // "=" continues the previous challenge, and quoted commas separate neither.
  const parameter = /^[!#$%&'*+.^_`|~0-9A-Za-z-]+[ \t]*=/;
  let quoted = false, start = 0, bareBearer = false;
  for (let index = 0; index <= value.length; index++) {
    const char = value[index];
    if (char === '"') quoted = !quoted;
    else if (quoted && char === "\\") index++;
    else if (!quoted && (char === "," || index === value.length)) {
      const part = value.slice(start, index).trim();
      start = index + 1;
      if (part === "") continue;
      if (bareBearer && !parameter.test(part)) return true;
      bareBearer = part.toLowerCase() === "bearer";
    }
  }
  return bareBearer && !quoted;
}

function withBearer(request: HTTPRequest, token: string | null): HTTPRequest {
  if (token === null) return request;
  return {
    ...request,
    headers: { ...request.headers, authorization: `Bearer ${token}` },
  };
}

function hasAuthorization(request: HTTPRequest): boolean {
  return Object.keys(request.headers).some(
    (name) => name.toLowerCase() === "authorization",
  );
}

function replayable(request: HTTPRequest): boolean {
  return (
    request.body === undefined ||
    typeof request.body === "string" ||
    request.body instanceof Blob
  );
}

/** Surface authentication descriptor binding this portal's operations to the runtime. */
export interface SurfaceAuthDescriptor<TClient, TProfile, TCredentials> {
  readonly guard: string;
  readonly identifier: keyof TCredentials;
  readonly login: (client: TClient, credentials: TCredentials) => Promise<IssuedAccess>;
  readonly refresh: (client: TClient) => Promise<IssuedAccess>;
  readonly logout: (client: TClient) => Promise<void>;
  readonly profile: (client: TClient) => Promise<TProfile>;
}

export interface PortalSessionOptions {
  readonly coordination?: SessionCoordination;
  readonly refreshTimeoutMs?: number;
  readonly now?: () => number;
  readonly lock?: TabLock;
  readonly channel?: TabChannel | null;
  readonly marginMs?: number;
}

/** A credential transition superseded a pending profile response. */
export class SessionChangedError extends Error {}

export interface PortalSession<TClient, TProfile, TCredentials> {
  readonly session: TokenSession;
  readonly api: TClient;
  readonly credentials: TClient;
  readonly identifier: keyof TCredentials;
  signInWithPassword(input: TCredentials): Promise<TProfile>;
  restoreSession(): Promise<TProfile | null>;
  signOut(): Promise<void>;
}

export function createPortalSession<TClient, TProfile, TCredentials>(
  descriptor: SurfaceAuthDescriptor<TClient, TProfile, TCredentials>,
  createClient: (transport: HTTPTransport) => TClient,
  baseTransport: HTTPTransport,
  options?: PortalSessionOptions,
): PortalSession<TClient, TProfile, TCredentials> {
  const credentialsClient = createClient(baseTransport);
  const session = createTokenSession({
    ...options,
    name: descriptor.guard,
    refresh: signal => cookieRefresh(
      () => descriptor.refresh(createClient(request => baseTransport({ ...request, signal }))),
      options?.now,
    ),
  });
  const apiClient = createClient(authenticatedTransport(baseTransport, session));
  return {
    session,
    api: apiClient,
    credentials: credentialsClient,
    identifier: descriptor.identifier,
    async signInWithPassword(input: TCredentials): Promise<TProfile> {
      const version = await session.runCredentials(async () => {
        const issued = await descriptor.login(credentialsClient, input);
        session.signIn(accessTokenFrom(issued, options?.now));
        return session.version();
      });
      const profile = await descriptor.profile(apiClient);
      if (session.version() !== version) {
        throw new SessionChangedError();
      }
      return profile;
    },
    async restoreSession(): Promise<TProfile | null> {
      const version = session.version();
      if ((await session.accessToken()) === null) return null;
      const profile = await descriptor.profile(apiClient);
      if (session.version() !== version) throw new SessionChangedError();
      return profile;
    },
    async signOut(): Promise<void> {
      await session.runCredentials(async () => {
        await descriptor.logout(credentialsClient);
        session.signOut();
      });
    },
  };
}
