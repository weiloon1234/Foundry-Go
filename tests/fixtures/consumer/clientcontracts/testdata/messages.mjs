import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";

const [sdk, members] = await Promise.all(process.argv.slice(2, 4).map(path => import(pathToFileURL(path).href)));
// One locale's JSON catalog files, as a bundler imports them.
const en = sdk.catalogTranslations([
  { cart: { items: { $plural: { one: "{{name}} has {{count}} item", other: "{{name}} has {{count}} items" } } }, welcome: "Hello {{name}}" },
  { auth: { failed: "Wrong {{identifier}} or password.", lockout: { $plural: { one: "Try again in {{minutes}} minute.", other: "Try again in {{minutes}} minutes." } } } },
  { position: { $plural: { one: "{{position}}st", two: "{{position}}nd", few: "{{position}}rd", other: "{{position}}th" } }, wire: { literals: "{{text}}={{enabled}}" } },
]);
const messages = { locale: "ms", translations: sdk.catalogTranslations([{ welcome: "Helo {{name}}" }]), fallback: { locale: "en", translations: en } };
assert.equal(sdk.formatMessage(messages, "welcome", { name: "Ada" }), "Helo Ada");
// The fallback catalog and the declaration's plural parameter and kind apply.
assert.equal(sdk.formatMessage(messages, "cart.items", { count: 1, name: "Ada" }), "Ada has 1 item");
assert.equal(sdk.formatMessage(messages, "cart.items", { count: "2", name: "Ada" }), "Ada has 2 items");
assert.equal(sdk.formatMessage(messages, "position", { position: 2 }), "2nd");
assert.equal(sdk.formatMessage(messages, "wire.literals", { enabled: true, text: "x" }), "x=true");
assert.equal(sdk.formatMessage(messages, "fields.name"), "fields.name");
// Frontend-only keys name their plural argument; unusable text returns the key.
assert.equal(sdk.formatText(messages, "auth.lockout", { minutes: 5 }, { plural: "minutes" }), "Try again in 5 minutes.");
assert.equal(sdk.formatText(messages, "auth.lockout", { minutes: 1 }, { plural: "minutes" }), "Try again in 1 minute.");
assert.equal(sdk.formatText(messages, "auth.lockout", { minutes: 5 }), "auth.lockout");
assert.equal(sdk.formatText(messages, "auth.failed", { identifier: "email" }), "Wrong email or password.");
assert.equal(sdk.formatText(messages, "auth.failed", {}), "auth.failed");
assert.equal(sdk.formatText(messages, "auth.failed", { identifier: Number.NaN }), "auth.failed");
assert.equal(sdk.formatText(undefined, "missing"), "missing");
assert.ok(Object.isFrozen(en) && Object.isFrozen(en["auth.lockout"]));
// The Go catalog rules reject what Load and NewCatalog would reject.
for (const files of [
  [{ Upper: "x" }], [{ a: 1 }], [{ a: [] }], ["text"], [null],
  [{ a: { $plural: { one: "x" } } }], [{ a: { $plural: { other: "x", many: 2 } } }], [{ a: { $plural: { other: "x", bogus: "y" } } }],
  [{ a: { $plural: { other: "x" }, b: "y" } }], [{ "a.b": "x" }, { a: { b: "y" } }], [{ a: "x\u0000" }],
]) assert.throws(() => sdk.catalogTranslations(files), sdk.ContractError);
// The server's configured locales are a frozen literal in every entry.
assert.deepEqual(sdk.catalogLocales, { default: "en", supported: ["ar", "en", "ms"] });
assert.ok(Object.isFrozen(sdk.catalogLocales) && Object.isFrozen(sdk.catalogLocales.supported));
assert.deepEqual(members.catalogLocales, sdk.catalogLocales);
// The public metadata describes every message, although the runtime itself reads only the plural ones.
for (const entry of [sdk, members]) {
  const { messages: declared, frontend_messages: frontend } = entry.contractMetadata().locales;
  assert.deepEqual(declared.find(message => message.key === "welcome").parameters.map(parameter => parameter.name), ["name"]);
  assert.ok(declared.some(message => message.key === "cart.items" && message.plural === "count"));
  assert.ok(frontend.some(message => message.key === "ui.farewell"));
  assert.deepEqual(JSON.parse(entry.manifestJSON).locales.messages.map(message => message.key), declared.map(message => message.key));
}
// Surfaces keep every declared message and share the runtime renderer.
assert.equal(members.formatMessage(messages, "welcome", { name: "Ada" }), "Helo Ada");
assert.equal(members.formatText, sdk.formatText);

