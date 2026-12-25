# Inbound webhook verification

<a id="agent-entry"></a>
## Agent entry

- [Construct a verifier](#recipe-webhook-verifier)
- [Deduplicate verified delivery](#recipe-webhook-deduplication)
- [Capture webhook requests for debugging](#recipe-webhook-capture)
- [Send webhooks from a configured application](#recipe-webhook-sending)

<a id="recipe-webhook-verifier"></a>
## Verify original request bytes

Foundry verifies provider signatures before typed decoding and every idempotent
replay. `webhook.Standard` supports Standard Webhooks HMAC-SHA256 (`whsec_`)
and Ed25519 public verification keys (`whpk_`). `webhook.Stripe` supports Stripe's
`Stripe-Signature` format and takes its event ID from the authenticated JSON body.
`webhook.HMAC` verifies a configurable single-header HMAC signature, with
`GitHubConfig`, `ShopifyConfig` and `SlackConfig` presets.
The same `whsec_` prefix has different key semantics in these protocols; select
the provider's actual protocol rather than guessing from its key prefix.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `auth`, `webhook/capture`, `clock`, `database`, `database/orm`, `encryption`, `httpclient`, `idempotency`, `jobs`, `webhook/outbound`, `secret`, `webhook`; the framework's `http` package is imported as `foundryhttp`.

`BillingAccountID` is the application's typed account ID, declared as `type BillingAccountID int64`.

<!-- compiled-source: tests/fixtures/consumer/security/contracts.go#webhook-verifier -->
```go
func BillingWebhook(account BillingAccountID, key secret.String, source clock.Clock) (*webhook.Verifier[BillingAccountID], error) {
	return webhook.New(webhook.DefaultConfig("billing", webhook.Standard), account, []secret.String{key}, source)
}
```

Account IDs retain their concrete Go type. The configured account/provider are
trusted routing declarations: use separate endpoint keys for separate accounts.
Never choose an account or verification key from an unsigned header. Rotations
accept up to eight configured keys; construct a new verifier with a new snapshot
and retire old keys deliberately. Keys/signature bytes are never diagnostic text.

The default freshness tolerance is five minutes in either direction and can be
configured between one second and one hour. Body limits default to 1 MiB and
cannot exceed 16 MiB; signature/header counts and sizes are bounded. Original
bytes are verified and restored unchanged for downstream typed decoding. The
HTTP adapter requires POST and rejects content encodings; verification must run
before decoding, normalization or decompression. Invalid/repeated signature
headers, ambiguous IDs and duplicate Stripe JSON keys fail closed. Stripe JSON
is additionally bounded to 64 levels and 10,000 nodes. Repeated timestamps are
rejected even when the first value is empty.

Verification work is bounded per request: duplicate signatures count once, at
most eight distinct supported signatures are considered, each HMAC key is
computed once and compared in constant time, verification stops at the first
match, and at most eight Ed25519 checks (each hashes the complete body) run
before failing closed. Standard Webhooks delivery IDs accept visible ASCII
except `.` (it delimits the signed content) and `,`, so provider IDs such as
`msg_…` values and UUIDs are accepted.

## Provider HMAC schemes

These recipes need no application model; the transport and helper types they use are declared or described on this page.

<!-- compiled-source: tests/fixtures/consumer/security/provider_recipe.go#repository-account-type -->
```go
// RepositoryAccountID identifies the configured repository owner.
type RepositoryAccountID int64
```

Inputs: `githubSecret secret.String`, `account RepositoryAccountID`.

<!-- compiled-source: tests/fixtures/consumer/security/provider_recipe.go#webhooks-2 -->
```go
config := webhook.GitHubConfig("github") // or ShopifyConfig / SlackConfig
return webhook.New(config, account,
	[]secret.String{githubSecret}, clock.System{})
```

`HMACScheme` names the `SignatureHeader`, an optional `Prefix` (for example
`sha256=`), the `Algorithm` (`SHA256`, `SHA512`, or `SHA1` for legacy providers
only) and the signature `Encoding` (`Hex` or `Base64`). The signed content is the
exact body or, with `TimestampHeader`, `PayloadPrefix + timestamp + Separator +
body`, and the Unix-seconds timestamp is checked against `Tolerance`.

These schemes never sign a delivery ID, so `Delivery.ID` is always `sha256-`
plus the digest of the verified signed content (the body, with the signed
timestamp when there is one). Provider headers such as `X-GitHub-Delivery` are
unauthenticated: set `DeliveryHeader` to expose one as
`Delivery.UnverifiedProviderID` for diagnostics, never for deduplication or
authorization. A configured `DeliveryHeader` is required: a request without
exactly one such value (visible ASCII without `.` or `,`) is refused. The GitHub
and Shopify presets set one. Without a signed timestamp (GitHub, Shopify) no
freshness check is possible, and the content-digest ID protects only against
replays of the identical body: durable idempotency rejects a captured request
replayed with a fresh delivery header, but a provider's legitimate resend of an
identical body is also treated as a duplicate. Prefer a scheme with a signed
timestamp when the provider offers one. `Delivery.ID` then covers the timestamp:
a retry that the provider signs with another timestamp has a new ID and is not
deduplicated by `http.Idempotent` (see
[durable duplicate handling](#recipe-webhook-deduplication)). Secrets are used
verbatim as HMAC keys and must be at least 16 bytes. The scheme must be zero for
the Standard and Stripe protocols.

| Preset | Signature header | Signed content | Delivery ID (unverified header) |
| --- | --- | --- | --- |
| `GitHubConfig` | `X-Hub-Signature-256: sha256=<hex>` | body | body digest (`X-GitHub-Delivery`) |
| `ShopifyConfig` | `X-Shopify-Hmac-Sha256: <base64>` | body | body digest (`X-Shopify-Webhook-Id`) |
| `SlackConfig` | `X-Slack-Signature: v0=<hex>` | `v0:{X-Slack-Request-Timestamp}:{body}` | signed-content digest (none) |

Outbound signed delivery lives in `webhook/outbound`; see
[sending webhooks](#sending-webhooks).

The HTTP adapter returns the shared error envelope: 401 for signature/freshness
failure, 413 for body limits (`MaxBodyBytes`, or a lower server or route limit),
400 for unreadable bodies, 408 for cancellation or deadline expiry, and 500 for
internal verification failure. Verifier formatting redacts both pointers and
copied values.

`verifier.FromContext(ctx)` returns a `webhook.Delivery[BillingAccountID]` from
that exact verifier. Its `Account`, `Provider`, `ID` and `Timestamp` methods expose
verified metadata without turning it into a global service container.
`Timestamp` is the zero time for an HMAC scheme without `TimestampHeader`.
Metadata is not current resource authorization; apply ordinary account/resource
policy.

<a id="recipe-webhook-deduplication"></a>
## Durable duplicate handling

`Submission` is the application's request DTO, here with a `Name` field, and `SubmissionBody()` its generated body binding. `ProviderAccount` is the typed account ID of the verifier below. The route needs the typed verifier, the configured idempotency store and a callback that owns the database effect:

<!-- compiled-source: tests/fixtures/consumer/idempotenthttp/webhook_route.go#verified-webhook-route -->
```go
type ProviderAccount int64

func WebhookRouter(verifier *webhook.Verifier[ProviderAccount], store *idempotency.Store, record func(context.Context, *database.Tx, Submission) error) (*foundryhttp.Router, error) {
	route := foundryhttp.DefineRoute(foundryhttp.RouteSpec{ID: "provider.webhook", Method: foundryhttp.POST, Access: foundryhttp.Public}, foundryhttp.StaticPath("/webhook"))
	endpoint := foundryhttp.DefineEndpoint(route, foundryhttp.EmptyQuery(), SubmissionBody(), foundryhttp.EmptyResponse(204))
	endpoint = foundryhttp.ConfigureEndpoint(endpoint, foundryhttp.Use(foundryhttp.VerifyWebhook(verifier)))
	idempotent := foundryhttp.Idempotent(endpoint, store, idempotency.Definition{ID: "provider.delivery", Version: 1})

	type input = foundryhttp.Input[foundryhttp.NoPath, foundryhttp.NoQuery, Submission]
	registration := idempotent.Handle(func(ctx context.Context, _ input) (idempotency.Scope, error) {
		delivery, ok := verifier.FromContext(ctx)
		if !ok {
			return idempotency.Scope{}, fmt.Errorf("verified delivery missing")
		}
		return idempotency.NewScope(string(delivery.Provider()), strconv.FormatInt(int64(delivery.Account()), 10))
	}, func(ctx context.Context, tx *database.Tx, in input) (foundryhttp.NoContent, error) {
		return foundryhttp.NoContent{}, record(ctx, tx, in.Body)
	})
	return foundryhttp.NewRouter(registration)
}
```

`http.VerifyWebhook` verifies the original body before JSON decoding or
any replay. The transaction callback is the sole owner of the database effect.

The HTTP adapter replaces untrusted `Idempotency-Key` with a stable digest of the
verified provider and delivery ID. Scope the existing idempotency operation using
both provider and typed account. A redelivery with the same delivery ID is
authenticated again and can then replay the existing committed result. Standard
Webhooks and Stripe keep that ID across retries. An HMAC scheme's ID digests the
signed content, so with `TimestampHeader` (`SlackConfig`) a retry signed with
another timestamp is a new delivery and the callback runs again. For such a
provider, also deduplicate inside the transaction callback: record the event ID
from the verified body under a unique constraint with `orm.Upsert` and
`DoNothing`, and when it returns no row, succeed without repeating the effect so
the provider stops retrying (see [upserts](model-upserts.md)). Freshness does not
replace durable deduplication, and no process-local webhook replay store is
introduced.

The [compiling PostgreSQL consumer](../../tests/fixtures/consumer/idempotenthttp/publication_test.go)
uses the real middleware, checks expiry/invalid signatures on replay, and proves
that changing an unsigned key cannot duplicate a database effect. Reuse the
[transactional outbox](outbox.md) for required background effects.

Non-HTTP adapters can call `Verify(ctx, headers, originalBody)` directly. The
returned delivery proves only those bytes; do not deserialize different bytes or
reuse a previous delivery as authorization for a new request.

Protocol references: [Standard Webhooks](https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md),
[Stripe signature verification](https://docs.stripe.com/webhooks/signature).

<a id="recipe-webhook-capture"></a>
## Capture webhook requests for debugging

`webhook/capture` records requests under declared path prefixes, including
router misses, kernel rejections and handler failures, so developers can see
what a gateway sent and what the application answered. Capture is a debugging
aid. Payment and other gateway domain tables stay authoritative.

Declare prefixes in Go next to the HTTP composition. Prefixes, exclusions and
full-body mode never come from deployment files. Pass the declarations to
`application.New(settings, options...).CaptureWebhooks(declarations...)`.
Use `http.ExcludeFromCapture()` for a subtree that carries credentials, such as
an authentication callback:

<!-- compiled-source: tests/fixtures/consumer/teamworkflow/capture.go#webhook-capture-declaration -->
```go
func Webhooks() ([]foundryhttp.CaptureDeclaration, error) {
	prefix, err := foundryhttp.ParsePathPrefix("/wh")
	if err != nil {
		return nil, err
	}
	auth, err := foundryhttp.ParsePathPrefix("/wh/stream-auth")
	if err != nil {
		return nil, err
	}
	return []foundryhttp.CaptureDeclaration{
		foundryhttp.CapturePrefix(prefix),
		foundryhttp.CapturePrefix(auth, foundryhttp.ExcludeFromCapture()),
	}, nil
}
```

This captures `/wh` and its descendants except `/wh/stream-auth` and its
descendants. The most specific declaration decides: a deeper capturing
declaration, such as `/wh/stream-auth/debug`, captures again with its own body mode.
Capture is skipped if the most specific declaration for either the decoded
request path or its cleaned form is an exclusion.
Exclusion happens in the kernel before any capture body preread. It creates no
snapshot, reserves no capture capacity, increments no `dropped_before` count
and emits no capture log. The handler receives the original body as usual.

Mount the viewer inside an existing guarded group with the store from
`services.WebhookCaptures()`. The access rule is a required argument; in an
admin portal use the developer read scope and the developer type permission so
a wildcard grant cannot read captured payloads. The routes send
`Cache-Control: no-store`.

`Actor` is the application's authenticated actor type with an integer `ID`. The viewer needs a developer permission and the application's guard binding (`foundryhttp.BindGuard`):

<!-- compiled-source: tests/fixtures/consumer/teamworkflow/capture.go#webhook-capture-permission -->
```go
// ReadCaptures is the application's developer gate: only the developer actor may
// read captured webhook payloads.
var ReadCaptures = auth.DefinePermission("workflow.captures.read", func(_ context.Context, actor Actor) (bool, error) {
	return actor.ID == 1, nil
})
```

Mount the viewer routes behind that permission:

<!-- compiled-source: tests/fixtures/consumer/teamworkflow/capture.go#webhook-capture-routes -->
```go
func CaptureRoutes(captures *capture.Store, binding foundryhttp.GuardBinding[Actor]) ([]foundryhttp.RouteRegistration, error) {
	return capture.Routes(foundryhttp.DefineScope("/developer", "developer"), captures, binding, foundryhttp.AllOf(foundryhttp.Permissions(ReadCaptures)))
}
```

The group's IDs become `<group>.webhook-captures.list` and `.show`. The list
takes `from` (required), `until`, `method`, `path_prefix`, `status` and `mode`,
spans at most 30 days (without `until` it ends at the request time) and pages
newest first with 30 items by default and 100 at most. Show takes the request ID
from `X-Request-ID`. Both are generated client operations, such as
`developerWebhookCapturesList`.

The root prefix, duplicate prefixes, more than 32 declarations, capture without
HTTP and an authenticated, upload-admission or plain WebSocket route under a
declared prefix fail `Build`. Exclusions do not relax the route restriction.
Each exclusion requires a strictly shorter capturing prefix that contains it at
a path segment boundary. Combining `FullCaptureBody()` with
`ExcludeFromCapture()`, or declaring only exclusions, also fails validation. At
least one declaration must capture; exclusions count toward the 32-declaration
limit.

### Settings

Runtime settings live under `features.webhook_capture` and only reduce what the
declaration allows.

| Key | Default | Meaning |
| --- | --- | --- |
| `enabled` | `true` | `false` stops capturing; the viewer and retention keep working |
| `database`, `schema` | default connection, its schema or `public` | where the table lives |
| `config.force_redacted` | `false` | store every prefix redacted |
| `config.mask_names` | `[]` | extra credential names under every prefix, exact and case-insensitive (at most 64, each 1 to 128 bytes, no control characters) |
| `config.body_bytes` | 2 MiB (1 KiB to 8 MiB) | body read before the handler; larger bodies are omitted |
| `config.value_bytes` | 4 KiB (64 B to 1 MiB) | longer query values in every mode, and longer string and field values in redacted bodies, read `[omitted N bytes]` |
| `config.rate`, `config.burst` | 50, 50 (1 to 10,000) | captures admitted per second per process |
| `config.queue_rows` | 256 (1 to 256) | captures being read, queued or written |
| `config.retained_bytes` | 64 MiB (up to 1 GiB) | memory those captures may hold |
| `config.retention` | 30 days (1 hour to 365 days) | age after which rows are deleted and hidden |
| `config.max_rows` | 100,000 (1,000 to 10,000,000) | newest rows kept |

Apply the framework migrations `foundry.webhook_capture/000001_create_webhook_captures`
and `foundry.webhook_capture/000002_add_response_headers` with the ordinary
migration command before relying on capture. Rolling the framework back keeps
the table. Register `application.WebhookCaptureCommand()` in the CLI registry to
get `webhook-captures prune`. It only counts unless `--apply` is given, which
deletes rows past the configured retention and row cap (`--before <time>` selects
rows older than that time instead).

### Privacy

Redacted mode is the default. It masks credential-named JSON, form and
multipart fields, replaces long values with their size, keeps multipart file
names, media types and sizes but never file bytes, and stores only JSON,
URL-encoded and multipart bodies. Malformed, compressed or other bodies are
omitted with a reason, never stored raw. Credential request headers such as
`Authorization` and `Cookie` and credential query values are masked in every
mode; signature headers such as `Stripe-Signature` stay visible. Request
headers, query values and body fields use the credential-name rule shared with
[outbound capture](http-client.md#recipe-outbound-capture): the audit
sensitive-name rule plus the word `auth`, `key` alone or as a final word set off
by `-`, `_` or `.` (but not `Idempotency-Key`), a few joined `...key` names and,
in query strings, the `ticket` parameter and names with the word `signature` or
`sig`. The same query rule masks values in
the query or fragment of a URL-valued request header (`Location`,
`Content-Location`, `Referer`, `Link`, `Refresh`); paths are never masked.
Multipart value parts without a form name are masked. `config.mask_names` adds
vendor credential names, such as `query` or `user`, under every webhook prefix.
Matching is exact and case-insensitive: `query` masks `Query`, but not
`query_id`. These names mask request headers, query values, including those in
URL-valued request headers, and redacted JSON, form and multipart fields.
Full-mode bodies stay exact, while request headers and query values stay masked.

`http.FullCaptureBody()` stores complete bodies within the limit exactly as
received, which is what a signature check needs. Those bodies can hold card
data, personal data and secrets. Declare full mode only on a narrow sandbox
prefix, keep the viewer behind the developer type gate and use
`config.force_redacted` to turn it off in production without a deploy. A
body over the limit is omitted, never stored in part.

The response head is the first 4 KiB the server accepted for writing. Response
headers are the header map the application had set when the response was
committed (first write or final status), within the same 16 KiB, 128-name
bound as request headers. Neither is redacted: `Set-Cookie` and any token a
handler returns are stored as sent. Headers net/http adds afterwards, such as
`Date`, `Content-Length` and a sniffed `Content-Type`, are not included.
Neither proves the gateway received the response.

### Loss and timing

Capture is best effort so a gateway never waits on the database. Admission
refusals, a full queue, failed writes (after two retries), a missing table and
shutdown leftovers are counted. The next stored row carries the count in
`dropped_before`, and the process logs `webhook captures were not stored` at
most once a minute with counts by reason. A crash loses queued captures.

The kernel reads up to `config.body_bytes` before routing, so a `100-continue`
client receives `Continue` before route checks, a slow upload spends the
server read timeout before the handler runs, and the handler still receives
every byte. See [request lifecycle](http-requests.md#webhook-capture-in-the-request-lifecycle).

### Storage sizing

Each row holds at most `config.body_bytes` of body plus about 56 KiB of
request and response headers, query and response head. Budget `max_rows` times that for the worst
case: 100,000 rows of 2 MiB bodies is about 200 GiB, while typical JSON
webhooks of a few KiB need well under 1 GiB. Every replica admits its own
`config.rate`. Retention runs beside the HTTP kernel every 10 minutes, and
every minute while it is behind, in 1,000-row batches under a lock that keeps
replicas from duplicating work.

## Sending webhooks

The blocks in this section continue one scope: an `Inputs:` line names only what no earlier block in the section has introduced.

`webhook/outbound` sends signed webhooks to registered endpoints through typed
jobs and the transactional outbox, and keeps a delivery log.

<!-- compiled-source: tests/fixtures/consumer/security/outbound_recipe.go#invoice-event -->
```go
// InvoicePaidPayload contains the merchant's public invoice reference.
//
//foundry:dto
type InvoicePaidPayload struct {
	Invoice string `json:"invoice"`
}

// InvoicePaid binds the public event name to its generated payload contract.
var InvoicePaid = outbound.DefineEvent("invoice.paid", InvoicePaidPayloadJSON())
var deliverWebhooks = outbound.DefineDeliveryJob("webhooks.deliver", jobs.DefaultPolicy("webhooks"))
```

Inputs: `db *database.DB`, `keyring *encryption.Keyring`, `restrictedClient *httpclient.Client`.

Build the service. The code that builds it owns it: call `service.Close(ctx)` on shutdown after the workers that use it have stopped (`outbound.Module` does this in foundation assembly).

<!-- compiled-source: tests/fixtures/consumer/security/outbound_recipe.go#webhooks-service -->
```go
return outbound.New(outbound.Dependencies{DB: db, Keys: keyring, Client: restrictedClient, Clock: clock.System{}}, outbound.DefaultConfig())
```

Inputs: `service *outbound.Service`.

Declare the delivery job once and register the declaration with the job registry:

<!-- compiled-source: tests/fixtures/consumer/security/outbound_recipe.go#webhooks-declare -->
```go
return deliverWebhooks.Declare(service)
```

Register the failure sink with every worker that runs the job:

<!-- compiled-source: tests/fixtures/consumer/security/outbound_recipe.go#webhooks-sink -->
```go
return deliverWebhooks.FailureSink(service)
```

Inputs: `producer *jobs.Outbox`.

Bind the job to the transactional outbox. `producer` is the job outbox the application already uses.

<!-- compiled-source: tests/fixtures/consumer/security/outbound_recipe.go#webhooks-queue -->
```go
return deliverWebhooks.ToOutbox(service, producer)
```

Inputs: `ctx context.Context`, `customerURL string`.

Register a customer endpoint. The signing secret is returned once.

<!-- compiled-source: tests/fixtures/consumer/security/outbound_recipe.go#webhooks-endpoint -->
```go
return service.CreateEndpoint(ctx, outbound.EndpointOptions{URL: customerURL, Events: []outbound.EventType{"invoice.paid"}})
```

Inputs: `tx *database.Tx`, `queue outbound.Queue`, `endpoint outbound.EndpointID`, `payload InvoicePaidPayload`.

Call one dispatch form inside the business transaction, according to its audience. `Send` targets one endpoint.

<!-- compiled-source: tests/fixtures/consumer/security/outbound_recipe.go#webhooks-send -->
```go
return outbound.Send(ctx, tx, queue, endpoint, InvoicePaid, payload)
```

`Publish` fans the event out to every active subscribed endpoint.

<!-- compiled-source: tests/fixtures/consumer/security/outbound_recipe.go#webhooks-publish -->
```go
return outbound.Publish(ctx, tx, queue, InvoicePaid, payload)
```

<a id="recipe-webhook-sending"></a>
### Send webhooks from a configured application

`application.New` needs three registrations: the module that owns the service, the
delivery job with `service.Deliver` as its handler, and the failure sink, which has no
call of its own on the builder. Add the migrations to them. `connection` is the name of
the worker's job connection, also when that is the default one, `config` is
`outbound.DefaultConfig()` with your schema, and `webhooks` is an HTTP client whose
destination policy is restricted:

<!-- compiled-source: tests/fixtures/consumer/security/outbound_recipe.go#webhooks-application -->
```go
// WebhooksKey resolves the service in the application's constructors.
var WebhooksKey = foundation.NewKey[*outbound.Service]("billing.webhooks")

func ConfigureWebhooks(builder *application.Builder, connection jobs.ConnectionName, config outbound.Config) *application.Builder {
	service := outbound.Module("billing.webhooks", WebhooksKey, []foundation.ProviderID{application.Provider}, func(resolver foundation.Resolver) (*outbound.Service, error) {
		services, err := application.FromResolver(resolver)
		if err != nil {
			return nil, err
		}
		db, err := services.Database()
		if err != nil {
			return nil, err
		}
		keyring, err := services.Encryption()
		if err != nil {
			return nil, err
		}
		restrictedClient, err := services.HTTPClients.Client("webhooks")
		if err != nil {
			return nil, err
		}
		return outbound.New(outbound.Dependencies{DB: db, Keys: keyring, Client: restrictedClient, Clock: clock.System{}}, config)
	})
	failures := foundation.Module{Name: "billing.webhook-failures", OnRegister: func(r *foundation.Registrar) error {
		return jobs.RegisterFailureSink(r, infrastructure.JobDispatcherKey(connection), "billing.webhooks", func(resolver foundation.Resolver) (jobs.FailureSink, error) {
			service, err := foundation.Resolve(resolver, WebhooksKey)
			if err != nil {
				return nil, err
			}
			return deliverWebhooks.FailureSink(service)
		})
	}}
	deliver := application.Job(deliverWebhooks.Definition(), func(services application.Services) (jobs.Handler[outbound.DeliveryRequest], error) {
		service, err := application.Resolve(services, WebhooksKey)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, request outbound.DeliveryRequest) error {
			return service.Deliver(ctx, request.Delivery)
		}, nil
	})
	return builder.Register(service, failures).Jobs(deliver.On(connection)).
		Migrations(infrastructure.MigrationTarget{Schema: config.Schema, Definitions: outbound.Migrations()})
}
```

The worker must consume the queue of the job's policy, here `webhooks`. The deliveries
need `features.outbox` with an entry for that connection: `services.JobOutbox(connection)`
is the `producer` of `ToOutbox` above, and `application.Resolve(services, WebhooksKey)`
gives the service to the code that sends.

### Endpoints, delivery and retention

Apply `outbound.Migrations()` in the same schema as the job outbox and name it in
`Config.Schema` (`public` by default);
`outbound.Module` owns the service in foundation assembly and drains it on
shutdown after workers stop. Events are
typed by their generated JSON contract; the body is the Standard Webhooks
envelope `{"type":…,"timestamp":…,"data":…}` encoded once, bounded by
`MaxPayloadBytes` (256 KiB by default, at most 1 MiB), and stored with the
delivery so every attempt and replay sends identical bytes.

**Endpoint registry.** Endpoints (at most `MaxEndpoints`) store a URL, the
event types `Publish` fans out to, and an active flag. Concurrent registrations
in the same schema wait for the current registration transaction to finish.
The service requires an `httpclient.Client` with a restricted destination policy
(`RestrictsDestinations`); each URL is checked against that policy when it is
registered and again for every send, so customer URLs cannot reach internal
services. `Send` targets one active endpoint; `Publish` targets every active
subscribed endpoint, each with its own delivery. Both only write the delivery
log and enqueue the job in the caller's transaction: a rollback sends nothing.

**Signing and secrets.** `CreateEndpoint` returns the first secret (`whsec_` +
base64 of 32 random bytes) once; only its encryption envelope is stored, bound
to the endpoint and secret record with the application's `encryption.Keyring`.
Each attempt sends `webhook-id` (`msg_` + the delivery ID, stable across retries
and replays), `webhook-timestamp` and `webhook-signature` with one
`v1,<base64 HMAC-SHA256>` of `id.timestamp.body` per signing secret, verifiable
by `webhook.Standard` above. `RotateSecret(ctx, endpoint)` adds a new current
secret; previous secrets keep signing alongside it for `Config.SecretGrace` (24
hours by default). `RotateSecretWithGrace(ctx, endpoint, grace)` takes an
explicit overlap (at most `MaxSecretGrace`, 7 days), and zero revokes previous
secrets at once. At most `MaxSigningSecrets` (4) sign at a time: a rotation with
a nonzero overlap beyond that is a conflict. With an error, `CreateEndpoint`
returns the endpoint ID and secret, and `RotateSecret` and
`RotateSecretWithGrace` return the new secret, only when the error confirms the
commit.

**Delivery and retries.** The job sends one attempt with no client retries and
records it. A 2xx status succeeds even when the receiver sends a large body.
The client drains up to 16 KiB. Receiver response bodies are never stored, even
with outbound capture enabled. Capture can still record the status and headers
under its configured policy.
Transport failures, timeouts, 408, 429, 5xx and failures before sending
(`store_failed`, `signing_unavailable`) are retried with the job policy's
backoff; each attempt is logged and the delivery stays `pending`. Other
statuses, a denied destination, a request the client refuses as invalid and an
inactive endpoint fail without retry. The
job runtime alone decides when retries end (attempts, retry deadline, exception
limit, timeouts): register `job.FailureSink(service)` with every worker that runs
the job (`jobs.WithFailureSink` or `jobs.RegisterFailureSink`) so terminal
failures are recorded as `failed`, keeping the last attempt's category.
Without the sink such deliveries stay `pending`; sinks run at most once, so an
operator can still find them with `webhooks deliveries --state pending`. A
duplicate job never resends a succeeded delivery; receivers still deduplicate by
`webhook-id`, because a retry can follow an unknown outcome.

**Delivery log, replay and retention.** `foundry_webhook_deliveries` records the
event, state (`pending`, `succeeded`, `failed`), attempts, last HTTP status and a
stable failure category (`status_retryable`, `status_rejected`,
`transport_failed`, `timeout`, `destination_denied`, `endpoint_inactive`,
`signing_unavailable`, `job_<reason>`, …) — never response bodies, error text or
secrets. It also stores each payload so retries and replays send identical
bytes; keep payloads free of secrets and prune finished rows.
`service.Deliveries` inspects the log without payloads. `queue.Replay(ctx, id)`
and `queue.ReplayFailed(ctx, endpoint, limit)` return deliveries to `pending`
with the same webhook-id and enqueue them; `ReplayFailed` skips inactive
endpoints (naming one explicitly is a conflict) and counts committed replays
only. `service.PruneDeliveries(ctx, olderThan, limit)` deletes up to `limit`
(at most `MaxPruneBatch`) succeeded or failed deliveries, with their payloads,
last updated more than `olderThan` (at least one hour) ago; pending ones are never
pruned. With an error, `ReplayFailed` and `PruneDeliveries` return 0 unless the
error confirms the commit. Run it from an ordinary scheduled task. The `webhooks` command
(`command.Declaration`) exposes `webhooks deliveries [--endpoint id] [--state
failed] [--limit 50] [--format json]`, `webhooks replay --delivery id | --failed
[--endpoint id] [--limit 100]` and `webhooks prune --older-than 720h [--limit
1000]`, which repeats batches until fewer than the limit remain.
