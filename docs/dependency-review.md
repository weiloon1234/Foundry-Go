# Dependency review

Root [go.mod](../go.mod) and [go.sum](../go.sum) own runtime versions and checksums.
Use those files for the current direct and indirect requirements rather than
maintaining a second dependency count or version table in prose. Tool versions are
pinned in `tools/gopls.version`, `tools/govulncheck.version` and the root `go.mod`
(Go SDK). The release measurement harness (`tools/measure-release.py`) records the
selected module graph and the hashes of the license, copying, notice and patent
files of the actual build in `dependency-review.json`; each module is marked
`review: required`.

Review every dependency family below when its adapter changes. MIT, BSD-style,
Apache-2.0 and ISC-style licence texts predominate; the inventory preserves the
actual files and does not replace their terms.

| Family | Role and review boundary |
| --- | --- |
| AWS SDK/config/credentials/S3 and Smithy | Existing provider transport, signing, credential chain and S3/R2 support. Retain Apache-2.0 license and supplied notices. Review endpoint, retry and credential behavior with adapter changes. |
| pgx/puddle/pgpass/pgservice | PostgreSQL protocol/pool integration. Root credentials stay private; tests use project-scoped namespaces. Review connection cancellation and transaction ownership. |
| go-redis and its indirect helpers | Redis-backed cache, queues, coordination and realtime. Keep script/atomicity, transport and failover tests together. |
| coder/websocket | Native WebSocket transport. Preserve transport limits, close ownership and origin policy. |
| x/crypto, x/net, x/sys, x/sync, x/text | Existing cryptographic, network, system, concurrency and text primitives. HTTP connection limits reuse x/net's LimitListener instead of adding another implementation. |
| brotli, gen2brain/vpx (WebP), gift, gav1d, x/image | Compression/image decoding and transforms. Malformed media, input dimensions, intermediate size, cancellation and codec-specific limits remain the framework boundary. |
| bluemonday/douceur/css | Existing HTML sanitization; retain the established library rather than introducing a second sanitizer. |
| github.com/yuin/goldmark | Direct dependency for the shared CommonMark/GFM AST reader used by documentation binding, rendering, retirement, references and links. Pure Go with no dependencies of its own. MIT licence, copyright 2019 Yusuke Inuzuka; retain its LICENSE in dependency notice inventories. |
| github.com/nyaruka/phonenumbers/v2 (and indirect google.golang.org/protobuf) | Phone number parsing and validation in `phone`. MIT licence, copyright Trey Tacon and Nyaruka; retain its notice. Review metadata updates and input bounds with adapter changes. |
| TOML, semver, cron | Configuration parsing, plugin requirements and schedule parsing. Review malformed input bounds and compatibility, not only successful examples. |

The gav1d source is a pure-Go AV1/AVIF implementation with architecture-specific
assembly. Its COPYING retains dav1d and libaom notices, and PATENTS is separate;
do not omit it from review or assume an unrelated native shared library is used.
The Go SDK and host C toolchain, when selected by ordinary Go builds, are separate
toolchain inputs and are recorded with the measured profile.

## Development-only tools

[tools/release/go.mod](../tools/release/go.mod) isolates x/mod from runtime
consumers. Packaging uses the maintained module parser, canonical ZIP validator and
`h1:` hashing. The module's ordinary tests and vet are included in `make verify`.
Run its own vulnerability check as well as the packaged runtime/consumer checks.

The existing gopls selection is pinned in [tools/gopls.version](../tools/gopls.version).
The TypeScript compiler and esbuild, which the client acceptance uses to check
minified bundles and tree-shaking, are development-only and pinned with their
lockfile under [tools/typescript](../tools/typescript/package.json); generated
clients have no runtime npm import. Review the selected scanner/gopls/TypeScript tool identities,
their dependency findings and the lockfile integrity before release. Installing
or upgrading a tool is an explicit verification setup step, not a side effect of
the measurement harness.

## Required evidence

Follow the [release checklist](release-checklist.md): verify module integrity in
the isolated candidate cache, retain scanner configuration/database timestamps
and every finding, evaluate reachable vulnerable functions, and fix applicable
issues before acceptance. Retain module-only findings for exposure review rather
than calling them function-level reachability evidence. Repeat affected tests
after upgrades and complete the final source gate. Missing scanner execution,
unsupported toolchains or absent database access leave review incomplete.

Findings from the pinned development tools (gopls, govulncheck) concern a binary
that is not a runtime dependency; they are binary-symbol evidence, not a
source-level reachability analysis. Reassess them when upgrading or rebuilding
the tool. The `golang.org/x/crypto` OpenPGP advisory (GO-2026-5932) is module-wide with no fixed
version: the retained x/crypto primitives are used by auth/encryption, OpenPGP is
outside the implemented surface. Scan results cover known database entries at the time of the
scan, not every future toolchain, platform or application import.

The module archives contain framework/plugin source and the approved MIT license;
they do not vendor dependency source or distribute a linked runtime binary.
Dependency module caches retain original license/notice files. A distributor of
linked applications must retain applicable copyright/license notices, AWS/Smithy
notices and gav1d's BSD COPYING plus separate AOM PATENTS terms. Bundled country
and IANA data provenance is recorded in [the data note](../countries/data/README.md);
the Rust-derived country snapshot has no recorded upstream dataset version.
