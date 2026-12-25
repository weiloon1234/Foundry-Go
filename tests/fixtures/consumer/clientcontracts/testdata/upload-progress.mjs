import assert from "node:assert/strict";
import { beforeEach, afterEach, describe, it, mock } from "node:test";
import { pathToFileURL } from "node:url";

const { authenticatedTransport } = await import(pathToFileURL(process.argv[2]).href);
const { APIError, ResponseContractError, createClient, fetchTransport } = await import(pathToFileURL(process.argv[3]).href);

/** The part of XMLHttpRequest an upload uses, with the event order of the XHR standard. */
class FakeXMLHttpRequest extends EventTarget {
  static requests = [];
  upload = new EventTarget();
  readyState = 0;
  status = 0;
  response = null;
  requestHeaders = [];
  aborts = 0;
  #headers = "";
  open(method, url) { Object.assign(this, { method, url, readyState: 1 }); }
  setRequestHeader(name, value) { this.requestHeaders.push([name, value]); }
  getAllResponseHeaders() { return this.#headers; }
  send(body) {
    this.body = body;
    FakeXMLHttpRequest.requests.push(this);
    this.#progress(this.upload, "loadstart", 0);
  }
  abort() {
    this.aborts++;
    if (this.readyState !== 4) this.fail("abort");
  }
  // The server and the network.
  sent(bytes) { this.#progress(this.upload, "progress", bytes); }
  answer(status, headers) {
    Object.assign(this, { status, readyState: 2 });
    this.#headers = headers;
    this.dispatchEvent(new Event("readystatechange"));
  }
  received(bytes) {
    this.readyState = 3;
    this.dispatchEvent(new Event("readystatechange"));
    this.#progress(this, "progress", bytes);
  }
  complete(text) {
    this.response = new TextEncoder().encode(text).buffer;
    this.#done("load");
  }
  fail(type = "error") {
    Object.assign(this, { status: 0, response: null });
    this.#headers = "";
    this.#done(type);
  }
  #done(type) {
    this.readyState = 4;
    this.dispatchEvent(new Event("readystatechange"));
    this.dispatchEvent(new Event(type));
    this.dispatchEvent(new Event("loadend"));
  }
  #progress(target, type, loaded) { target.dispatchEvent(Object.assign(new Event(type), { loaded })); }
}

const reply = '{"bytes":11,"detected_type":"text/plain","name":"fixture.txt"}';
const json = "content-type: application/json\r\n";
const upload = { body: { document: { filename: "fixture.txt", data: new Blob(["upload body"], { type: "text/plain" }) } } };
const client = (options = {}) => createClient(fetchTransport, { baseURL: "https://api.example.test", ...options });
const request = (overrides = {}) => ({
  method: "PUT", url: "https://api.example.test/raw", headers: { "content-type": "application/octet-stream" }, body: new Blob(["raw bytes"]),
  credentials: "same-origin", redirect: "follow", maxBodyBytes: 1024, maxResponseBytes: 64, onUploadProgress: () => {}, ...overrides,
});
const started = async count => {
  for (let turn = 0; turn < 1000 && FakeXMLHttpRequest.requests.length < count; turn++) await new Promise(resolve => setImmediate(resolve));
  return FakeXMLHttpRequest.requests[count - 1] ?? assert.fail("the upload was not sent with XMLHttpRequest");
};
const text = async body => {
  let result = "";
  for await (const bytes of body) result += new TextDecoder().decode(bytes);
  return result;
};

describe("onUploadProgress", () => {
  let fetchCall;
  beforeEach(() => {
    FakeXMLHttpRequest.requests = [];
    globalThis.XMLHttpRequest = FakeXMLHttpRequest;
    fetchCall = mock.method(globalThis, "fetch", async () => new Response(reply, { status: 201, headers: { "content-type": "application/json" } }));
  });
  afterEach(() => { fetchCall.mock.restore(); delete globalThis.XMLHttpRequest; });

  it("reports the bytes of the multipart body as sent and answers like any call", async () => {
    const seen = [];
    const pending = client().uploadsProfile(upload, { onUploadProgress: progress => seen.push(progress) });
    const xhr = await started(1), total = xhr.body.size;
    assert.ok(total > "upload body".length, "the total includes the multipart framing");
    assert.match(await xhr.body.text(), /upload body/);
    assert.equal(xhr.method, "POST");
    assert.match(Object.fromEntries(xhr.requestHeaders)["content-type"], /^multipart\/form-data; boundary=/);
    xhr.sent(40);
    xhr.sent(total);
    xhr.answer(201, json);
    xhr.complete(reply);
    assert.equal((await pending).bytes, "11");
    assert.deepEqual(seen, [{ sent: 0, total }, { sent: 40, total }, { sent: total, total }]);
    assert.equal(xhr.aborts, 0);
    assert.equal(fetchCall.mock.callCount(), 0);
  });

  it("gives the declared error of a refused upload", async () => {
    const pending = client().uploadsProfile(upload, { onUploadProgress: () => {} });
    const xhr = await started(1);
    xhr.answer(413, json);
    xhr.complete('{"status":413,"error_code":"payload_too_large","message":"Too large."}');
    await assert.rejects(pending, error => error instanceof APIError && error.status === 413 && error.code === "payload_too_large");
  });

  it("starts at 0 again when the request is sent a second time with a renewed token", async () => {
    let token = "a1";
    const session = { accessToken: async () => token, rejected: () => { token = "a2"; }, runCredentials: work => work(), status: () => "signed-in", version: () => 0, subscribe: () => () => {} };
    const seen = [];
    const pending = authenticatedTransport(fetchTransport, session)(request({ onUploadProgress: ({ sent }) => seen.push(sent) }));
    const first = await started(1);
    first.sent(9);
    first.answer(401, `${json}www-authenticate: Bearer\r\n`);
    const second = await started(2);
    second.sent(9);
    second.answer(204, "");
    second.complete("");
    const response = await pending;
    assert.equal(response.status, 204);
    await response.close();
    assert.deepEqual(seen, [0, 9, 0, 9]);
    assert.deepEqual([first, second].map(xhr => Object.fromEntries(xhr.requestHeaders).authorization), ["Bearer a1", "Bearer a2"]);
    assert.equal(first.aborts, 1, "the first response is closed");
    assert.equal(await second.body.text(), "raw bytes");
  });

  it("keeps credentials, the order of headers and repeated headers", async () => {
    for (const [credentials, withCredentials] of [["same-origin", false], ["include", true]]) {
      FakeXMLHttpRequest.requests = [];
      const pending = fetchTransport(request({ credentials, headers: { "content-type": "application/octet-stream", "x-b": "2", "x-a": "1" } }));
      const xhr = await started(1);
      assert.equal(xhr.withCredentials, withCredentials);
      assert.deepEqual(xhr.requestHeaders, [["content-type", "application/octet-stream"], ["x-b", "2"], ["x-a", "1"]]);
      const lines = "x-z: last\r\nlink: <a>; rel=next\r\nlink: <b>; rel=prev\r\nx-url: https://a.test:8443/\r\nx-empty: \r\n";
      xhr.answer(200, lines);
      xhr.complete("body");
      const response = await pending;
      const expected = new Headers([["x-z", "last"], ["link", "<a>; rel=next"], ["link", "<b>; rel=prev"], ["x-url", "https://a.test:8443/"], ["x-empty", ""]]);
      assert.deepEqual(Object.entries(response.headers), [...expected]);
      assert.equal(await text(response.body), "body");
      await response.close();
    }
  });

  it("rejects with the reason of the signal before, during and after the upload", async () => {
    const reason = new Error("caller stopped"), aborted = new AbortController();
    aborted.abort(reason);
    await assert.rejects(fetchTransport(request({ signal: aborted.signal })), error => error === reason);
    assert.equal(FakeXMLHttpRequest.requests.length, 0, "an aborted request is never sent");

    const uploading = new AbortController();
    const pending = fetchTransport(request({ signal: uploading.signal }));
    const first = await started(1);
    first.sent(4);
    uploading.abort(reason);
    await assert.rejects(pending, error => error === reason);
    assert.equal(first.aborts, 1);

    const reading = new AbortController();
    const second = fetchTransport(request({ signal: reading.signal }));
    (await started(2)).answer(200, json);
    const response = await second, body = text(response.body);
    reading.abort(reason);
    await assert.rejects(body, error => error === reason);

    const finished = new AbortController();
    const third = fetchTransport(request({ signal: finished.signal }));
    const xhr = await started(3);
    xhr.answer(204, "");
    xhr.complete("");
    await (await third).close();
    finished.abort(reason);
    assert.equal(xhr.aborts, 0, "a finished request no longer listens to the signal");
  });

  it("says that the outcome is unknown when the connection fails", async () => {
    const pending = fetchTransport(request());
    (await started(1)).fail();
    await assert.rejects(pending, error => error instanceof TypeError && /outcome is unknown/.test(error.message));

    const answered = fetchTransport(request());
    const xhr = await started(2);
    xhr.answer(200, json);
    const response = await answered;
    xhr.fail();
    await assert.rejects(text(response.body), error => error instanceof TypeError && /outcome is unknown/.test(error.message));
  });

  it("stops a response that exceeds its limit while it arrives", async () => {
    const pending = client().uploadsProfile(upload, { onUploadProgress: () => {} });
    const xhr = await started(1);
    xhr.answer(201, json);
    xhr.received(1 << 30);
    await assert.rejects(pending, error => error instanceof ResponseContractError && error.issues.some(issue => issue.code === "limit"));
    assert.ok(xhr.aborts > 0);
  });

  it("stops the request when its response is closed unread", async () => {
    const pending = fetchTransport(request());
    const xhr = await started(1);
    xhr.answer(200, json);
    await (await pending).close();
    assert.equal(xhr.aborts, 1);
  });

  it("reports an error of the callback and finishes the upload", async () => {
    const failure = new Error("broken progress bar");
    const reported = [];
    process.setUncaughtExceptionCaptureCallback(error => { reported.push(error); });
    try {
      const pending = client().uploadsProfile(upload, { onUploadProgress: () => { throw failure; } });
      const xhr = await started(1);
      xhr.sent(xhr.body.size);
      xhr.answer(201, json);
      xhr.complete(reply);
      assert.equal((await pending).bytes, "11");
      await new Promise(resolve => setImmediate(resolve));
      assert.deepEqual(reported, [failure, failure]);
    } finally { process.setUncaughtExceptionCaptureCallback(null); }
  });

  it("uses fetch and stays silent where only fetch keeps the contract", async () => {
    const onUploadProgress = mock.fn();
    await client({ credentials: "omit" }).uploadsProfile(upload, { onUploadProgress });
    delete globalThis.XMLHttpRequest;
    await client().uploadsProfile(upload, { onUploadProgress });
    globalThis.XMLHttpRequest = FakeXMLHttpRequest;
    for (const overrides of [{ body: "text" }, { body: new ReadableStream() }, { redirect: "manual" }, { redirect: undefined }, { maxResponseBytes: undefined }]) {
      await (await fetchTransport(request({ ...overrides, onUploadProgress }))).close();
    }
    // Without the callback nothing changes.
    await client().uploadsProfile(upload);
    assert.equal(fetchCall.mock.callCount(), 8);
    assert.equal(FakeXMLHttpRequest.requests.length, 0);
    assert.equal(onUploadProgress.mock.callCount(), 0);
  });

  it("hands the callback to a custom transport only when the client reads the whole answer", async () => {
    const outgoing = [];
    const api = createClient(async sent => {
      outgoing.push(sent);
      return { status: 503, headers: {}, body: "", close() {} };
    }, { baseURL: "https://api.example.test" });
    const onUploadProgress = () => {};
    for (const call of [() => api.uploadsProfile(upload, { onUploadProgress }), () => api.download({}, { onUploadProgress }), () => api.membersEvents({}, { onUploadProgress }), () => api.sessionContinue({}, { onUploadProgress }), () => api.uploadsProfile(upload)]) {
      await assert.rejects(call());
    }
    assert.deepEqual(outgoing.map(sent => sent.onUploadProgress === onUploadProgress), [true, false, false, false, false]);
    assert.deepEqual(outgoing.map(sent => Object.hasOwn(sent, "maxResponseBytes")), [true, false, false, false, false]);
  });
});
