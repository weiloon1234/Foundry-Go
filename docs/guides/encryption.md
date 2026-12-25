# Authenticated encryption

The `encryption` package provides authenticated encryption for MFA factors, encrypted model fields, and cookies.

<a id="agent-entry"></a>
## Agent entry

- [Encrypt and rotate record secrets](#recipe-encrypt-record)
- [Borrow the application keyring](#recipe-configured-keyring)

<a id="recipe-encrypt-record"></a>
## Keys and record ownership

Framework imports from `github.com/weiloon1234/Foundry-Go`: `application`, `database/encrypted`, `encryption`, `model`, `secret`, `value`.

Load an explicitly configured key using `encryption.ParseKey(id, secretValue)`,
then construct an immutable `encryption.NewKeyring(activeID, keys...)`. A key is
32 random bytes encoded as canonical unpadded base64url. `GenerateKey` supports
explicit setup: persist its `Secret()` in the application's secret store before
using it for durable records. Generating a replacement at startup would make
existing records unreadable. Construction performs no I/O.

Every operation requires an `encryption.Context`: a nominal `Purpose` and exact
record binding. Construct the binding from trusted tenant/model/record identity,
including an enrollment generation when replacing a factor. Read it from the
owning record's identity, not a submitted ciphertext or untrusted owner field.
The binding is authenticated but is not embedded in the envelope.

<!-- compiled-source: tests/fixtures/consumer/developeroperations/encryption.go#load-record-keys -->
```go
func LoadRecordKeys(id encryption.KeyID, material secret.String, previous ...encryption.Key) (*encryption.Keyring, error) {
	active, err := encryption.ParseKey(id, material)
	if err != nil {
		return nil, err
	}
	return encryption.NewKeyring(id, append([]encryption.Key{active}, previous...)...)
}
```

`consumer.records.secret.v1` is the example application's own purpose label; choose a stable, versioned purpose of your own for each kind of record you encrypt.

`RecordContext` binds an encryption context to a trusted record binding:

<!-- compiled-source: tests/fixtures/consumer/developeroperations/encryption.go#encrypt-record -->
```go
func RecordContext(trustedRecordBinding secret.String) (encryption.Context, error) {
	return encryption.NewContext("consumer.records.secret.v1", trustedRecordBinding)
}

func EncryptRecord(ctx context.Context, keys *encryption.Keyring, owner encryption.Context, plaintext secret.String) (encryption.Ciphertext, error) {
	return keys.Encrypt(ctx, owner, plaintext)
}

func DecryptRecord(ctx context.Context, keys *encryption.Keyring, owner encryption.Context, ciphertext encryption.Ciphertext) (secret.String, error) {
	return keys.Decrypt(ctx, owner, ciphertext)
}

func ReencryptRecord(ctx context.Context, keys *encryption.Keyring, owner encryption.Context, ciphertext encryption.Ciphertext) (encryption.Ciphertext, error) {
	return keys.Reencrypt(ctx, owner, ciphertext)
}
```

The [independent consumer](../../tests/fixtures/consumer/multifactor/primitives.go)
provides complete typed functions for encryption, decryption and rotation. This
fixture demonstrates primitives; it does not implement factor enrollment or grant
authentication authority.

<a id="recipe-configured-keyring"></a>
## Application key ring

Configured applications load one key ring from settings instead of building it
by hand. `Encryption.KeyID` names the active key and `Encryption.Key` holds its
material; `Encryption.Previous` retains retired keys by ID. Keep the material in
secret files or environment variables, for example:

```sh
APP__ENCRYPTION__KEY_ID=app_2026
APP__ENCRYPTION__KEY_FILE=/run/secrets/app_2026
APP__ENCRYPTION__PREVIOUS__APP_2025__KEY_FILE=/run/secrets/app_2025
```

The `PREVIOUS__...` line is a [per-entry override](named-services.md#recipe-named-tables):
the loader reads it only when `config.Inputs` also sets `Environ: os.Environ`.
Without it the variable is ignored and the retired key is not loaded.

Keys and the previous-key table are sensitive settings: provenance reports mark
them secret and never include values. `application.New` parses every key before
acquiring resources; malformed material, a key without an ID, or the active ID
repeated under `Previous` fails the build. An empty `KeyID` disables the key
ring. `Services.Encryption()` returns it (`fault.Missing` when not configured),
and `Services.CookieEncrypter()` returns an `http.CookieEncrypter` using it and
the application clock for `Cookie.Encrypted`. Maintenance bypass cookies use
the same ring. The configured MFA store
(`Features.Auth.MFA`) requires it; see [MFA](mfa.md#key-rotation).

Resolve and retain the configured keyring during construction:

<!-- compiled-source: tests/fixtures/consumer/developeroperations/encryption.go#configured-encryption -->
```go
func ConfiguredKeys(services application.Services) (*encryption.Keyring, error) {
	return services.Encryption()
}
```

## Envelope and limits

`fg1:<keyID>:<payload>` stores a version, key ID and canonical base64url payload.
The payload contains the nonce, ciphertext and authentication tag. Version, key ID,
purpose and exact binding are authenticated with unambiguous length prefixes.
A parsed `Ciphertext` has valid structure; only `Decrypt` authenticates it.
Unknown keys, altered ciphertext and wrong bindings return no plaintext. There is
no key fallback, implicit format upgrade or unauthenticated legacy decoding.

Encryption uses Go's standard AES-256-GCM with randomly generated 96-bit nonces.
Go requires no more than 2^32 encryptions with one key's material. Copies of a
Foundry key share a local counter, including across keyrings. Loading the key
again, restarting or using another process creates another counter: **the local
counter is not an aggregate usage guarantee**. Operators must rotate keys before
that total across all instances and restarts. Duplicate IDs or material within
one keyring are rejected. See the [Go cipher documentation](https://pkg.go.dev/crypto/cipher#NewGCMWithRandomNonce).

A keyring accepts at most 32 keys; plaintext is limited to 1 MiB, context bindings
to 8 KiB. Operations check cancellation at entry and before returning output; the
bounded local cipher call is not interruptible. An admitted encryption consumes
its local budget even if cancellation prevents publication. This API does not
provide stream encryption or global concurrency admission.

## Encrypted model fields

Like Laravel's `encrypted` and `encrypted:array/json` casts, a model field of type
`encrypted.Text` or `encrypted.JSON[T]` (package `database/encrypted`, optionally
inside `value.Nullable`) is stored as an envelope and used as plaintext. `Settings` is your own JSON struct, here with `Region string` and `Limits []int`:

<!-- compiled-source: tests/fixtures/consumer/vault/entry.go#encryption-entry -->
```go
// Entry keeps an API token and optional connection settings encrypted at rest.
//
//foundry:model table=vault_entries var=Entries key=ID identity=false
type Entry struct {
	ID       model.ID[Entry]
	Label    string
	Token    encrypted.Text
	Settings value.Nullable[encrypted.JSON[Settings]]
}
```

The [model directive](../../tests/fixtures/consumer/vault/entry.go) generates
the required encrypted text and nullable encrypted JSON bindings. Write through
`orm.Insert` with `orm.Set(vault.Entries.Token, encrypted.NewText(apiToken))`
and `orm.SetNull(vault.Entries.Settings)`. The returned model
exposes plaintext through `Token.Reveal()`; the column holds an envelope.

Configured applications give every database connection the application key ring
(`Encryption.KeyID`/`Key`), so nothing else is wired; a direct pool uses
`database.WithEncryption(keys)`. Without a key ring, encrypted reads and writes fail
with `fault.Missing` instead of exposing or storing plaintext. Store envelopes in
a `text` column.

Writes seal the plaintext inside the write transaction with the active key, and
every hydration path decrypts while scanning; a value that cannot be decrypted
fails the read. Each value is authenticated (not stored) with the purpose
`foundry.model.field.v1`, its table, its column and the row's primary key, so a
ciphertext copied into another row, column or table does not decrypt. The primary
key must therefore be application-assigned (Foundry's default `model.ID`), and an
encrypted field cannot be the key, use a database default, declare a mutator or
appear in a projection. Declaration validation rejects invalid columns; typed
projection adapters exclude encrypted fields. Renaming the table or column, or
changing a primary key, needs re-encryption.

Every write uses a fresh random nonce, so encrypted fields have no `Eq`, `Like`,
ordering, conflict-update, `rows.Select` mapping or aggregate operations; the compiler
rejects them, and a nullable field offers only `orm.IsNull`/`orm.IsNotNull`. Set-based
writes (`orm.UpdateAll`, `Values` on insert-from or update-from) reject encrypted
assignments, because one envelope cannot belong to many rows; per-model writes
such as `orm.CreateEach` bind each row to its own key. An upsert seals the
inserted row; a conflict update cannot touch an encrypted field, so an existing
row keeps its envelope. Change detection compares plaintext, so reassigning the
same value is not a change. Formatting, JSON, logs and audit values are redacted,
and cursor and identity keys reject encrypted fields. `encrypted.JSON[T]` opens
with the same strict shape checks as `value.ParseJSON`.

Declare the fields inside `T` with plain types, such as `string` for a token: the
whole value is encrypted and redacted. `encrypted.NewJSON` refuses a value with a
type that encodes only as `[REDACTED]`, such as `secret.String`, because the stored
text could not give the credential back.

## Rotation and disclosure

Install the next key alongside retained keys and make it active. `Reencrypt`
authenticates the old envelope with its retained key and emits a new envelope under
the active key. Callers atomically replace the persisted value using the same
record binding. Retire old keys only after all relevant records have migrated.
Key IDs must never be reassigned to different material. `EnvelopePrefix(id)`
returns the non-secret text every envelope under that key starts with, so
storage adapters can select records that still use another key.

With the application key ring, rotation is: generate a new key, set it as
`Encryption.KeyID`/`Key` and move the old one to `Encryption.Previous`, deploy,
run [`mfa reencrypt`](mfa.md#key-rotation) with the application's factor bindings
(and re-encrypt any application-owned records), then remove
the previous key once nothing uses it. Encrypted model fields keep decrypting
with the previous key; a row is written with the active key whenever its field is
assigned again, and the envelope prefix (`EnvelopePrefix`) shows which rows still
use the previous key. Encrypted cookies stay readable while the previous key is
retained. Setting a cookie encrypts it with the active key.

No command re-encrypts [webhook signing secrets](webhooks.md#sending-webhooks) or
[encrypted job envelopes](jobs.md#recipe-declare-job). Before you remove the
previous key from `Encryption.Previous`, both of these must also be true:

- Every webhook endpoint with a secret sealed by it has been rotated with
  `RotateSecret` or `RotateSecretWithGrace` by a process whose active key is the
  new one, the receiver has the new signing secret and the grace has passed. The
  rows still in use are those in `foundry_webhook_secrets` that have not expired
  (`expires_at` is null or in the future) and whose `ciphertext` starts with
  `encryption.EnvelopePrefix(oldID)`. Delivery opens every unexpired secret of an
  endpoint, so one that cannot be opened stops its deliveries with
  `signing_unavailable`.
- No encrypted job envelope sealed by it can still run. Check jobs that are
  waiting, delayed or running in a queue or waiting in the outbox, the steps and
  callbacks of unfinished workflows, and failed jobs that the queue or the
  failed-job archive still keeps and that may be retried or replayed.

If the key was removed too early, put it back in `Encryption.Previous`.

Keys, contexts and ciphertext redact ordinary formatting, JSON and structured
logging. `Key.Secret()`, `Ciphertext.Encoded()` and decrypted `secret.String.Reveal()`
are explicit disclosure boundaries. Do not include those outputs in diagnostics.
Redaction does not promise memory erasure, key custody, or protection after an
application deliberately reveals a value.
