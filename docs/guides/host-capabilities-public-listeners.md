# Host capabilities: public listeners, PROXY protocol and DNS

Exposing a raw TCP listener: outbound PROXY v1, managed Cloudflare DNS, external DNS, Docker-host NAT, open connections and one public port per copy. Operators and application agents read it when a service needs a public port.

Each public listener's nginx stream server admits only loopback and the profile's
`source_cidrs`, waits at most 5 seconds to connect to its backend, and closes a
connection after 120 seconds with no traffic (`proxy_timeout 120s`). A protocol
with longer idle periods needs its own keepalive.

By default the program behind a public port runs under the account of the instance, which can
read the application's settings, database password and storage keys. Give a program that you did
not write [an account of its own](host-capabilities-declarations.md#a-program-under-its-own-account).

A public port of a service that Foundry does not manage is no listener of a role. Its
profile declares it in
[`external_listeners`](deployment-declarations.md#public-listeners-of-other-services).

## Outbound PROXY protocol

The example opts its `ingress` listener into `"proxy_protocol": "v1"`. This is a
topology fact: the backend must parse a PROXY header before application bytes.
The profile still owns only the public ports, addresses and source policy. Omit
the field for an ordinary backend; the default sends no header and the backend
sees nginx's connection identity. Role-level, private TCP, Unix and profile-level
listener declarations reject the field. The built-in HTTP role keeps its
forwarded headers; HTTP sites and inbound PROXY from an upstream load balancer
to nginx are outside this capability.

Both `tls: "none"` and `tls: "edge"` support the opt-in. The owned stream server
renders `proxy_protocol on; # v1` only for that listener and still validates the
complete nginx configuration before reload. Nginx sends the client address and
port in a plaintext v1 header to the private backend, after terminating TLS when
enabled. The public client sends its normal protocol, with no PROXY header.
Foundry accepts only v1 and configures nginx to send it with `proxy_protocol on`.
See [nginx's stream directive](https://nginx.org/en/docs/stream/ngx_stream_proxy_module.html#proxy_protocol).

Readiness must target a **separate non-PROXY listener**. The example's `control`
listener serves ordinary HTTP readiness. Validation rejects both TCP and HTTP
readiness on a PROXY-enabled listener because local probes do not send the
header. This keeps application health independent of edge framing; a successful
local probe does not prove remote client identity delivery. The opt-in container
acceptance checks that separately for IPv4/IPv6 and plaintext/edge TLS. Reports
include `proxy_protocol` per public listener (`"v1"` or `null`).

Foundry's built-in Go HTTP server does not serve these custom stream backends.
For an application-owned Go TCP server, use an existing parser such as
[`pires/go-proxyproto`](https://github.com/pires/go-proxyproto) at the application's
listener boundary. Require a header, set a finite header-read timeout, and enforce
bounded header parsing. Bind the backend to its allocated loopback endpoint and
trust headers only from the local edge, based on the underlying socket peer,
never the advertised source. Loopback access alone does not authenticate a local
process: untrusted local processes must not be able to reach this backend. Client
addresses remain metadata, not application authentication or authorization. Keep
the control/readiness listener outside the PROXY wrapper.

## Managed Cloudflare DNS

Managed DNS creates A and AAAA records for public listener hostnames. The record's
address determines its family. All records require `proxied: false`, including
plain TCP listeners. Use a separate hostname from a proxied HTTP site.
DNS-only records disclose the origin address and do not provide Cloudflare HTTP
WAF or authentication.

Managed records describe the hostname and addresses, independent of the number
of role copies or their public ports. Count changes and port changes leave DNS
records unchanged. Each numbered stream server inherits the listener's PROXY
setting and uses its own separate non-PROXY readiness listener. Recovery restores
the selected copies before DNS cutover, then uses a fresh public-readiness budget.

Each managed listener declares the following `dns` object:

```json
{
  "mode": "managed",
  "hostname": "relay.example.org",
  "public_addresses": ["203.0.113.10", "2001:db8::10"],
  "proxied": false,
  "zone_id": "0123456789abcdef0123456789abcdef",
  "records": [
    {"ownership_id": "ceadee2d-9789-483a-902c-c7c4ff59cd6a", "address": "203.0.113.10", "ttl": 300},
    {"ownership_id": "944a3de2-287b-47be-a8ae-d0371fda6b52", "address": "2001:db8::10", "ttl": 300}
  ]
}
```

Generate each ownership UUID once and keep it across address and TTL changes.
The records must cover `public_addresses` exactly once. TTL is `1` for automatic
or 60–86400 seconds. An ownership UUID cannot move to another zone, hostname, or
address family. Listeners sharing a hostname must share the same DNS declaration.
Addresses always come from the profile, never SSH or a provider lookup.

The certificate owner supplies the token from its root-only
`/etc/foundry/cloudflare/zones/<zone-id>.ini`. The zone must match the instance's
certificate `zone_ref`. Bootstrap takes `secrets.cloudflare_dns_token` through
private SSH stdin. `ACTION=dns-token-rotate` refuses on a feature instance. Run on
a standard instance in the same zone, it replaces the token for feature instances
too.
There is no DNS token field in a profile and no service access to this token.

For the shared certificate and managed-DNS token, create these Cloudflare API
token permissions, restricted to **Include / Specific zone / the selected zone**:

- **Zone / DNS / Edit**, named `DNS Write` in the API reference.
- **Zone / Zone / Read**, required by the existing certificate owner's zone lookup.

No account-wide permission or Global API Key is needed. The record endpoints
accept [DNS Write](https://developers.cloudflare.com/api/resources/dns/subresources/records/methods/create/).
The isolated live test below takes an explicit zone ID and needs only DNS Edit on
that test zone. A subdomain test prefix limits test writes; it does not narrow the
token's zone-wide permission.

`release-plan` includes `managed_dns` changes with the prior provider state and
exact desired state. Apply rechecks record IDs, name, family, address, TTL, proxy
mode, ownership comment, provider version, ETag when returned, and a metadata
digest. Any changed state invalidates the plan. Existing unowned records at the
hostname are refused, even when they already have the requested address.

The root-owned instance configuration file `managed-dns.json` records provider
IDs and the full instance, ownership, and creation operation UUIDs. The provider
comment is `foundry:v1:` followed by the 64-character SHA-256 digest of the
canonical JSON array `[instance_id, ownership_id, create_operation_id]`. Its 75
characters fit Cloudflare's 100-character limit on every plan; planning validates
that limit. Verification matches the comment exactly and checks the stored record
ID and hostname. Matching an address or comment alone cannot adopt an existing
record. The encrypted configuration backup includes this file. Take a
new backup after changing DNS if the replacement host must recover those records.

Activation and rollback use the same planner. DNS changes occur after observed
listener closure and private health, before public admission. Removing a listener
deletes only its owned record IDs after closure. Shared records remain while a
listener still declares them. Stopping a service retains its DNS records.
DNS application has a separate 300-second budget. Recovery, activation, and
rollback give public opening a fresh readiness budget after DNS reconciliation.

Each provider mutation has a durable intent before its single write attempt.
Only an HTTP 4xx write response with `success: false` and an entirely allow-listed
set of validation error codes proves rejection. HTTP 408, 409, and 429 are always
uncertain, regardless of their codes. The allow-list is deliberately limited to:

| Code | Fixed diagnostic | Evidence for rejection before mutation |
| --- | --- | --- |
| 9005 | Invalid IPv4 record content. | Cloudflare's [SDK exception example](https://github.com/cloudflare/python-cloudflare/tree/2.19.0#exception-handling) documents this response to creating an A record with invalid IPv4 content. |
| 9313 | DNS record comment exceeds the provider limit. | The owner's test-zone certification observed this validation rejection with no record created; Cloudflare documents the [comment limits](https://developers.cloudflare.com/dns/manage-dns-records/reference/record-attributes/). |

These codes describe invalid record input, not authentication, service availability,
or a conflicting operation. No other code is inferred from its numeric range or
message. Nested error chains, malformed entries, and mixed lists containing any other
code remain uncertain. Cloudflare [removed the generic validation wrapper](https://developers.cloudflare.com/fundamentals/api/reference/deprecations/#2024-10-01);
the deprecated wrapper code 1004 is not allow-listed.

A definite rejection records `rejected`, with later changes marked `not_attempted`,
and returns `dns_provider_rejected`. Earlier applied records retain their ownership
IDs and provider snapshots. The DNS operation closes with `public_admission: "failed"`;
it cannot commit admission or replay writes. Reports include
`managed_dns_provider_rejected` with each record's result and numeric rejection codes.
After cleanup proves workload exit and listener closure, a new reviewed release or
rollback can proceed from fresh provider observations. For example, if A applied
and B was rejected, the next plan binds A's owned ID and B's absence. Restart alone
cannot reopen admission; a reviewed operation must fully succeed.
The corrective plan includes the failed operation's intended running roles,
subject to current enablement, dependencies, and maintenance holds.

Unlisted coded 4xx, HTTP 408, 409, 429, 5xx, incomplete or invalid error responses, timeouts, and lost
acknowledgements remain uncertain and trigger read-back rather than another write.
A lost create acknowledgement is matched to its persisted creation
identity. An absent unknown create remains unresolved and never triggers a second
POST. Updates and deletes reconcile through the same owned provider IDs:

- Exact desired state proves application. Delete is proved by absence of its ID.
- Exact prior state permits a newly reviewed operation, never an automatic retry.
- Any third state requires operator review. Foundry does not delete and recreate
  the record, claim rollback, or open public admission.

The DNS owner retains both states and the operation identity for reconciliation.
Deployment cleanup still owns stopped workloads and admission; DNS read-back
alone cannot clear an unresolved deployment. Reports include record mode, safe
provider snapshots, drift, and unresolved operation IDs. Host readiness, provider
application, and DNS propagation remain separate results.
The DNS operation records `public_admission: "pending"` before lifecycle writes
and changes it to `"committed"` only after successful deployment admission.
If opening fails after provider updates, cleanup closes the workloads and the
report includes `managed_dns_public_admission_pending`, with the operation UUID,
prior and desired records, and fresh provider outcomes. DNS read-back alone does
not clear this phase or restart the service. For a
[failed operation](host-capabilities-troubleshooting.md#recover-from-a-failed-or-interrupted-operation),
`ACTION=reconcile` reads back writes still recorded as `pending`. When none stays
`pending` or `conflict` and closure is proven, it ends the operation with
`public_admission: "failed"`, leaves the instance stopped, and requires a newly
reviewed release or rollback.

Reports also inspect owned record IDs absent from the selected profile. These
produce `managed_dns_retained_record`, even when the last DNS operation succeeded.
The record reports whether the provider still publishes it, has drifted, is absent,
or could not be observed. A failed listener removal cannot hide retained DNS.

Cloudflare's documented record update endpoint has no conditional-update
contract. Foundry re-reads immediately before writing, but an external editor can
still change a record between that read and the write. Serialize manual provider
edits with deployments. Requests disable redirects and proxies, use a 10-second
socket timeout and a 15-second wall budget, and cap responses at 256 KiB. Record
inventories and operations are limited to 128 records. Diagnostics retain at most
three numeric provider error codes, with fixed framework-authored descriptions for
known validation codes and a generic description for others. Provider free text is
discarded: it never reaches CLI errors, persisted rejection details, or reports.
The complete error-code list is checked before classifying a rejection, even when
only the first three codes are displayed. Errors never print complete API responses.

Replacement-host `RecoveryPublicBinding` uses `dns_cutover: "managed_pending"`
when any listener uses managed DNS. Each managed listener includes
`managed_records`, a list of the typed `managed_dns` change objects. Each object
contains `zone_id`, `ownership_id`, `instance_id`, `create_operation_id`, `prior`,
and `desired`. Use the source report's ownership and provider snapshots for the
IDs and prior state; change only the desired address. The intent preserves the
source binding digest, deployment digest, source and target identities, and
operation UUID. Planning compares custody with the encrypted backup and reads the
provider afresh. Apply compares again after old-server-stopped confirmation and
private takeover health. `managed_applied` proves provider read-back, while
`dns_propagation` reports address observations separately. External listeners in
the same recovery still produce manual instructions. Rehearsal cannot publish a
managed cutover.

The local controlled provider tests exercise the real HTTP adapter and lifecycle
owners without Cloudflare credentials:

```sh
cd tools/deploy/tests
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest test_dns test_dns_live
```

The live test skips unless `FOUNDRY_TEST_CLOUDFLARE_REQUIRED=1`. Supply
`FOUNDRY_TEST_CLOUDFLARE_ZONE_ID`, `FOUNDRY_TEST_CLOUDFLARE_API_TOKEN`, and
`FOUNDRY_TEST_CLOUDFLARE_DOMAIN` privately in the environment. The domain must be
the test zone or a subdomain of it. The test creates random names under
`foundry-dns-test.<domain>` and deletes only IDs with its own creation receipt and
matching random hostname. It never resets the zone. The container feature scenario
also runs `tools/deploy/tests/acceptance_dns.py`, as its `managed-dns` phase, against the controlled loopback provider.
Ordinary application rehearsal continues to use external local DNS.

## External DNS and Docker-host NAT

Create external DNS-only A/AAAA records for the listener hostname, pointing at the
intended reachable addresses. Raw TCP is not HTTP: do not enable a provider's HTTP
proxy on this name. `proxied: false` records that requirement; DNS answers alone
cannot prove the provider configuration or a completed global cutover. External mode
does not create, update or delete these application records. Certificate
DNS challenges remain the separate existing certificate owner's responsibility.

Bootstrap and release plans and network reports show the required records and
the recursive lookup state: `resolved`, `unresolved` (resolution failed), or
`unavailable` (the two-second lookup deadline expired or no usable observation
could be collected). A first deployment does not require the hostname to resolve.
External DNS is informational: changed answers do not invalidate a reviewed release plan,
and neither readiness nor public exposure depends on them. Recovery retains failed
observations explicitly and leaves external cutover pending.

Release activation rechecks the reviewed host observations inside its owned
executor. Session and transient units, foreign runtime activity, and unrelated
package changes do not invalidate review. Required package versions, unit
configuration, and Foundry unit identity remain checked. Among Foundry units,
only that verified executor's newly created systemd unit is excluded, and a
scheduled certificate renewal or backup may start and end unless it fails.
A `stale_plan` observation
error lists changed key names, never values, and records those names in the
private operation directory's `stale-plan.json`. Review a fresh plan after
resolving the reported changes.
For `host_configuration_sha256`, see
[Diagnose a stale release review](host-capabilities-troubleshooting.md#diagnose-a-stale-release-review).

Failed executor and cleanup commands have separate private journals in that
operation directory: `operation-commands.json` and
`operation-cleanup-commands.json`. These record command names, systemctl
subcommands, unit names and exit status; they omit other arguments, stdout and
stderr. A failure during initial validation can be retried with a fresh review
only after cleanup proves workload and listener closure and verifies that
publication never began. Uncertain or later failures still require reconciliation.

Both iptables-legacy and the supported iptables-nft/UFW layout are observed. The
network owner inventories `filter`, `nat`, `raw` and `mangle`, including live and
persisted rules. Docker DNS or masquerade rules in NAT `OUTPUT`/`POSTROUTING` can
coexist. Inbound `PREROUTING`/`INPUT` jumps are followed: DNAT or REDIRECT that can
match the claimed TCP port refuses, including broad or ambiguous port guards.
Explicit rules proven disjoint from that port can coexist. Unknown hooks, foreign
allows and raw/mangle behavior that could alter claimed ingress still refuse.
NAT support does not mean arbitrary Docker firewall configurations are accepted.

The addresses in `public_addresses` must belong to the namespace where Foundry
runs. A Docker host's published address is not automatically an address inside a
container. Foundry neither publishes Docker ports nor configures an upstream
router. Do not add Docker port publishing or DNAT over a Foundry-owned port in the
same observed namespace. Test reachability from a peer namespace or another
machine, not from the host loopback; verify permitted traffic reaches the relay
through nginx stream and that stop closes it.

## Open connections

An open connection to any site of this nginx, for example a WebSocket or a large
download, keeps an old nginx worker running with the routes it was started with.
Foundry never stops an old worker, and no deploy, rollback, configuration change,
restart, `down`, `up`, `stop` or reconcile waits for one. A connection to a service
that Foundry stops ends with that service.

A service behind nginx starts on a new private port. No route that Foundry has seen
since the last boot points to that port, so an old worker cannot reach the service.
Foundry reads the routes of every site before each change of its own routes. It does
not know a route that another site dropped before the first of these readings: an old
connection of that site could then reach a service that Foundry starts on that port.

One case still waits: a service that starts again on a port that nginx has already
used since the last boot. That happens when you start the boot coordinator again by
hand. It waits up to ten seconds for the old workers, then refuses with
`network_old_workers`. After a reboot no port has been used yet, so nothing waits.

Dynamic or DNS upstream references in the nginx configuration make Foundry refuse,
because it cannot prove where nginx sends requests.

## One public port per copy

For two placed `renderer` copies with a topology-declared public TCP listener
named `ingress`, the profile can bind:

```json
{
	"listeners": {
		"renderer.ingress": {
			"ports": [9551, 9552],
			"source_cidrs": ["203.0.113.0/24"],
			"dns": {
				"mode": "external",
				"hostname": "render.example.org",
				"public_addresses": ["203.0.113.10"],
				"proxied": false
			}
		}
	}
}
```

List position selects the ordinal: port 9551 routes to copy 1's private backend,
and port 9552 routes to copy 2's. The list length must equal the placed count.
Ports are unique across the profile, with the existing reserved-port rules.
Each copy gets its own nginx stream server and firewall opening for the selected
addresses and permitted source CIDRs. No shared-port load balancing is inferred.
The topology still owns TLS and authentication policy.

A `public_listener` binding exposes `PublicListener.Ports []deployment.PublicPort`.
Each entry contains `Ordinal int` and `Port uint16`. The slice is ordered and
caller-owned. `PublicListener.Port` remains the first copy's port for existing
singleton callers. Singleton wire records stay unchanged; numbered records add
`ports: [{"ordinal": 1, "port": 9551}, {"ordinal": 2, "port": 9552}]`.
The Go reader also supplies a one-entry `Ports` slice for singleton records.
