import * as sdk from "./contracts_foundry.gen.js";
import type { TokenSession } from "./contracts_runtime_auth_foundry.gen.js";

// doc-example:begin realtime-connection
export async function withRealtimeConnection(
  url: string,
  issueTicket: (signal: AbortSignal) => Promise<string>,
  signal: AbortSignal,
  use: (realtime: sdk.Realtime) => Promise<void>,
  onError: (error: Error) => void,
): Promise<void> {
  const transport = await sdk.openRealtimeSocket(url, await issueTicket(signal), signal);
  const realtime = sdk.createRealtime(transport, { onError });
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
    open: async (attempt) =>
      sdk.createRealtime(await sdk.openRealtimeSocket(url, await issueTicket(attempt), attempt), { onError }),
    channel: (realtime) => realtime.channels.updates(roomID),
    attach: (room) => {
      room.on.updated(apply);
    },
  });
}
// doc-example:end realtime-follow

// doc-example:begin realtime-share
export function connectPage(
  url: string,
  session: TokenSession,
  issueTicket: (signal: AbortSignal) => Promise<string>,
  onError: (error: Error) => void,
): sdk.RealtimeShare<sdk.Realtime> {
  return sdk.shareRealtime({
    session,
    onError,
    open: async (signal) =>
      sdk.createRealtime(await sdk.openRealtimeSocket(url, await issueTicket(signal), signal)),
  });
}

export function followNotices(
  live: sdk.RealtimeShare<sdk.Realtime>,
  roomID: sdk.Int64,
  refetch: () => void,
  hide: () => void,
): () => void {
  return live.follow({
    channel: (realtime) => realtime.channels.notices(roomID),
    attach: (room) => {
      room.on.changed(refetch);
    },
    onSubscribed: refetch,
    onDenied: hide,
  });
}
// doc-example:end realtime-share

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
