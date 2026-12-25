type receivedResponse = { readonly status: number; readonly headers: Headers; readonly body: ReadableStream<Uint8Array> | null };
/**
 * Sends a Blob as fetch does, and reports the bytes sent, which fetch cannot.
 * The promise settles with the response headers, and cancelling the body stops
 * the request. XMLHttpRequest hands over the response body only when it is
 * complete, so its limit is checked here while it arrives.
 */
function sendWithProgress(request: HTTPRequest, body: Blob, maxResponseBytes: number, signal?: AbortSignal): Promise<receivedResponse> {
  return new Promise((resolve, reject) => {
    const xhr = new globalThis.XMLHttpRequest(), total = body.size;
    let finish = (): void => {}, fail: (error: unknown) => void = reject;
    const abort = (): void => xhr.abort();
    const report = (event: { readonly loaded: number }): void => request.onUploadProgress?.({ sent: event.loaded, total });
    xhr.upload.addEventListener("loadstart", report);
    xhr.upload.addEventListener("progress", report);
    xhr.addEventListener("readystatechange", () => {
      if (xhr.readyState !== 2) return; // the response headers are there
      const headers = new Headers();
      for (const line of xhr.getAllResponseHeaders().split("\r\n")) {
        const colon = line.indexOf(":");
        if (colon > 0) headers.append(line.slice(0, colon), line.slice(colon + 1));
      }
      resolve({ status: xhr.status, headers, body: new ReadableStream<Uint8Array>({
        start(controller) {
          fail = error => controller.error(error);
          finish = () => {
            const bytes = new Uint8Array(xhr.response as ArrayBuffer);
            if (bytes.byteLength) controller.enqueue(bytes);
            controller.close();
          };
        },
        cancel: abort,
      }) });
    });
    xhr.addEventListener("progress", event => {
      if (event.loaded <= maxResponseBytes) return;
      fail(new ContractError([{ path: "", code: "limit" }]));
      abort();
    });
    // Fires after a complete response, whose status is set, and after a failure or an abort, with status 0.
    xhr.addEventListener("loadend", () => {
      signal?.removeEventListener("abort", abort);
      if (xhr.status === 0) fail(new TypeError("Upload ended without a complete response; outcome is unknown"));
      else finish();
    });
    xhr.open(request.method, request.url);
    xhr.responseType = "arraybuffer";
    xhr.withCredentials = request.credentials === "include";
    for (const [name, value] of Object.entries(request.headers)) xhr.setRequestHeader(name, value);
    signal?.addEventListener("abort", abort, { once: true });
    xhr.send(body);
  });
}
/**
 * fetchTransport streams responses for createClient and createPortalSession.
 * the client owns decoding and byte limits; fetch owns networking and cancellation.
 * declared redirects are forwarded, with "error" as the fallback. requires fetch
 * and web streams support; no network resources are acquired until called.
 * an upload with onUploadProgress uses XMLHttpRequest instead of fetch, unless it
 * needs what only fetch offers: another redirect than "follow", or credentials "omit".
 * its response arrives in one piece, up to maxResponseBytes.
 */
export const fetchTransport: HTTPTransport = async request => {
  const timeoutMs = requestTimeout(request.requestTimeoutMs);
  const controller = timeoutMs > 0 && (request.body === undefined || typeof request.body === "string")
    ? new AbortController() : undefined;
  const abort = () => controller?.abort(request.signal?.reason);
  if (controller) {
    if (request.signal?.aborted) abort();
    else request.signal?.addEventListener("abort", abort, { once: true });
  }
  const signal = controller?.signal ?? request.signal;
  const failure = (error: unknown): unknown => signal?.aborted ? signal.reason : error;
  const timer = controller ? setTimeout(() => controller.abort(new DOMException(
    request.method.toLowerCase() === "get" || request.method.toLowerCase() === "head"
      ? "Request timed out before response headers"
      : "Request timed out before response headers; outcome is unknown",
    "TimeoutError",
  )), timeoutMs) : undefined;
  const cleanup = () => request.signal?.removeEventListener("abort", abort);
  const { body, onUploadProgress, maxResponseBytes } = request;
  let response: receivedResponse;
  try {
    checkAbort(signal);
    const progress = onUploadProgress && maxResponseBytes !== undefined && body instanceof Blob &&
      request.redirect === "follow" && request.credentials !== "omit" && typeof globalThis.XMLHttpRequest === "function";
    response = progress ? await sendWithProgress(request, body, maxResponseBytes, signal) : await fetch(request.url, {
      method: request.method,
      headers: request.headers,
      ...(body === undefined ? {} : { body }),
      ...(signal === undefined ? {} : { signal }),
      ...(body instanceof ReadableStream ? { duplex: "half" } : {}),
      credentials: request.credentials,
      redirect: request.redirect ?? "error",
    });
  } catch (error) {
    cleanup();
    // fetch may reject with AbortError instead of the supplied reason.
    throw failure(error);
  } finally {
    clearTimeout(timer);
  }
  let reader: (NonNullable<typeof response.body>["getReader"] extends () => infer T ? T : never) | undefined;
  async function* chunks(): AsyncIterable<Uint8Array> {
    reader = response.body?.getReader();
    if (!reader) { cleanup(); return; }
    try {
      for (;;) {
        const next = await reader.read();
        if (next.done) return;
        yield next.value;
      }
    } catch (error) {
      throw failure(error);
    } finally {
      try { await reader.cancel(); }
      catch (error) { throw failure(error); }
      finally { reader.releaseLock(); reader = undefined; cleanup(); }
    }
  }
  return {
    status: response.status,
    headers: Object.fromEntries(response.headers),
    body: chunks(),
    close: async () => {
      try {
        if (reader) await reader.cancel();
        else if (response.body && !response.body.locked) await response.body.cancel();
      } catch (error) {
        throw failure(error);
      } finally { cleanup(); }
    },
  };
};
