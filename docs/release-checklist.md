# Release checks

Repeat these checks for each release; existing
evidence does not imply that a later source revision or provider account passed.

The repository uses the approved [MIT license](../LICENSE). Publishing, tagging,
committing, pushing, merging and production deployment remain operator actions.
The local candidate tooling performs none of them.

## Release line and version

Choose the version from the [release lines](compatibility.md#release-lines) rule
before the gate:

- Use the next patch for corrections. A correction can include a required forward migration.
- A compatible addition (an exported declaration, an optional configuration key,
  a forward migration, a higher deploy tools generation): the next minor.
- Anything a v1 release may not contain does not ship on v1. It waits for the
  next major line, which the owner opens.

After the next major line opens, land a correction on `main` first, apply the
same change to `release/v1`, run the gate on that branch and tag the v1 patch
from it.

## Corrections in copied code

An application owns the code that it copied from the Starter or from a guide, so a new
pin does not correct it. When a security or data-loss defect in such code is corrected,
list it in the next release's `CHANGELOG.md` entry under "What needs a look before the
upgrade", also when no file of the framework changed. Start it with
`**Security fix.** Application code:` or `**Data-loss fix.** Application code:` and name
the exact edit.

## Source and compatibility gate

Finish the milestone's source, tests, consumers and documentation first. Confirm
the [compatibility policy](compatibility.md) describes any changed
API or persisted/wire format. Keep all module Go requirements aligned with root
[go.mod](../go.mod). Regenerate owned output with the candidate generator, then
format and run the consolidated verification/fix rounds. Do not hand-edit
generated files or discard their ownership manifests.

The final source must pass `make verify`, required PostgreSQL/Redis integration,
relevant race/fuzz/fault suites, all compiler rejection/editor scenarios and the
real TypeScript HTTP/realtime contract gate. Existing project services and unique
non-destructive test namespaces supply integration infrastructure. Record exact
commands, source hashes, tool versions, failures/fixes and final results. A skipped
required backend or editor check does not pass its acceptance requirement.

Review [storage certification](guides/storage.md). Repeat the live provider cases
after changes to signing, transport, multipart, ownership or provider behavior;
otherwise state that no live provider check ran for this source. Never claim a
later account or provider check from historical evidence. Real-account email sends
are not part of the gate; local SMTP/TLS and provider contract fixtures are the
email evidence.

## Changelog section

`foundry upgrade` prints what a project has to look at from `CHANGELOG.md`, so every
release section has this list, before its other lists:

```text
What needs a look before the upgrade:

- **Behaviour change.** What happens now, what happened before, and what to do.
- **Upgrade step.** What to run or change by hand.
```

Each item begins with one of the classes of the
[compatibility policy](compatibility.md#corrections). Input that is refused now
belongs in the same list, as **Input rejection.**, and changed deploy tools are
an **Upgrade step.** When nothing needs a look, write the line `Nothing.` below the
heading. `make docs-check` holds this shape for every section after v1.6.0 and for
the list of an `Unreleased` section that has one.

## Retired-names baseline

The retired-names check compares the current API inventory with the recorded release.
`make generate` records signatures, and `make generate-check` checks the inventory
against source and the release baseline. Keep the recorded API and the signatures of
the internal and unexported types it names on v1.

In the same commit that renames the `CHANGELOG.md` heading `Unreleased` to
`vX.Y.Z`, and before tagging, record the new baseline.

```sh
go run ./internal/cmd/exportsurface --release vX.Y.Z
```

The command refuses a malformed tag, a tag whose major the module path does not serve,
and a tag lower than the recorded release. On a stable line, when the module path
serves the recorded major at v1 or later, it refuses removed or renamed declarations,
changes to their declaration kind, and changes to recorded signatures, even with a
ledger entry. It also checks that previously recorded ledger entries are retained.
On a new major line, a removal or kind change requires a ledger entry. After these
checks pass, the command rewrites
`internal/retirement/release/exported-surface.txt`,
`internal/retirement/release/retired-names.txt` and
`internal/retirement/exported-surface.txt` from the current tree, so the next
release's removals are measured against this one. Review the diff of all three files,
then commit them with the heading change; tag that commit. A test compares the
baseline's version with the newest released heading of `CHANGELOG.md`, so a heading
without the baseline, or the baseline without the heading, fails in that commit and its
CI. Do not run it for any other purpose: the baseline is the last release, not the
working tree.

## Declarations without a doc comment

Report in the release notes how many declarations `internal/apicomment/uncommented.txt`
lists (`go run ./internal/cmd/apicomments` prints the number). The file only
shrinks and the target is an empty file. It may hold only lines of the copy recorded at the
last release, so the release commit records the new copy: in the same commit that renames
the `CHANGELOG.md` heading `Unreleased` to `vX.Y.Z`, and before tagging, run:

```sh
go run ./internal/cmd/apicomments --release vX.Y.Z
```

The command refuses a malformed tag and any staging file the check refuses, then rewrites
`internal/apicomment/release/uncommented.txt` from the staging file. Review the diff (it can
only have lost lines), then commit it with the heading change. A test compares the copy's
version with the newest released heading of `CHANGELOG.md`, as it does for the retired-names
baseline. The first recorded copy is a starting point written under the label of the newest
released version at the time; the next `--release vX.Y.Z` replaces it. Do not run it for any other
purpose.

## Private packaged consumer gate

[tools/release](../tools/release) is an independent development module using
Go's maintained `golang.org/x/mod` module parser, ZIP validator and module hashing.
It adds no runtime dependency to Foundry-Go. `make verify` includes its tests and
the Python harness tests. Module checksums remain committed alongside its go.mod.

After final generation, prepare a new private output directory:

```sh
cd tools/release
go run . --root ../.. --out ../../.cache/release-candidate-24 \
  --version v0.0.0-candidate.24
```

The example is a synthetic local candidate version, not a chosen public release.
Select a new unused output path for every attempt. The packager refuses existing
destinations, copies rather than edits source modules, and produces:

- Canonical framework, base-plugin and dependent-plugin module ZIPs, `.mod` and
  `.info` records behind a private file module proxy.
- A full independent consumer and two smaller consumers. The ordinary and
  configured consumers share the [production profile](../tests/fixtures/consumer/productionprofile).
  The configured consumer also includes the configured startup and localization
  sources. All use candidate requirements with local replacements removed.
- A separate Go-way consumer, with the same candidate requirement
  rewriting and ownership-manifest preservation.
- SHA-256 source/archive inventories and Go `h1:` archive hashes. Generated
  ownership manifests and the root license remain in the packages.

Hidden configuration, caches, credentials files, dependency trees, Git metadata
and nested modules are excluded. Unexpected non-source files and symbolic links
fail packaging. Explicitly review new asset types before extending that policy.
The policy is a file boundary, not a universal secret detector: review selected
source and artifact content as well. A failed preparation may leave an incomplete
private directory; it is not an accepted candidate and is never overwritten.

Run the [native measurements](guides/developer-resource-measurements.md) against
that directory. The harness pins `GOTOOLCHAIN=local`, so pass `--go` the binary of
the root `go.mod` `toolchain` (for example `$(GOTOOLCHAIN=<toolchain> go env GOROOT)/bin/go`);
an older local SDK makes the scan report that SDK's fixed standard-library advisories. Downloads and builds use a new module cache, `GOWORK=off`, no
local replacement, the candidate file proxy, and the public Go proxy for third
party dependencies. The root and plugin versions must match the candidate, every
dependency directory must be inside that isolated module cache, `go mod verify`
must pass, and the generated-source hashes must remain reproducible. The ordinary
fixture runs query compilation without starting services; the configured fixture
boots named memory caches and a loopback HTTP kernel, checks a request and drains
its resources. Format-3 manifests add the Go-way consumer to those three profiles; historical
format-2 and format-1 manifests remain readable. 

The artifacts prove private package consumption without the workspace or Rust
sibling. They do not prove that a public tag exists or that a public proxy has
ingested it. Go module ZIPs intentionally exclude nested test modules, so the
repository gate runs against the checkout; the packaged consumer gate runs
against downloaded candidate modules.

## Dependency and security review

Record the complete selected module graph, Go SDK, gopls build identity, native
platform, and dependency license file hashes. Review root direct dependencies,
transitive provider/client dependencies, tool-only modules, native components and
the TypeScript development lockfile. Check retained license/notice obligations
before distribution; unclassified or missing license files require review.

Use an explicitly selected, existing `govulncheck` binary against the packaged
framework and independent consumer. Retain its JSON configuration and findings;
JSON mode can exit successfully while reporting vulnerabilities. The measurement
harness fails on reported function-level findings and leaves all findings for
review. Investigate reachability and fix applicable findings, then rerun affected
checks and the final gate. An unavailable/incompatible scanner or unreachable
database is an incomplete review, never a clean scan. A scan covers known
database entries at that time, not all possible vulnerabilities.

The scanner follows the [Go vulnerability workflow](https://go.dev/doc/security/vuln/).
No dependency is automatically upgraded or scanner installed by the harness.
Record any approved upgrade, its reason, compatibility impact and validation.

## Current client contracts

Run `make publish-client-contracts` to refresh
`tests/fixtures/consumer/clientcontracts/testdata/current-contracts` after a reviewed
contract change. Review its artifacts and ownership manifests together.
`make datatable-contracts` compares current generation with this baseline. Git tags retain release history; releases do not copy the baseline.

## Final acceptance and handoff

Publish measured conditions and results, explicit omissions, rolling-upgrade
instructions and the [operations runbook](guides/production-operations.md).
Perform one complete framework-wide implementation audit after verification;
batch its fixes, repeat affected checks and complete a final full gate. Preserve evidence and give the operator a concrete
source/artifact result to review before any publication or deployment.
