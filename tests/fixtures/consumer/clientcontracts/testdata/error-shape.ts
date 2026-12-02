import * as sdk from "./strict/contracts_foundry.gen.js";
import * as services from "./strict/contracts_services_foundry.gen.js";
import * as queue from "./strict/contracts_queue_foundry.gen.js";
import * as members from "./strict/contracts_members_foundry.gen.js";
import * as inline from "./strict/inline.js";

export function errorPresentationTypes(error: unknown): void {
  if (sdk.isOperationError("serviceProbe", error)) {
    const variant: services.Operations["serviceProbe"]["error"] = error;
    if (variant.status === 400) {
      const wire: "invalid_request" = variant.response.code;
      // @ts-expect-error The error status belongs to the HTTP response.
      variant.response.status;
      // @ts-expect-error A queue uses another shape.
      variant.response.reason;
      void wire;
    }
    if (variant.code === "temporarily_unavailable") {
      const status: 429 | 500 | 503 = variant.status;
      // @ts-expect-error The target declaration's own status cannot narrow this union.
      const wrong: 503 = variant.status;
      void [status, wrong];
    }
  }
  if (services.isOperationError("alternateProbe", error) && error.status === 400) {
    const alternate: "bad_request" = error.response.code;
    void alternate;
  }
  if (queue.isOperationError("queuesProbe", error) && error.status === 409) {
    const reason: "queue_busy" | "invalid_request" = error.response.reason;
    // @ts-expect-error This response has only a reason field.
    error.response.code;
    void reason;
  }
  if (members.isOperationError("membersCreate", error) && error.code === "member_exists") {
    const name: string = error.response.details.existing.name;
    void name;
  }
  if (inline.isOperationError("serviceProbe", error) && error.status === 429) {
    const only: "temporarily_unavailable" = error.code;
    void only;
  }
  // @ts-expect-error The queue entry cannot use a sibling operation.
  queue.isOperationError("serviceProbe", error);
  // @ts-expect-error A mapping reachable only through the service is absent.
  void queue.ErrorCode.TemporarilyUnavailable;
}

// doc-example:begin strict-client-narrowing
export function retryService(error: unknown): boolean {
  if (!sdk.isOperationError("serviceProbe", error)) return false;
  return error.response.code === "temporarily_unavailable" && error.status === 503;
}
// doc-example:end strict-client-narrowing
