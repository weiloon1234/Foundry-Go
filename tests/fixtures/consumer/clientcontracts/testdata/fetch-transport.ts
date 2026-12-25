import { createClient, fetchTransport, type API, type HTTPTransport, type Operations, type UploadReply } from "./contracts_foundry.gen.js";
import { fetchTransport as surfaceTransport } from "./contracts_browser_foundry.gen.js";
import { fetchTransport as standaloneTransport } from "./legacy.js";

// doc-example:begin fetch-client
export function browserClient() {
  const transport: HTTPTransport = fetchTransport;
  return createClient(transport, { credentials: "include" });
}
// doc-example:end fetch-client

// doc-example:begin upload-progress
type ProfileUpload = Operations["uploadsProfile"]["request"]["body"];

export function uploadProfile(api: API, body: ProfileUpload, bar: HTMLProgressElement): Promise<UploadReply> {
  return api.uploadsProfile({ body }, {
    onUploadProgress: ({ sent, total }) => {
      bar.max = total;
      bar.value = sent;
    },
  });
}
// doc-example:end upload-progress

export function fetchClients(): void {
  const transport: HTTPTransport = fetchTransport;
  createClient(surfaceTransport, { requestTimeoutMs: 15_000 });
  createClient(standaloneTransport, { requestTimeoutMs: 0 });
  // Custom transport injection keeps the same request and response contract.
  createClient(async request => transport(request));
}
