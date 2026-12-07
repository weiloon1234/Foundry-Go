import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { pathToFileURL } from "node:url";

const { authenticatedTransport } = await import(pathToFileURL(process.argv[2]).href);
const sdk = await import(pathToFileURL(process.argv[3]).href);

function request() {
  return { method: "POST", url: "/api/user/v1/notes", headers: { "content-type": "application/json" }, body: "{}", credentials: "same-origin", redirect: "follow", maxBodyBytes: 1024 };
}

describe("authenticatedTransport and application 401", () => {
  for (const code of ["note_locked", "unauthenticated"]) it(`passes the handler's ${code} response through untouched`, async () => {
    let effects = 0;
    let reads = 0;
    const body = (async function* () {
      reads++;
      yield new TextEncoder().encode(JSON.stringify({ error_code: code, message: "The note is locked." }));
    })();
    const refusal = new class {
      get status() { return 401; }
      get headers() { return { "content-type": "application/json" }; }
      get body() { return body; }
      close() {}
    }();
    const base = async () => {
      effects++;
      return refusal;
    };
    let index = 0;
    const tokens = ["a1", "a2"];
    const session = {
      status: () => "signed-in", version: () => 0, runCredentials: work => work(), subscribe: () => () => undefined,
      accessToken: async () => tokens[Math.min(index, tokens.length - 1)] ?? null,
      signIn: () => undefined, rejected: () => { index++; }, signOut: () => undefined, dispose: () => undefined,
    };
    const response = await authenticatedTransport(base, session)(request());
    assert.equal(response, refusal);
    assert.equal(response.status, 401);
    assert.equal(effects, 1, "the handler's effect ran " + effects + " times after an application 401");
    assert.equal(index, 0);
    assert.equal(reads, 0, "the transport read the response body");
    for await (const chunk of response.body) assert.equal(JSON.parse(new TextDecoder().decode(chunk)).error_code, code);
    assert.equal(reads, 1);
  });
});

// Audit 4 claim 18. client-contracts.md:943: "Event data decodes tolerantly
// within `limits.Response`." The Go server may send data of exactly
// limits.Response.Bytes; the SDK must deliver it, not charge a phantom LF.
describe("event stream data at the declared byte ceiling", () => {
  it("delivers one event whose data is exactly limits.Response.Bytes long", async () => {
    const operation = sdk.contractMetadata().http.find(entry => entry.name === "membersEvents");
    const declared = operation.limits.Response.Bytes, ceiling = Number(typeof declared === "object" ? declared.text : declared);
    const frame = '{"display":""}';
    const deliver = async size => {
      const data = '{"display":"' + "x".repeat(size - frame.length) + '"}';
      assert.equal(new TextEncoder().encode(data).length, size);
      const client = sdk.createClient(async () => ({ status: 200, headers: { "content-type": "text/event-stream" }, body: "data: " + data + "\n\n", close: () => {} }));
      const received = [];
      try { for await (const event of await client.membersEvents({})) received.push(event.data.display.length); }
      catch (error) { throw new Error("event data of " + size + " bytes (ceiling " + ceiling + ") was refused: " + error.issues?.map(issue => issue.code), { cause: error }); }
      return received;
    };
    // Control: one byte under the ceiling is delivered, so only the boundary differs.
    assert.deepEqual(await deliver(ceiling - 1), [ceiling - 1 - frame.length]);
    assert.deepEqual(await deliver(ceiling), [ceiling - frame.length]);
  });
});
