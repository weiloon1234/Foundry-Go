import assert from "node:assert/strict";
import { browserStorage } from "./browser-storage.mjs";
import { describe, it, mock } from "node:test";
import { pathToFileURL } from "node:url";

const { accessTokenExpiring, createTokenSession, SessionCoordinationError } = await import(pathToFileURL(process.argv[2]).href);

/** One exclusive lock shared by the tabs of a test, like Web Locks. */
function sharedLock() {
  let tail = Promise.resolve();
  let transition = null;
  return {
    coordination: {
      read: () => transition,
      write: next => { transition = next; },
    },
    run(_name, work) {
      const result = tail.then(work);
      tail = result.catch(() => undefined);
      return result;
    },
  };
}

/** Delivers each tab's messages to the other tabs, asynchronously. */
function sharedChannel(delayed = false) {
  const pending = [];
  const receivers = new Set();
  const channel = () => {
    let own;
    return {
      post(message) {
        for (const receive of receivers)
          if (receive !== own) {
            const deliver = () => receive(message);
            if (delayed) pending.push(deliver);
            else queueMicrotask(deliver);
          }
      },
      listen(receive) {
        own = receive;
        receivers.add(receive);
        return () => receivers.delete(receive);
      },
    };
  };
  channel.deliver = () => { for (const receive of pending.splice(0)) receive(); };
  return channel;
}

const at = (value, expiresAt) => ({
  value,
  expiresAt,
});
const renewed = (token) => ({
  kind: "renewed",
  token,
});

function tab(
  refresh,
  shared,
  now = () => 0,
) {
  return createTokenSession({
    name: "test",
    refresh,
    now,
    lock: shared.lock,
    coordination: shared.lock.coordination,
    channel: shared.channel(),
  });
}

