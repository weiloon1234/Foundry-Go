import { JSONNumber, integerPattern, manifestVersion, parseWire, reject, runtimePolicy } from "./runtime.js";
import type { JSONLimits, JSONValue, RuntimeDocument } from "./runtime.js";
function metadataLimits(): JSONLimits { return { Bytes: runtimePolicy.metadataBytes, Depth: runtimePolicy.maxDepth, Nodes: 1 << 20, Steps: 1 << 22, Issues: 1 }; }
/** Returns an owned lossless snapshot, including enum labels, permissions, locales and tables. */
export function contractMetadata(): JSONValue { return parseWire(manifestJSON, metadataLimits()); }
/**
 * The supported locale of `catalogLocales` that a BCP 47 tag selects, by the
 * rule of the server (Go's LocaleSet.Match): the tag itself, else its nearest
 * parent (`en-GB` selects `en`), the language with the script that the tag
 * implies (`zh-TW` selects `zh-Hant`), or the bare language when that is written
 * in the same script. Undefined when nothing matches or no catalog is exported.
 */
export function matchLocale(tag: string): Locale | undefined {
  let parts: string[];
  try {
    parts = (Intl.getCanonicalLocales(tag)[0] ?? "").split("-");
  } catch {
    return undefined;
  }
  const language = parts[0] ?? "", second = parts[1] ?? "";
  const script = /^[A-Za-z]{4}$/.test(second) ? second : undefined;
  const candidates = parts.map((_, index) => parts.slice(0, parts.length - index).join("-"));
  if (candidates.length > 1) candidates.pop();
  if (script === undefined) candidates.push(`${language}-${localeScripts[`${language}-${second}`] ?? localeScripts[language]}`);
  if (script === undefined || script === localeScripts[language]) candidates.push(language);
  for (const candidate of candidates) {
    const match = catalogLocales?.supported.find(locale => locale === candidate);
    if (match !== undefined) return match;
  }
  return undefined;
}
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
  const document = runtimeMetadata(parseWire(runtimeJSON(), metadataLimits()), false, clampLimits) as RuntimeDocument;
  if (document.version !== manifestVersion) reject("", "manifest_version");
  return document;
}
