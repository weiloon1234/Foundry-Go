# Notifications

<a id="agent-entry"></a>
## Agent entry

- [Declare and capture notifications](#recipe-notification)
- [Bind delivery channels](#recipe-notification-channels)
- [Enqueue in a transaction](#recipe-enqueue-notification)
- [Localize email output](email.md#recipe-localized-mail-job)

## Overview

`notifications` binds a versioned input DTO to a typed recipient and channel
renderers. It owns PostgreSQL notification/inbox rows and per-channel progress.
It borrows the existing authentication provider, email mailer, WebSocket publisher
and jobs/outbox infrastructure. No separate queue or transport runtime is created.
The independent [consumer fixture](../../tests/fixtures/consumer/notifying/orders.go)
shows generated DTO contracts, model-owned keys and thin domain services.

<a id="recipe-notification"></a>
## Declarations and sending

Declare an input DTO with `//foundry:dto`, generate its JSON descriptor, then use
`notifications.Define(name, version, InputJSON())`. Reuse that same declaration for
every recipient binding. `DefineRecipient` takes an existing `auth.Provider[M,K]`,
its exact `auth.Guard[M]` declaration and a preference callback. The framework
reuses the declared key codec and current eligibility policy. Matching provider
names do not permit substituting a different lookup authority.

`notifications.Bind(definition, recipient, channels...)` retains both model and
payload types. Freeze its `Registration()` with `NewRegistry`, then construct
`notifications.New(existingDB, registry, config)`. Duplicate recipient, notification/version or
channel declarations fail explicitly. A binding supports at most 16 channels and
one database channel. Construction performs no I/O or migrations.

Run `notifications.Migrations()` explicitly using the ordinary migration runner
in `Config.Schema`. Keep notifications and the jobs outbox in the same schema.
The tables contain private payloads, email routes and rendered content; access to
the database requires the same protection as application messages.

`models.User` and `models.Order` are your application models with typed IDs. Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `database`, `database/orm`, `email`, `jobs`, `model`, `notifications`, `outbox`, `websocket`; the framework's `http` package is imported as `foundryhttp`. The declarations below are the application's own and the later blocks use them:

<!-- compiled-source: tests/fixtures/consumer/notifying/orders.go#notification-declarations -->
```go
//foundry:dto
type OrderPlaced struct {
	OrderID model.ID[models.Order] `json:"order_id"`
	Summary string                 `json:"summary"`
}

//foundry:dto
type OrderCard struct {
	OrderID model.ID[models.Order] `json:"order_id"`
	Summary string                 `json:"summary"`
}
type UserRecipient = notifications.Recipient[models.User, model.ID[models.User]]
type OrdersBinding = notifications.Binding[models.User, model.ID[models.User], OrderPlaced]
type UserNotifications struct{}
type PrivateNotifications = notifications.Realtime[UserNotifications, models.User, model.ID[models.User], OrderCard]

var Placed = notifications.Define("order.placed", 1, OrderPlacedJSON())
var Delivery = notifications.DefineDeliveryJob("notifications.deliver", jobs.DefaultPolicy("communications"))
var Database = notifications.Database("inbox", OrderCardJSON(), card)

func card(_ context.Context, _ models.User, _ notifications.DeliveryContext, input OrderPlaced) (OrderCard, error) {
	return OrderCard{input.OrderID, input.Summary}, nil
}
```

Declare the recipient from the application's authentication provider and guard:

<!-- compiled-source: tests/fixtures/consumer/notifying/orders.go#notification-recipient -->
```go
func Users(provider auth.Provider[models.User, model.ID[models.User]], guard auth.Guard[models.User]) UserRecipient {
	return notifications.DefineRecipient("users", provider, guard, func(context.Context, models.User, notifications.Name, notifications.ChannelID) (bool, error) {
		return true, nil
	})
}
```

Capture a typed reference and input once when caller retries must preserve an ID:

<!-- compiled-source: tests/fixtures/consumer/notifying/orders.go#notifications-capture -->
```go
func Capture(ctx context.Context, binding OrdersBinding, user models.User, input OrderPlaced) (notifications.PendingNotification[models.User, OrderPlaced], error) {
	return binding.Capture(ctx, orm.IdentityOf(models.Users.Table, models.Users.Key()).ReferenceOf(user), input, notifications.ID[models.User]{})
}
```

The zero ID generates a UUIDv7. An explicit ID is a transport/retry boundary, not
authorization. Reusing an ID with different input or recipient returns a
conflict. A stored notification keeps the channel selection it was captured with:
adding, removing or retiring a channel in a later deployment's binding does not
make older notifications unreadable. Their delivery rows record the captured
channels; a channel added later is not attempted for them, a retired channel's
row is left untouched, and recapturing the same ID with the same input stays
idempotent. The first stored capture also freezes provenance; later
enqueue attempts reuse it even when called from a different request context.
Provenance is metadata and never authentication evidence. Capture validates and snapshots data without loading a model
or contacting any service. It rejects live model payloads through the shared DTO
contract. Runtime pending handles are deliberately not JSON serializable.

`binding.Send` is a convenience for a new notification; repeat a captured pending
handle to retry the same notification. Inspect its report even when an error is
returned. A delivered channel is never run again by notification retries.

<a id="recipe-notification-channels"></a>
## Channel outputs and timing

`NewOrders` declares the notification with its email, realtime and database channels:

<!-- compiled-source: tests/fixtures/consumer/notifying/orders.go#notification-channels -->
```go
func NewOrders(recipient UserRecipient, mailer *email.Mailer, from email.Address, realtime PrivateNotifications, publisher websocket.PublisherSource) OrdersBinding {
	mail := notifications.Email("email", mailer, func(_ context.Context, user models.User, _ notifications.DeliveryContext, input OrderPlaced) (email.Message, error) {
		to, err := email.ParseAddress(user.Email)
		return email.NewMessage(from, "Order placed", to).Text(input.Summary), err
	})
	real := notifications.RealtimeChannel("realtime", realtime, publisher, card)
	return notifications.Bind(Placed, recipient, Database.Channel(), mail, real)
}
```

For localized email output, use the [captured-locale message recipe](email.md#recipe-localized-mail-job)
when constructing the email channel's message.

`Database(id, OutputJSON(), renderer)` returns a typed database channel. Bind its
`Channel()`, and use `Decode(ctx, definition, record)` to obtain the concrete inbox
output. The input DTO and inbox DTO may differ. Renderers receive the fresh model,
input and `DeliveryContext`, including a stable notification and delivery ID.

`Email(id, mailer, renderer)` returns an email channel. Its renderer returns the
ordinary `email.Message`. Foundry captures a bounded `email.Snapshot`, including
addresses, headers, bodies and pinned attachment references. Retrying a definite
temporary rejection reuses that exact content and provider idempotency key.
Attachments must specify storage `Version` or `IfMatch`. Files, readers and paths
never enter the durable snapshot. Snapshot size is bounded by the shared JSON
limit; notification input and prepared output each have a 768 KiB limit.

`DefineRealtime[C]` creates an owned private room and server-only event using the
recipient's exact guard and declared model key. Register its `Registration()`
with the existing WebSocket registry before constructing a hub or distributed
publisher. On a token guard, name the required scopes with
`WithAccessScopes` on the declaration, or registration fails. `RealtimeChannel`
binds that declaration to a typed renderer and publisher; the renderer cannot
choose another recipient room. `RealtimeMessage[D]` adds the stable notification
ID, name and version to the output schema without repeating the DTO's fields.
Whole-channel and foreign-room subscriptions fail.
Publication success means local admission/distributed publication attempt, not
receipt by every user device. Reuse the existing replay/TTL policies as needed.
A publication failure that provably happened before anything was published
(`websocket.NotPublished`: local admission refused, a closing hub, a channel
that is not registered on the publisher) leaves the channel `Prepared` so the
notification job retries it; a failure carrying `fault.Invalid`, such as a
message over the hub's `Payload` limits (32 KiB by default) or the channel's
replay byte bound, is `Rejected`. Any other failure, such as a distributed
publish that may have partially fanned out or written history, is `Uncertain`
and is never retried automatically; resolve it with `ResolveDelivery`. Every
message carries the stable notification ID, so clients should ignore an ID they
already handled.

`Custom(id, OutputJSON(), renderer, transport)` accepts a focused
`Transport[D].Deliver(ctx, DeliveryID, D)` implementation. Put custom routing data
inside that declared output so it is frozen too. Return `Accepted`, `Retry`,
`Reject` or `Unknown`. **Retry promises definite nonacceptance**; transport errors,
panic, Goexit or invalid outcomes are uncertain and never silently retried.

Recipient lookup, eligibility and preferences run immediately before **each
channel attempt**, including retries of prepared outputs. Missing/disabled models
become terminal `Ineligible`; a false preference becomes terminal `Skipped` for
this notification. Lookup/preference failures leave the channel retryable.
Recipient error inspection is bounded to 256 nodes and 64 unwrap levels. An
incomplete lookup error graph leaves the channel pending without rendering or
sending. Custom error methods must return; graph bounds cannot interrupt a method.
Eligibility/preferences are checked again after rendering before admission.
Renderers run only while pending and must be pure, deterministic and free of
external side effects. A renderer that returns an error or panics, or whose
output is invalid or over the size limit, makes the channel `Rejected`, which is
not retried. If the operation context has ended, the channel stays `Pending`
instead. Concurrent callers may render more than once before one snapshot wins.
Once prepared, routes/content remain frozen even if the profile changes; current
eligibility/preferences still apply. A change cannot retract a delivery already
admitted or accepted.

## Inbox ownership

`recipient.Inbox(manager)` creates an inbox accessor. `List`, `UnreadCount`,
`MarkRead`, `MarkUnread` and `Status` resolve the verified guard from the current
context and recheck current eligibility. They take no client-supplied recipient
identity. Stored predicates include recipient/guard/provider/model scope and the
canonical stored key. Equal keys belonging to other models or guards do not
collide. Parsing or retyping an ID cannot grant access.

`List(ctx, orm.PageRequest, unreadOnly)` returns bounded pages of `Record[M]`.
Decode a record through its database channel and build the application's declared
HTTP response DTO; records do not implicitly serialize their private payload.
`MarkRead`/`MarkUnread` return false for both absent and foreign IDs, and with an
error return true only when the error confirms the commit. Repeating
`MarkRead` preserves the original read instant. `MarkAllRead(ctx)` marks every
unread record of the current recipient read in bounded transactions (up to 500
rows each) until a batch finds no unread records. It returns the number of rows
it changed. On an error the count covers the batches whose commit the error
confirms: a batch that committed and then failed to release its connection or
run an after-commit callback is counted; a rolled-back batch, an unknown commit
outcome, or an error that cannot be inspected completely is not. The count is
never higher than the rows changed, and calling again is safe. Records marked
read by another call keep their first read instant.
`Delete(ctx, id)` removes one of the current recipient's records (false for
absent or foreign IDs; with an error it returns true only when the error confirms
the commit); the notification and its delivery states are kept, so a
retry never recreates it. Pagination count and rows use
separate read-committed queries, so concurrent changes may affect their snapshots.

## On-demand routes and bulk notification

`notifications.BindOnDemand(definition, channels...)` binds a notification to
on-demand routes instead of a recipient model. A `notifications.Route` holds an
email address and/or an opaque address for custom channels (for example a phone
number); channel renderers receive the route as their model (for example
`Email` addressing `route.Email`). Capture or send with `route.Reference()`.
Routes are stored as the notification's identity (private data) and have no
inbox, preferences or eligibility check; database and realtime channels are
rejected.
Storage, retries, delivery jobs and operator resolution work as for recipients.

`binding.EnqueueMany(ctx, manager, job, producer, recipients, input, batch)`
notifies up to 10,000 recipients with the same input: each recipient gets its
own notification and delivery job, and each batch (default 100, at most 500)
is stored together with its delivery-job outbox rows in one transaction of its
own. Every recipient is captured before the first batch is stored. On a
failed batch, `BulkResult` lists every ID in recipient order: `Stored`
(committed batches), `Unconfirmed` (the failed batch, whose commit outcome may
be unknown) and `NotAttempted` (later recipients). Reconcile the unconfirmed
IDs, or supply the IDs yourself with
`binding.EnqueueManyWithIDs(ctx, manager, job, producer, recipients, ids, input, batch)`
(one per recipient) and rerun it with the same IDs and input: each
notification is stored at most once, and its delivery job ID is derived from it.

`Manager.PruneInbox(ctx, cutoff, readOnly, limit)` deletes up to `limit` (at
most 10,000; 0 means 1,000) inbox records created before `cutoff` across
recipients, oldest first, optionally only read ones. Stop on an error; otherwise
repeat until fewer than `limit` are deleted. With an error the count is 0 unless
the error confirms the commit (the delete committed and a later release or
callback failed).
Notifications and delivery states are kept, so retries never recreate a pruned
record. Migration `000002_add_inbox_prune_index` adds the supporting
`(created_at, id)` index with `CREATE INDEX IF NOT EXISTS`, so a large inbox can
be indexed `CONCURRENTLY` beforehand under the same name,
`foundry_notification_inbox_created`. Configured applications can run it on a
schedule through the [housekeeping schedule](production-operations.md#housekeeping-schedule) (read records older than 90 days by default).

<a id="recipe-enqueue-notification"></a>
## Queued and transactional delivery

`DefineDeliveryJob(name, jobs.Policy)` declares the existing worker handler.
Register `job.Declare(manager)` in the normal jobs registry and prepare an ordinary
`jobs.Outbox`. Capture the notification outside retrying business transactions,
then enqueue it inside the business transaction:

<!-- compiled-source: tests/fixtures/consumer/notifying/orders.go#enqueue-notification -->
```go
func Enqueue(ctx context.Context, tx *database.Tx, manager *notifications.Manager, producer *jobs.Outbox, pending notifications.PendingNotification[models.User, OrderPlaced]) (outbox.ID[notifications.DeliveryRequest], error) {
	return pending.Enqueue(ctx, tx, manager, Delivery, producer)
}
```

Notification rows and the ordinary outbox message share a savepoint in that exact
borrowed database pool. Any enqueue error rolls back both, even if application
code ignores the error and commits its outer transaction. Schema changes are
restored before control returns. The outer commit decides durability; rollback
cannot leak a queue message. Publication and queue deduplication retain the
ordinary jobs/outbox guarantees. The job payload contains only a stable
notification ID; fresh workers restore input and per-channel state from storage.

One job attempts all available channels. Only retryable channels cause another
attempt; completed/terminal channels are skipped. A terminal failure alongside a
retryable channel does not prevent that remaining channel from being attempted.
When every remaining outcome is terminal, the job stops retrying. Notification
state records deletion/preference decisions even when no inbox row was created.

## Persistent outcomes and ownership

| State | Meaning and retry behavior |
| --- | --- |
| `Pending` | Input captured; current recipient checks/rendering can run. |
| `Prepared` | Output frozen; a definite nonacceptance may retry it. |
| `Running` | An external call was durably claimed. It may still be active or its process may have been lost. No automatic reclaim/resend. |
| `Delivered` | Database transaction committed, transport reported acceptance or an operator confirmed it. |
| `Skipped` | Current preferences disabled this channel. Terminal. |
| `Ineligible` | Recipient was missing or ineligible at delivery. Terminal. |
| `Rejected` | Renderer failure, invalid rendered output, definite permanent transport rejection or an operator decision. Terminal. |
| `Uncertain` | External acceptance cannot be established. Terminal. |

Database delivery creates one inbox row and records delivery in the same locked
transaction. External channels claim before I/O and persist outcomes afterward.
No database transaction holds locks while user renderers/transports run. A crash
after claiming or a failed completion write leaves `Running`, preserving evidence
instead of risking an automatic duplicate. Operators must investigate these rows
and uncertain outcomes against the provider before deciding on a new send; this
API does not claim exactly-once external delivery or automatically repair unknown
results. Finite provider idempotency retention does not change that policy.

`Manager.Deliveries(ctx, state, limit, after)` lists up to 100 deliveries in a
state, oldest update first, as safe metadata (delivery ID, notification ID,
channel, kind, state, attempts, update time; never payload, route or rendered
content). Continue with the last returned ID as `after`; when that delivery was
since resolved or otherwise left the state, the call returns
`notifications.ErrDeliveryAnchorMoved` (a `Conflict`) rather than silently
restarting, so restart the listing from a zero `after`. `Manager.ResolveDelivery(ctx, id, expected, resolution)` records an
operator decision for a `Running` or `Uncertain` delivery only while it is still
in the observed state: `ResolveDelivered` (confirmed acceptance),
`ResolveRejected` (confirmed non-acceptance, no resend) or `ResolveResend`
(returns the frozen output to `Prepared`). It also invalidates the running claim,
so a process that was still active cannot overwrite the decision. Resolve
`Running` only after confirming its process is gone; resending risks a duplicate
if the provider did accept. `Manager.Deliver(ctx, notificationID)` then attempts
every retryable channel now, as the delivery job does. Operator tooling that
receives a delivery ID as text (the command's `--id` and `--after` flags do)
restores it with `notifications.ParseDeliveryID`, which validates the text but
grants no authority: authorize the caller separately. Register
`notifications/command.Declaration` in the application's CLI registry:

```sh
./service notifications deliveries --state uncertain --limit 20
./service notifications resolve --id DELIVERY_ID --expect uncertain --as resend
./service notifications deliver --notification NOTIFICATION_ID
```

Manager admission and contexts are bounded: beyond `MaxActive` (default 128)
an operation waits briefly for a slot and then fails with `fault.Overloaded`; a
nested operation from an active one never waits. Callbacks own their actual lifetime;
panic/Goexit are contained, but an uncooperative callback is not abandoned.
Completion/status persistence has a separate five-second cleanup bound after an
operation deadline. `Close` cancels admission/work; its context bounds the caller's
wait while `Done` remains open until actual completion. A callback cannot wait for
its own manager to close. `Module` integrates this ownership with foundation;
declare every borrowed dependency in `Requires` so shutdown drains in order.
Default formatting omits captured payloads, stored route identities and rendered
content. A `notifications.Route` value itself is not redacted: printing or logging
it shows `Address`, and a JSON log handler also shows the email address.

Provider verification status is in [email](email.md).
