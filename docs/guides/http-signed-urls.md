# Typed temporary URLs

Create a URL signer from the same immutable `SigningKeys` rotation set used by
[cookies](http-cookies.md), with an injected application clock. No key is inferred
from an application name or environment global. Ordinary formatting redacts key
material. Configure scope, middleware, validation and limits on a route/endpoint
before binding its signer.

The application owns `models.User` and any generated tables or identities used below.

`models.Status` is the application's string-backed `//foundry:enum`, with `StatusActive = "active"` and `StatusDisabled = "disabled"`; generate its enum descriptor with the model package.

Framework imports from `github.com/weiloon1234/Foundry-Go`: `clock`, `http` as `foundryhttp`, `model`, `value`.

Declare the path and query types used to assemble signed links:

<!-- compiled-source: tests/fixtures/consumer/httpsigned/guide_recipes.go#signed-preview-inputs -->
```go
// UserPath identifies the user whose preview link is signed.
//
//foundry:path pattern=/users/{user}
type UserPath struct {
	User model.ID[models.User]
}

// SearchInput retains the query values included in the signature.
//
//foundry:query
type SearchInput struct {
	User     model.ID[models.User]
	Search   value.Optional[string] `query:"q"`
	Statuses []models.Status        `query:"status"`
}
```

Inputs: `ctx context.Context`, `keys foundryhttp.SigningKeys`, `applicationClock clock.Clock`, `publicOrigin foundryhttp.Origin`, `userID model.ID[models.User]`, `expiresAt time.Time`, `Preview foundryhttp.Endpoint[UserPath, SearchInput, foundryhttp.NoBody, foundryhttp.NoContent]`.

Generate their descriptors and supply a configured `Preview` endpoint with these
concrete input types:

<!-- compiled-source: tests/fixtures/consumer/httpsigned/guide_recipes.go#http-signed-urls-1 -->
```go
signer, err := foundryhttp.NewURLSigner(keys, applicationClock)
if err != nil {
	return "", err
}
preview := foundryhttp.Signed(Preview, signer)
return preview.URL(ctx, publicOrigin,
	UserPath{User: userID},
	SearchInput{
		User:     userID,
		Search:   value.Set("中文 + a/b"),
		Statuses: []models.Status{models.StatusActive},
	},
	expiresAt,
)
```

`preview.Handle` requires the same concrete path, query, body and response types as `Preview.Handle`.
Raw routes use `foundryhttp.SignedRouteURL(foundryhttp.SignRoute(route, signer), ctx, origin, path, expiresAt)` and
`HandleSignedRaw`. Neither API accepts an arbitrary untyped query map.

The same signed descriptor generates links and registers verification. Reusing
the original unsigned descriptor for registration deliberately creates an
unsigned route; the framework does not guess authorization from a matching path.

## Admission, signing and decoding

Run [PublicURLs](http-public-urls.md) outside the router. When behind a trusted
proxy, run `TrustedProxy` before `PublicURLs`. Missing public-origin admission
is a server configuration error (500). A malformed or unapproved incoming origin
is rejected by that middleware before the signed route executes.

Signatures bind the route ID, declared method, pattern, actual approved public
origin, exact escaped path, original query bytes and expiry. Hostname casing and
default ports use the shared origin normalization. A canonical alias used for
ordinary URL generation does **not** make signatures portable between admitted
origins: the request must arrive at the origin in the signed link. Proxy headers
only supply that origin when the peer is explicitly trusted.

Verification happens before path/query/body codecs, validation and domain handlers.
Typed endpoints receive only their original application query. Native
`URL`, `RequestURI`, headers, body and response writer remain unchanged; raw
handlers can still inspect the original signing parameters. Middleware outside
the verifier retains its normal position and executes before verification.

GET signatures also permit HEAD through Go's GET routing semantics. A separately
declared HEAD route has its own signing scope. Other methods remain exact. TRACE
cannot declare a signed URL.

## Relative, permanent and decorated links

`RelativeRouteURL(route, ctx, path, expires)` and `RelativeEndpointURL(endpoint, ctx, path, query, expires)` sign an origin-relative link (`RelativeAuthenticatedRouteURL` does the same for a signed authenticated route). Its
envelope version is `r1` and its MAC purpose differs from absolute links, so a
relative signature never verifies as an absolute one. It is **not** bound to an
origin: it verifies on every origin `PublicURLs` admits for the route. Use `URL`
when a link must stay on one host or tenant.

`AvatarPath` aliases the following `httpkernel.AssetPath`; `AvatarRoute` is a route built with `AssetPathDescriptor()`.

Links without expiry require an explicit opt-in on the signed descriptor:

<!-- compiled-source: tests/fixtures/consumer/httpkernel/path_declarations.go#asset-path-declaration -->
```go
//foundry:path pattern=/assets/{file...}
type AssetPath struct {
	File string
}
```