describe("createTokenSession", () => {
  it("M1 persists only transition metadata, and another browser tab settles a renewal without an answer", async () => {
    const original = Object.getOwnPropertyDescriptor(globalThis, "window");
    const stored = new Map();
    Object.defineProperty(globalThis, "window", {
      configurable: true,
      value: { localStorage: {
        getItem: key => stored.get(key) ?? null,
        setItem: (key, value) => stored.set(key, value),
      } },
    });
    const lock = sharedLock();
    const record = () => JSON.parse([...stored.values()][0]);
    const one = createTokenSession({ name: "browser", lock, channel: null, refresh: async () => { throw new TypeError("lost response"); } });
    const settle = mock.fn(async () => renewed(at("settled", Date.now() + 60_000)));
    const two = createTokenSession({ name: "browser", lock, channel: null, refresh: settle });
    try {
      await one.runCredentials(async () => one.signIn(at("memory-only", 0)));
      assert.deepEqual(Object.keys(record()).sort(), ["identity", "revision", "status"]);
      await assert.rejects(one.accessToken(), TypeError);
      assert.equal(stored.size, 1);
      const { identity, revision, ...rest } = record();
      assert.deepEqual([identity, revision], [2, 3]);
      assert.deepEqual(rest, { status: "uncertain", renewal: true });
      assert.equal(await two.accessToken(), "settled");
      assert.equal(settle.mock.callCount(), 1);
      assert.deepEqual(record(), { identity: 2, revision: 5, status: "active" });
      stored.set("foundry.browser.session.transition", "invalid");
      await assert.rejects(two.accessToken(), SessionCoordinationError);
    } finally {
      one.dispose();
      two.dispose();
      if (original === undefined) delete globalThis.window;
      else Object.defineProperty(globalThis, "window", original);
    }
  });

  it("M1 refuses refresh if the shared uncertainty marker cannot be written", async () => {
    const refresh = mock.fn(async () => renewed(at("unsafe", 60_000)));
    const unavailable = new Error("storage unavailable");
    const session = createTokenSession({
      name: "storage-failure", channel: null, refresh,
      coordination: { read: () => null, write: () => { throw unavailable; } },
    });
    await assert.rejects(session.accessToken(), SessionCoordinationError);
    assert.equal(refresh.mock.callCount(), 0);
    session.dispose();
  });

  it("M1 ends the session in every tab when the server refuses the cookie of a renewal without an answer", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel(true) };
    const lost = mock.fn(async () => { throw new TypeError("lost rotation response"); });
    const first = tab(lost, shared);
    const used = mock.fn(async () => ({ kind: "signed-out" }));
    const second = tab(used, shared);
    const outcomes = await Promise.allSettled([first.accessToken(), second.accessToken()]);
    assert.ok(outcomes[0].reason instanceof TypeError);
    assert.deepEqual(outcomes[1], { status: "fulfilled", value: null });
    const third = tab(used, shared);
    assert.equal(await third.accessToken(), null);
    shared.channel.deliver();
    assert.equal(await first.accessToken(), null);
    assert.deepEqual([lost.mock.callCount(), used.mock.callCount()], [1, 1], "a refused cookie is never sent again");
    assert.deepEqual([first, second, third].map(session => session.status()), ["signed-out", "signed-out", "signed-out"]);
    await second.runCredentials(async () => second.signIn(at("new-login", 60_000)));
    assert.equal(await second.accessToken(), "new-login");
    for (const session of [first, second, third]) session.dispose();
  });

  for (const transition of ["signed-out", "signed-in", "token"]) it(
    `M2 ignores delayed ${transition} messages after a newer login`,
    async () => {
      const shared = { lock: sharedLock(), channel: sharedChannel(true) };
      const first = tab(async () => renewed(at("old-refresh", 120_000)), shared);
      const second = tab(async () => renewed(at("new-renewal", 60_000)), shared);
      if (transition === "token") await first.accessToken();
      else await first.runCredentials(async () => {
        if (transition === "signed-out") first.signOut();
        else first.signIn(at("old-login", 120_000));
      });
      await second.runCredentials(async () => second.signIn(at("new-login", 60_000)));
      const version = second.version();
      if (transition === "token") second.rejected("new-login");
      shared.channel.deliver();
      assert.equal(await second.accessToken(), transition === "token" ? "new-renewal" : "new-login");
      assert.equal(second.version(), version);
      assert.equal(await first.accessToken(), "new-login");
      first.dispose();
      second.dispose();
    },
  );

  for (const operation of ["signIn", "signOut"]) it(
    `N1 invalidates local credentials when ${operation} cannot publish metadata`,
    async () => {
      const lock = sharedLock();
      let fail = false;
      const unavailable = new Error("storage unavailable");
      const refresh = mock.fn(async () => renewed(at("unsafe", 60_000)));
      const session = createTokenSession({
        name: "failed-transition", channel: null, now: () => 0, lock, refresh,
        coordination: {
          read: lock.coordination.read,
          write: next => { if (fail) throw unavailable; lock.coordination.write(next); },
        },
      });
      session.signIn(at("account-a", 60_000));
      const version = session.version();
      fail = true;
      assert.throws(() => session[operation](at("account-b", 60_000)), SessionCoordinationError);
      assert.equal(session.status(), "signed-out", `N1 ${operation} local invalidation`);
      assert.notEqual(session.version(), version);
      await assert.rejects(session.accessToken(), SessionCoordinationError);
      assert.equal(refresh.mock.callCount(), 0);
      fail = false;
      await assert.rejects(session.accessToken(), SessionCoordinationError, "storage recovery must not revive the old identity");
      session.signIn(at("new-login", 60_000));
      assert.equal(await session.accessToken(), "new-login");
      session.dispose();
    },
  );

  it("N2 notifies an account change when refresh supersedes its sign-in message", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel(true) };
    const one = tab(async () => renewed(at("account-b-refresh", 60_000)), shared);
    const two = tab(async () => ({ kind: "signed-out" }), shared);
    await one.runCredentials(async () => one.signIn(at("account-a", 60_000)));
    shared.channel.deliver();
    const version = two.version();
    const statuses = [];
    two.subscribe(status => statuses.push(status));
    await one.runCredentials(async () => one.signIn(at("account-b", 60_000)));
    one.rejected("account-b");
    assert.equal(await one.accessToken(), "account-b-refresh");
    shared.channel.deliver();
    assert.equal(await two.accessToken(), "account-b-refresh");
    assert.notEqual(two.version(), version);
    assert.deepEqual(statuses, ["signed-in"], "N2 account change must notify even without a status change");
    one.rejected("account-b-refresh");
    await one.accessToken();
    shared.channel.deliver();
    assert.deepEqual(statuses, ["signed-in"], "same-identity renewal must remain silent");
    one.dispose();
    two.dispose();
  });

  for (const webLocks of [true, false]) it(`cancels queued renewal and permits the next renewal (Web Locks=${webLocks})`, async t => {
    const previous = Object.getOwnPropertyDescriptor(globalThis, "navigator");
    const queue = [];
    const signals = [];
    let active = false;
    const next = () => { if (!active) queue[0]?.(); };
    const locks = {
      request(_name, options, work) {
        if (options.signal) signals.push(options.signal);
        return new Promise((resolve, reject) => {
          const remove = () => {
            queue.splice(queue.indexOf(start), 1);
            options.signal?.removeEventListener("abort", abort);
          };
          const abort = () => { remove(); reject(options.signal.reason); };
          const start = () => {
            remove();
            active = true;
            Promise.resolve().then(work).then(resolve, reject).finally(() => { active = false; next(); });
          };
          if (options.signal?.aborted) { reject(options.signal.reason); return; }
          options.signal?.addEventListener("abort", abort, { once: true });
          queue.push(start);
          next();
        });
      },
    };
    Object.defineProperty(globalThis, "navigator", { configurable: true, value: webLocks ? { locks } : {} });
    t.after(() => {
      if (previous) Object.defineProperty(globalThis, "navigator", previous);
      else delete globalThis.navigator;
    });
    const release = Promise.withResolvers();
    const entered = Promise.withResolvers();
    const writes = [];
    const refresh = mock.fn(async () => renewed(at("renewed", 60_000)));
    const session = createTokenSession({
      name: "queued", channel: null, refresh, refreshTimeoutMs: 10, now: () => 0,
      coordination: { read: () => writes.at(-1) ?? null, write: next => writes.push(next) },
    });
    const holder = session.runCredentials(async () => {
      session.signIn(at("expired", 0));
      entered.resolve();
      await release.promise;
    });
    await entered.promise;
    const before = [...writes];
    try {
      for (let attempt = 0; attempt < 2; attempt++) {
        await assert.rejects(session.accessToken(), { name: "TimeoutError" });
        assert.equal(session.status(), "signed-in", "a renewal that waited too long says nothing about the session");
        assert.equal(refresh.mock.callCount(), 0);
        assert.deepEqual(writes, before, "queued abort must not publish uncertainty");
        if (webLocks) {
          assert.equal(signals.length, attempt + 1, "each wait gets a fresh renewal controller");
          assert.equal(signals.at(-1).aborted, true);
          assert.equal(queue.length, 0, "aborted waiter leaves the native queue");
        }
      }
      release.resolve();
      await holder;
      assert.equal(await session.accessToken(), "renewed");
      assert.equal(refresh.mock.callCount(), 1, "aborted work never runs after the holder exits");
    } finally {
      release.resolve();
      await holder;
      session.dispose();
    }
  });

  it("a renewal that times out keeps the session, records the missing answer and lets the next call ask", async () => {
    const lock = sharedLock();
    const answers = [
      signal => new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), { once: true })),
      async () => renewed(at("second", Date.now() + 60_000)),
    ];
    const refresh = mock.fn(signal => answers.shift()(signal));
    const session = createTokenSession({ name: "holder", lock, coordination: lock.coordination, channel: null, refresh, refreshTimeoutMs: 10 });
    try {
      await session.runCredentials(async () => session.signIn(at("expired", 0)));
      const version = session.version();
      await assert.rejects(session.accessToken(), { name: "TimeoutError" });
      assert.equal(session.status(), "signed-in");
      const { status, renewal } = lock.coordination.read();
      assert.deepEqual({ status, renewal }, { status: "uncertain", renewal: true });
      assert.equal(await session.accessToken(), "second");
      assert.equal(session.version(), version, "the same person stays signed in");
      assert.equal(refresh.mock.callCount(), 2);
    } finally { session.dispose(); }
  });

  it("a call right after a time-out starts its own renewal, and never beside the first request", async () => {
    const lock = sharedLock();
    let running = 0, most = 0, calls = 0;
    const finish = Promise.withResolvers();
    const refresh = async () => {
      most = Math.max(most, ++running);
      // The first request ignores its signal, as a transport of the application may.
      if (++calls === 1) await finish.promise;
      running--;
      return renewed(at(`answer-${calls}`, Date.now() + 60_000));
    };
    const session = createTokenSession({ name: "retry", lock, coordination: lock.coordination, channel: null, refresh, refreshTimeoutMs: 100 });
    try {
      let retried;
      await session.accessToken().catch(error => {
        assert.equal(error.name, "TimeoutError");
        retried = session.accessToken();
      });
      await new Promise(resolve => setTimeout(resolve, 5));
      assert.equal(calls, 1, "the second renewal waits for the first request");
      finish.resolve();
      assert.equal(await retried, "answer-2");
      assert.equal(most, 1);
    } finally { session.dispose(); }
  });

  it("M5 bounds refresh waits without releasing an uncooperative credential writer", async () => {
    const entered = Promise.withResolvers();
    const finish = Promise.withResolvers();
    const lock = sharedLock();
    const session = createTokenSession({
      name: "uncooperative",
      channel: null,
      lock,
      coordination: lock.coordination,
      refreshTimeoutMs: 10,
      refresh: () => { entered.resolve(); return finish.promise; },
    });
    const pending = session.accessToken();
    await entered.promise;
    let acquired = false;
    const login = session.runCredentials(async () => {
      acquired = true;
      session.signIn(at("new-login", Date.now() + 60_000));
    });
    try {
      assert.equal(await Promise.race([pending.catch(error => error.name), new Promise(resolve => setTimeout(() => resolve("pending"), 100))]), "TimeoutError");
      assert.equal(acquired, false);
    } finally {
      finish.resolve(renewed(at("late-refresh", Date.now() + 60_000)));
      await login;
      session.dispose();
    }
  });

  it("serializes login cookie writes behind an in-flight refresh", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel() };
    let finish;
    const first = tab(
      () => new Promise((resolve) => (finish = resolve)),
      shared,
    );
    const second = tab(async () => ({ kind: "signed-out" }), shared);
    const refresh = first.accessToken();
    await Promise.resolve();
    const login = mock.fn(async () => second.signIn(at("new", 60_000)));
    const signingIn = second.runCredentials(login);
    await Promise.resolve();
    assert.equal(login.mock.callCount(), 0);
    finish(renewed(at("old", 120_000)));
    await refresh;
    await signingIn;
    await Promise.resolve();
    assert.equal(await first.accessToken(), "new");
    assert.equal(await second.accessToken(), "new");
  });

  it("accepts a newer login even when its token expires sooner", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel() };
    const one = tab(async () => ({ kind: "signed-out" }), shared);
    const two = tab(async () => ({ kind: "signed-out" }), shared);
    one.signIn(at("old", 120_000));
    await Promise.resolve();
    two.signIn(at("new", 60_000));
    await Promise.resolve();
    assert.equal(await one.accessToken(), "new");
  });

  it("ignores a refresh arriving after disposal", async () => {
    let finish;
    const session = tab(
      () => new Promise((resolve) => (finish = resolve)),
      { lock: sharedLock(), channel: sharedChannel() },
    );
    const pending = session.accessToken();
    await Promise.resolve();
    session.dispose();
    finish(renewed(at("disposed", 60_000)));
    assert.equal(await pending, null);
    assert.equal(await session.accessToken(), null);
  });

  for (const origin of ["local", "other tab"]) it(
    `discards a refresh finishing after ${origin} sign-out`,
    async () => {
      const shared = { lock: sharedLock(), channel: sharedChannel() };
      let finish;
      const refresh = mock.fn(
        () => new Promise((resolve) => (finish = resolve)),
      );
      const session = tab(refresh, shared);
      const other = tab(async () => ({ kind: "signed-out" }), shared);
      const pending = session.accessToken();
      await Promise.resolve();
      if (origin === "local") session.signOut();
      else other.signOut();
      await Promise.resolve();
      finish(renewed(at("revoked", 60_000)));
      assert.equal(await pending, null);
      assert.equal(session.status(), "signed-out");
      assert.equal(await session.accessToken(), null);
      assert.equal(other.status(), "signed-out");
    },
  );

  for (const outcome of ["renewed", "signed-out", "failed"]) it(
    `ignores an old ${outcome} refresh after a new sign-in`,
    async () => {
      let finish;
      let fail;
      const session = tab(
        () =>
          new Promise((resolve, reject) => {
            finish = resolve;
            fail = reject;
          }),
        { lock: sharedLock(), channel: sharedChannel() },
      );
      const pending = session.accessToken();
      await Promise.resolve();
      session.signIn(at("new-login", 60_000));
      if (outcome === "failed") fail(new TypeError("network"));
      else
        finish(
          outcome === "renewed"
            ? renewed(at("old-login", 120_000))
            : { kind: "signed-out" },
        );
      assert.equal(await pending, null);
      assert.equal(session.status(), "signed-in");
      assert.equal(await session.accessToken(), "new-login");
    },
  );

  it("does not start a queued refresh after sign-out", async () => {
    const refresh = mock.fn(async () => renewed(at("revoked", 60_000)));
    const session = tab(refresh, {
      lock: sharedLock(),
      channel: sharedChannel(),
    });
    const pending = session.accessToken();
    session.signOut();
    assert.equal(await pending, null);
    assert.equal(refresh.mock.callCount(), 0);
  });

  it("renews once for concurrent callers", async () => {
    const refresh = mock.fn(async () => renewed(at("a1", 60_000)));
    const session = tab(refresh, {
      lock: sharedLock(),
      channel: sharedChannel(),
    });
    const tokens = await Promise.all(
      Array.from({ length: 5 }, () => session.accessToken()),
    );
    assert.deepEqual(tokens, ["a1", "a1", "a1", "a1", "a1"]);
    assert.equal(refresh.mock.callCount(), 1);
    assert.equal(session.status(), "signed-in");
  });

  it("reuses a fresh token and renews within the margin before expiry", async () => {
    let clock = 0;
    const outcomes = [renewed(at("a1", 60_000)), renewed(at("a2", 120_000))];
    const refresh = mock.fn(async () => outcomes.shift());
    const session = tab(
      refresh,
      { lock: sharedLock(), channel: sharedChannel() },
      () => clock,
    );
    assert.equal(await session.accessToken(), "a1");
    clock = 29_000;
    assert.equal(await session.accessToken(), "a1");
    clock = 31_000;
    assert.equal(await session.accessToken(), "a2");
    assert.equal(refresh.mock.callCount(), 2);
  });

  it("lets a tab waiting for the lock adopt another tab's renewal", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel() };
    const first = mock.fn(async () => renewed(at("a1", 60_000)));
    const second = mock.fn(async () => renewed(at("b1", 60_000)));
    const one = tab(first, shared);
    const two = tab(second, shared);
    const [a, b] = await Promise.all([one.accessToken(), two.accessToken()]);
    assert.deepEqual([a, b], ["a1", "a1"]);
    assert.equal(first.mock.callCount(), 1);
    assert.equal(second.mock.callCount(), 0);
  });

  it("lets a tab opened during another tab's renewal wait for its token", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel() };
    let finish;
    const one = tab(() => new Promise((resolve) => (finish = resolve)), shared);
    await one.runCredentials(async () => one.signIn(at("expired", 0)));
    const renewing = one.accessToken();
    // The renewing tab has recorded uncertainty and sent its refresh.
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(shared.lock.coordination.read().status, "uncertain");
    const retry = mock.fn(async () => renewed(at("unsafe-retry", 60_000)));
    const two = tab(retry, shared);
    const waiting = two.accessToken();
    assert.equal(two.status(), "unknown");
    finish(renewed(at("a1", 60_000)));
    assert.equal(await renewing, "a1");
    assert.equal(await waiting, "a1");
    assert.equal(two.status(), "signed-in");
    assert.equal(retry.mock.callCount(), 0);
    one.dispose();
    two.dispose();
  });

  it("signs every tab out when the server rejects the refresh credential", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel() };
    const one = tab(async () => ({ kind: "signed-out" }), shared);
    const otherRefresh = mock.fn(async () => renewed(at("b1", 60_000)));
    const two = tab(otherRefresh, shared);
    assert.equal(await one.accessToken(), null);
    await Promise.resolve();
    assert.equal(one.status(), "signed-out");
    assert.equal(two.status(), "signed-out");
    assert.equal(await two.accessToken(), null);
    assert.equal(otherRefresh.mock.callCount(), 0);
  });

  it("keeps every tab signed in while renewals get no answer, and renews when the server is back", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel() };
    const offline = new TypeError("network");
    const outcomes = [offline, offline, renewed(at("a2", 120_000))];
    const refresh = mock.fn(async () => {
      const outcome = outcomes.shift();
      if (outcome === offline) throw offline;
      return outcome;
    });
    const one = tab(refresh, shared, () => 60_000);
    const two = tab(async () => ({ kind: "signed-out" }), shared);
    await one.runCredentials(async () => one.signIn(at("a1", 60_000)));
    await Promise.resolve();
    const versions = [one.version(), two.version()];
    const statuses = [];
    for (const session of [one, two]) session.subscribe(status => statuses.push(status));
    // Callers of the same moment share one attempt and its error.
    const together = await Promise.allSettled([one.accessToken(), one.accessToken()]);
    assert.deepEqual(together.map(outcome => outcome.reason), [offline, offline]);
    await assert.rejects(one.accessToken(), error => error === offline);
    assert.equal(await two.accessToken(), "a1", "a tab with a valid token goes on");
    assert.equal(await one.accessToken(), "a2");
    assert.equal(refresh.mock.callCount(), 3);
    await Promise.resolve();
    assert.equal(await two.accessToken(), "a2");
    assert.deepEqual([one.version(), two.version()], versions);
    assert.deepEqual(statuses, [], "nobody sees a sign-out");
  });

  for (const operation of ["sign-in", "sign-out"]) it(
    `never renews after a ${operation} without an answer`,
    async () => {
      const shared = { lock: sharedLock(), channel: sharedChannel() };
      const refresh = mock.fn(async () => { throw new TypeError("network"); });
      const session = tab(refresh, shared);
      await session.runCredentials(async () => session.signIn(at("expired", 0)));
      // The renewal's mark must not survive the person's own decision.
      await assert.rejects(session.accessToken(), TypeError);
      await assert.rejects(session.runCredentials(async () => { throw new TypeError("lost answer"); }), TypeError);
      assert.deepEqual(Object.keys(shared.lock.coordination.read()).sort(), ["identity", "revision", "status"]);
      assert.equal(await session.accessToken(), null);
      const opened = tab(refresh, shared);
      assert.equal(await opened.accessToken(), null);
      assert.deepEqual([session.status(), opened.status()], ["signed-out", "signed-out"]);
      assert.equal(refresh.mock.callCount(), 1);
    },
  );

  it("lets a later call ask only after a renewal, never after another transition", async () => {
    for (const record of [
      { status: "uncertain", renewal: "true" },
      { status: "uncertain", renewal: 1 },
      { status: "signed-out", renewal: true },
    ]) {
      const shared = { lock: sharedLock(), channel: sharedChannel() };
      const refresh = mock.fn(async () => renewed(at("never", 60_000)));
      shared.lock.coordination.write({ revision: 1, identity: 1, ...record });
      assert.equal(await tab(refresh, shared).accessToken(), null);
      assert.equal(refresh.mock.callCount(), 0, JSON.stringify(record));
    }
  });

  it("follows the sign-in of another tab when its own renewal fails meanwhile", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel(true) };
    let fail;
    const one = tab(() => new Promise((_, reject) => (fail = reject)), shared);
    const two = tab(async () => ({ kind: "signed-out" }), shared);
    await one.runCredentials(async () => one.signIn(at("a1", 0)));
    const pending = one.accessToken();
    await new Promise((resolve) => setImmediate(resolve));
    two.signIn(at("b1", 60_000)); // Its message has not arrived yet.
    fail(new TypeError("network"));
    assert.equal(await pending, null, "the failure belongs to the account that left");
    shared.channel.deliver();
    assert.equal(await one.accessToken(), "b1");
  });

  it("starts no renewal for a caller whose signal a status listener aborts", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel() };
    const refresh = mock.fn(async () => { throw new TypeError("network"); });
    const session = tab(refresh, shared);
    await session.runCredentials(async () => session.signIn(at("expired", 0)));
    const { revision, identity } = shared.lock.coordination.read();
    shared.lock.coordination.write({ revision: revision + 1, identity: identity + 1, status: "active" });
    const caller = new AbortController(), reason = new Error("the page is gone");
    session.subscribe(() => caller.abort(reason));
    await assert.rejects(session.accessToken(caller.signal), error => error === reason);
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(refresh.mock.callCount(), 0);
  });

  it("ignores a renewal failing after disposal", async () => {
    let fail;
    const session = tab(
      () => new Promise((_, reject) => (fail = reject)),
      { lock: sharedLock(), channel: sharedChannel() },
    );
    const pending = session.accessToken();
    await Promise.resolve();
    session.dispose();
    fail(new TypeError("network"));
    assert.equal(await pending, null);
  });

  it("renews a rejected token but keeps a newer one", async () => {
    const refresh = mock.fn(async () => renewed(at("a2", 60_000)));
    const session = tab(refresh, {
      lock: sharedLock(),
      channel: sharedChannel(),
    });
    session.signIn(at("a1", 60_000));
    session.rejected("stale");
    assert.equal(await session.accessToken(), "a1");
    session.rejected("a1");
    assert.equal(await session.accessToken(), "a2");
    assert.equal(refresh.mock.callCount(), 1);
  });

  it("shares sign-in and sign-out with the portal's other tabs", async () => {
    const shared = { lock: sharedLock(), channel: sharedChannel() };
    const refresh = mock.fn(async () => renewed(at("x", 60_000)));
    const one = tab(refresh, shared);
    const two = tab(refresh, shared);
    const statuses = [];
    two.subscribe((status) => statuses.push(status));
    one.signIn(at("a1", 60_000));
    await Promise.resolve();
    assert.equal(await two.accessToken(), "a1");
    one.signOut();
    await Promise.resolve();
    assert.equal(two.status(), "signed-out");
    assert.deepEqual(statuses, ["signed-in", "signed-out"]);
    assert.equal(refresh.mock.callCount(), 0);
  });

  it("computes expiry from expires_in seconds", () => {
    assert.deepEqual(accessTokenExpiring("a", 900, () => 1_000), {
      value: "a",
      expiresAt: 901_000,
    });
  });
});

