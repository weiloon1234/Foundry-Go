import { JSONNumber, integerPattern, manifestVersion, parseWire, reject, runtimePolicy } from "./runtime.js";
import type { JSONLimits, JSONValue, RuntimeDocument } from "./runtime.js";
function metadataLimits(): JSONLimits { return { Bytes: runtimePolicy.metadataBytes, Depth: runtimePolicy.maxDepth, Nodes: 1 << 20, Steps: 1 << 22, Issues: 1 }; }
/** Returns an owned lossless snapshot, including enum labels, permissions, locales and tables. */
export function contractMetadata(): JSONValue { return parseWire(manifestJSON, metadataLimits()); }
// Converts the numbers of an owned document in place.
function runtimeMetadata(value: JSONValue, bounded = false, clampLimits = true): unknown {
  if (value === null || typeof value !== "object") return value;
  if (value instanceof JSONNumber) {
    const number = Number(value.text);
    if (Number.isSafeInteger(number) && integerPattern.test(value.text)) return number;
    if (clampLimits && bounded && number >= 0) return Math.min(number, Number.MAX_SAFE_INTEGER);
    return value;
  }
  const items = value as unknown as Record<string, unknown>;
  for (const key of Object.keys(items)) items[key] = runtimeMetadata(items[key] as JSONValue, bounded || key === "limits" || key === "file_transfer_bytes", clampLimits);
  return items;
}
// clampLimits=false keeps unsafe-size limits exact for public inspection; the
// invoker's operational copy clamps them.
function loadRuntimeDocument(clampLimits = true): RuntimeDocument {
  const document = runtimeMetadata(contractMetadata(), false, clampLimits) as RuntimeDocument;
  if (document.version !== manifestVersion) reject("", "manifest_version");
  return document;
}
