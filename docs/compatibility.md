# Compatibility and rollout policy

This policy accompanies the first complete Foundry-Go implementation and its
[local candidate acceptance](production-acceptance.md). Rust supplies the feature
reference; Go source names and diagnostics schemas are native contracts, not
byte-for-byte Rust API compatibility. Public releases follow the rollout rules below.

## Resumable realtime subscriptions — protocol 2, manifest 14

Realtime protocol 2 replaces protocol 1, for every application with realtime
channels, whether or not a channel declares history. There is no `foundry.v1`
alongside it.

- `websocket.ProtocolVersion` is 2 and `websocket.Subprotocol` is `foundry.v2`. A frame
  with `v: 1` gets `unsupported_version`, and an upgrade that does not offer
  `foundry.v2` gets 400. A browser tab that holds a client bundle generated for
  protocol 1 cannot connect until it reloads the regenerated bundle, and a protocol 2
  bundle cannot connect to a hub of the previous release.
- `subscribe` may carry `resume` (valid only on subscribe, never with `replay`).
  `subscribed` always carries `status` (`fresh`, `resumed` or `resync`) and, on a
  channel with history, `head`. A `resync` frame is a new response type. The
  exported protocol description gains `responses.resync` and `subscription_statuses`
  (`websocket.ProtocolResponses.Resync`, `websocket.ProtocolInfo.SubscriptionStatuses`).
  `websocket/testdata/protocol-v2.json` is the recorded conversation and replaces
  `protocol-v1.json`.
- **Manifest version 14** carries realtime protocol 2. Version 13 and version 14
  readers reject each other's manifests.
- The generated TypeScript `subscribe()` resolves `{ status, members }` (a channel
  without history) or `{ status, head, members }` (a channel with history) instead of
  the members array. `SubscribeOptions` is `{ signal }`; `replay` and `resume` exist
  only on channels with history (`RealtimeResumableSubscribeOptions`, never both) and are a
  compile error elsewhere. An event handler of a channel with history returns a
  promise (a handler that returns nothing no longer compiles). New exports:
  `followRealtime`, `RealtimeResumePosition`, `RealtimeSyncToken`,
  `RealtimeSubscriptionStatus`, `RealtimeUnsyncedReason`, `RealtimeResumableHandle` and
  related types; `Realtime.closed`; the
  handle gains `position`, `isSynced`, `syncToken`, `settled`, `synced` and
  `onUnsynced` on channels with history.
- Breaking for clients generated with v0.59.0: the twelve realtime runtime types that v0.59.0
  exported without a prefix carry the `Realtime` prefix (`FollowOptions`, `ResumableEventHandler`,
  `ResumableEventInfo`, `ResumableHandle`, `ResumableSubscribeOptions`, `ResumableSubscribeResult`,
  `ResumePosition`, `SettleOptions`, `SubscribeResult`, `SubscriptionStatus`, `SyncToken` and
  `UnsyncedReason`, each now `Realtime<Name>`), because a reserved name renames an application type of
  the same name. Consumer migration: regenerate the client; code that imported one of the twelve names
  uses the prefixed name; an application type that v0.59.0 renamed returns to its own name.
- `websocket.ClusterBackend`: `WebSocketPublish` replaces `WebSocketAppend`;
  `WebSocketHistory` takes a `HistoryRequest` and returns a `HistoryResult`;
  `websocket.NewClusterKey` takes a `history` flag; `websocket.NotApplied` marks an
  adapter refusal as definite. `redis.WebSocketBackend` is the only adapter in the
  framework; a custom backend moves to the new methods.
- History is per scope: a room and the whole channel each keep their own events
  within `ReplayConfig`, and room replay no longer filters one channel-wide bucket. A
  replay that does not fit the connection's queue or byte budget answers `resync`
  instead of disconnecting the consumer. A replayed event can repeat an event the
  connection already received (after a resubscribe, or a broadcast first received
  through another room), so handlers are idempotent.
- New settings, `MaxHistoryScopes` (default 1,024, 1 to 262,144) and
  `MaxHistoryBytes` (default 256 MiB, 1 MiB to 64 GiB), on `websocket.Config` and
  `websocket.ClusterConfig` (generated keys `realtime.config.max_history_scopes`,
  `realtime.config.max_history_bytes`, `cluster.max_history_scopes` and
  `cluster.max_history_bytes`). Construction refuses a registry whose history worst
  case exceeds `MaxHistoryBytes` and names the channel and the ways out; this
  replaces the fixed 256 MiB check of the local hub, and the local estimate now also
  counts the stored payload. Breaking for a literal: a `websocket.Config` or
  `websocket.ClusterConfig` composed as a struct literal must set both fields, because
  zero is out of range and refused at construction; a configuration that starts from
  `DefaultConfig` or `DefaultClusterConfig`, and a configured application, is
  unaffected. A local hub reads `Config`'s pair; a distributed hub and a publisher
  read `ClusterConfig`'s pair and only range-check `Config`'s.
- Redis: a namespace whose registry has a channel with history uses layout 2
  (per-scope keys, an `epoch` key and a `layout` field in the metadata) and requires
  Redis 7 and `publish` on the namespace's fan-out channel; it needs no new ACL
  command (`multi exec discard del eval evalsha` are in the deployment tooling's
  list), tool generation or re-render. Layout 2 and the previous layout refuse each
  other without writing. The previous per-channel history keys are neither read nor
  written and expire by their own TTL. A namespace without a channel with history
  keeps its Redis metadata, keys, commands and permissions.

Consumer migration:

1. Adopt the release and regenerate the client (`contracts:export` and the client
   build); reload open browser tabs.
2. Replace hard-coded `Version: 1` frames in tests and tools with
   `websocket.ProtocolVersion`. Move a custom `ClusterBackend` to `WebSocketPublish` and
   the new `WebSocketHistory`, and pass the history flag to `NewClusterKey`.
3. TypeScript: read `subscribe()` as a result object; remove `replay` on channels
   without history; make handlers of channels with history return a promise that
   covers their work and idempotent; for a channel with history, replace a
   hand-written reconnect loop with `followRealtime`, or await `syncToken()` before
   the load and call `synced(token)` after it. The load must reflect at least the
   `head` the server answered, so publish after commit and read from the primary.
4. An application without a channel with history changes nothing in Redis and its
   deploy is an ordinary rolling one; during the roll, event publications across
   releases are dropped (counted in `DroppedEnvelopes`).