describe("without Web Locks", () => {
  /** Opens tabs that share storage and messages, but nothing that tells them whether another tab's request is still out. */
  function opener(t) {
    const previous = Object.getOwnPropertyDescriptor(globalThis, "navigator");
    Object.defineProperty(globalThis, "navigator", { configurable: true, value: {} });
    t.after(() => previous ? Object.defineProperty(globalThis, "navigator", previous) : delete globalThis.navigator);
    let transition = null;
    const coordination = { read: () => transition, write: next => { transition = next; } };
    const channel = sharedChannel();
    return (refresh, options) =>
      createTokenSession({ name: "fallback", coordination, channel: channel(), now: () => 0, refresh, ...options });
  }

  it("a tab never sends the cookie of a renewal that is still out in another tab", async t => {
    const open = opener(t), answer = Promise.withResolvers();
    const first = open(() => answer.promise);
    const beside = mock.fn(async () => ({ kind: "signed-out" })), second = open(beside);
    await first.runCredentials(async () => first.signIn(at("expired", 0)));
    const pending = first.accessToken();
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(await second.accessToken(), null, "it waits for the token of the other tab");
    answer.resolve(renewed(at("shared", 60_000)));
    assert.equal(await pending, "shared");
    await Promise.resolve();
    assert.equal(await second.accessToken(), "shared");
    assert.equal(beside.mock.callCount(), 0);
  });

  it("asks again after a renewal that ended without an answer, also after a page load", async t => {
    const open = opener(t), offline = new TypeError("offline");
    const first = open(async () => { throw offline; });
    await first.runCredentials(async () => first.signIn(at("expired", 0)));
    for (let attempt = 0; attempt < 2; attempt++)
      await assert.rejects(first.accessToken(), error => error === offline);
    assert.equal(await open(async () => renewed(at("settled", 60_000))).accessToken(), "settled");
  });

  it("an open tab asks itself after the renewal of another tab ended without an answer", async t => {
    const open = opener(t), answer = Promise.withResolvers();
    const first = open(() => answer.promise), second = open(async () => renewed(at("settled", 60_000)));
    await first.runCredentials(async () => first.signIn(at("expired", 0)));
    const pending = first.accessToken();
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(await second.accessToken(), null);
    answer.reject(new TypeError("offline"));
    await assert.rejects(pending, TypeError);
    assert.equal(await second.accessToken(), "settled");
  });

  it("a renewal without an answer leaves the running sign-in of another tab alone", async t => {
    const open = opener(t), renewal = Promise.withResolvers(), login = Promise.withResolvers();
    const beside = mock.fn(async () => ({ kind: "signed-out" }));
    const first = open(() => renewal.promise), second = open(beside), third = open(beside);
    await first.runCredentials(async () => first.signIn(at("expired", 0)));
    const pending = first.accessToken();
    await new Promise((resolve) => setImmediate(resolve));
    const signingIn = second.runCredentials(async () => second.signIn(await login.promise));
    await new Promise((resolve) => setImmediate(resolve));
    renewal.reject(new TypeError("offline"));
    assert.equal(await pending, null);
    assert.equal(await third.accessToken(), null);
    assert.equal(beside.mock.callCount(), 0, "the cookie belongs to the sign-in");
    login.resolve(at("b1", 60_000));
    await signingIn;
  });

  it("a lock of the application counts as one across tabs", async t => {
    const open = opener(t), answer = Promise.withResolvers(), lock = sharedLock();
    const session = open(() => answer.promise, { lock, coordination: lock.coordination });
    await session.runCredentials(async () => session.signIn(at("expired", 0)));
    const pending = session.accessToken();
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(lock.coordination.read().renewal, true);
    answer.resolve(renewed(at("a1", 60_000)));
    assert.equal(await pending, "a1");
  });
});

