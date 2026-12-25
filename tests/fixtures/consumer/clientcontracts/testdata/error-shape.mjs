import assert from "node:assert/strict";
import { getEventListeners } from "node:events";
import * as full from "./dist/strict/contracts_foundry.gen.js";
import * as service from "./dist/strict/contracts_services_foundry.gen.js";
import * as queue from "./dist/strict/contracts_queue_foundry.gen.js";
import * as members from "./dist/strict/contracts_members_foundry.gen.js";
import * as inline from "./dist/strict/inline.js";

const baseURL = process.argv[2];
const transport = async request => {
  const response = await fetch(request.url, {
    method: request.method, headers: request.headers, body: request.body, signal: request.signal,
  });
  return {
    status: response.status, headers: Object.fromEntries(response.headers), body: response.body ?? new Uint8Array(),
    async close() { if (response.body && !response.body.locked) await response.body.cancel(); },
  };
};
assert.equal(service.APIError, full.APIError);
assert.equal(queue.APIError, full.APIError);
assert.equal(members.APIError, full.APIError);

for (const strictResponses of [true, false]) {
  for (const sdk of [full, service, inline]) {
    const client = sdk.createClient(transport, {baseURL, strictResponses});
    for (const [name, code, other] of [
      ["serviceProbe", "invalid_request", "alternateProbe"],
      ["alternateProbe", "bad_request", "serviceProbe"],
    ]) {
      await assert.rejects(client[name]({}), error => {
        assert(error instanceof sdk.APIError);
        assert.equal(error.status, 400);
        assert.equal(error.code, code);
        assert.deepEqual({...error.response}, {code});
        assert(sdk.isOperationError(name, error));
        assert(!sdk.isOperationError(other, error));
        if (sdk !== inline) assert(full.isOperationError(name, error));
        return true;
      });
    }
    await assert.rejects(client.serviceHead({}), error => {
      assert(error instanceof sdk.APIError);
      assert.equal(error.status, 503);
      assert.equal(error.response, undefined);
      return true;
    });
  }
  for (const sdk of [queue, full, inline]) {
    await assert.rejects(sdk.createClient(transport, {baseURL, strictResponses}).queuesProbe({}), error => {
      assert(sdk.isOperationError("queuesProbe", error));
      assert.equal(error.status, 409);
      assert.equal(error.code, "queue_busy");
      assert.deepEqual({...error.response}, {reason: "queue_busy"});
      if (sdk !== inline) assert(!full.isOperationError("serviceProbe", error));
      return true;
    });
  }
  for (const sdk of [members, full, inline]) {
    const api = sdk.createClient(transport, {baseURL, strictResponses});
    for (const [name, code] of [["existing", "member_exists"], ["closed", "registration_closed"]]) {
      await assert.rejects(api.membersCreate({body: {name}}), error => {
        assert(error instanceof sdk.APIError);
        assert(sdk.isOperationError("membersCreate", error));
        assert.equal(error.response.error_code, code);
        if (name === "existing") assert.equal(error.response.details.existing.name, "Existing member");
        if (sdk !== inline) assert(!full.isOperationError("serviceProbe", error));
        return true;
      });
    }
  }
}

const encode = text => new TextEncoder().encode(text);
for (const forged of [
  new full.APIError(429, "invalid_request", {code: "invalid_request"}),
  new full.APIError(400, "invalid_request", {code: "temporarily_unavailable"}),
  new full.APIError(400, "invalid_request", {code: "invalid_request", extra: true}),
  new full.APIError(400, "invalid_request", {reason: "invalid_request"}),
]) assert(!service.isOperationError("serviceProbe", forged));

const contentType = {"content-type": "application/json"};
const valid = '{"code":"invalid_request"}';
const temporary = '{"code":"temporarily_unavailable"}';

async function exercise({body, status = 400, headers = contentType, strictResponses = false, check, close}) {
  let closes = 0, requests = 0;
  const controller = new AbortController();
  const api = full.createClient(async () => {
    requests++;
    return {
      status, headers, body, async close() { closes++; await close?.(); },
    };
  }, {baseURL, strictResponses});
  await assert.rejects(api.serviceProbe({}, {signal: controller.signal}), error => {
    assert.equal(error.status, status);
    if (check) check(error);
    else assert(error instanceof full.ResponseContractError);
    return true;
  });
  assert.equal(requests, 1, "error decoding repeated a POST");
  assert.equal(closes, 1);
  assert.equal(getEventListeners(controller.signal, "abort").length, 0);
}

