# Email

<a id="agent-entry"></a>
## Agent entry

- [Resolve a configured mailer](#recipe-configured-mailer)
- [Render and send typed mail](#recipe-mail-template)
- [Attach files](#recipe-mail-attachments)
- [Send mail in a captured locale](#recipe-localized-mail-job)

## Overview

Provider adapters are verified against local protocol and HTTP fixtures only; no real-account sends are part of the gate.

`email` owns validated addresses, immutable message builders, typed templates, bounded attachment resolution and MIME. A `Mailer` borrows a transport and the existing storage registry. Use the ordinary [jobs](jobs.md) API for queued data and transactional publication; there is no separate email queue.

<a id="recipe-configured-mailer"></a>
## Consumer configuration and provider selection

Configure mailers under `application.Settings.Services.Mail`; `application.New`
constructs and drains their transports. Each entry starts with
`infrastructure.DefaultMailerSettings()` and needs a sender. The default aliases
one named mailer. Empty mailers disable email, and unknown explicit names fail.

```toml
[services.mail]
default = "transactional"

[services.mail.mailers.transactional]
driver = "cloudflare"
[services.mail.mailers.transactional.config]
from = "Example <hello@example.com>"
[services.mail.mailers.transactional.api]
account_id = "0123456789abcdef0123456789abcdef"
```

Supply the token using `APP__SERVICES__MAIL__MAILERS__TRANSACTIONAL__API__TOKEN`
or its `_FILE` form. Load with `config.Inputs[application.Settings]{Prefix:
"APP", Environment: os.LookupEnv, Environ: os.Environ}` so per-entry environment
overrides merge with file configuration. See [named services](named-services.md#typed-configuration-tables).
The [executable configuration](../../tests/fixtures/consumer/mailing/testdata/mailers.toml)
adds a Resend backup and a failover mailer; its
[consumer test](../../tests/fixtures/consumer/mailing/configured_test.go) loads
the file, injects secrets and sends through `application.New`.

| `driver` / typed Go constant | Entry settings in addition to `config.from` |
| --- | --- |
| `smtp` / `infrastructure.SMTPMail` | `smtp.address`, optional `smtp.security` (a number: `1` STARTTLS, the default, `2` TLS, `3` loopback plaintext), `smtp.username` and secret `smtp.password` |
| `resend` / `infrastructure.ResendMail` | Secret `api.token` |
| `cloudflare` / `infrastructure.CloudflareMail` | `api.account_id` and secret `api.token` |
| `postmark` / `infrastructure.PostmarkMail` | Secret `api.token`, optional `api.message_stream` |
| `mailgun` / `infrastructure.MailgunMail` | `api.domain` and secret `api.token`; optional EU `api.endpoint` |
| `ses` / `infrastructure.SESMail` | `api.region`, `api.credentials` naming a configured credential source (empty selects `default`), optional `api.configuration_set` |

An entry that sets no `driver` uses `log` (`infrastructure.LogMail`), which
reports acceptance and delivers nothing. The other built-in drivers are
`preview`, `memory` (`memory_capacity`, default 128), `failover` and
`roundrobin`; see [Transports](#transports).

For typed Go configuration use `infrastructure.Mailers` keyed by
`email.MailerName`, `MailerSettings.Driver` and the provider's fields under
`SMTP` or `API`. `MailerSettingsConfigKeys()` provides generated typed overrides,
including `API.AccountID` and `API.Token`. Driver-specific settings affect
transport only; messages, templates and attachment APIs stay the same.

Resolve a named mailer from the started application's resources:

<!-- compiled-source: tests/fixtures/consumer/mailing/mailers.go#configured-mailer -->
```go
func ResolveMailer(app *application.App, name email.MailerName) (*email.Mailer, error) {
	return app.Resources().Mailers.Mailer(name)
}
```

Resolve the mailer once in a domain constructor and retain that concrete handle.
Consumers may also register their own transport with `application.WithMailDriver`
under a distinct `infrastructure.MailDriver`; built-in names cannot be overridden.

<a id="recipe-mail-template"></a>
## Typed messages and templates

`Welcome` and `Article` are the application's own types. `Welcome` is the job payload and `Sender` the service that renders it; `email.Template[Welcome]` renders the typed template. Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `database`, `email`, `i18n`, `jobs`; the framework's `http` package is imported as `foundryhttp`.

<!-- compiled-source: tests/fixtures/consumer/mailing/welcome.go#mail-types -->
```go
type Welcome struct {
	Recipient email.Address      `json:"recipient"`
	Name      string             `json:"name"`
	Documents []email.Attachment `json:"documents,omitempty"`
}

type Sender struct {
	mailer   *email.Mailer
	from     email.Address
	template email.Template[Welcome]
}
```

Construct the sender once with its mailer and a validated sender address:

<!-- compiled-source: tests/fixtures/consumer/mailing/welcome.go#mail-template -->
```go
func NewSender(mailer *email.Mailer, from email.Address) (*Sender, error) {
	if from.Validate() != nil {
		return nil, email.Construction
	}
	template, err := email.NewTemplate[Welcome](email.TemplateSource{Subject: "Welcome {{.Name}}", Text: "Hello {{.Name}}", HTML: "<p>Hello {{.Name}}</p>", MaxBytes: 16 << 10})
	if err != nil {
		return nil, err
	}
	return &Sender{mailer: mailer, from: from, template: template}, nil
}
```

`Build` renders the template and returns the message without sending it:

<!-- compiled-source: tests/fixtures/consumer/mailing/welcome.go#send-templated-mail -->
```go
func (s *Sender) Build(ctx context.Context, input Welcome) (email.Message, error) {
	body, err := s.template.Render(ctx, input)
	if err != nil {
		return email.Message{}, err
	}
	return body.Message(s.from, input.Recipient).Attach(input.Documents...), nil
}
```

`Send` builds the message and sends it:

<!-- compiled-source: tests/fixtures/consumer/mailing/welcome.go#send-mail -->
```go
func (s *Sender) Send(ctx context.Context, input Welcome) (email.Result, error) {
	message, err := s.Build(ctx, input)
	if err != nil {
		return email.Result{}, err
	}
	return s.mailer.Send(ctx, message, email.SendOptions{})
}
```

`TemplateSource.Layout` (`email.Layout{Text, HTML}`) wraps the message bodies with a shared trusted layout: the layout renders the body where it calls `{{template "content" .}}`, receives the same typed data, and applies only to parts the message defines; the subject is never wrapped. `email.NewLocalizedTemplate[T](localeSet, map[i18n.LocaleID]TemplateSource)` holds one template per locale (the set's default is required) and `Render(ctx, locale, data)` selects along the set's fallback chain (`pt-BR`, then `pt`, then the default). The returned `Body.Locale` records the locale used, and `Body.Message` carries it to `Message.Locale`. MIME transports send a message's locale as `Content-Language`; it is kept in rendered snapshots.

`email.NewDataAttachment(filename, mediaType, bytes)` (optionally `WithContentID` for inline `cid:` use) and `Message.AttachData` attach in-memory content such as a generated invoice. Each is bounded by `MaxDataAttachmentBytes` (10 MiB) and the mailer's `MaxAttachmentBytes`/`MaxMessageBytes`, and counts toward the 32-attachment limit. The bytes are copied. A job can create a data attachment while rendering its message. `CaptureMessage` rejects data attachments, so durable rendered snapshots use stored references.

`NewTemplate[T]` requires a named struct. `NewDynamicTemplate` explicitly accepts `map[string]any`; it is an escape hatch, not the normal contract. Template source is trusted application code. HTML data is escaped by `html/template`; do not inject untrusted template source or convert untrusted strings to `template.HTML`. Missing keys, evaluation failures, subject injection and output limits fail before submission. Subject/text use text templates. Rendering waits for custom methods to actually exit, including methods that ignore context. `MaxBytes` bounds the combined rendered output, not each field independently.

Every template constructor makes the program about a third larger. Go's template
packages call methods by name, so the linker then keeps every exported method of
every type. An application that sends only short messages can build them in Go and
escape each inserted value:
`mailer.Message(subject, recipient).Text(text).HTML("<p>" + html.EscapeString(text) + "</p>")`.

`ParseAddress` handles one mailbox and an optional display name. Mailboxes use ASCII local/domain parts; Unicode display names are encoded for MIME. SMTPUTF8 and implicit IDN conversion are outside this API. Zero addresses, CR/LF/control characters and address lists are rejected. The bounded validator intentionally accepts a narrower mailbox subset than every RFC edge case. JSON serialization of an address deliberately reveals its value for a declared job DTO; ordinary formatting and structured logging redact it. `Address.JSONContract`
provides the shared string wire metadata for generated DTOs and contract export,
as shown by the consumer `RecipientRequest`; runtime parsing stays in email.

`NewMessage(from, subject, to...)` has immutable `Text`, `HTML`, `Cc`, `Bcc`, `ReplyTo`, `Header` and `Attach` builders. Collections returned by accessors are copies. Custom headers cannot replace delivery/MIME/authentication headers. Limits are 50 combined recipients, 32 attachments, 32 custom headers and a 2,000-byte subject. BCC is included in the SMTP/SES envelope and provider API envelope, and excluded from MIME headers. MIME supports text/HTML alternatives, related inline parts and ordinary mixed attachments, with encoded subject/filenames and bounded physical lines. Runtime messages reject JSON serialization; queue their declared source DTO instead.

<a id="recipe-mail-attachments"></a>
## Storage attachments and limits

Consumers do not convert uploads or model attachments into provider-specific
blobs. These helpers feed the same attachment preparation used by every adapter.

Keep the base message immutable on a reused service. Each invocation returns a
request-local message containing that invocation's upload; send that returned
message without assigning it back to the service. Do not retain request upload
handles on the service. `base` is the application's immutable base message and
`foundryhttp.UploadedFile` is the framework's request upload:

<!-- compiled-source: tests/fixtures/consumer/mailing/upload_mail.go#attach-request-upload -->
```go
type UploadMailService struct {
	base email.Message
}

func (s *UploadMailService) Build(ctx context.Context, upload foundryhttp.UploadedFile) (email.Message, error) {
	message, err := s.base.AttachUpload(ctx, upload)
	if err != nil {
		return email.Message{}, err
	}
	return message, nil
}
```

Attach loaded model slots with `AttachStored`. `Article` is the application's model with its `Logo` and `Galleries` slots loaded:

<!-- compiled-source: tests/fixtures/consumer/articles/email_references.go#attach-stored-files -->
```go
func ArticleImagesMessage(from, to email.Address, article Article) (email.Message, error) {
	message, err := email.NewMessage(from, "Article images", to).Text("Attached").AttachStored(article.Logo)
	if err != nil {
		return email.Message{}, err
	}
	for _, file := range article.Galleries.All() {
		message, err = message.AttachStored(file)
		if err != nil {
			return email.Message{}, err
		}
	}
	return message, nil
}
```

A queued payload carries pinned references instead of attachments:

<!-- compiled-source: tests/fixtures/consumer/articles/email_references.go#durable-email-references -->
```go
func EmailReferences(article Article) ([]email.Attachment, error) {
	logo, err := article.Logo.EmailAttachment()
	if err != nil {
		return nil, err
	}
	gallery, loaded := article.Galleries.Get()
	if !loaded {
		return nil, errors.New("article gallery was not loaded")
	}
	files := []email.Attachment{logo}
	for _, file := range gallery {
		reference, err := file.EmailAttachment()
		if err != nil {
			return nil, err
		}
		files = append(files, reference)
	}
	return files, nil
}
```

`AttachUpload` opens, reads up to `MaxDataAttachmentBytes` (10 MiB), and closes
the upload reader before returning. It snapshots the bytes, so subsequent HTTP
request cleanup does not invalidate the returned message. It uses the shared
byte-based media detector; browser content type is only a compatible text hint.
It does not create an attachment record or storage object. Cancellation, invalid
metadata, empty/oversized content, read/close failures and extension panic/Goexit
produce a safe error with no partial message. Custom sources must honor context;
the helper waits until they actually exit. Mailer size limits still apply at Send.

`AttachStored` accepts `attachments.File[M]`, `attachments.Attachment[M, K]` or a
loaded `attachments.One[M]`. It captures metadata and an immutable version (or
conditional ETag), without reading bytes. An empty/unloaded slot fails instead
of silently omitting the file. The mailer needs the same storage disk registered;
configured application mailers receive it automatically. Authorize the record
before attaching it. See the [browser upload](../../tests/fixtures/consumer/mailing/upload_mail.go)
and [stored model](../../tests/fixtures/consumer/articles/email_references.go)
consumer sources.

For queued DTOs, `file.EmailAttachment()` (also available on a single-file slot)
returns a pinned `email.Attachment` to put in a concrete payload. Runtime upload
bytes cannot be queued or snapshotted: persist them through the existing storage
or attachment system first. Retain that object until delivery/reconciliation is
finished; a reference does not prevent deletion. Deleted or changed content fails
preparation before any provider submission.

An `email.Attachment` contains a typed disk ID, `storage.ObjectKey`, filename, media type, optional content ID and optional immutable version or conditional ETag. It contains no OS path, URL downloader or open reader. Use a [local storage disk](storage.md) for local files. An inline reference needs a nonempty HTML body and a unique content ID; reference it with `cid:your-id` in trusted markup.

Mailer resolves each reference through the borrowed registry, bounds reads even when metadata lies, and closes readers before transport submission or on failure. Defaults allow 64 active sends, 5 MiB per attachment, 10 MiB total encoded MIME and a 30-second operation timeout. The hard configurable MIME ceiling is 32 MiB. Encoding overhead counts against the total, so an attachment near the raw-byte ceiling can still exceed the MIME budget. Active operations retain their slot until all callbacks really return. A send beyond `MaxActive` waits briefly (bounded by its context, the operation timeout and the shared five-second admission wait) and then fails as `Transient` joined with `fault.Overloaded`, so queued email retries and HTTP callers receive a retryable 503; a nested send from an active send never waits. Memory retained by application inputs, adapter encoding and optional recorders is additional to the encoded-MIME budget; this is not a process RSS limit.

Queue handlers require every stored attachment reference to pin `Version` or `IfMatch`. An ETag pins current content but does not promise historical reads; replacement then fails instead of silently mailing new bytes. Store durable attachment objects before enqueueing and retain them for the queue's retry/inspection lifetime.

## Transports

Every transport has a pure constructor. `email.New(driver, disks, config, observer)` borrows it. API configuration uses `email.DefaultHTTPConfig()` and `secret.String` credentials. Endpoint overrides require HTTPS, except explicit loopback HTTP fixtures. API requests do not follow redirects, retry, or expose replayable request bodies. A custom borrowed RoundTripper must preserve that policy. Close a provider driver after its mailer drains; `Close` releases only its owned idle HTTP connections.

| Adapter | Configuration and behavior |
| --- | --- |
| `email/smtp` | Explicit host:port and `STARTTLS`, implicit `TLS`, or loopback-only `PlainLoopback`. TLS verifies certificates, requires TLS 1.2+, and uses an optional cloned TLS config. `Auth` selects `plain` (default with a username), `login` or `xoauth2` (the password is the OAuth 2.0 access token), all over TLS only; a server that does not advertise the mechanism, or rejects it with 5xx (including 504), is a `Permanent` configuration failure, while 4xx is `Transient`. `LocalName` sets the EHLO identity; empty uses the machine host name (never `localhost`) or the local address literal. `MaxIdle` > 0 keeps up to that many authenticated connections for `IdleTimeout` (default 30s) and resets them with `RSET` before reuse; a pooled session that fails its first command before any reply is replaced once. Zero opens one connection per message. Configured mailers default to `MaxIdle` 2. All RCPT commands must succeed before DATA. A final DATA acceptance survives later connection-close failure. |
| `email/resend` | Token, default `https://api.resend.com`; JSON recipient arrays, headers and base64 attachments/inline content IDs. Forwards `SendOptions.IdempotencyKey`. |
| `email/cloudflare` | Cloudflare Email Service account ID (32 hexadecimal characters) and API token, default `https://api.cloudflare.com/client/v4`; submits shared MIME to `/accounts/{account_id}/email/sending/send_raw` with explicit To/CC/BCC envelope addresses. Requires `success: true` and a valid message ID. Enforces the general 5 MiB MIME limit including attachments. Uses the shared no-retry/no-redirect HTTP transport; stable MIME Message-ID is not provider idempotency. |
| `email/postmark` | Server token, optional message stream, default `https://api.postmarkapp.com`; header **arrays**, base64 attachments and `cid:` inline IDs. Checks both HTTP status and `ErrorCode`. |
| `email/mailgun` | API key and sending domain, default US `https://api.mailgun.net`; use `https://api.eu.mailgun.net` for EU. Multipart body, `h:` headers, ordinary/inline files. Inline multipart filename uses ContentID, matching Mailgun's `cid:filename` convention. Header option bytes are capped at 16 KiB. |
| `email/ses` | Explicit AWS region and existing `aws.CredentialsProvider`; existing AWS SDK SigV4 signs `SendRawEmail`, including session credentials. Sends shared MIME/attachments and explicit envelope destinations. Optional configuration set. SES has its own 10 MiB raw-message limit. |
| `email/failover` | `failover.New(transports...)` tries 2 to 8 borrowed transports in order; `failover.RoundRobin` starts each send at the next transport and fails over through the rest. A send moves on only after a `Transient` failure; `Permanent`, `Construction` and `Ambiguous` outcomes stop immediately because an ambiguous submission may already have been accepted. Configured mailers use `driver = "failover"` or `"roundrobin"` with `transports = ["primary", "backup"]` naming other non-composed mailers; the composition owns its own transport instances built from their settings. |
| `email/memory` | Explicit bounded message capacity; opt-in private in-memory snapshots for tests/development. `Messages`, `Reset` and `Close`; no delivery. |
| `email/log` | Injected slog logger; records recipient count, MIME byte count and attachment count only. Simulated acceptance; no delivery. `log.NewPreview(logger, maxBytes)` (configured as `driver = "preview"`) is the development variant: it logs the rendered message (sender, To/Cc addresses, BCC count, subject, locale, headers, bounded text and HTML bodies, attachment names, types and sizes) with the value of any header whose name contains auth, token, secret, key, password, signature, cookie or session redacted and attachment bytes omitted. It records private content; use it only locally. |

Provider contracts are based on [Postmark email API](https://postmarkapp.com/developer/api/email-api), [Postmark errors](https://postmarkapp.com/developer/api/overview), [Resend send API](https://resend.com/docs/api-reference/emails/send-email), [Resend inline attachments](https://resend.com/docs/dashboard/emails/embed-inline-images), [Mailgun message API](https://documentation.mailgun.com/docs/mailgun/api-reference/send/mailgun/messages/post-v3--domain-name--messages), and [SES SendRawEmail](https://docs.aws.amazon.com/ses/latest/APIReference/API_SendRawEmail.html). Provider-side verified sender, sandbox, account, quota and attachment-type policies still apply.

The Cloudflare adapter follows [SendRaw](https://developers.cloudflare.com/api/resources/email_sending/methods/send_raw/),
[REST errors](https://developers.cloudflare.com/email-service/api/send-emails/rest-api/)
and [sending limits](https://developers.cloudflare.com/email-service/platform/limits/).
It requires Email Sending access and an onboarded sending domain. A successful
submission can include bounced or suppressed recipients; `Accepted` remains
provider acceptance, so the framework does not resend the whole message. Consult
provider delivery logs for recipient outcomes. HTTP 429 and the explicit 503
authentication-upstream rejection (10100) are transient; other server failures
and malformed/contradictory success envelopes are ambiguous. The adapter does not
assume Cloudflare's larger allowance for verified destination addresses.

## Outcomes and retries

A successful `Result.Accepted` means the transport/provider accepted the submission. It does not prove inbox delivery. Receipt IDs are opaque and redacted by ordinary formatting. Apart from the `preview` transport, the API never logs provider error bodies, authentication data, recipients, message bodies, reset links or attachment content.

| Failure kind | Meaning | JobHandler action |
| --- | --- | --- |
| `Construction` | Invalid input/template, missing or stale pinned attachment, size limit or preparation failure | Terminal failed job |
| `Permanent` | Known recipient/provider/configuration rejection | Terminal failed job |
| `Transient` | Known non-acceptance that may recover, such as explicit throttling or temporary SMTP rejection | Existing job policy retries |
| `Ambiguous` | Lost response, malformed success, unknown transport failure or uncertain server error | Terminal failed job; reconcile before explicit retry |

A DNS, dial or TLS-handshake failure before a provider connection was obtained wrote no request bytes, so it is `Transient` and queued email retries. SMTP connection and handshake failures and 4xx replies are likewise `Transient`, while a 5xx reply or a server certificate that fails verification is `Permanent`; an SMTP connection lost while the message body or its final reply is in flight is `Ambiguous`. Other API network errors (after a connection was obtained, or through any round tripper that is not a `*http.Transport`) and generic 5xx responses are conservative `Ambiguous` outcomes. Documented rejection codes refine that: Postmark maintenance, SES throttling/service-unavailable, and Resend concurrent-idempotent-request responses are transient. Resend key/payload conflicts are permanent. Underlying error text is not returned. Custom error inspection and callbacks are isolated for panic and Goexit. Error traversal is bounded to 256 nodes and 64 unwrap levels. Incomplete driver error graphs produce `Ambiguous`; incomplete attachment error graphs fail preparation with `Construction`. Neither is automatically retried by `JobHandler`. Custom error methods must return; these bounds limit traversal, not work inside a method.

`jobs.Permanent(err)` marks terminal failure without pretending success and is preserved through ordinary wrapping/joining. It wins over timeout/stopping when the handler knows repetition is unsafe; explicit queue cancellation still retains queue semantics. Worker ownership and heartbeats continue through custom error classification.

After provider acceptance, `JobHandler` calls `jobs.PreventRetry(ctx)`. If the
handler then returns nil the attempt succeeded, even when its deadline passed; if
later job middleware fails, the job records terminal failure while the email
remains accepted. It is not sent again automatically. The marker
is scoped to the live attempt and cannot survive a worker crash before finalization.

[Resend idempotency](https://resend.com/docs/dashboard/emails/idempotency-keys) retains a key for 24 hours. `JobHandler` uses `email/` plus the stable execution ID for every attempt. MIME transports derive the `Message-ID` from the same idempotency key, so every retry of one delivery carries the same Message-ID and receivers can recognise a repeated submission; a send without a key gets a random ID. `Config.MessageIDDomain` sets its right-hand side (default: the sender's domain). Provider APIs that submit native fields (Resend, Postmark, Mailgun) implement `email.StructuredDriver`, so the mailer skips MIME rendering for them while applying the same size budget. Ambiguous outcomes remain terminal even with a key because arbitrary redelivery can exceed provider retention. Builders must render identical content on retry: capture template inputs, recipient and pinned references in the DTO, and version the job when changing its meaning. Do not reuse one execution for several distinct messages.

Worker/process loss after acceptance but before recording success can still redeliver an email. Other adapters provide no general idempotency guarantee. There is no exactly-once claim; use provider reconciliation and domain idempotency when duplicate delivery is unacceptable. Retrying an uncertain send is an explicit operational decision.

<a id="recipe-localized-mail-job"></a>
## Jobs and transactional enqueue

`WelcomeArgs` is the application's `//foundry:dto` message-arguments struct with a `Name` field, `WelcomeArgsMessage()` its generated message definition, and `localization` the application's package that declares them (see [localization](localization.md)).

Capture the supported recipient locale in the concrete job payload. Resolve the
configured mailer and catalog during handler construction. Apply that locale to
the job context, format typed catalog text, and set the resolved message locale before
delivery:

<!-- compiled-source: tests/fixtures/consumer/background/localized_mail.go#localized-mail-job -->
```go
type LocalizedWelcome struct {
	Recipient email.Address      `json:"recipient"`
	Name      string             `json:"name"`
	Locale    i18n.LocaleID      `json:"locale"`
	Documents []email.Attachment `json:"documents,omitempty"`
}

var LocalizedWelcomeJob = jobs.Define[LocalizedWelcome]("mail.localized-welcome", 1, jobs.DefaultPolicy("communications"))

func LocalizedWelcomeDeclaration(mailerName email.MailerName) application.JobDeclaration {
	return application.Job(LocalizedWelcomeJob, func(services application.Services) (jobs.Handler[LocalizedWelcome], error) {
		mailer, err := services.Mailers.Mailer(mailerName)
		if err != nil {
			return nil, err
		}
		catalog, err := services.Locales()
		if err != nil {
			return nil, err
		}
		return email.JobHandler(mailer, func(ctx context.Context, input LocalizedWelcome) (email.Message, error) {
			ctx, err := i18n.WithLocale(ctx, catalog, input.Locale)
			if err != nil {
				return email.Message{}, err
			}
			welcome, err := localization.WelcomeArgsMessage().Format(ctx, catalog, input.Locale, localization.WelcomeArgs{Name: input.Name})
			if err != nil {
				return email.Message{}, err
			}
			return mailer.Message(welcome.Text, input.Recipient).Text(welcome.Text).Locale(welcome.Locale).Attach(input.Documents...), nil
		}), nil
	})
}
```

Register `LocalizedWelcomeDeclaration` through `Builder.Jobs`. Register the
existing `WelcomeArgsMessage` definition and its catalog translations through
the application's locale declarations. `i18n.WithLocale` accepts only supported
locales. The payload carries pinned stored references, never request upload
bytes. Provider outcome/retry classification remains in `email.JobHandler`.

Define one `jobs.Definition[Welcome]` and register `WelcomeEmail.Declare(email.JobHandler(mailer, build))`. The builder has the concrete signature `func(context.Context, Welcome) (email.Message, error)`. The existing job middleware, attribution, capture, dispatch, scheduling and worker kernel apply. `JobHandler` requires a live job context and refuses unpinned attachments. A builder error fails the job terminally unless it matches `email.Transient` (for example `errors.Join(email.Transient, err)`) and no other email failure kind, or the attempt's context has ended; wrap recoverable lookup failures that way so they retry.

Call `WelcomeEmail.Capture` before a retriable business transaction when its execution ID must remain stable across retries. Call the captured pending value's `Enqueue(ctx, tx, producer)` inside the transaction. The shared jobs outbox publication route exposes only committed rows; rollback suppresses delivery. `EnqueueWelcome` in the consumer fixture shows the direct one-transaction convenience path. Never call `Send` inside a business transaction expecting it to roll back.

## Lifecycle, observation and tests

`email.Module` integrates an injectable mailer with the normal foundation lifecycle. Declare dependencies on providers owning borrowed disks/transports. `Close(ctx)` cancels admission and active I/O; its context limits the caller's wait. `Done` closes only after every actual send, resolver, observer and custom error classifier exits. Close borrowed resources afterward. Self-close from an active send context returns `fault.Cycle`; preserving the supplied context is part of the callback contract.

Observers receive safe `Prepared` and `Finished` notices. A Prepared failure vetoes submission. A Finished failure sets `Result.ObserverFailed` and diagnostic counts while preserving known acceptance, avoiding accidental duplicate retries. `Snapshot` exposes counts/active/closing state without private content. Protect application diagnostic endpoints with existing authorization.

`testkit/email.AssertCount`, `AssertRecipientCount`, `AssertSent`, `AssertNotSent` and `AssertSentCount` work with the memory driver and redact assertion failure text. Test sources include MIME/escaping/injection/bounds, reader closure, callback ownership, native local SMTP/TLS/STARTTLS, provider HTTP contract fixtures, response loss, typed queue retries, real PostgreSQL rollback/commit visibility, and an independent consumer module. Compiler-rejection and real-gopls probes cover typed boundaries.

Local protocol fixtures do not prove external deliverability; real-account smokes need provider credentials, a verified sender identity and an explicitly approved recipient.

## Explicit durable rendered snapshots

`CaptureMessage(message)` and `Snapshot.Message()` serve
notification orchestration. This explicit snapshot freezes validated addresses,
headers, bodies and pinned attachment references within `value.JSONMaxBytes`.
`Message.MarshalJSON` still rejects implicit runtime serialization. Snapshot
formatting stays redacted; its explicit JSON contains private email content and
must be protected. See [notifications](notifications.md) for delivery-time
eligibility and retry behavior.