for (const denial of ["getter", "read", "write"]) {
  for (const active of [false, true]) it(`browser ${denial} denial fails closed (active=${active})`, async t => {
    const storage = browserStorage(t);
    const refresh = mock.fn(async () => renewed(at("rotated", 60_000)));
    if (!active) storage.deny(denial);
    const session = createTokenSession({ name: "denied", channel: null, now: () => 0, refresh });
    t.after(() => session.dispose());
    assert.equal(storage.accesses(), 0, "construction must defer storage access");
    assert.equal(session.status(), "unknown");
    if (active) {
      session.signIn(at("old-bearer", 60_000));
      assert.equal(await session.accessToken(), "old-bearer");
      session.rejected("old-bearer");
      storage.deny(denial);
    }
    assert.doesNotThrow(() => session.version());
    await assert.rejects(session.accessToken(), SessionCoordinationError);
    assert.equal(session.status(), "signed-out");
    assert.throws(() => session.signIn(at("unsafe", 60_000)), error => {
      assert.ok(error instanceof SessionCoordinationError);
      assert.equal(error.name, "SessionCoordinationError");
      assert.equal(error.message, "Session coordination is unavailable");
      assert.equal(error.cause, undefined);
      return true;
    });
    let sent = false;
    await assert.rejects(session.runCredentials(async () => { sent = true; }), SessionCoordinationError);
    assert.equal(sent, false);
    assert.equal(refresh.mock.callCount(), 0);
    storage.deny(null);
    await assert.rejects(session.accessToken(), SessionCoordinationError, "readable old metadata cannot revive credentials");
    session.signIn(at("new-bearer", 60_000));
    assert.equal(await session.accessToken(), "new-bearer");
    assert.equal(JSON.stringify([...storage.stored.values()]).includes("bearer"), false);
  });

  it(`browser ${denial} denial clears an existing fresh bearer`, async t => {
    const storage = browserStorage(t);
    const session = createTokenSession({ name: "fresh", channel: null, now: () => 0, refresh: async () => renewed(at("unsafe", 60_000)) });
    t.after(() => session.dispose());
    session.signIn(at("old", 60_000));
    const before = session.version();
    storage.deny(denial);
    assert.throws(() => session.signIn(at("new", 60_000)), SessionCoordinationError);
    assert.equal(session.status(), "signed-out");
    assert.notEqual(session.version(), before);
    storage.deny(null);
    await assert.rejects(session.accessToken(), SessionCoordinationError);
  });
}

