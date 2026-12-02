import type { Client } from "./workers/worker_foundry.gen.js";
import type { Client as Workers } from "./workers/worker_workers_foundry.gen.js";

declare const client: Client;
declare const selected: Workers;
void client.workersStatus;
void selected.workersStatus;
void client.workersChallenge;
void selected.workersChallenge;
// @ts-expect-error The raw WebSocket upgrade has no HTTP operation.
void client.workersConnect;
// @ts-expect-error Selecting the workers surface preserves the raw route.
void selected.workersConnect;
