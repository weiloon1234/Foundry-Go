# HTTP contract and lifecycle changes

These instructions add to the [repository rules](../AGENTS.md). Start from the
closest public endpoint/middleware consumer. The [endpoint recipe](../docs/guides/http-endpoints.md#recipe-compose-endpoint)
and [staged routes](../docs/guides/flat-routes.md) show composition; [request contracts](../docs/guides/http-requests.md) own decoding
and request lifecycle details.

## One handler contract

- Keep path/query/body/response types connected through the actual endpoint and
  handler. Declared status, media type and application errors must match runtime
  output and exported manifest/OpenAPI/TypeScript metadata.
- Reuse `contract`, `validation` and generated descriptors. Do not maintain a
  separate hand-written response schema or use untyped JSON to bypass a missing API.
- Preserve typed generic envelopes, union discriminators, model-owned identifiers,
  lossless wide numbers and typed pagination through every adapter.
- Keep decoding, preparation, prohibited-input checks, validation and authorization
  in the established order. Decode failures retain useful field paths; preparation
  must not erase evidence that a prohibited field was originally supplied.
- Preserve omitted/null/value and explicit zero/false/empty values. Different media
  types keep their own cardinality and parsing rules; form text `null` is not JSON null.

## Authority, effects and transport ownership

- Every guarded route declares an access rule: `AllOf`/`AnyOf` for named access,
  `AnyActor()` for an open read, or `AnyActorSigningOut()` for a route that only
  ends the caller's own session. A token guard (credentials that carry scope grants)
  names a scope on POST, PUT, PATCH and DELETE except for own-session logout, because
  token scopes are the credential's ceiling: every `AllOf` and every `AnyOf` alternative of
  such a route holds an `http.Scopes(...)`, and a permission-only conjunction is refused at
  registration (a permission belongs to the actor and narrows who among the scope's holders
  may act). A session guard carries no scopes: it accepts `AnyActor()` and named
  rules without a scope on every method, and refuses `AnyActorSigningOut()` and
  `http.Scopes(...)`.
  Framework-owned datatable reads retain their private POST-read exception.
  Open routes of any other method, and those datatable reads, use `AnyActor()`, never
  `AnyActorSigningOut()`. Whether a
  guard's credentials can carry scopes is fixed where its strategy is built
  (`internal/authscope`); a new framework credential family whose proofs can never be
  scoped marks its strategy there, and every strategy built from an application
  callback counts as scope-carrying.

- Guarded handlers receive concrete actors. Nested binding resolves the child through
  its declared parent scope; alternate keys must not bypass tenant/resource policy.
- Idempotency claims and replay retain current authorization, caller/operation scope,
  payload comparison and the exact stored response contract. Use the runner's actual
  transaction for atomic business writes and durable follow-up work.
- Preserve body/stream closure, request capacity, asset leases and drain ownership
  across failures and cancellation. Avoid formatting arbitrary I/O errors in logs.
  Existing typed faults own public status/messages and safe diagnostic context.
- Middleware changes must preserve documented ordering, headers, body limits,
  streaming/abort behavior, proxy trust and authentication/CSRF protections.

## Evidence to select for the completed batch

Exercise actual handlers/kernels and clients for changed wire behavior, including
failure responses and a healthy request after failure. Use real database tests for
binding/idempotency/persistence changes. Contract changes need exported metadata,
strict TypeScript compilation/runtime and meaningful Go compile-fail coverage.
Use relevant races/fuzzing for changed concurrency/parser boundaries; do not repeat
full editor/compiler suites after each minor middleware edit.