for (const denial of ["getter", "read"]) it(`cross-tab messages contain browser ${denial} denial`, async t => {
  const storage = browserStorage(t);
  const channel = sharedChannel(true);
  const lock = sharedLock();
  const one = createTokenSession({ name: "messages", lock, channel: channel(), now: () => 0, refresh: async () => ({ kind: "signed-out" }) });
  const two = createTokenSession({ name: "messages", lock, channel: channel(), now: () => 0, refresh: async () => ({ kind: "signed-out" }) });
  t.after(() => { one.dispose(); two.dispose(); });
  await one.runCredentials(async () => one.signIn(at("old", 60_000)));
  channel.deliver();
  assert.equal(await two.accessToken(), "old");
  await one.runCredentials(async () => one.signIn(at("new", 60_000)));
  storage.deny(denial);
  assert.doesNotThrow(() => channel.deliver());
  assert.equal(two.status(), "signed-out");
  await assert.rejects(two.accessToken(), SessionCoordinationError);
});

it("custom coordination read errors are redacted and clear a fresh bearer", async t => {
  let transition = null;
  let denied = false;
  const session = createTokenSession({
    name: "custom-read", channel: null, now: () => 0,
    refresh: async () => renewed(at("unsafe", 60_000)),
    coordination: {
      read() { if (denied) throw new Error("private storage detail"); return transition; },
      write: next => { transition = next; },
    },
  });
  t.after(() => session.dispose());
  session.signIn(at("old", 60_000));
  denied = true;
  await assert.rejects(session.accessToken(), error => {
    assert.ok(error instanceof SessionCoordinationError);
    assert.equal(error.message, "Session coordination is unavailable");
    assert.equal(error.cause, undefined);
    return true;
  });
  assert.equal(session.status(), "signed-out");
  denied = false;
  await assert.rejects(session.accessToken(), SessionCoordinationError);
});
