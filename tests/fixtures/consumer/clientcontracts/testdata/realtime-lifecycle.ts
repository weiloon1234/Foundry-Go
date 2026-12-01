import * as sdk from "./contracts_foundry.gen.js";

// doc-example:begin realtime-connection
export async function withRealtimeConnection(
  url: string,
  issueTicket: (signal: AbortSignal) => Promise<string>,
  signal: AbortSignal,
  use: (realtime: sdk.Realtime) => Promise<void>,
  onError: (error: Error) => void,
): Promise<void> {
  signal.throwIfAborted();
  const ticket = await issueTicket(signal);
  const transport = await openBrowserSocket(url, ticket, signal);
  let realtime: sdk.Realtime;
  try {
    realtime = sdk.createRealtime(transport, { onError });
  } catch (error) {
    transport.close();
    throw error;
  }
  try {
    await use(realtime);
  } finally {
    realtime.close();
  }
}
// doc-example:end realtime-connection

// doc-example:begin realtime-room
type Updates = ReturnType<sdk.Realtime["channels"]["updates"]>;
type UpdateListener = Parameters<Updates["on"]["updated"]>[0];

export async function withUpdatesRoom(
  connectionOwner: sdk.Realtime,
  roomID: sdk.Int64,
  render: UpdateListener,
  use: (room: Updates) => Promise<void>,
): Promise<void> {
  const room = connectionOwner.channels.updates(roomID);
  const off = room.on.updated(render);
  try {
    await room.subscribe({ replay: 4 });
    room.synced(await room.syncToken());
    await use(room);
    await room.unsubscribe();
    room.dispose();
  } catch (error) {
    // The caller authorizes closing every room if work or cleanup fails.
    connectionOwner.close();
    throw error;
  } finally {
    off();
  }
}

export async function publishUpdate(
  room: Updates,
  payload: Parameters<Updates["publish"]["relay"]>[0],
  onAccepted: () => void,
): Promise<void> {
  await room.publish.relay(payload, { onAccepted });
}
// doc-example:end realtime-room

// doc-example:begin realtime-follow
export function keepUpdatesSynced(
  url: string,
  roomID: sdk.Int64,
  issueTicket: (signal: AbortSignal) => Promise<string>,
  refetch: (signal: AbortSignal) => Promise<void>,
  apply: Parameters<ReturnType<sdk.Realtime["channels"]["updates"]>["on"]["updated"]>[0],
  onError: (error: Error) => void,
  signal: AbortSignal,
): Promise<void> {
  return sdk.followRealtime({
    signal,
    onError,
    load: refetch,
    open: async (attempt) => {
      const transport = await openBrowserSocket(url, await issueTicket(attempt), attempt);
      try {
        return sdk.createRealtime(transport, { onError });
      } catch (error) {
        transport.close();
        throw error;
      }
    },
    channel: (realtime) => realtime.channels.updates(roomID),
    attach: (room) => {
      room.on.updated(apply);
    },
  });
}
// doc-example:end realtime-follow

// doc-example:begin realtime-manual-resume
export async function syncUpdatesOnce(
  room: Updates,
  resume: sdk.RealtimeResumePosition | undefined,
  load: (signal: AbortSignal) => Promise<void>,
  onUnsynced: (reason: sdk.RealtimeUnsyncedReason) => void,
  signal: AbortSignal,
): Promise<sdk.RealtimeSubscriptionStatus> {
  const off = room.onUnsynced(onUnsynced);
  try {
    const answer = await room.subscribe(resume === undefined ? { replay: 0, signal } : { resume, signal });
    if (answer.status !== "resumed") {
      const token = await room.syncToken({ signal });
      await load(signal);
      room.synced(token);
    }
    return answer.status;
  } catch (error) {
    off();
    throw error;
  }
}
// doc-example:end realtime-manual-resume

// doc-example:begin browser-realtime-transport
async function openBrowserSocket(
  url: string,
  ticket: string,
  signal: AbortSignal,
): Promise<sdk.RealtimeTransport> {
  signal.throwIfAborted();
  const native = new WebSocket(url, sdk.realtimeProtocols(ticket));
  native.binaryType = "arraybuffer";
  await new Promise<void>((resolve, reject) => {
    const cleanup = () => {
      clearTimeout(timer);
      native.removeEventListener("open", opened);
      native.removeEventListener("error", failed);
      native.removeEventListener("close", failed);
      signal.removeEventListener("abort", aborted);
    };
    const opened = () => {
      cleanup();
      resolve();
    };
    const failed = () => {
      cleanup();
      native.close();
      reject(new Error("Realtime connection did not open"));
    };
    const aborted = () => {
      cleanup();
      native.close();
      reject(signal.reason);
    };
    const timer = setTimeout(failed, 10_000);
    native.addEventListener("open", opened);
    native.addEventListener("error", failed);
    native.addEventListener("close", failed);
    signal.addEventListener("abort", aborted, { once: true });
    if (signal.aborted) aborted();
  });
  return {
    protocol: native.protocol,
    send: (text) => native.send(text),
    close: () => native.close(),
    listen(receive, closed) {
      if (native.readyState !== WebSocket.OPEN) {
        closed();
        return () => {};
      }
      const message = (event: MessageEvent<unknown>) => {
        if (typeof event.data === "string") receive(event.data);
        else if (event.data instanceof ArrayBuffer) receive(new Uint8Array(event.data));
        else closed();
      };
      native.addEventListener("message", message);
      native.addEventListener("close", closed);
      native.addEventListener("error", closed);
      return () => {
        native.removeEventListener("message", message);
        native.removeEventListener("close", closed);
        native.removeEventListener("error", closed);
      };
    },
  };
}
// doc-example:end browser-realtime-transport