Inputs: `ctx context.Context`, `signer foundryhttp.URLSigner`, `publicOrigin foundryhttp.Origin`, `path AvatarPath`, `AvatarRoute foundryhttp.Route[AvatarPath]`.

<!-- compiled-source: tests/fixtures/consumer/httpsigned/guide_recipes.go#http-signed-urls-2 -->
```go
avatar := foundryhttp.SignRoute(AvatarRoute, signer)
avatar = foundryhttp.ConfigureSignedRoute(avatar, foundryhttp.PermanentLinks())
return foundryhttp.PermanentRouteURL(avatar, ctx, publicOrigin, path)
```

A permanent link omits `expires` and uses its own MAC purpose, so removing the
expiry from an expiring link invalidates it. It stays valid until its signing
key leaves the rotation set; prefer expiring links. A descriptor without the
opt-in rejects permanent links during both generation and verification.

`IgnoredParameters("utm_source", "fbclid")` in `ConfigureSigned` declares query parameters that
mail clients or trackers may append. Verification removes them (including
percent-encoded name aliases) before authenticating; they never reach typed query
decoding, cannot be signed into a link, and cannot collide with a signed
endpoint's declared query fields or the reserved signing parameters. At most 32
names are declared. The authenticated signed route/endpoint adapters expose the
same options.

A query parameter that the framework consumes as request metadata, such as the
`?lang=ms` locale selector, may also be appended without a declaration. When the
link does not verify as received, verification retries without it.

Route inspection, the client manifest and OpenAPI (`x-foundry-signed-url`) export
this policy in `SignedURLInfo`: `relative` (always true), `permanent` and the
sorted `ignored_parameters`. The TypeScript client uses it to accept absolute
links on the origin of its `baseURL` (none without one), relative links (sent
below that URL, whose path they do not carry), permanent links when the route
permits them, and links decorated with declared ignored parameters.

## Wire and failure contract

Foundry appends two reserved parameters in this order:

```text
?expires=1789387260&signature=v1.rotation-key.base64url-hmac
```

An existing application query precedes these parameters with `&`. The signer
appends the signature last. Declaring `expires` or `signature` as a signed endpoint's domain
query field fails registration, including optional fields that happen to be absent.

Expiry is required unless the descriptor opts into permanent links, and is measured in whole Unix seconds. Generation rejects an
expiry at or before the current second, or outside the supported 1970–9999 range.
Verification rejects at `now >= expires`. Removing a previous key invalidates
its links; a rotation set signs new links with its active key and verifies retained
previous keys. Cookie and URL MAC purposes are distinct.

After removing declared ignored parameters, verification rejects duplicate or
encoded aliases of reserved parameters, noncanonical reserved values, malformed
query escapes, data after the signature, and changes to path or query spelling.
Reordering repeated values or changing `+` to `%20`
invalidates the link even if another URL parser considers them equivalent.
Generation preserves the original descriptor's escaping; it never normalizes a
signed query after authentication. URI equivalence has several levels; this
framework deliberately authenticates the exact path/query representation.
[RFC 3986, comparison](https://www.rfc-editor.org/rfc/rfc3986#section-6)

The complete absolute URL is bounded by `MaxSignedURLBytes` (64 KiB).
The `MaxSignedURLQueryPairs` limit (1024) includes the signing envelope and
applies after verification removes declared ignored parameters.
Typed endpoint query limits also apply to the decoded application query.
Malformed, expired, tampered and retired-key links share a 403 error response;
internal clock/configuration failures remain server errors. The internal
`ErrInvalidSignedURL` sentinel can be recognized with `errors.Is`.
MAC comparison uses the shared standard-library `hmac.Equal` implementation.
[Go HMAC documentation](https://pkg.go.dev/crypto/hmac#Equal)

A signed URL grants integrity of the URL, not confidentiality, authentication,
request-body integrity or one-time use. Repeated use remains valid until expiry.
Keep secrets out of query parameters and use separate domain state when consuming
an action exactly once. A URL may protect a download or preview while the handler
still applies its normal authorization and validation rules.

## Authenticated signatures

`SignedAuthenticated(endpoint, signer)` and `SignedOptionalAuthentication(endpoint, signer)` sign required and optional typed authentication endpoints; `SignAuthenticatedRoute(route, signer)` and `SignOptionalRoute(route, signer)` sign native route adapters. Their signatures reuse this guide's origin, purpose,
expiry and key rules; authentication still requires its own live credentials.
An authenticated signed endpoint can also use `modelbinding.BindAuthenticated`
without losing its subject type, resource type or DTO contracts. See
[authentication](authentication.md#signed-endpoints-and-bound-resources).