5. An application with a channel with history: set `MaxHistoryScopes` or
   `MaxHistoryBytes` when the sum over its history channels of
   `Bytes + 512 x Messages + 1 KiB` exceeds 256 KiB (the construction error says
   so; the two limits are not part of the namespace policy, so changing them needs no
   cutover, but lowering a channel's `ReplayConfig` is a policy change and does); ensure Redis 7 and the `publish` grant; and cut over: deploy under a new
   realtime namespace and switch publishers together with the hubs, or stop every hub
   and publisher of the previous release and wait for its metadata to expire (the
   larger of twice the connection TTL and the longest replay TTL), then start the
   new release. Until then a new hub fails to start with `PolicyConflict`.
6. An application that adds its first channel with history changes its policy and
   its metadata layout: check Redis 7 and the `publish` grant and set the history
   limits first, then follow step 5.

A Redis restart, `SCRIPT FLUSH` and a release that changes the websocket script each
make every resume answer `resync` once; see the
[distributed guide](guides/websocket-distributed.md#restarts-and-script-cache).

## Private realtime channels of token guards — manifest 13

A private realtime channel (`websocket.Private`, `websocket.OwnedRooms` or
`notifications.DefineRealtime`) on a token guard (credentials that carry scope
grants) must now name the scope its tokens need with `.WithAccessScopes(...)`, because
a token's scopes are its ceiling. Channel registration refuses:

- a private channel of a token guard that names no scope (`invalid: a private channel of a token guard is open to a token of any scope: name the scope with .WithAccessScopes(...)`);
- `.WithAccessScopes(...)` with an empty set;
- `.WithAccessScopes(...)` on a public channel;
- `.WithAccessScopes(...)` on a session guard (credentials carry no scopes).

Session-guard private channels without `.WithAccessScopes(...)` and public channels
without `.WithAccessScopes(...)` are unchanged. At runtime, a scoped private channel
resolves its subject with `auth.Guard.RequireScopes` on subscribe and every
periodic authorization refresh, refusing a credential that lacks any required
scope with `forbidden` (and ending active subscriptions on refresh).

`websocket.ChannelInfo` and **Manifest version 13** add optional sorted
`required_scopes` on realtime channels (`json:"required_scopes,omitempty"`),
bounded by `auth.MaxAccessScopes` and rejected on public channels or when empty
or repeated. Following the manifest compatibility policy, version 12 readers
reject version 13 manifests and version 13 readers reject version 12 manifests.

Consumer migration: a `websocket.Private`, `websocket.OwnedRooms` or
`notifications.DefineRealtime` channel on a token guard adds `.WithAccessScopes(...)`
with the guard's scope that its ticket route names, and applications regenerate
the client with `contracts:export`.

## Migration status action — deploy generation 20

Deploy tool generation advances from 19 to 20 for `ACTION=migrate-status` (server
action `migrate-status`). Protocol 2.0, `minimum_host_generation` (19), and
`minimum_client_generation` (19) remain unchanged, and there are no per-action
generation gates.

Upgrade a generation-19 host once through the reviewed `ACTION=tools-plan` and
`ACTION=tools-apply` flow before calling `ACTION=migrate-status`. If a generation-20
client invokes an action unknown to a generation-19 host, the client checks `hello`
and reports `host_upgrade_required` naming `ACTION=tools-plan` then
`ACTION=tools-apply`. The stable host launcher stays byte-identical, so
`migrate-status` is unavailable while a tools upgrade is pending (like `config-keys`
and `sync`).

The host report's `migration_status_unavailable` problem carries the fixed `detail`
`Run ACTION=migrate-status to see why.`, while continuing to omit application output
and logs.

## Open state-changing routes

On a token guard (credentials that carry scope grants), registration refuses
`binding.AnyActor()` on POST, PUT, PATCH and DELETE. For logout that only ends the
caller's own session, replace it with `binding.AnyActorSigningOut()`. A session guard
carries no scope grants: it keeps `binding.AnyActor()` on every method and registration
refuses `binding.AnyActorSigningOut()` on it.
Every other application write names a scope through `http.AllOf(http.Scopes(...))`
or a scoped `http.AnyOf(...)` alternative. Every other method retains `AnyActor()` for
open reads and refuses `AnyActorSigningOut()`. Framework-owned datatable queries and export
tickets retain their open-read exception and refuse `AnyActorSigningOut()`; applications
cannot opt their own POST into it.

A named rule follows the same ceiling. On those methods of a token guard, registration also
refuses a rule with a conjunction that names no scope: `http.AllOf(http.Permissions(...))`,
or an `http.AnyOf` with a permission-only alternative. The refusal is located like the others
(`POST /profile (profile): invalid: http.Permissions(...) without http.Scopes(...) opens a
state-changing route to a token of any scope: name a scope in the rule, and in every
http.AnyOf alternative`). Migration: a POST, PUT, PATCH or DELETE route of a token guard whose
rule names only permissions adds `http.Scopes(...)` with the guard's scope that fits, in every
`http.AnyOf` alternative. A permission-only rule keeps registering on GET and HEAD routes, on
every method of a session guard, and in the framework-owned datatable reads
(`datatable.ReadAccess`, `datatable.ExportAccess`).

On a session guard (credentials that carry no scope grants), registration refuses
`http.Scopes(...)` on every method, in `http.AllOf` and in any `http.AnyOf` alternative
(`METHOD pattern (id): invalid: http.Scopes(...) is for a guard whose credentials carry scopes: this guard's sessions carry none, name http.Permissions(...) or use binding.AnyActor()`).
Migration: a route on a session guard drops `http.Scopes(...)` and names `http.Permissions(...)`
or `binding.AnyActor()`.

<a id="access-rule"></a>
## Access rule on guarded routes — v0.53.0

Every constructor of a guarded route now requires its access rule, so a route cannot
be declared without deciding who may call it. This is a breaking source change. Wire
formats, route manifests, persisted data and the deployment protocol do not change: a
route that was `Authenticated(e, b, http.Scopes(s))` has the same required scopes
before and after.

| From | To |
| --- | --- |
| `http.Authenticated(e, b, http.Scopes(s), http.Permissions(p))` | `http.Authenticated(e, b, http.AllOf(http.Scopes(s), http.Permissions(p)))` |
| `http.Authenticated(e, b, http.AnyOf(...))` | unchanged spelling; `AnyOf` now returns an `http.AccessRule` |
| `v := http.Authenticated(e, b)` then `http.ConfigureAuthenticated(v, http.Scopes(s))` | `v := http.Authenticated(e, b, http.AllOf(http.Scopes(s)))` |
| `http.Authenticated(e, b)` (read open to any authenticated actor) | `http.Authenticated(e, b, b.AnyActor())` |
| `http.RequireAuthentication(e, a, g, ...)` | `b, err := http.BindGuard(a, g)` once, then `http.Authenticated(e, b, rule)` |
| `http.RequireRouteAuthentication(r, a, g, ...)` | `b, err := http.BindGuard(a, g)` once, then `http.RouteAuthenticated(r, b, rule)` |
| `http.OptionalAuthentication(e, a, g, ...)` | `http.OptionallyAuthenticated(e, b, ...)` with `b` from `http.BindGuard(a, g)` |
| `http.OptionalRouteAuthentication(r, a, g, ...)` | `http.RouteOptionallyAuthenticated(r, b, ...)` with `b` from `http.BindGuard(a, g)` |
| `http.TicketAuthenticated(e, b, redeemer, options...)` | `http.TicketAuthenticated(e, b, redeemer, rule, options...)` |
| `pagination.Authenticated(p, b, options...)` | `pagination.Authenticated(p, b, rule, options...)` |
| `http.ConfigureAuthenticated(v, ...)`, `ConfigureAuthenticatedRoute`, `pagination.ConfigureAuthenticated` | accept `http.ActorMiddleware` only |
| `datatable.ReadAccess(opts...)`, `ExportAccess(opts...)`, `datatable.Routes(g, t, c, options...)` | `datatable.Routes(g, t, c, datatable.ReadAccess(rule), datatable.ExportAccess(rule))`; `ReadAccess` is required, an exportable table also requires `ExportAccess`; `RouteOption` is replaced by `ReadOption` and `ExportOption` |
| webhook and outbound capture `Routes(group, store, guard, opts...)` | `Routes(group, store, guard, rule)` |

`http.GuardOption`, `datatable.RouteOption`, `http.RequireAuthentication`,
`http.RequireRouteAuthentication`, `http.OptionalAuthentication`,
`http.OptionalRouteAuthentication` are removed and in the retired-names ledger. A guarded declaration always starts from a `GuardBinding`, so there
is one constructor per kind: `Authenticated` (endpoint), `RouteAuthenticated` (raw route),
`TicketAuthenticated`, `OptionallyAuthenticated` and `RouteOptionallyAuthenticated`.
`GuardBinding.AnyActor` is the only spelling of an open route; the manifest shows such a
route with no scope and no permission. A rule value no constructor produced (nil or the
zero `GuardAlternative`) is refused when the route registers, with a message that names
the route (`GET /profile (profile): invalid: a guarded route requires an access rule: ...`).

Migrate with the codemod, from the application directory while the application still
builds against the previous release (it type-checks against the pinned dependency, not
against its own version):

```
go run github.com/weiloon1234/Foundry-Go/tools/accessmigrate@<release> --dir . ./...
```

`--dry-run` prints the plan and writes nothing; `--tags a,b` also loads files behind
build tags. It wraps inline `Scopes` and `Permissions` in `AllOf` (a wrapped rule that names only
permissions is refused on a token guard's write route, as described under
Open state-changing routes), keeps an `AnyOf` as
the rule, folds a later `ConfigureAuthenticated` into the constructor that assigned the
value (one assignment, one configure, in straight-line code of the same function; actor
middleware stays in the configure call), and prints one line per call or declaration:
`file:line:col: rewritten: ...` or `file:line:col: left: <reason>`. It also converts the
two shapes applications use to build access options. A variable holding an options slice
(`member := []http.GuardOption[User]{http.Scopes(s), http.Permissions(p)}`) becomes the
rule (`member := http.AllOf(http.Scopes(s), http.Permissions(p))`), and every use
`member...` becomes `member`; a helper whose every return is such a slice literal gets
the result type `http.AccessRule[M]` and returns the `AllOf` (or the single `AnyOf`).
A slice or helper is converted only when every use of it can be rewritten; otherwise
both the declaration and each use are listed. Those lines are
`left declaration:` or `rewritten declaration:` and are counted apart from calls. It
never writes `AnyActor`. It leaves, and the developer decides, each with its recipe:

- **A route with no scopes and no permissions** (`http.Authenticated(e, b)`): on a token
  guard, use `http.Authenticated(e, b, b.AnyActor())` for an open read or
  `http.Authenticated(e, b, b.AnyActorSigningOut())` for own-session logout, and name a
  scope with `http.Authenticated(e, b, http.AllOf(http.Scopes(s)))` on any other POST,
  PUT, PATCH or DELETE route (adding permissions as required). On a session guard
  (credentials carry no scopes), use `http.Authenticated(e, b, b.AnyActor())` or a
  permission-only `http.AllOf`/`http.AnyOf` rule on every method.
- **A helper that wraps a constructor and returns its result**: give the helper an
  `http.AccessRule[M]` parameter and pass it to the constructor, or declare the rule
  there using the same read, logout and scoped-write decisions.
- **A helper returning `[]http.GuardOption[M]` with a `nil` or empty path** (for
  example `tableGuardOptions` returning `nil, nil` for "no capability"): `nil` meant "open
  to every admin", which is now a written decision. Before:
  `return nil, nil` / `return []http.GuardOption[models.Admin]{http.Scopes(s), http.Permissions(p)}, nil`.
  After, with the result type `http.AccessRule[models.Admin]`: `return binding.AnyActor(), nil`
  where the table is open, or the capability's `http.AllOf(http.Scopes(s), http.Permissions(p))`.
  Then the callers' `datatable.ReadAccess(options...)` becomes `datatable.ReadAccess(rule)`.
  A helper that picks among capabilities returns `http.AnyOf(alternatives...)`.
- **An options slice that is also used as a slice** (`len(member)`, `append`, a loop, passed to
  a function) **or reassigned**: build the rule once as an `http.AccessRule[M]` with
  `http.AllOf(...)` and keep the slice only if something else needs it.
- **An options slice holding actor middleware**: split it. The access part becomes
  `http.AllOf(...)`; the `http.ActorMiddleware[M](...)` part stays an argument after the
  rule: `http.Authenticated(e, b, rule, http.ActorMiddleware[M](m))`.
- **An empty options slice** (`[]http.GuardOption[M]{}`): the open case, a decision for a
  person: on a token guard, `b.AnyActor()` for an open read, `b.AnyActorSigningOut()`
  for own-session logout, or a named scope for a write; on a session guard,
  `b.AnyActor()` (or permission-only `AllOf`/`AnyOf`) on every method.
- **A constructor and a later configure call that both declare access**
  (`Authenticated(e, b, http.Scopes(s))` then `ConfigureAuthenticated(e, member...)`):
  merge them into one `http.AllOf(...)` on the constructor.
- **A value configured more than once, conditionally, inside a function literal, used before
  it is configured, or used unconfigured after the configure call**: choose the rule where
  the constructor is called; `ConfigureAuthenticated` now takes actor middleware only, so
  a conditional rule becomes a conditional choice of the rule argument.
- **`AnyOf` combined with `Scopes` or `Permissions`** (the old API refused it) and option
  values of a type other than the calls above: write one rule, `http.AnyOf(http.AllOf(...), ...)`.
- **Every call of the removed guard-taking constructors** (`RequireAuthentication`,
  `RequireRouteAuthentication`, `OptionalAuthentication`, `OptionalRouteAuthentication`):
  the codemod cannot create the binding. Build it once, `b, err := http.BindGuard(a, g)`,
  and write `http.Authenticated(e, b, rule)`, `http.RouteAuthenticated(r, b, rule)`,
  `http.OptionallyAuthenticated(e, b)` or `http.RouteOptionallyAuthenticated(r, b)`; the
  rule is the one the old call carried, wrapped in `AllOf`.
- **`datatable.Routes` without `ReadAccess`**, and datatable and capture options passed as a
  slice: write `datatable.ReadAccess(rule)` (and `datatable.ExportAccess(rule)` for an
  exportable table); `datatable.ReadAccess(config.Guard.AnyActor())` for a table every actor
  may read.

Run the codemod before repinning, then repin, regenerate and build; each remaining call
site fails to compile with `not enough arguments in call to http.Authenticated` (the
wanted arguments include `AccessRule[M]`) or `type RequirementOption[User] of
http.Scopes(...) does not match inferred type AccessRule[User]`; the
[authentication guide](guides/authentication.md#recipe-access-rule) shows both messages
in full.

<a id="telemetry-auth-failures-threshold"></a>
## Telemetry authentication threshold — v0.53.0

A telemetry configuration whose `Alerts.Thresholds.AuthFailures` is larger than half of
the collector's `MaxEvents` is now refused: at application startup, and by
`telemetry.New` for a direct construction (both call `telemetry.Config.ValidateWith`).
A capture holds at most `MaxEvents/2` security issues, so a larger threshold could never
be reached and the authentication burst rule silently never fired. `MaxEvents` 1 holds no
security issue, so an enabled alert policy (which requires `AuthFailures` of at least 1)
needs `MaxEvents` of at least 2. This is a source and startup compatibility change; no
runtime behaviour, persisted data or wire format changes. Fix: lower
`features.telemetry.config.alerts.thresholds.auth_failures` or raise
`features.telemetry.collector.max_events`; the error names `AuthFailures` and `MaxEvents`.

## Enum lists and registered migrations in `models check` — v0.53.0

`foundry models check` (and so each application's quick gate and the framework's
`make models-check`) gains two rules that read the migrations without a database. The
`[enum-list]` rule evaluates every live `CHECK` constraint that mentions the column of an
enum-typed model field (or `value.Nullable`, `value.JSON`, slice or array of one) once per
enum case, with the column set to that case: a constraint that rejects a case means the
case can never be stored, whatever form the constraint takes (`IN`, `=`, `<>`, `NOT IN`,
`= ANY (ARRAY[...])`, `BETWEEN`, ordering operators on integers, `CASE`, `<@ '[...]'::jsonb`).
A part of the expression that does not mention the column neither proves nor refutes. A
test of the column the rule does not evaluate (a function, a regular expression, `LIKE`) is
reported as unreadable, never passed in silence, and a
literal the database admits that is no enum case is a finding too. It prints the list a new
migration must hold. The `[migration-unregistered]`
rule reports a migration function that no list registers. The foundry tag gains
`values=Case|Case`, which declares the cases a deliberately narrower column holds; the
list must then equal exactly those cases. The generator refuses `values` on a field that
holds no enum, and `models check` refuses a name that is not a case and a list that names
every case. The two rules are listed in the rule table of the
[tooling guide](guides/developer-tooling-and-testing.md#diagnostic-rules) and taught in the
[migrations guide](guides/migrations-and-seeding.md#recipe-enum-lists).

This is a source and gate compatibility change. An application whose constraint lists
rejects a case of its enum, or admits a literal that is no case, fails `models check` at
the next pin until it either
declares the narrowing with `values=` on the field and runs `foundry generate` (no
database change; the option is part of the model's declaration, so the generated-output
check fails until it is regenerated) or adds a new migration that writes the list again
with every case. A constraint the rule cannot read (a `DO` block that rewrites it, a
regular-expression or `LIKE` test, a function on the column, a domain or database enum type) is a finding until a new migration
writes the constraint as literal `DROP CONSTRAINT` and `ADD CONSTRAINT` statements that
compare the column with literals. The rule evaluates one column at a time: a comparison with
another plain column counts as depending on other data, so a constraint that ties the enum
column to another column restricted by a second constraint (`status = other` beside
`CHECK (other = 'draft')`) is not detected. An application whose constraints reject no case, or
whose enum columns carry no constraint, sees no change. No runtime behavior, persisted format or generated wire contract changes.

## Retired-names ledger completeness — v0.53.0

Every exported identifier removed since the previous release must now appear in the
[retired-names ledger](../internal/retirement/denied.json). `make generate` records
the exported API of the importable packages in
`internal/retirement/exported-surface.txt`; `make generate-check` and `make verify`
compare that record with the previous release's record and refuse a removed function,
type, method, field, constant, variable, alias or package that has no entry. A removed
type covers its members; a member removed from a type that remains needs its own entry.
A ledger entry never disappears: the names retired in the previous release must still
be in the ledger.

Each ledger entry now states either `replacement` or `noReplacement: true`, never
neither and never both; the 103 entries that recorded no replacement now say so
explicitly. A bare name is refused in the framework's own documents only when no
current top-level export of any importable package has that name, even an unrelated
package (a bare word cannot be attributed to a package), decided from the
recorded inventory; the same rule applies to every entry, and a method or field of
that name does not count as a live namesake. The qualified spelling of an entry is
always refused. The ledger gains 354 names that earlier releases removed and left
unrecorded; with the 398 names of v0.52.0 and the 6 of the access-rule change the ledger
now holds 758: 295 `database/orm` names (262 functions and 33 types
by the v0.47.0 inventory; the v0.48.0 note below counts 262 and 36), `database/query`
and its public names, `attachments.MaxUploadBytes`, `datatable.DefineColumn` and the
TypeScript `Options.React` and `Options.Vue` fields, each with its replacement. Source
checks refuse an import of any package the ledger retires as a package. A compile-fail
case that names a retired name on purpose is not a use of it: its runner asserts
that the compiler rejects it.

Application effect: `go tool foundry docs check` refuses the qualified spelling of
every ledger name in an application's active documents, so a document that writes
`orm.TextEq` or `datatable.DefineColumn` fails at the next pin; the diagnostic prints
the replacement (`orm.TextEq is retired; use orm.Eq.`).

No runtime behavior, persisted format or generated wire contract changes. Application
code that already compiled against the previous release is unaffected.

## Telemetry run admission — v0.52.0

Ordinary console commands and provider-only application boots now leave no
telemetry run on shutdown. HTTP, worker and scheduler kernels continue recording,
including fast exits. Explicitly selecting `foundation.CLI` retains console
telemetry. Direct engine assembly and the explicit test flush retain their
capture contracts.

A full run table now reclaims only enough old empty stopping runs to admit a new
writer, within existing transaction/cascade bounds. If a lowered cap requires
more than 50 deletions, each attempt commits up to 50 eligible deletions while
still refusing the run, so later attempts converge. A cleanup commit never counts
as batch persistence; an unknown commit is not confirmed progress. For deficits
within 50, reclamation and admission remain one atomic transaction.
The stored version 1 snapshot
and heartbeat determine eligibility; no schema migration or new finalization
marker is required. `Retention.EmptyRunQuietPeriod` is additive: zero selects one
hour, and explicit values must be one hour–30 days. Existing configurations need
no changes. A host already full of eligible empty ended runs recovers on its next
admission attempt after upgrading, without separate cleanup or raising the cap.

A run is reclaimable only when its stored snapshot is stopping, it has been
silent for the quiet period, and it has no metric bucket, no alert and no
unexpired receipt. Issues and events are not attached to a run and are never
touched by run reclamation; a same-release issue or an orphan event does not
prevent it. Their rows, counts, detail and independent retention remain intact.
A table containing only protected runs still refuses new runs. See the
[precise reclamation and retry rules](guides/persisted-telemetry.md#retention-and-reads).
Missing writers pass admission again with stable process/receipt identities.
Refused units recover without a restart when space appears; warnings now occur
once and then hourly, with one notice after confirmed recovery.

## Model conversion tool removal — v0.52.0

The migration-only `foundry models convert` command and its ORM snapshot bridge
are removed. Consumers already using directive models need no source changes.
The generator, `orm.ModelFingerprint`, both stale-generation guards,
`foundry models check` and model scaffolding retain their behavior.

For a consumer still on a version before v0.51.0, convert on v0.51.1 first
(the last release with the tool), then upgrade to v0.52.0.
Complete any pending source publication recovery with the v0.51.1 tool before
upgrading. Version 8 journals are no longer supported; their staging is retained.
Ordinary generation continues to use version 2 journals.

<a id="generated-model-declarations"></a>
## Generated model declarations — v0.51.0

Concrete table-backed models with constant table names now use one declaration:
`//foundry:model table=users var=Users key=ID` on the struct, with `foundry` field
tags. Generation emits the table type, binding and identity block. Applications,
shipped stores and non-test consumer fixtures use these generated declarations.
The field/query/write APIs remain typed ORM APIs; this does not restore the
retired generated query or draft APIs. Row projections remain handwritten.

This is a source and gate compatibility change. `foundry models check` rejects
handwritten constant-table declarations for concrete models outside the ORM tree
and test files. Generic model builders and runtime-computed names remain outside
the directive. There is no exemption flag or comment. Consumers that already use
DTO or enum generation must also generate their model declarations.

### Keep declarations current

A structural field edit fails compilation at the generated shape assertion.
A `foundry` tag edit fails declaration validation with
`model changed since generation; run foundry generate`. The fingerprint covers
ordered field names and exact `foundry` tags, including ignored fields, once at
declaration time. Directive comments require `foundry generate --check` because
reflection cannot see comments. See [staleness](guides/model-declarations.md#stale-declarations).

## WebAssembly CSP source

`http.CSPWasmUnsafeEval()` is additive and opt-in. Existing policies are unchanged.
This restores the constructor removed in v0.47.0, with directive validation at
assembly. Its retirement-ledger entry is removed. The JavaScript eval constructor
remains retired and unavailable.
Only `ScriptSrc` and `DefaultSrc` accept it; it enables WebAssembly compilation
without enabling JavaScript eval. No generated contract, wire schema, or stored
format changes. See [WebAssembly CSP configuration](guides/http-content-security-policy.md#allow-webassembly-compilation).

<a id="model-id-form-inputs"></a>
## Model ID form inputs — v0.50.3

Generated client form bindings now identify `Identity<…>` fields and turn
entered text into that field's branded `Identity<…>` without a cast or owner
string ([form guide](guides/client-forms.md#recipe-form-identity-text)). This
release is additive: `FieldBinding` gains the read-only `identity: boolean`
member — true when the field's generated TypeScript value is an `Identity<…>`
(a `model.ID[T]` or any other scalar Go declares with the UUID format that the
generator brands the same way, such as `mfa.EnrollmentID[M]`, including a row
of a list or a map entry; false for models keyed by an integer or plain string,
for whole collections, and for UUID-format enums with declared cases) — and
every client entry exports `fieldIdentity(binding, text)` returning
`Extract<V, Identity<string>> | undefined` for text `newIdentity` accepts (a
canonical hyphenated UUID in any letter case, never the nil ID, which the JSON
wire contract accepts but `fieldIdentity` and the URL, form and multipart
codecs deliberately reject). Existing forms compile unchanged. Manifest version
12, wire formats, stored data and the deployment protocol do not change.
Reserved schema names do not change (`fieldIdentity` is lowercase and no new
capitalized module-scope declaration is added, so no application schema is
renamed).

<a id="unset-nested-form-fields"></a>
## Unset nested form fields — v0.50.2

The generated `fieldBinder` now accepts form values that leave any leaf unset
(`undefined` or omitted) at any depth — inside a nested object or a row object —
as well as any absent or `undefined` nested object, binding leaves that may be
unset as `FieldBinding<V | undefined>` while keeping `FieldBinding<V>` for
leaves the form's values type always holds
([form guide](guides/client-forms.md#recipe-form-values)). Types only widen:
existing forms and `Required<FormValues<T>>` drafts compile unchanged, and
request building still rejects an unset value flowing into a required request
field. Manifest version 12, wire formats, stored data and the deployment
protocol do not change. One generated name can change: the runtime's helper
types `DraftFields` and `DraftValue` are added to the reserved schema name
list, so an application schema named `DraftFields` or `DraftValue` is generated
under its package-qualified name after regeneration.

<a id="required-wire-types-and-decimal-precision"></a>
## Required wire types and decimal precision — manifest 12, v0.50.1

Generated client form bindings now publish two facts that Go enforces at
decoding and validation time ([form guide](guides/client-forms.md#recipe-field-facts)).
**Manifest version 12** adds the optional boolean `non_empty` on string type
entries (`contract.Type.NonEmpty`). Following the manifest compatibility policy,
version 11 readers (v0.50.0) reject version 12 manifests and version 12 readers
(v0.50.1) reject version 11 manifests; regenerate Go descriptors, manifest,
OpenAPI and TypeScript together with the matching framework pin. No wire format,
stored data or deployment protocol changes.

What applications change:

- More non-optional, non-nullable fields report `required: true` (and
  `checks.required: true` on non-prepared operations): any field on a required
  presence path whose Go contract declares `NonEmpty: true` (emitted as
  `non_empty: true` in manifest version 12 and enforced by the framework itself
  at JSON body, query, path, multipart text and request header decoding
  boundaries before the type's own codec runs). The framework declares this on
  every framework-owned scalar string codec exportable in generated client
  contracts that rejects empty text: `model.ID`, `mfa.EnrollmentID`,
  `decimal.Decimal`, `temporal.Date`, `temporal.Time`, `temporal.DateTime` /
  `time.Time`, `temporal.LocalDateTime`, `temporal.Interval`,
  `password.Plaintext` (a non-optional `password.Plaintext` field is now
  required without any validation rule), `mfa.TOTPCode`, `mfa.RecoveryCode`,
  `challenge.Token` / `passwordreset.Token` / `emailverification.Token`,
  `email.Address`, `storage.ObjectKey`, `money.Currency`, `orm.Cursor` and the
  auth refresh/MFA credential wrappers. Application custom codecs may opt in
  through the same public `contract.Type{..., NonEmpty: true}` declaration
  ([validation guide](guides/validation.md#non-empty-wire-codecs)), which also
  enforces empty rejection at all framework decoding boundaries. Optional,
  nullable, pointer and `omitzero` fields remain unrequired unless an
  unconditional presence rule (`Required`, `Present`, `NotNull` or `NotNil`)
  makes them required; `base64` (`[]byte`) and custom-codec fields without
  `NonEmpty` are unchanged, and transformed rules still publish no bounds. Bound
  selects and pickers over required reference IDs, dates and decimals now
  display the required marker and refuse empty submits before sending.
- On JSON request bodies, an empty string `""` for the formatless framework
  types (`password.Plaintext`, `mfa.TOTPCode`, `mfa.RecoveryCode`,
  `challenge.Token` / `passwordreset.Token` / `emailverification.Token`,
  `email.Address`, `storage.ObjectKey`, `money.Currency`,
  `authtransport.MFAChallengeCredential`, and `authtransport.RefreshCredential`)
  still returns HTTP `400` with `error_code: "bad_request"` (no status or error
  code changes) and now also carries a field-level issue with code `"value"` at
  the field's path (for example `{"path": "/body/password", "code": "value"}`),
  where `issues` was previously omitted. Formatted JSON framework types and all
  URL/query/path/multipart types keep their exact previous status, error code,
  and `value` issue.
- Decimal fields publish `limits.maxPlaces` from `DecimalMaxPlaces` and
  `DecimalMultipleOf` (enforced in `checks.limits.maxPlaces` only once the field
  is edited and omitted on prepared operations), export `decimalPlaces(text)`
  matching Go's `decimal.Parse` and `Decimal.Scale` grammar (aligned with
  `outOfRange`), and set `checks.malformed: true` always for non-empty malformed
  decimal text — including for an untouched field and on a prepared operation —
  because Go's codec rejects it before preparation runs (it is an
  input-integrity state, never a required error). Update bound decimal inputs to
  check `checks.malformed` and `checks.limits.maxPlaces` without trimming
  whitespace.
- Reserved schema names do not change (`decimalPlaces` is lowercase; no new
  capitalized module-scope declaration is added).

<a id="form-bindings-replace-the-form-controller"></a>
## Form bindings replace the form controller — v0.50.0

The generated SDK removes `createForm`, `FormController`, the form task API and
the React and Vue `useForm` adapters, with the `React`/`Vue` generator options
and the `--react`/`--vue` flags. Regenerating deletes the owned
`contracts_react_foundry.gen.ts` and `contracts_vue_foundry.gen.ts` modules. Forms
bind fields with `fieldBinder` ([form guide](guides/client-forms.md)). Upload
descriptors move `accept` and `maxBytes` under `limits`. This is a frontend
source change; wire formats, stored data and the deployment protocol do not
change.

What applications change:

- Create one binder per client entry and bind each form once per render through
  one binder state per mounted form: in React,
  `useFields = fieldBinder((key: FieldMessageKey) => t(key), useFormFieldState)`
  where `useFormFieldState` keeps `useState(formFieldState)[0]` and commits each
  shown render with `useLayoutEffect(() => commitFormFields(state))`, then
  `const f = useFields(operation("x"), draft, setDraft, feedback.issues)`, or
  for a form that submits several operations
  `const [created, updated] = useFields([create, update], draft, setDraft, feedback.issues)`,
  each control bound through the operation the form submits.
  A child component takes the bindings it shows as props. Shared controls take
  `field={f.name}` and drop hand-written `name`, `label`, `required`, limits and
  `error`; a control that edits no request field takes no `name` or `error`.
  Client entries export `FieldBinding` as a type only: an object literal, a
  spread or a copy of a binding and the class value (`new`, `.prototype`) no
  longer compile as a binding; a value typed `any` still does.
- Build each request body as a fresh literal typed as the request, or a PATCH
  body assigned field by field; the request encoder rejects a key the request
  does not declare, which a spread or a wider variable hides from the compiler.
  The baseline's form convention test rejects both, at any depth and through
  map entries, and a form that validates or submits an operation its binder
  call does not bind.
- Read issues by descriptor (`fieldIssues`, `issueAt`), not by a hand-written
  pointer or field name; do not read submitted `FormData` by name.
- Add `client:"label=…"` to every request field a control shows (a nested
  object or a list of objects needs no label of its own), and
  `client:"kind=password"` to every `password.Plaintext` field: generation now
  fails without the kind.
- A control's `required` now follows Go: a field Go accepts empty (a password
  with no rule, an optional value) is no longer required, and one an enum or a
  length minimum makes non-empty becomes required. Declare a rule where an
  empty value must be refused; a password that is verified rather than set
  needs a rule that does not trim (a password may be spaces), for example
  `validation.PasswordValue` with a minimum of 1.
- Bounds wait until a field's value differs from the one the form first bound,
  lengths count code points (no native `maxlength`), decimals are text inputs
  with an exact range check, and a request with a preparation step enforces
  nothing in the browser. A control never enforces anything stricter than Go:
  a bound input takes no `type` (email and URL kinds are text inputs with
  keyboard and autofill hints; a password reveal passes `revealed`), a slider's
  ends and step come from Go (a form may pass `min`/`max` to supply a missing
  end or narrow the track inside Go's range, clamped to Go's range, and `step`
  only to make it coarser), a PIN draws Go's length and keeps the text as
  typed, a contact number's country is required only by its own rule, a select
  or radio group keeps a held choice its options leave out, a bound picker
  takes its kind from Go and no `isDateDisabled` or `minuteStep`, and a
  checkbox or switch is required only when Go's `Accepted` demands true.
  Browser tests that relied on a native `maxlength`, a native email check, a
  number input for a decimal or an untouched value being range-checked change
  with them.
- Custom rules publish bounds by composing built-in rules
  ([validation guide](guides/validation.md#publish-bounds)); a bound failure
  then reports the built-in code and message instead of the custom one, and the
  bound counts the text as sent, before the custom check trims it, so a padded
  value at the limit is now rejected.
- `MaxBytes` is checked by the generated validator; client validation now
  reports `foundry.max_bytes` before sending.
- The manifest's validation tree gains a `transformed` flag on rules whose value
  has a wire transform (`Required`, `RequiredNullable`, `Prohibited`, a locale
  requirement and a pair comparison take their value's) and a `locales`
  parameter (`none`, `default` or `all`) on the required rule of a translated
  map. Both are additive.
- Generated names: entries export the types `FieldBinding`, `FieldBinder`,
  `FieldChecks`, `FieldLimits`, `FieldPresentation`, `FieldMessageKey`,
  `FormFieldState`, `FormValues`, `FormUpdate`, `BoundField`, `BoundFields` and
  `OperationBodyLabels` (each operation's bound body fields as a tree:
  `true`, an object of fields, `[entry]` for a labelled list or map, or
  `(entry)[]` for a list bound by row only), and the values
  `fieldBinder`, `formFieldState`, `commitFormFields`, `fieldIssues`,
  `issueAt` and `outOfRange`; the form controller's names are gone.
- Reserved schema names: a schema whose name is reserved is qualified by its
  package (`Billing_Invoice`). The rule, kept with its list in
  `typescript/standard_globals.go`: reserved are the names the generated module
  declares at module scope (the renderer's and the runtime's), the global names
  its code refers to, and a fixed list of standard global types that
  application files commonly use beside imported generated types (fetch and
  DOM: `Animation`, `Blob`, `Cache`, `Comment`, `Document`, `Element`,
  `Event`, `File`, `FormData`, `Headers`, `History`, `Image`, `Location`,
  `Node`, `Notification`, `Option`, `Range`, `Request`, `Response`, `Screen`,
  `Selection`, `Storage`, `Text`, `Touch`, `URL`, `Worker`; TypeScript and
  ECMAScript: `Array`, `Awaited`, `Boolean`, `Date`, `Error`, `Exclude`,
  `Extract`, `Function`, `Iterator`, `Map`, `NonNullable`, `Number`,
  `Object`, `Omit`, `Parameters`, `Partial`, `Pick`, `Promise`, `Readonly`,
  `Record`, `Required`, `ReturnType`, `Set`, `String`, `Symbol`). Newly
  reserved: the runtime's new form types above with their internal helpers
  (`BinderBody`, `BinderContext`, `BinderDescriptor`, `BinderLabels`,
  `BinderRoot`, `BinderValues`, `BinderWrite`, `BoundEntries`, `BoundRows`,
  `Constraint`, `EntryValue`, `FieldBindingInit`, `FormFieldData`,
  `FormMemory`, `FormRender`, `FormValue`, `IssueSnapshot`, `RowsMemo`),
  `ReadonlyArray` and the standard global types not reserved
  before. No longer reserved: words only comments, strings, property names or
  type parameters spelled (such as `Name`, `Session`, `Value`, `Type`), the
  removed form controller's names, and `EnumLabel`, `NewIdentity` and
  `Schemas`, which the renderer no longer declares (a test now keeps the
  renderer's list equal to what it declares). Measured against the four
  applications' checked-in manifests, one type is renamed in each:
  `Httpclient_Name` becomes `Name` (no application code names it);
  `Datatable_Request` keeps its name, and no application type is named
  `BoundEntries`, `BoundRows`, `EnumLabel`, `NewIdentity` or `Schemas`.

## Datatable columns and sources — v0.49.0

This release makes a datatable its columns plus its base source. Each column
selects its own row field, so the handwritten row-column struct, the `rows.Define`
schema and the `rows.Select(…, rows.Map(…))` list of a table are removed.
`datatable.DefineColumn` is removed; `datatable.Column` replaces it. `Spec.Source`
now returns the unselected `rows.SelectionSource[S]` instead of a `rows.Query[S, R]`.
The nine direct constructors (`Text`, `Number`, `Time`, `Enum`, `Bool` and the four
`Nullable*` forms) keep their call-site text but take a `validation.Binding`. A row
DTO is declared `//foundry:dto role=row`, and its generated `XRowColumns()` replaces
`XRowValidationFields()`. The [datatable guide](guides/datatable.md) teaches current column and source
declarations. The [retired-names ledger](../internal/retirement/denied.json) gives
the replacement for documented retired names.

Applications must convert every table before updating the framework pin; there are
no compatibility aliases, and the old and new spellings do not compile together.
This is a source compatibility change. SQL text, stored data, wire formats and
generated clients do not change.

## Unified ORM operators and direct datatable columns — v0.48.0

This release replaces the per-kind ORM operator, assignment and adapter functions
with one function per operation that takes the column directly, and adds nine
direct column constructors to `datatable`. 262 functions and 36 adapter or
interface types leave `database/orm`, including `orm.KeyNotIn` (now `orm.NotIn`).
The [query guide](guides/model-queries.md) teaches current operators. The
[retired-names ledger](../internal/retirement/denied.json) gives the replacement
for documented retired names.

Applications must convert every call site before updating the framework pin;
there are no compatibility aliases. This is a source compatibility change. SQL
text, stored data, wire formats and generated clients do not change.

## Unused public API removal — v0.47.0

This release removes 203 uncalled functions and methods, plus the two request/result
types owned exclusively by prefix deletion. `orm.KeyNotIn` remains because
skin-analyzer calls it. The [v0.47.0 changelog](../CHANGELOG.md#v0470--2026-11-19)
lists every removed family, replacement and gap beside retained siblings.

Applications must stop using removed names before updating the framework pin.
Supply custom observation reporters and exporters through a recorder passed to
`application.WithObservability`, with limits and sampling set explicitly on the
recorder. No application option preserves custom-channel handler behavior.
Direct `logging.PrepareChannels` assembly with `logging.WithHandler` retains
channel level filtering and counters. `application.WithLogger` borrows a default
logger, bypasses that wrapper, and still requires a declared default channel.
See [custom handlers](guides/logging.md#custom-handlers) for the migration.

No persisted format, queue layout, database schema, generated wire contract or
deployment generation changes. Generate application declarations with the matching
framework and run the application's route check after changing its pin. The
retirement ledger rejects reintroducing removed public names, except for the
explicitly restored [WebAssembly CSP source](#webassembly-csp-source).

## Framework cleanup — v0.46.0

Replace `attachments.MaxUploadBytes` with `attachments.MaxBufferedBytes`; the
buffer bound is unchanged. Route construction now requires a local for every
stage-typed call passed as an argument, including application helpers. Follow the
[staged route rule](guides/flat-routes.md#the-rule) and run `go tool foundry routes check`
for each application module. Generated HTTP helpers keep their existing signatures.
Application console examples use colon-separated names such as `contracts:export`.

The migration-only dependency query and retired source-edit journal error are
removed. Unsupported journals still fail without changing their staging. Runtime
route behavior, persisted data and deployment compatibility readers are unchanged.

## CLI retirement — v0.24.0, 2026-11-12

The `--field-docs` option is removed from `foundry generate`
and scaffold commands. Remove that option from scripts and Makefile recipes.
Generation leaves handwritten comments unchanged. Unknown fields and unsupported
journal versions are rejected and retain staging.

## Managed Cloudflare DNS — unreleased

All deployment features are available with generation-19 hosts and clients.
Stored instance generation floors remain readable and carry forward through
rollback and recovery. Existing external DNS profiles remain external and do not
authorize provider writes.

Managed public listeners require explicit record ownership UUIDs, zone IDs,
addresses, and TTLs. Activation, rollback, and replacement-host recovery change
only owned records after provider-state review. Unknown write outcomes require
reconciliation before public admission. See the
[managed DNS guide](guides/host-capabilities.md#managed-cloudflare-dns).

## Outbound PROXY protocol — unreleased

Public TCP listeners may declare `proxy_protocol: "v1"` in topology schema 2.
Existing declarations send no PROXY header. Upgrade
the application backend to parse v1 before opting in, and provide a separate
non-PROXY readiness listener. HTTP sites and runtime binding records retain their
existing contracts. See the
[PROXY protocol guide](guides/host-capabilities.md#outbound-proxy-protocol).

## Numbered copy consumers — release 2a

Role-binding schema 1 adds `copies` only when a consumer declares a list binding.
Numbered public listener records add an ordered `ports` collection; singleton
records retain their existing wire shape. Upgrade affected consumer binaries
before adding either declaration. Older strict readers reject these new fields.
`deployment.Bindings.Copies` returns owned values, and `PublicListener.Ports`
returns owned ordinal/port entries while `Port` retains the first copy's port.

Copy-scoped secret snapshots use a separate private namespace. Existing shared
keys and files remain valid. Shrinking retains values for rollback and regrowth.
Like role secrets, copy-scoped secrets are readable by every role of the instance
because roles share one account. Console descriptors omit copy secret paths; this
limits descriptor contents, not filesystem access. See
[numbered copy consumers](guides/host-capabilities.md#numbered-copy-consumers).
Current tools support reviewed count changes, copy selection, backup and recovery.
Tools upgrades must advance the network-boot coordinator. Installed runtime bytes
must match the selected bundle exactly. The upgrade journals, publishes and
verifies the coordinator pin before selecting the new tools. Registry
writes require the selected bundle's coordinator to satisfy stored instance floors.
The pin must advance for a changed bundle even when both bundles report generation 19.

## Loopback confinement — v0.35.0

Role `network.confinement: "loopback"` and private TCP listener `wildcard: true`
are available with generation-19 hosts and clients. Existing endpoint wire records
remain unchanged;
consumers receive a loopback address and the allocated port. Confinement denies
external inbound and outbound IP traffic for the entire role, while preserving
loopback and Unix sockets. See the
[confinement guide](guides/host-capabilities.md#loopback-confined-roles-and-wildcard-private-listeners).

## Unix endpoint bindings — v0.34.0

Unix listeners are available with generation-19 hosts and clients. Existing TCP/HTTP endpoint
records keep their wire shape; Unix records carry `directory`, `name` and `path`
instead of `address` and `port`. Runtime resolutions include `unix_endpoints` only
when used. Upgrade application consumers before declaring a Unix binding for them;
older strict descriptor readers reject the new scheme. `deployment.Endpoint` adds
Unix fields and `Network()` while preserving TCP addressing and URLs. Use keyed
struct literals when constructing endpoint values.

Socket files are runtime-only. Recovery restores declarations and prepares new
socket paths; it never restores sockets from backup. See the
[Unix listener guide](guides/host-capabilities.md#unix-socket-listeners).

## Shared directory bindings — v0.35.0

Declared shared directories are available with generation-19 hosts and clients.
Role-binding schema 1
adds `shared_directories` only for roles granted access. Upgrade those application
binaries before declaring the directories: earlier strict descriptor readers
reject the new field. Roles with no grant retain their previous descriptor shape.

Only disposable state is supported. Recovery restores declarations, never cached
files. Reboot, release changes and shared-directory declaration changes discard
the contents. See the [shared directory guide](guides/host-capabilities.md#shared-file-directories).

## Maintenance commands and deploy tools

The server writes `config/deploy-runtime.json` into each unpacked release.
This server-owned runtime descriptor is excluded from the client archive and its
checksummed manifest. Release verification permits the server-written descriptor.
`ACTION=shell` opens an interactive SSH session in the
current release with the recorded host key and saved personal connection settings.

Before first use, run `ACTION=tools-plan`, then `ACTION=tools-apply` with the
reviewed plan to install the current generation declared in
[`tools/deploy/protocol.json`](../tools/deploy/protocol.json). Tool generation 10
prevents generation-9 planners from reselecting retired bundles after journal
pruning. Generation-9 clients can still run ordinary deployments. The minimum host
generation is 9; protocol 2.0 and minimum client generation 1 are unchanged. Hosts below the
floor receive `tools_upgrade_floor` before candidate staging or installation.
Completed upgrade journals for other bundles are pruned after their target and
previous digests are atomically recorded in the root-owned retired-bundle ledger.
Pruning then atomically moves those journals into a private deletion area and syncs
both parents before removing their contents. Retries finish queued deletions even
without an intent file; planning and resume ignore them as upgrade journals.
Retired bundles remain forbidden, and active-bundle journals preserve operation replay.
A missing ledger is empty; invalid ledger content fails closed with
`invalid_retired_tools`. See [tool upgrades](guides/deployment.md#tool-protocol-and-upgrades).

Build and deploy on Foundry-Go
v0.22.0 or later to use bare server-side artisan commands and the live
`maintenance:status --format json` probe. Applications must register
`application.MaintenanceCommands()` and configure a shared `maintenance.store`.
The `down` and `up` JSON commands remain available on v0.20.0 and later.

Maintenance comes from the shared application store and its live status probe. A
down status selects `/health/live` with `{"status":"ok"}` for lifecycle checks.
An unsupported status command is treated as serving. `up` requires normal
`/health/ready` with `{"ready":true}` without rollback on failure.
Keep both health routes reachable during maintenance.

`status` always probes. `report` probes only as root and remains available without
sudo. Non-root reports leave maintenance null and add `maintenance_probe_unavailable`
only when readiness is false. Bypass paths remain visible only in the generating
`down` response. See the [deployment guide](guides/deployment.md) for parameters
and rollout steps.

<a id="unmatched-fallbacks-b10"></a>

## Unmatched fallbacks: B10 parts 1–2

The router fallback API now accepts typed declarations through
`Router.WithFallbacks`. The former two-argument method has been removed; migrate
custom not-found handlers to `DefineFallback` with a parsed root `PathPrefix` and
`DefaultFallbackConfig`. Configured applications use `Builder.Fallback` with an
`application.FallbackRoutes` factory. There is no compatibility dispatch path.

Root asset mounts migrate from `Register()` to `Fallback(config)`; development
proxies migrate from typed-tail routes to `DefineFallback`. Remove those native
catch-alls when adopting. Specific asset mounts and ordinary routes retain their
existing registration behavior. Fallbacks run only after native routing reports
404, preserving native 405 and `Allow`. The most specific owner is terminal on
method misses, exclusions and missing assets; exclusions are declaration-local.
A raw fallback and SPA at the same prefix now fail registration as ambiguous.

Methods are explicit; the default lists GET and HEAD. HEAD is not inferred from
GET. Asset fallbacks retain middleware and B30 navigation composition, reject
escaped separators before file lookup, and reuse existing confined asset
sources. Typed-tail canonicalization is unchanged; fallback requests bypass that
decoder. No manifest, OpenAPI or TypeScript operation is added, and no generated
client or persisted data migration is required. `RegisterRouterWithRoutes` gains
optional fallback constructors; exact function-value assignments to its former
signature need updating. See [routing](guides/http-routing.md) and
[assets](guides/http-assets.md#recipe-declare-fallbacks).

<a id="any-of-route-guards-manifest-10"></a>

## Any-of route guards: manifest 10

`http.AnyOf(http.AllOf(...), ...)` adds ordered alternatives to required route
authentication. Each alternative is a conjunction of typed scopes and permissions.
Existing direct `Scopes` and `Permissions` calls keep their AND semantics. See
[declarations and admission](guides/authentication.md#recipe-any-of-guards).

`Scopes` and `Permissions` now return `http.RequirementOption[M]`, which embeds
`http.GuardOption[M]`. Ordinary calls and `[]GuardOption[M]` route collections
remain valid. Exact function-value assignments using the old return type need
an updated signature or an explicit wrapper returning `GuardOption[M]`. Branch
collections use `[]RequirementOption[M]`; Go slices are not covariant. Adding
`AuthenticationInfo.AnyOf` also requires updating positional struct literals;
keyed literals remain valid.

Manifest version 10 adds mutually exclusive grouped `any_of` requirements.
Version 9 readers reject version 10, and version 10 readers reject version 9.
Regenerate and publish the manifest, OpenAPI and TypeScript together with the
matching framework pin, even for applications that retain flat guards. Strict
metadata readers must understand the grouped form before adopting it. OpenAPI
3.1.1 uses non-OAuth role labels on the existing credential scheme for each
alternative; consumers needing the scope/permission distinction must read
`x-foundry-authentication`. Generated TypeScript metadata is readonly and
descriptive, not an authorization evaluator. See
[contract encoding](guides/client-contracts.md#recipe-guard-contracts).

Shared policy, permission and hook inspection now treats only a concrete typed
denial behind a fully inspected transparent unary wrapper chain as a normal
denied decision. `auth.NewDenial` and ordinary `fmt.Errorf` wrapping continue to
work. Joined errors (including all-denial joins), classified wrappers, custom
`As` denial projections, cycles, exhausted inspection and inspection failures
remain terminal errors. In particular, an authority failure joined with a denial
cannot enable fallback to another branch. Custom classification methods are not
invoked to establish fallback eligibility. Existing flat guards still refuse
such requests, but `Inspect` results and HTTP error classification can change.
Return a single typed denial when expressing one normal authorization decision.

No database, stored token, session, ticket, DTO or public error-code migration is
required. Resource and tenant policies still run after admission. Application
owners retain control of which read and export alternatives to declare.

<a id="diagnostic-output-shape"></a>
## Diagnostic output shape — v0.53.0

Consumers that read the output of `foundry routes check`, `models check`,
`lint --no-raw`, `generate --check`, `generate` or `docs check` see one finding
shape: `path:line:col: [rule] subject: problem; fix. Foundry guide: <guide>#<anchor>`,
where `<guide>#<anchor>` is the token a `Foundry guides:` line declares, with
`(skill: name)` appended in an application whose skill declares that token.
Each finding is its own line. `:col` (and `:line`) are omitted rather than printed
as zero, so parsers must not expect `:0`; `docs check` no longer prints `file:0:`
locations. Previously `routes check` printed `position: code: message`, `models check`
`position: target: message`, `lint --no-raw` only `file:line`, and `generate --check`
one heading line followed by indented `file: reason` lines. The exit codes, the
closing error line and the checks' findings are unchanged; the message wording
changed to state the public name and the fix. `generate --check` prints the package scope once, as a closing `scope:` line, not on
each finding. `foundry contracts` and `foundry deploy` still print their own shapes and
are outside this change. Rule IDs are stable and listed in
[Read a check finding](guides/developer-tooling-and-testing.md#diagnostic-rules).

## Pinned documentation

Use `go tool foundry docs check` from the application's matching framework pin
to validate guide names, explicit anchors and `Foundry guides:` references.
An unsupported command must fail the verifier.

Each API release ships its matching guides and retirement rules. Guide names and
explicit anchor IDs are reference contracts. Preserve an ID when its heading
moves or changes. Removing or renaming a referenced page or ID requires a
documented transition, with a redirect link at the old owner when practical.
Corrections ship in a new normal or patch release, never by changing a published
tag or overwriting module-cache documentation.

Framework documentation checks require explicit targets for local `agent-entry`
and `recipe-*` fragments. Agent entry navigation uses only those anchors; other
heading fragments retain path-only checking. Application `Foundry guides:`
references validate every supplied fragment against explicit IDs in the selected
release, without inferring heading slugs. Rendered recipes ship in that release
and remain readable without fixture sources or TypeScript tools.
The pinned tool must match both the effective module path and version, including
versioned replacements; an equal version on a different module is not a match.

At the next application pin, retarget any `Foundry guides:` declaration naming
`orm-migration` to a current task guide. The ORM migration page is removed.
Use [model declarations](guides/model-declarations.md),
[conditional expressions](guides/conditional-expressions.md),
[projection declarations](guides/model-projections.md), or
[JSON models](guides/json-models.md) for the relevant task.
Diagnostics have new wording and include replacements recorded in the
[retired-names ledger](../internal/retirement/denied.json), or state that none is
recorded. Replacement metadata adds no retirement-name, arity or chain rule.

`go tool foundry docs check` reads each active document (`AGENTS.md` files and
`.claude/skills` Markdown) with the shared Goldmark v1.8.7 CommonMark reader (MIT
licence; [dependency review](dependency-review.md) records its role). Compared with
v0.52.0, at the next pin an application sees these changes. Its `go.mod` gains
`github.com/yuin/goldmark v1.8.7` as an indirect requirement through the `foundry` tool;
run `go mod tidy` after repinning, then `go tool foundry docs check`, which prints every
refusal with its line:

- A document is refused, with its line number, when it is over 512 KiB, has a line
  over 16 KiB, has a line opening with more than 16 quote or list markers, or uses
  CR-only line endings. A path component starting with `.env` or a symlink is
  refused unread, and reads are confined to the application directory and to
  regular files.
- An HTML comment with no closing `-->` is refused, with the line it opens on,
  instead of hiding the rest of the document.
- Retired names inside HTML comments are no longer reported; text after a comment
  on the same line is still checked.
- Fences inside quotes and list items are real fences, so a TypeScript or
  JavaScript fence there is skipped like a top-level one; indented blocks are
  checked as code rather than prose; inline code spans pair as CommonMark pairs
  them.
- `Foundry guides:` declarations are read from paragraph text, including list items
  and quotes, and no longer from indented or raw HTML blocks.
- The diagnostic wording is `name is retired; use replacement.`, and the retirement
  diagnostic's heading is `documentation retirement check failed` (it was
  `operation failed`).

The framework's own guides, `AGENTS.md` files and skills additionally require
compiled-source bindings, supported fence tags and fenced code instead of indented
blocks or HTML `pre`/`code` elements, and reject a bare retired name in a
code span when no current top-level export of any importable package has that name
(the message names the retired members it matches and asks for the qualified name).
Framework documents are limited to 512 KiB each, except the dated records
`docs/evidence/` and `CHANGELOG.md` at 1.5 MiB.

An application's documents satisfy the binding, tag and block rules against the
application's own code; see [Application documents](#application-documents).

Review reference diagnostics alongside runtime and generator changes during an
upgrade. A rollback must restore compatible application references and workflow
instructions if the earlier pin lacks the checker or newer anchors. No separate
skill version or copied framework teaching is installed. These checks change no
runtime, wire, persisted-data, or generated-client format. The
[developer-tooling guide](guides/developer-tooling-and-testing.md#pinned-documentation-checks)
owns the grammar, offline lookup, scan scope, and command instructions.

<a id="application-documents"></a>

## Application documents bind to the application's own code — v0.53.0

At the first pin that carries this change, `go tool foundry docs check` refuses an
application's `AGENTS.md` or `.claude/skills` Markdown that does not meet the binding
rules. After repinning, run `go tool foundry docs render --check --dir .` and fix what it
lists (`docs check` refuses the documents until they satisfy these rules; no earlier
release has the check). The documents must satisfy:

- every `go`, `typescript` and `tsx` fence is preceded by a
  `<!-- compiled-source: path#region -->` directive and equals that region of a
  handwritten file under `internal/`, `cmd/` or `examples/` (Go) or `web/` or
  `client/tests/` (TypeScript and TSX); generated files, `*.d.ts`, `testdata`,
  `deploy`, `config`, nested modules, paths through a symlink and TypeScript files
  with `@ts-nocheck` are refused (directory and `.env` names compare without regard to
  case), and a test file (`_test.go`, `*.test.ts(x)`, `*.spec.ts(x)`, any TypeScript
  file below a `tests` directory) is bindable only from the `testing` skill;
- a Go source is a file of a package of the module that the default build compiles;
- every fence carries a tag of the closed list (`go`, `typescript`, `tsx`, `sh`, `toml`,
  `json`, `sql`, `text`, `ini`, `markdown`, `yaml`, `makefile`), and a `text` or
  `markdown` fence holds no code that looks executable;
- the documents contain no indented code block and no HTML `pre` or `code` element;
- the size and shape limits above hold;
- a skill with a `worked-example` app-owned region holds a bound block with a line of
  code there, or exactly the explicit statement and a `Foundry guides:` line of the
  guide's rule, never an empty, comment-only or vague region.

Quoted code that is not a binding (a route sketch, a directory tree whose text looks
like a call) becomes prose, an `sh` or `json` fence, or a bound region. `go tool foundry
docs render --dir .` writes bound blocks from their sources (all or nothing: it
writes nothing while any document has another binding finding), `docs render --check`
compares, and `docs bindings --language typescript --dir .` lists the TypeScript files
an application's own convention test asserts are type-checked. The checks change no
runtime, wire, persisted-data or generated-client format. Rolling back to an earlier pin
removes the checks; the markers and directives stay as harmless comments. The
[developer-tooling guide](guides/developer-tooling-and-testing.md#recipe-application-documents)
owns the grammar.

<a id="webhook-capture"></a>

## Webhook capture

`Builder.CaptureWebhooks`, `http.CapturePrefix`, `http.FullCaptureBody`,
`webhook/capture` and `application.WebhookCaptureSettings` are additive. An
application without a capture declaration gets no store, writer, migration
target or kernel capture, and its request handling is unchanged.

Declaring capture adds the framework migrations
`foundry.webhook_capture/000001_create_webhook_captures`, which creates
`foundry_webhook_captures` in the configured schema, and
`000002_add_response_headers` (v0.18.0), which adds `response_headers` with an
empty-array default. Apply them before the release serves traffic; until then
capture logs that the table is unavailable or counts failed writes, and drops
captures without affecting responses. There is no legacy table or reader.
Rolling the framework back leaves the table and column in place; older writers
store an empty `response_headers`. Remove rows with `webhook-captures prune
--apply` before dropping the table by hand.

Mounting `capture.Routes` adds two generated operations, `<group>.webhook-captures.list`
and `.show`, with the `Capture*` enums and `Captured*` DTOs. Regenerate the
manifest, OpenAPI and TypeScript client under the matching framework pin.
Admitted requests are read up to `features.webhook_capture.config.body_bytes`
before routing, which sends `100 Continue` earlier and spends the server read
timeout before the handler; response status and bytes are unchanged. See
[webhook capture](guides/webhooks.md#recipe-webhook-capture).

<a id="outbound-capture"></a>

## Outbound capture

Outbound capture is on by default for every application with a database:
after the upgrade, every attempt of a client built by `httpclient.Module`
(settings-named clients included) is recorded, best effort, with no call-site
change and no change to what is sent, read or retried. `httpclient.New`
clients and applications without a database are unaffected. Set
`features.outbound_capture.enabled = false` to turn it off; the store, viewer
and migration remain.

The release adds the framework migration
`foundry.outbound_capture/000001_create_outbound_captures`, registered whenever
a database exists, in the default connection's primary schema (or `public`).
An application that places framework tables in another schema sets
`features.outbound_capture.schema` beside its other feature schemas. Apply it before the release serves traffic; until then the
first capture in each process logs that the table is unavailable and captures
are counted as lost without affecting calls. There is no legacy table or
reader. Rolling the framework back leaves the table in place and unused;
remove rows with `outbound-captures prune --apply` before dropping it by hand.

New public API: `httpclient.Request.WithoutBodyCapture`, the
`httpclient/capture` package (`Config`, `Exclusion`, `Store`, `Routes`,
`Module`, `Migrations`, the `Outbound*` enums and DTOs), and in `application`
`OutboundCaptureSettings` (`features.outbound_capture`),
`Builder.FullOutboundCapture`, `Services.OutboundCaptures`,
`OutboundCaptureCommand`, `OutboundCaptureProvider` and `OutboundCaptureKey`.
Regenerate configuration key sets; mounting `capture.Routes` adds
`<group>.outbound-captures.list` and `.show`, so regenerate the manifest,
OpenAPI and TypeScript client under the matching framework pin.

The same release tightens [webhook capture](#webhook-capture): its request
headers, query values and body fields use the credential-name rule shared with
outbound capture, which also masks the word `auth`, a final word `key` and a
few joined `...key` names, credential query and fragment values inside
URL-valued request headers such as `Referer`, and multipart value parts without
a form name. Response headers stay unmasked. Rows written before
the upgrade keep what they stored. `webhook/capture.Command`, `ParsePrune` and
`PruneCommand` are removed; `application.WebhookCaptureCommand()` declares the
same `webhook-captures prune` command. See
[outbound capture](guides/http-client.md#recipe-outbound-capture).

## Persisted telemetry

`telemetry`, `telemetry/sourcemap`, and `application.TelemetrySettings` are
additive opt-ins. When telemetry is disabled, existing Prometheus, OTLP,
diagnostics, and log reporting are unchanged, and no telemetry collector,
reporter, loop, or migration target is created.

Enabling the feature requires explicit bounds, configured observability, and
PostgreSQL migrations applied before the new reader or writer starts. The
`foundry.telemetry` definitions create new `foundry_telemetry_*` tables with
version 1 payloads. There is no legacy-table migration or legacy-format reader;
existing application telemetry archives and historical migrations remain intact.
Applications retain authorization, acknowledgement actor tables, public DTO
mapping, and browser transport controls. See [persisted telemetry](guides/persisted-telemetry.md)
for assembly, receipt outcomes, retention, and rollback ownership.

## SPA runtime data

`SPAConfig.Runtime`, `DefineSPARuntime` and `SPARuntime.WrapProxy` are additive
opt-ins. A zero runtime descriptor preserves existing static serving. Enabled HTML
documents use `no-store`, omit validators and range support, and return the full
representation for conditional requests. HEAD emits headers without a body.
The default script ID remains `foundry-portal-runtime`, with
`type="application/json"`.

Remove application response-rewriting middleware when enabling the hook. Documents
without an explicit head element, with an existing runtime element, or beyond the
configured bounds now fail with a safe 503 instead of silently omitting runtime
data. JSON limits also apply after HTML escaping. Enable `StyleNonceCarrier` to
preserve applications that supply an empty nonce-bearing style element for client
libraries. Proxy navigation predicates must exclude APIs and assets that require
native conditional and range behavior. See [runtime data and adoption](guides/http-assets.md#inject-public-runtime-data).
No generated contract or persisted format changes are required by this hook.

## Standard Fetch transport

Regenerate TypeScript clients to expose the additive `fetchTransport: HTTPTransport`
export from the full entry and every surface entry. It ships in the existing core
runtime module; generated filenames, publication ownership format and manifest
version are unchanged. `typescript.Render` includes the same transport. Custom
transport injection remains unchanged.

Packages with an application-owned `./fetch` export can point it at the compiled
generated entry and delete their local adapter. See
[injected HTTP transport](guides/client-contracts.md#injected-http-transport).
The shipped transport forwards a declared `HTTPRequest.redirect`, with `"error"`
as the fallback when absent. Generated requests supply `"follow"` or `"manual"`;
switching from a local adapter that hard-coded `"error"` therefore changes redirect
handling: ordinary operations follow redirects, and redirect operations use
`"manual"`. In browsers a manual redirect stays opaque, so the generated client
rejects it with `opaque_redirect`; a server-side transport can return its
`Location`. Keep a custom transport if every API redirect must be rejected. Stream
bodies receive `duplex: "half"`; other bodies do not.

## Upload kind messages in the standard catalog

The standard validation catalog gains `validation.file_kinds` and
`validation.image_kinds`. Every application with locale-enabled manifests therefore
exports two more message definitions, and its generated `CatalogMessageKey` and
`CatalogMessageArguments` change, even if it never uses `FileKinds` or image kinds.
Regenerate contracts and clients with the matching framework pin, as for any
upgrade. Already-deployed clients are not wire-incompatible because of the extra
definitions. Manifest version 9 and the ownership format are unchanged.

## Typed error details: manifest 9, v0.7.0

Regenerate Go descriptors, manifest, OpenAPI and TypeScript together. Manifest 9
adds optional `details_type` to error definitions; v8 documents are rejected.
Use the application's normal generation and contract publication commands.
Declare details with a generated non-nullable object DTO and register the same
`DefineErrorDetails` declaration on the endpoint; see
[application HTTP errors](guides/http-application-errors.md).

`http.Errors` now takes the sealed `ErrorDeclarationOption` interface so one call
can mix plain and detailed declarations. Direct calls remain valid. A
`[]http.ErrorDeclaration` cannot be spread into it: change a declaration collection
to `[]http.ErrorDeclarationOption`, then call `http.Errors(declarations...)`.
A detailed declaration requires `.New(payload)` before it can be returned as an error.

Projection now keeps built-in errors plus the application errors referenced by
selected operations. This affects **detail-free applications too**. Regenerating
can remove `ErrorCode` members from a portal: for example, `ConsumerChanged` is
absent from the members, browser and live consumer surfaces. Code importing or
accessing such a member no longer compiles. Remove the import/use, or declare the
error on an operation that the portal really uses. Do not retain unrelated errors
just to recreate the former application-wide catalog.

`APIError` remains extensible: application code can attach metadata, assign a
cause or capture a stack trace. When details are present, `isOperationError` and
the code select the received payload type; the guard validates the current
response each time. Plain variants have no details. A portal with no detailed
errors generates no `isOperationError`; code shared across portals cannot assume
that export exists. For error codes they already recognize, existing strict clients
reject an unexpected `details` property as a response-contract failure, while
tolerant clients ignore it. Deploy clients that need the payload with the
regenerated contract before relying on it.

Detailed rejections are not stored by idempotency. Their transaction and claim
roll back, so retrying the same key re-executes against current state; durable
rejection replay remains deferred.

## Attachment transactions and locale configuration — v0.5.2

`Collection.ClearIn`, `DetachIn`, `FirstIn` and `ListIn`, and `ClearIn` on
attachment handles, are additive. Existing `Clear` and `Detach`
retain their own-transaction behavior. Caller-transaction retirement is pending
until the outer commit; cleanup runs only afterward. No database migration or
generated contract update is required. See [attachment transactions](guides/attachments.md#deletion-and-inspection).

Enabled `application.LocaleSettings` now rejects a nonempty `Fallback` that
differs from `Default`, even when both are supported. Before upgrading, clear
`Fallback` to inherit `Default`, or make both equal to the intended common
fallback. The existing rejection of an unconfigured fallback remains. This
validation tightening changes startup behavior without changing persisted locale
data or removing the field. See [localization](guides/localization.md).

## R2 attachments

Variant generations use `foundry-attachments/<scope>/variants/<variant ID>`.
As of v0.23.0, keys under `foundry-attachment-variants/<scope>/<variant ID>`
are invalid. The bounded orphan sweep only lists the current scope prefix.
No database migration or generated contract change is needed. See
[attachment recovery](guides/attachments.md#publication-and-recovery).

## Ticket-authenticated routes: manifest 8, v0.4.0

Regenerate Go descriptors, manifest, OpenAPI and TypeScript together. Manifest 8
adds credential kind `ticket`; version 7 documents must be regenerated. The
OpenAPI scheme is `apiKey` in query parameter `ticket`. TypeScript credential
metadata retains its string kind and domain query DTOs omit the ticket.

Move `websocket.TicketRedeemer` references to `auth.TicketRedeemer`, including
`application.RealtimeDeclarations.Tickets`. There is no compatibility alias.
Replace `datatable.Tickets[M, A]{Issue, Redeem}` with
`datatable.TokenTickets(tokens)`, which returns `datatable.Tickets[M]`.
`datatable.IssuedTicket` and `DownloadQuery.Ticket` are removed.

Standard table downloads are guarded ticket routes and enforce `ExportAccess`.
Their handler resolves the actor through `Authority(ctx, actor)` in a scope that
stays open through streaming. Remove manual ticket redemption and temporary
redeemed-actor authority modes. Preserve separate queued-export authority where
needed. HEAD now returns 405 and does not consume a ticket. Follow the
[ticket security notes](guides/authentication.md#ticket-authenticated-routes).

## Framework-owned table routes — v0.3.2

`datatable.Routes` is additive; custom protocols continue to use the endpoint
constructors and binders. Standard routes retain the existing query, export and
download suffixes and JSON field names. Framework DTO schema identities replace
application DTO identities when an application adopts this helper. Regenerate
Go descriptors and clients together and update generated type imports; manifest
version 7 is unchanged. Format labels remain application-owned.

## Explicit table operations — manifest 7

Regenerate Go contracts, manifest, OpenAPI, and TypeScript together. Version 7
adds `Operation.TableOperation` and `Table.Page`; version 6 documents must be
regenerated. Declare associations with the datatable endpoint constructors and
binders. Route IDs, suffixes, and shared request/row schemas no longer create
helpers or retain tables in projections. There is no compatibility switch.

Queries require the canonical numbered page, including its metadata and links.
Migrate custom envelopes that previously supplied only a `data` array. A full
manifest rejects duplicate query/export/download slots before client selection.

`contract.TableID` replaces `datatable.TableID` without an alias. A DTO field
using this type now references `github.com/weiloon1234/Foundry-Go/contract.TableID`
in the schema graph; review regenerated TypeScript names and explicit imports.
Its string wire representation is unchanged.

Generated `TableMetadata<Row>` replaces `TableDescriptor`.
The mapped metadata registry `tables` and indexed row maps preserve generic
table access. Call operations only through `tableQueries`, `tableExports`, and
`tableDownloads`, each mapped over its own key set. Missing slots have no keys;
`tableExportKinds` exposes the literal ticket/file kind. Per-entry operation
methods and `createTableDescriptor` are removed. Ticket results retain the
application DTO. File exports and the new download helper return `FileResult`.
Server export capability does not promise a helper in every projected client.
See the [migration examples](guides/datatable.md#declare-http-operation-bindings).

## Application-error containment (H1)

Generated contracts and stored formats are unchanged. PostgreSQL configuration
adds the explicit `Config.RegisterTypes` hook and `TypeRegistry` described below.
Returned extension errors retain `errors.Is` and `errors.As` identity; routine
formatting now shows framework operation text instead of application error text.
Adapter classifiers may receive safely wrapped driver errors; use identity/type
inspection rather than requiring the original error at the graph root.
SQL and JSON conversion failures remain opaque inside native libraries and regain
their causes at the framework boundary. Previously discarded JSON causes remain
diagnostic-only for HTTP classification, preserving existing response bytes and
explicit outer classifications.

JSON conversion and HTTP error classification now contain `runtime.Goexit`, as
well as panic, and wait for the callback's actual exit. They return a safe failure
instead of ending the caller's goroutine. Custom methods must still terminate:
containment does not abandon an active callback or release its resources early.

The implementation adds internal conversion adapters and tests without changing
dependencies. Native SQL/JSON libraries inspect and format callback errors before
returning control to Foundry, so those boundaries require protected conversion.

Custom PostgreSQL type registration now belongs in
`Config.RegisterTypes func(context.Context, *postgres.TypeRegistry) error`.
The hook runs once per physical connection during setup. Its registry exposes
`LoadType(context.Context, string) (*pgtype.Type, error)`,
`RegisterType(*pgtype.Type) error`, and
`RegisterDefaultPgType(any, string) error`. These contained methods are valid only
while the hook runs. Foundry retains connection-owned descriptor graphs and
shared aliases. `LoadType` resolves the requested type under the original search
path, scopes native discovery to `pg_catalog, pg_temp`, then restores the path.
This is explicit connection-setup SQL, not an application query-observer event;
discovery or restoration failures prevent connection admission. See the [PostgreSQL guide](guides/postgresql.md#custom-postgresql-types)
for a qualified-name example.

This public addition replaces type-map mutation inside custom query rewriters.
Move native `RegisterType` and `RegisterDefaultPgType` calls into the hook.
Before and after custom rewriting, Foundry checks a synthetic cached encoding
plan through pgx's public API. Cache invalidation rejects the rewritten statement
with a safe error naming `postgres.Config.RegisterTypes`, closes the connection,
and does not automatically retry the operation. Native registration invalidates
the cache even when the caller reuses the same descriptor pointer, so such calls
inside a rewriter are also rejected. Rewriters that change SQL or arguments, or
execute unrelated SQL without changing registrations, remain supported.

There is no per-rewrite catalog query. The registration contract avoids a pgx
fork or reflection into its private registry. Existing applications without
custom type registration need no configuration change; generated contracts and
stored values do not change.

Application callbacks own calls they explicitly make inside their bodies,
including direct calls to native JSON functions. Foundry protects the callbacks
it dispatches and its own nested value helpers; containment cannot change an
application callback's implementation. Native caller-installed `WithMarshalers`
functions also retain their native precedence and callback ownership. Native
JSON entry points can return partial bytes alongside a contained error; callers
must reject that result whenever the error is non-nil.

## Client presentation metadata — manifest 6

Manifest version 6 adds bounded presentation metadata to public properties and
parameters. Versions 1–5 must be regenerated; readers continue rejecting unknown
versions and fields. Use the same framework revision for runtime, Go generation,
manifest/OpenAPI export and TypeScript. Existing direct SDK calls retain their
signatures. New reserved descriptor names can qualify a colliding schema type
name; review explicit type imports after regeneration. New descriptors and public
presentation declarations are documented
in [client descriptors](guides/client-descriptors.md).

Presentation is optional and never changes request codecs or validation rules.
Explicit password hints reject output graphs and credential body examples/default
parameters; applications should keep dedicated input and response views. No
headless form controller or frontend adapter is introduced by this change.

The 2026-09-30 re-audit tightened declarations that exporting a client would
already have refused. Route registration now rejects JSON and event-stream
responses reaching a password hint, even in applications that never export
clients. Path parameters, endpoint query parameters and manifest URL/room
parameters reject password hints; move credentials into a request body.
Contradictory hints on enum fields and plain scalar transport fields now fail
generation instead of registration. Declarations that passed before and export
cleanly are unaffected.

The follow-ups of 2026-09-30 add generated TypeScript names `Locale`,
`LocaleMap` and `OperationJSONBodies`; a schema with one of those names is
qualified after regeneration, so review explicit type imports. Request maps keyed
by `i18n.LocaleID` change from `Record<string, V>` to `LocaleMap<V>`: code that
wrote an unsupported locale now fails type checking, and descriptors address
their entries with `.at(locale)` instead of `.field(...)`. Received values keep
string keys. `FormTaskOptions` gained an operation type parameter with a default,
and `failed` form submissions gained `outcome`; exhaustive matches on
`ContractError` continue to match `ResponseContractError`. Registration now
rejects password-hinted datatable rows, notification inbox and realtime
payloads, presence members and server-to-client events that client export already
refused.

## Modules and public Go APIs

Root `go.mod` owns the supported Go requirement. All fixtures and development
modules use that requirement; release tools read it rather than pinning a second
SDK. Public Go packages, generated consumer APIs and observable behavior form the
release surface. `internal` packages are implementation details. Exported structs
should be initialized by named fields or provided constructors so additive fields
do not force positional-literal changes.

Before 1.0, a minor release may contain documented breaking changes; a patch
release preserves supported public signatures and wire contracts except an
explicitly documented security correction. Once a stable major is declared,
breaking source changes require the corresponding Go major module path and a
migration guide. This document does not choose a tag or publish any version.

Pin the framework version in each application and plugin. Run generation with
that same version and keep generated outputs together with their ownership
manifests. Changes to binary ownership, native field capabilities, query
scopes or method signatures require regeneration and consumer compilation. A
successful runtime codec test alone does not establish declaration support.
Do not combine a newer generator with an older runtime by accident. Enum cases
are the exported typed constants declared as values; aliases of another case are
not cases. An unexported constant with its own value was a case in earlier
releases, so regeneration now fails on it instead of dropping that wire value:
export it to keep it, or mark it `//foundry:ignore` to remove it deliberately.

Plugin release versions and framework compatibility requirements use the existing
typed [plugin manifest](../plugin/manifest/manifest.go). Its `FrameworkVersion`
identifies the plugin API contract independently of Go's SDK version or an
application payload version. Change it deliberately when that compatibility
surface changes and verify base/dependent/consumer resolution together. It is
not inferred from a synthetic packaging candidate version.

## Validated framework capabilities (B31)

The framework-only `FoundryObservers`, `FoundryAutocommitQuery`,
`FoundryStatementUnknown`, `FoundryCollection` and `FoundryLinked` bridges now
use distinct validated internal seal types. Inferred zero seals fail closed;
`FoundryDiagnostic` also rejects a zero seal. These exported bridge signatures
are a documented security correction to the public Go surface, even though
ordinary application calls never need their internal arguments. Do not infer or
retain bridge tokens; use the ordinary database, relation and diagnostic APIs.

Observer lookup trusts concrete framework owners only, including pointer and
value forms of `PrimaryExecutor` and the internal enclosing transaction. Custom
wrappers, including wrappers embedding a pool, cannot prove observer absence: per-model
writes use their supplied transaction, and set-based writes require the existing
`WithoutModelHooks()` acknowledgement when absence is unknown. Adapter no-op
markers carry no capability and are never invoked; concrete package ownership
remains required. Application diagnostic methods are likewise never issued a
capability. Framework relation loaders now copy input slices before publication;
model fields retain ordinary Go value-copy semantics.

Normal caller signatures, generated declarations, persisted data and transport
formats are unchanged. Keep generator/runtime pins aligned; no generated-output
or database migration is introduced. The asset navigation hook (B30) is opt-in
and additive; see [assets and SPA routing](guides/http-assets.md).

## Persisted and transport formats

| Contract | Rollout rule |
| --- | --- |
| Generator ownership/journal format | Use its existing versioned decoder and recovery rules. Keep manifests with owned output; never overwrite unknown ownership. |
| Public contract manifest/OpenAPI/TypeScript | Export from the registered descriptors, regenerate adapters together, and validate old/new clients against the server. Strict decoders can reject additive fields. Generated TypeScript clients decode responses and events tolerantly by default (`strictResponses`/`strictEvents` restore strict decoding); schema names no longer carry hash suffixes, so regenerate clients and update imports of renamed types together. |
| Standalone JSON Schema | Additive: `openapi.JSONSchema` renders one `contract.Schema` as a Draft 2020-12 JSON Schema document with reachable `$defs` and validates declared label keys through the shared `label-untranslated` rule without embedding catalog definitions. Existing manifest, OpenAPI and TypeScript outputs are unchanged. |
| WebSocket protocol | Retain the declared protocol version and frozen transport fixtures. A version change requires explicit negotiation/migration; do not silently reinterpret messages. Handshake tickets are an additive opt-in: frames are unchanged by them, the exported protocol description gains `ticket_subprotocol_prefix`, and hubs without `WithTickets` reject a ticket with 401. Ticket issuance needs the token migration `000004_create_tickets`. |
| Job payload `Version` | Keep handlers for retained producer versions until queued, delayed, retried and workflow work has drained or been deliberately migrated. |
| Job envelope transport version | Format 3 (`jobs.CurrentEnvelopeVersion`) is the only accepted and emitted format; trace is optional. Convert v0.22.x format-1/2 data in queues, workflows, outbox rows and failed-job archives before activating v0.23.0. See [envelope activation requirements](guides/job-trace-rollout.md). |
| WebSocket history layout | An application with a channel that declares history stores per-scope history in Redis layout 2; layout 2 and the previous layout refuse each other without writing (the new release reports `PolicyConflict` naming the layout; the previous release fails its calls with `fault.Invalid`, message `stored Redis WebSocket state is corrupt`, although nothing is corrupt and nothing is written, so do not repair it), so deploy under a new realtime namespace or wait for the old metadata to expire. An application without such a channel keeps its previous layout. See [resumable subscriptions](#resumable-realtime-subscriptions--protocol-2-manifest-14). |
| WebSocket cluster policy | The namespace policy fingerprint includes cluster limits such as `MaxConnections` (default now 65,536). During a rolling upgrade, pin the previous value on new processes or deploy the new release under a new realtime namespace; mixed fingerprints are rejected as `PolicyConflict`. Fan-out envelopes stay readable by earlier releases: excluding the sender (`RelayToOthers`, `ExceptConnection` of a local connection) adds no envelope field. Excluding a connection on another instance does, and earlier releases stop their hub on such an envelope, so `ClusterConfig.ExcludeRemoteConnections` stays off (such publications fail with `fault.Invalid`) until every instance runs this release; alternatively deploy under a new namespace. This release drops a single envelope it cannot read instead of stopping. |
| Redis cache entries | Tagged cache payloads store their snapshot fingerprint. Entries written by an earlier release are misses that the next write replaces; for a rolling upgrade shared by old and new processes, deploy the new release under a new cache namespace. |
| Redis rate-limit buckets | Fixed windows start at a per-key phase. Retired version-1 buckets are rejected without writes or automatic replacement. Use a new rate-limit namespace when old and new processes overlap; `Clear` is the explicit repair path for an owned address. See [Redis bucket validation and repair](guides/rate-limiting.md#redis-authority) and [typed namespaces](guides/rate-limiting.md). |
| Redis job queue storage layout | Layout 3 only; unsupported layouts fail closed without writes. Embedded envelopes, terminal workflow members in the independent finished index, and groups without string catch/finally fields are invalid. Quarantine and current sparse-field defaults remain. See [storage layout](guides/jobs-operations.md#redis-queue-storage-layout). |
| Job layout migration API | v0.16.0 removes `jobs.LayoutMigrator`, `jobs.ErrLegacyLayout`, `jobs.Dispatcher.MigrateLayout`, `redis.JobBackend.JobMigrateLayout`, and `jobs migrate-layout`. Remove consumer routing and calls. There are no aliases or replacement migration APIs. |
| Queue storage inspection | v0.17.0 removes the remaining read-only Redis queue layout inspection API and its result types. Remove custom consumer calls. Runtime layout-3 enforcement is unchanged. |
| Deployment queue admission inventory | v0.16.0 removes `deploy:jobs-inspect`, `application.Builder.JobQueues`, `InspectJobQueues`, `WriteJobQueues`, `ProbeJobQueues`, and `JobQueuesCommand`; `JobQueueReport`, `JobQueueInventory`, `JobConnectionInventory`, `JobInventoryNamespace`, `JobQueueCoverage`, `JobQueueBlockerCode`, `JobQueueBlocker`, and their constants, including `JobQueueInventorySchema`, `JobQueueBlockerLayout1RequiresUpgrade`, and all `MaxJobQueue*` inventory limits. Remove inventory consumers. `application.DeployJobCommands`, `JobCommand`, and `RunJobCommand` are also removed. Register `jobs/command.Declaration` through the normal application CLI and resolve `services.Jobs`. Deploy-tool generation 6 is required because generation 5 calls the removed command. |
| Infrastructure queue inventory API | v0.16.0 removes `infrastructure.ConfigureJobs`, `Plan.Jobs`, `Plan.RedisStorageID`, `JobConnectionLayoutResult`, `redis.Config.StorageID`, and `redis.JobPolicyID`, which served deployment admission. Ordinary `Plan.RedisKeys` ACL inventory remains. Exact-key queue enumeration was removed in v0.47.0. |
| Outbox records | Preserve captured bytes, IDs and destinations across retries. An ambiguous publish is reconciled using the same captured pending operation. |
| Application/database schema | Use reviewed forward migrations with compatible expansion/backfill before contraction. No automatic destructive synchronization or reset. Framework-owned migrations (sessions, tokens, outbox, idempotency, audit, settings/extensions, translations, countries, notifications, attachments, job archive, outbound webhooks, MFA) must be applied before the release that reads them serves traffic; application boot never applies them. Down migrations are optional and run only through `migrate rollback --step N --confirm`. `app.RunDatabaseCommand` keeps each schema target's history in `<schema>.schema_migrations`, as the PostgreSQL testkit does; it does not read history that a hand-built `DefaultPostgresConfig` runner wrote to `foundry_ops.schema_migrations`, so keep that runner for such a deployment. |
| Model extension slots | Native handles declare slot names explicitly; `DefineORMOwner` takes an owner name and `OwnerOptions.StorageModel`. Preserve both names before renaming a Go field or a table; otherwise existing translations, metadata and files are hidden, not deleted. `translations`, `metadata` and `attachments` `undeclared` commands report stored names no slot declares. |
| Encrypted model fields | Opt-in native encrypted-column declarations retain their concrete plaintext and ciphertext types. Keep every key that encrypted stored values in `Encryption.Previous`: removing it makes those rows unreadable. Values are bound to table, column and primary key, so renaming either or rewriting a key needs re-encryption. |
| Browser refresh cookies | Opt-in: `TokenCookieResponse`, `RefreshTokenCookie`, `RefreshTokenCookieLogout` and `ClearRefreshCookie` add a cookie transport beside the unchanged JSON transport for the same guard. Endpoint metadata, the manifest and OpenAPI gain an optional `refresh_cookie` description (with `optional` for a cookie logout); existing operations export as before. `Tokens.LogoutRefresh` requires the backend to implement `token.RefreshRevocationBackend`, which the PostgreSQL backend does; a custom backend without it fails with `fault.Invalid`. |
| Client message formatting | Additive: entries export `catalogTranslations`, `formatText`, `formatMessage`, `CatalogMessageKey` and `CatalogMessageArguments`. The last two names are now reserved, so a schema with exactly that name receives a qualified TypeScript name. |
| Generated TypeScript layout | `contracts:export` now also publishes `<prefix>_runtime_foundry.gen.ts` and `<prefix>_runtime_realtime_foundry.gen.ts`, which the client entry imports; commit and serve them with the entry. The entry's exported API is unchanged. `manifestJSON` holds compact JSON of the same document, so code comparing its text must compare parsed values. `typescript.Render` still returns one self-contained module. Surfaces are additive; `typescript.ExportCommand` gains a variadic `Surface` parameter, so existing calls compile. |
| Per-guard token lifetimes | Additive: `token.New` and `application.NewTokenGuard` gain a variadic `Option` parameter, so existing calls compile and issue with the store's lifetimes as before. Only a function value of their exact former type needs updating. Families already issued keep their stored lifetimes. |
| Token refresh history | Refresh keeps the current and previous generation rows and moves older consumed refresh digests to `foundry_token_consumed_refreshes`. A rollback to an earlier release keeps valid tokens working but loses reuse detection for digests already moved. |

See [job trace rollout](guides/job-trace-rollout.md),
[client contracts](guides/client-contracts.md), [realtime](guides/websocket.md),
[plugins](guides/plugins.md) and [outbox](guides/outbox.md) for the actual typed
contracts and limits. Existing application-specific payload migrations remain the
application's responsibility; a framework upgrade cannot infer their meaning.

Adding a field, changing optional/null behavior, changing numeric representation,
renaming an operation or tightening validation can break a strict peer. Test both
directions with retained old fixtures before calling a change compatible. Keep
all readers compatible with retained data before enabling new writers. Rollback
must preserve a reader capable of consuming formats already written.

## Typed query compilation footprint

Handwritten typed tables use `orm/expr` for expressions and `orm/rows` for
projections, sets and CTEs. Use `expr.AsSelected(row)` for selection. Shared
lowering preserves bindings, hydration and lifecycle behavior without a parallel
query runtime. See [typed field computations](guides/typed-field-computations.md)
and [model projections](guides/model-projections.md).
The [build measurements](guides/query-build-resources.md) retain historical cost
evidence; they do not describe a second supported runtime.

ORM columns are methodless. One package function per operation replaces their
operators, for example `orm.Eq(column, value)`. Query terminals and table operations are
also package functions, such as `orm.All(ctx, db, query)` and
`orm.Find(ctx, db, table, key)`. Expression and source APIs take the column
directly, such as `expr.Value(column)`. The old methods, per-kind operator names
and column adapters have no compatibility aliases; migrate callers together. Model, value, input and role
constraints remain concrete. Query chains, CASE builders and window builders remain methods; expression comparisons and ordering are package functions.

Cursor request contract IDs now use the native ORM owner. Regenerate manifests,
OpenAPI and TypeScript together; cursor token encoding and model identity stay
unchanged. See the [publication evidence](evidence/goway-stage8d3c-report.md).

## Operational behavior

Datatable client-input rejection now matches `http.BadRequest` as well as the
existing `fault.Invalid`. HTTP handlers returning these errors unchanged receive
400 instead of 500. Remove blanket `fault.Invalid`-to-400 mappings when adopting:
server declaration/configuration and source failures must remain 500. There is no
persisted, generated-schema or catalog change. Table-specific request errors use
the existing generic public message; direct decoder causes/issue paths remain
available to Go callers.

Remote attachment imports now share `Manager.MaxActive` and its operation timeout
from the start of the download through publication. Imports waiting for capacity
do not contact the remote server or retain its body. Size limits, destination
restrictions and publication outcomes keep their existing contracts. Generator
discovery refuses import values that could be interpreted as Go command flags;
ordinary generation of declarations awaiting generated definitions still works.
Unavailable error responses omit `Retry-After` if custom error methods panic
during overload classification, while retaining the safe 503 response.

A SPA more specific than a matching asset mount no longer runs inside that
mount's route middleware or budget; move middleware that must cover SPA
responses to the kernel or router. Model extension cleanup observers are
registered on every configured database connection: a model deleted through a
connection other than the extension store's is cleaned after commit instead of
failing or leaving orphans, and that connection must reach the model table in the
same database. Direct assembly sets `slots.Runtime.Store` for this. With
`features.extension_cleanup.jobs`, that cleanup is an outbox-enqueued job instead:
each configured connection must reach the outbox's database (startup refuses one
that does not), and a worker must consume the job connection's default queue.
Every connection now carries a deletion observer for slot-owning models: their
set-based deletions (`DeleteAll`, `ForceDeleteAll`) need `WithoutModelHooks()` on
every connection, and per-model deletions take the observed path there, while
creates, updates, `UpdateAll` and `Increment` are unaffected. In-transaction
attachment publication is two-phase: `PrepareFile` stores the file before the
transaction, and `ReplaceIn`/`AddIn` use only the caller's transaction.

The [stabilization handoff](guides/stabilization-20260929.md) records the boilerplate
upgrade order and additional authentication/retry corrections. Custom session
adapters require the optional `session.ResumptionBackend` capability for atomic
impersonation resume; the built-in PostgreSQL adapter already implements it.
The second review replaced `ConsumeActorIn` with `ResumeActor`: custom adapters
must rotate the exact live actor session in place without extending its absolute
lifetime, following the [session contract](guides/sessions.md).

Password logins using `WithLockout` must bind a declaration made with
`lockout.DefineLogin(name, codec, lockout.DefaultLimits())` (or explicit validated
limits). The older single-key `lockout.Define` remains useful for authenticated
MFA/challenge attempts, but password-login construction rejects it. Regeneration
does not replace handwritten declarations. Request attribution and configured
trusted proxies supply the client address; see [login lockout](guides/login-lockout.md).

Scheduler capacity now waits according to `CapacityWait` before skipping work.
Tests with manual clocks must advance that clock through the wait, or explicitly
select zero when testing immediate rejection. HTTP numbered/simple pagination
also enforces `MaximumPage`; exceeding it reports the page field's validation
path before offset arithmetic. Preserve those bounds when updating consumer
tests. Migration tests should compare the configured declarations and their
states rather than retaining a fixed framework migration count.

The [second review](guides/second-review-20260929.md) also requires these consumer
adjustments when the corresponding features are enabled:

| Feature | Upgrade requirement |
| --- | --- |
| Password confirmation | Configure `PasswordLogin.WithConfirmationLockout` and the confirmation route's HTTP rate limit; see [password confirmation](guides/browser-sessions.md). |
| Datatable downloads | Declare the download route with `http.Timeout(manager.DownloadTimeout())`; see [datatable exports](guides/datatable.md). |
| Failed-job archive | Apply its new migration and use cursor paging with `ListOptions.After`; see [archive operations](guides/jobs-operations.md). |
| Outbound webhook workers | Register `job.FailureSink(service)` with every worker running the delivery job so terminal failures update delivery state; see [outbound delivery](guides/webhooks.md). |
| Login limits | The per-address ceiling is now opt-in. Review [login lockout](guides/login-lockout.md) before enabling it for shared client addresses. |
| Public readiness | Dependency results are cached for one second by default; lifecycle and maintenance state remain live. See [public probes](guides/production-diagnostics.md) when setting load-balancer probe expectations. |
| SPA fallbacks and asset mounts | A SPA more specific than a matching asset mount now owns its subtree, and a SPA with the same prefix answers the mount's misses; before, a root mount at `/` answered those paths itself, usually with 404. Check paths under each SPA prefix that a root mount used to serve from its own directory; they are now 404 unless the SPA's build contains them. See [SPA composition](guides/http-assets.md). |
| Maintenance bypass | Share application encryption keys across instances. Without keys, bypass cookies work only in the issuing process; configure trusted proxies before using client allowlists behind a load balancer. See [maintenance](guides/readiness-and-maintenance.md). |

Apply the new session/token constraint-validation and idempotency-index migrations
before serving the revised runtime, as well as migrations for any other enabled
framework store. Migration commands must target each store's configured database
and schema; enabling a feature does not apply its schema automatically.

Default-safe opt-ins remain explicit: incoming trusted trace context, outgoing
HTTP propagation, queued trace transport and read-pool routing. Replica reads do
not promise immediate visibility after primary commits. Use the primary executor
or actual transaction when the operation requires that visibility.

Maintenance stops admission while existing owners finish. A deadline bounds the
caller's wait; it does not prove a callback stopped or release its resources.
Do not turn a timeout into silent data loss or close a dependency under admitted
work. Use lifecycle state, owner `Done` signals and bounded diagnostics during
rolling termination. Operational additions preserve ordinary authentication,
permissions, redaction and typed identifiers.

## Optional generated form adapters

Removed by [form bindings](#form-bindings-replace-the-form-controller); this
record is history. The form controller was additive to the existing SDK and
manifest v6. Regenerate with the matching tool/runtime and review type imports: new
SDK declarations can qualify colliding DTO names. React/Vue output is opt-in and
uses separate generated modules/subpath exports; the core stays dependency-free.
The generator owns adapter imports, freshness and removal along with all other
artifacts. Never hand-edit generated adapters or re-export optional peers from a
core entry point. Database startup logs add safe diagnostics without changing
connection budgets or the B08 release disposition.

The 2026-09-30 re-audit changed `FormSubmission`, which no published starter uses
yet. Edits no longer abort a sent request or produce `stale`: completed results
carry `changed`, and `canceled` carries `outcome` (`not_sent` or `unknown`).
`FormTaskResult` no longer includes `stale`; an ended run is `canceled`. The
descriptor `variant()` type now requires a key that tags every union member, so
calls passing an enum-typed property of a plain object stop compiling (they
already failed at runtime). Update any code that matched `stale` and regenerate
the SDK with the matching tool.