for (const strictResponses of [true, false]) {
  for (const body of [
    '{}', '[]', '{"reason":"invalid_request"}', '{"code":null}', '{"code":"unknown"}',
    '{"code":"invalid_request","code":"invalid_request"}', '{"code":"invalid_request","other":1}',
    '{"status":400,"error_code":"bad_request","message":"Invalid request"}', valid + valid,
    '{"code":"temporarily_unavailable"}',
  ]) await exercise({body, strictResponses});
  await exercise({body: valid, status: 429, strictResponses});
  await exercise({body: valid, headers: {"content-type": "text/plain"}, strictResponses});
}
const limited = error => {
  assert(error instanceof full.ResponseContractError);
  assert(error.issues.some(issue => issue.code === "limit"));
};
await exercise({body: " ".repeat(97), check: limited});
await exercise({body: "é".repeat(49), check: limited});
await exercise({body: '{"code":[[]]}', check: limited});
await exercise({body: '{"code":"invalid_request","a":1,"b":2,"c":3,"d":4}', check: limited});
await exercise({body: "{}", close() { throw new Error("cleanup must preserve the contract failure"); }});
for (const [hint, expected] of [["1", 1], ["900", 900], ["86400", 86400], ["86401", undefined], ["0", undefined], ["1.5", undefined]]) {
  await exercise({
    body: temporary, status: 503, headers: {...contentType, "retry-after": hint},
    check(error) {
      assert(error instanceof service.APIError);
      assert(service.isOperationError("serviceProbe", error));
      assert(service.isOperationError("alternateProbe", error), "identical legal tuples are structurally shared");
      assert(!full.isOperationError("queuesProbe", error));
      assert.equal(error.retryAfterSeconds, expected);
    },
  });
}

let empties = 0;
await exercise({body: (async function* () {
  for (let i = 0; i < 80; i++) { empties++; yield new Uint8Array(); }
})()});
assert.equal(empties, 64);
await exercise({
  body: (async function* () {
    for (const byte of encode(valid.padEnd(96))) {
      for (let i = 0; i < 63; i++) yield new Uint8Array();
      yield Uint8Array.of(byte);
    }
  })(),
  check(error) { assert(full.isOperationError("serviceProbe", error)); },
});

// Transport close joins iterator release even when the triggering chunk already arrived.
{
  let release, returns = 0;
  const released = new Promise(resolve => { release = resolve; });
  await exercise({
    body: {
      [Symbol.asyncIterator]() { return this; },
      async next() { return {done: false, value: new Uint8Array(97)}; },
      async return() { returns++; release(); throw new Error("secondary iterator failure"); },
    },
    async close() { await released; throw new Error("secondary close failure"); },
    check: limited,
  });
  assert.equal(returns, 1);
}

// This transport wakes its read only from close(). Checking the signal only
// after next() resolves would leave the invocation pending.
for (const preAborted of [false, true]) {
  const controller = new AbortController();
  const reason = new Error("caller stopped reading");
  let closes = 0, reads = 0, wake;
  let entered;
  const reading = new Promise(resolve => { entered = resolve; });
  const client = full.createClient(async () => {
    if (preAborted) controller.abort(reason);
    return {
      status: 400, headers: contentType,
      body: {
        [Symbol.asyncIterator]() { return this; },
        next() {
          reads++;
          entered();
          return new Promise(resolve => { wake = () => resolve({done: true}); });
        },
      },
      async close() { closes++; wake?.(); throw new Error("secondary close failure"); },
    };
  }, {baseURL});
  const rejected = assert.rejects(client.serviceProbe({}, {signal: controller.signal}), error => error === reason);
  if (!preAborted) {
    await reading;
    assert(getEventListeners(controller.signal, "abort").length > 0);
    controller.abort(reason);
  }
  await rejected;
  assert.equal(reads, preAborted ? 0 : 1);
  assert.equal(closes, 1);
  assert.equal(getEventListeners(controller.signal, "abort").length, 0);
}
console.log("PASS strict HTTP error bytes, projections, bounded bodies and cancel-to-close transport");