// S9: formatFrontendMessage runtime tests
const feTranslations = sdk.catalogTranslations([
  { ui: { welcome: "Hello, {{name}}!", farewell: "Goodbye" }, auth: { notice: { $plural: { one: "{{attempts}} attempt remaining", other: "{{attempts}} attempts remaining" } } } }
]);
const feMessages = { locale: "en", translations: feTranslations };
assert.equal(sdk.formatFrontendMessage(feMessages, "ui.welcome", { name: "Ada" }), "Hello, Ada!");
assert.equal(sdk.formatFrontendMessage(feMessages, "ui.farewell"), "Goodbye");
assert.equal(sdk.formatFrontendMessage(feMessages, "auth.notice", { attempts: 1 }), "1 attempt remaining");
assert.equal(sdk.formatFrontendMessage(feMessages, "auth.notice", { attempts: 3 }), "3 attempts remaining");

// S6: decodePublicEnv runtime tests
const env = sdk.decodePublicEnv({ VITE_APP_NAME: "My App", VITE_DEFAULT_LOCALE: "ms" });
assert.equal(env.appName, "My App");
assert.equal(env.defaultLocale, "ms");
const defaultEnv = sdk.decodePublicEnv({});
assert.equal(defaultEnv.appName, "ConsumerApp");
assert.equal(defaultEnv.defaultLocale, "en");
assert.equal(defaultEnv.timeZone, undefined);
for (const value of [undefined, "", "  "]) {
  assert.equal(sdk.decodePublicEnv({ VITE_FORMAT_LOCALE: value }).formatLocale, undefined);
}
for (const value of ["en-MY", "zh-Hant-TW", "de-DE-u-nu-latn", "en-my"]) {
  assert.equal(sdk.decodePublicEnv({ VITE_FORMAT_LOCALE: ` ${value} ` }).formatLocale, value);
  assert.deepEqual(sdk.findPublicEnvProblems({ VITE_FORMAT_LOCALE: value }, "VITE_"), []);
}
for (const value of ["en_MY", "en--MY", "private invalid locale"]) {
  assert.throws(() => sdk.decodePublicEnv({ VITE_FORMAT_LOCALE: value }), error => {
    assert.match(error.message, /VITE_FORMAT_LOCALE is invalid/);
    assert.equal(error.message.includes(value), false);
    return true;
  });
  assert.equal(sdk.findPublicEnvProblems({ VITE_FORMAT_LOCALE: value }, "VITE_").length, 1);
}
assert.throws(() => sdk.decodePublicEnv({ VITE_DEFAULT_LOCALE: "en-MY" }));
assert.equal(sdk.decodePublicEnv({ VITE_TIME_ZONE: undefined }).timeZone, undefined);
assert.equal(sdk.decodePublicEnv({ VITE_TIME_ZONE: "  " }).timeZone, undefined);
assert.equal(sdk.decodePublicEnv({ VITE_TIME_ZONE: " UTC " }).timeZone, "UTC");
assert.equal(Object.isFrozen(defaultEnv), true);
assert.deepEqual(sdk.findPublicEnvProblems({ VITE_TIME_ZONE: "" }, "VITE_"), []);
assert.throws(() => sdk.decodePublicEnv({ VITE_TIME_ZONE: "private-invalid-zone" }), (error) => {
  assert.match(error.message, /VITE_TIME_ZONE is invalid/);
  assert.equal(error.message.includes("private-invalid-zone"), false);
  return true;
});
assert.deepEqual(sdk.findPublicEnvProblems({ VITE_SECRET: "123" }, "VITE_"), ["VITE_SECRET is not a declared public key."]);

console.log("catalog messages ok");
