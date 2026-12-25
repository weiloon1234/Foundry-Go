# Typed password hashing

Typed Argon2id passwords and hashes integrate with handwritten ORM fields, model-first login, lockout and checked credential issuance. See [recovery](account-recovery.md) and [credential changes](credential-changes.md) for related flows.

## Hash and check

The application owns `Account` and any generated tables or identities used below.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth`, `database/orm`, `model`, `auth/password`, `secret`, `value`.

Inputs: `ctx context.Context`, `submittedPassword string`.

<!-- compiled-source: tests/fixtures/consumer/passwords/hashing_recipes.go#hash-and-check -->
```go
// Share one hasher across login and reset operations.
hasher, err := password.New(password.DefaultConfig())
if err != nil {
	return false, err
}
plain, err := password.NewPlaintext(secret.New(submittedPassword))
if err != nil {
	return false, err
}
// Apply the application's password-strength rules before storing a new hash.
stored, err := hasher.Hash(ctx, plain)
if err != nil {
	return false, err
}
matches, err := hasher.Check(ctx, plain, stored)
if err != nil {
	return false, err
}
// Construct an authenticated proof only when matches is true.
return matches, nil
```

`password.Plaintext` and `password.Hash` are distinct types. Formatting and JSON
redact both. `Hash.Encoded()` explicitly returns a `secret.String` for a
persistence or migration adapter; `ParseHash(secret.String)` restores a bounded
canonical PHC value or an imported bcrypt value. The stored hash is preserved;
custom getters do not replace it. Generated models use the sensitive
`password.Codec()` automatically.

Hashing uses the Go project's approved `golang.org/x/crypto/argon2` implementation.
Default Argon2id policy is 64 MiB, three passes, four lanes, a random 16-byte salt
and a 32-byte derived key. This matches the constrained-memory parameter choice
in the [official package guidance](https://pkg.go.dev/golang.org/x/crypto/argon2).
Argon2 hashing and verification use the supplied password bytes as-is.
Inputs must be nonempty and at most 4,096 bytes; domain strength validation remains
explicit through `Plaintext.Secret()` when needed. A mismatch returns `false, nil`; invalid hashes, invalid input, overload
and cancellation before the computation starts return errors. Login transport must avoid revealing whether the
account, hash or supplied password caused rejection.

## Generated login inputs

A login DTO declares the password with `password.Plaintext`:

<!-- compiled-source: tests/fixtures/consumer/passwords/passwords.go#password-request-input -->
```go
//foundry:dto http=body
type LoginRequest struct {
	Email    string             `json:"email"`
	Password password.Plaintext `json:"password" client:"kind=password"`
}
```

Generation discovers the password's string wire contract through its native
`JSONContract`. Runtime decoding constructs bounded plaintext, while later logging
and JSON encoding remain redacted. Hash deliberately has no public JSON contract.
The [consumer example](../../tests/fixtures/consumer/passwords/passwords.go) keeps
hashing and checking typed without converting either value into a public model DTO.
This declaration does not register a login route or decide model eligibility.

## Rehash and resource policy

`NeedsRehash(stored)` compares the stored algorithm, parameters, salt length and
key length with the configured issuance policy. It does not authenticate or write anything.
Only update after a successful check, using a compare-and-swap against the original
stored hash so concurrent password changes cannot be overwritten. Parameter policy
changes can raise or lower costs; choose deployment policy deliberately.
`auth.PasswordLogin` makes this decision after verification and calls the model's
typed conditional replacement, as described below.

Verification ceilings are separate from issuance parameters. Defaults permit
existing hashes up to 128 MiB, six passes and eight lanes, with at most four active
KDF operations per shared hasher (`MaxConcurrent`). Each running Argon2 check
allocates its hash's memory cost: 64 MiB with the default parameters and up to
`VerifyLimit.MemoryKiB` (128 MiB) for imported hashes. So the checks that run at the
same time use at most 256 MiB with the defaults (512 MiB worst case). Without a memory
limit the process needs more: during a burst of checks the Go heap grows to a little more
than twice the memory in use, and Go gives it back later. On a Mac, 16 hashes requested at
the same time took a small program to 607 MB with the defaults, to 415 MB with
`GOMEMLIMIT=384MiB`, and to 351 MB with `MaxConcurrent` 2. All three took about the same
time. The deploy tools [set `GOMEMLIMIT`](deployment-host-services.md#memory-of-the-http-role)
for the HTTP role. Size `MaxConcurrent` to the instance's memory budget. For a server with
one or two processors, a project from the Starter can set it in `config/deploy.toml`:

```toml
[identity.password]
max_concurrent = 2
```

Parameters and salt/key lengths are bounded before
any Argon2 allocation. A hash above this instance's ceiling is rejected; configure
an explicit ceiling suitable for supported imported hashes rather than letting stored
parameters choose unbounded memory/CPU work. New hashing requires at least 19 MiB
and two passes; only [a test binary](#recipe-test-hash-cost) accepts one lower cost. New
hashes are always version 19 Argon2id PHC values.

Password import is a permanent feature, independent of framework upgrades.
Imported hashes are accepted for verification only: version 19 Argon2i PHC values
and bcrypt (`$2a$`, `$2b$`, `$2y$`, for example users imported from Laravel).
`MaxBcryptCost` (default 13; zero rejects bcrypt) bounds bcrypt work, and like PHP
`password_verify` only the first 72 password bytes are compared. `NeedsRehash`
reports every imported hash, so a successful `PasswordLogin` replaces it with
Argon2id through the model's conditional `Rehash` callback.

Imported hashes change login timing until they are rehashed: a bcrypt check
takes bcrypt time for its stored cost, while missing accounts run the Argon2id
dummy check, so response latency can reveal which accounts still hold an
imported hash (and therefore exist). Rehash imported accounts promptly (for
example by prompting their next login), keep imported bcrypt costs close to the
Argon2id timing, and rely on login lockout and request rate limits rather than
on timing uniformity.

`PasswordLogin.Confirm(ctx, model, password)` re-verifies the current model's
hash for a password-confirmation step. Configure
`login.WithConfirmationLockout(throttle)` with a per-subject declaration, for
example `lockout.Define("accounts.confirm", auth.ConfirmationKeys(),
lockout.DefaultPolicy())`: without it a stolen session could brute-force the
password through confirmation. A locked subject fails with `lockout.Locked`
(HTTP 429) before any hashing. The lock counts per person, so somebody with a stolen
sign-in can also keep it closed for the owner. Offer a route on the account page that
ends every sign-in (`RevokeAll`), and give it no rate limit per person.

The timeout bounds admission. Excess checks queue for at
most min(`Timeout`, 5s) before any KDF work starts, then fail with
`fault.Overloaded`, which HTTP maps to 503 with `Retry-After`. Argon2 itself cannot
stop mid-computation. Once the computation starts, it holds the capacity slot until
it completes, and the caller receives the result even if the deadline passed in
the meantime. Each call owns its temporary byte buffers; the framework
does not promise that passwords or Argon2 working memory can be securely erased from
Go's process memory. Rate limiting and model login policy remain separate controls.

<a id="recipe-test-hash-cost"></a>
## Hash at the lowest cost in tests

A test that creates an account or logs in pays for every hash, and with the race detector
a hash can take many times longer, for example on an Apple Silicon Mac.
`password.TestParameters()` returns the lowest cost: 8 KiB, one pass and one lane. Use it
where the cost itself is not under test.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `auth/password`.

<!-- compiled-source: tests/fixtures/consumer/passwords/lockout_postgres_test.go#test-hash-cost -->
```go
config := password.DefaultConfig()
config.Parameters = password.TestParameters()
hasher, err := password.New(config)
```

A hash of this cost protects nothing. `Config.Validate` therefore accepts exactly this
value, and only in a binary that `go test` built. A program from `go build` or `go run`
refuses it with `fault.Invalid`, even when its configuration supplies the three
numbers, and every other cost below 19 MiB or two passes is refused in tests too. A
test may pass the numbers by configuration to a program that it starts from its own
test binary. When a real program verifies a hash of this cost, for example from a
copied test database, `NeedsRehash` reports it like any other changed cost.

## Typed stored model fields

The model stores the password hash as a `password.Hash`, under a name that does not mark it sensitive:

<!-- compiled-source: tests/fixtures/consumer/passwords/tables.go#password-hashing-account-table -->
```go
// Digest deliberately avoids a conventional sensitive field name: the
// password.Hash type, not the name, owns redaction.
//
//foundry:model table=password_accounts var=AccountRecords key=ID identity=false
type Account struct {
	// Table owns the concrete account key. Example: orm.Eq(AccountRecords.Key(), id).
	ID model.ID[Account]
	// Email binds the stored field. Example: orm.Set(AccountRecords.Email, "member@example.test").
	Email string
	// Sensitive stored password hash: typed persistence uses password.Codec; ordinary formatting and JSON are redacted. Automatic audit values are redacted and cursor/identity keys are rejected. Compare-and-swap with the stored Hash; verify plaintext with password.Hasher.Check rather than SQL equality.
	//
	// Digest binds the stored field. Sensitive stored hash; plaintext verification uses password.Hasher. Example: orm.Set(AccountRecords.Digest, hash).
	Digest password.Hash
	// Sensitive stored password hash: typed persistence uses password.Codec; ordinary formatting and JSON are redacted. Automatic audit values are redacted and cursor/identity keys are rejected. Compare-and-swap with the stored Hash; verify plaintext with password.Hasher.Check rather than SQL equality.
	//
	// Backup binds the stored field. Sensitive stored hash; plaintext verification uses password.Hasher. Example: orm.Set(AccountRecords.Backup, hash).
	Backup value.Nullable[password.Hash]
	// Enabled binds the stored field. Example: orm.Set(AccountRecords.Enabled, true).
	Enabled bool `foundry:"role=column"`
}
```

The declaration supplies `orm.Set(AccountRecords.Digest, hash)`, typed hash predicates,
hydration and nullable `orm.Set(AccountRecords.Backup, hash)`/`orm.SetNull(AccountRecords.Backup)` operations. Hash fields accept
stored `password.Hash` values, never plaintext or arbitrary strings. They expose
scalar equality rather than string `LIKE` operators. Use equality for conditional
replacement; verification of submitted plaintext always belongs to the hasher.

`password.Codec` stores the encoded hash text and marks its values sensitive. The
same metadata redacts automatic audit capture even for a field named `Digest`,
and rejects model identity and cursor keys containing a hash. Nullable and
validated codecs retain the flag. Ordinary model JSON redacts the hash; it is
still not a public DTO contract. Explicit SQL binding and `Hash.Encoded()` are
intentional persistence boundaries that reveal stored bytes to the database.

Document the sensitive stored hash on the handwritten model field and handle,
including the distinction between conditional stored-hash replacement and plaintext
verification. Completion, hover and definition expose those comments directly.
Generation selects the sensitive codec from required or nullable `password.Hash` fields. The [model consumer](../../tests/fixtures/consumer/passwords/account.go)
and [integration test source](../../tests/fixtures/consumer/passwords/account_postgres_test.go)
exercise typed CRUD, projections, conditional updates and audit/cursor protection.

## Model-first login

`auth.NewPasswordLogin(provider, hasher, binding, auth.DefaultConfig())` connects
a model provider to `auth.PasswordModel[Account, LoginKey]`. Its five callbacks
are domain behavior: look up a model by the typed login key, lock its current model
at issuance, read its stored hash, conditionally replace a hash, and evaluate
whether MFA is required. The existing
provider still owns current model eligibility. All callbacks are required; no
implicit MFA policy is assumed.

`LoginRequest` is the body DTO shown above; `login` is an `*auth.PasswordLogin[Account, model.ID[Account], string]` configured for email lookup.

Inputs: `ctx context.Context`, `login *auth.PasswordLogin[Account, model.ID[Account], string]`, `email string`, `request LoginRequest`.

<!-- compiled-source: tests/fixtures/consumer/passwords/hashing_recipes.go#password-result -->
```go
result, err := login.Authenticate(ctx, email, request.Password)
if err != nil {
	return Account{}, auth.Proof[Account, model.ID[Account]]{}, err
}
account := result.Subject() // Already resolved concrete model.
proof := result.Proof()     // Model/key types retained.
// Pass proof to session/token issuance using its matching assurance mode.
```

The [complete consumer binding](../../tests/fixtures/consumer/passwords/login.go)
uses `orm.First(ctx, db, AccountRecords.Query().Where(...))` and a typed conditional `orm.Update`.
Foundry performs one login lookup, verifies the password, checks provider
eligibility, rehashes when needed, and evaluates MFA policy. It does not invoke the
provider's identity lookup again. A normal successful result contains an
`Authenticated` proof; a required second factor produces only `PendingMFA`.
Ordinary guards reject pending proofs. Reading `Subject()` is not a shortcut
around second-factor authorization. The result's formatting and JSON omit its
model and proof; map an explicit response DTO.

The replacement callback compares the original hash inside its write transaction
and returns the complete updated model. When the comparison is lost (for example
to a parallel login's rehash), Foundry reloads the model once and verifies the
password against the winning hash; if it still matches, login continues with that
model. If the password itself changed, the attempt is rejected with
`auth.Unauthenticated` without counting as a lockout failure.
Foundry verifies the returned identity/hash and checks eligibility again after a
replacement; it never retries an uncertain write. Model hooks can roll back the
normal update. Credentials are issued subsequently, using an automatic proof
check that locks and revalidates the post-rehash model inside the issuance
transaction. A reset that wins that lock prevents issuance from the old proof;
a reset that follows issuance revokes its credentials. HTTP delivery remains
outside the transaction. See [credential changes](credential-changes.md) for the
typed revocation group and lock/rollback contracts.

Missing accounts, disabled models, unusable hashes and mismatched passwords all
produce `auth.Unauthenticated`. Missing or unusable credentials run bounded dummy
verification using the same hasher admission policy. This removes a cheap rejection
branch, but imported hash costs and database latency still differ; it is not a
constant-time account-discovery guarantee. Operational errors retain their cause
behind safe formatting. Every failure or cancellation returns a zero result.
Lockout classification inspects at most 256 error nodes and 64 wrapping levels.
An unreached authentication marker remains an operational failure: it grants no
authority and does not count as a confirmed failed password. Error methods and
callbacks must still return; these bounds do not interrupt application code.

The login callback limit uses `auth.Config`; share a hasher to bound total Argon2
work. Callbacks that ignore cancellation retain capacity until their actual exit.
Apply request-rate limiting before verification and use `login.WithLockout` for
shared failed-password protection. See [typed login lockout](login-lockout.md).
The callback capacity bound is not a request-rate limit; successful passwords do
not clear IP quotas.

`provider.RecheckPassword(ctx, tx, result)` reuses that issuance validator and
returns the current locked model for a sensitive password-authorized change.
It requires the same provider declaration as the original login and performs
no second provider lookup. Keep the result request-local; the recheck verifies
current state, not a persisted ticket's age. Pending MFA still requires its
second factor. See [typed MFA factors](mfa.md).
