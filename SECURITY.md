# Security policy

## Supported versions

| Version | Support |
| --- | --- |
| v1, newest release | Security and other corrections |
| v0.x | Not supported. Move to v1.0.0, which has the runtime source of v0.69.0 |

A correction ships in a new v1 patch or minor release, never by changing a
published tag; pin the newest v1 release to receive it. After a later major is
released, the previous major receives security and data-loss corrections for 90
days. This policy does not promise a response time. The
[compatibility policy](docs/compatibility.md#release-lines) owns the release
lines and what each release may contain.

## Report privately

Use [GitHub private vulnerability reporting](https://github.com/weiloon1234/Foundry-Go/security/advisories/new)
for this repository. Include the affected revision, reproducible steps or a small
private test, expected/actual behavior, impact and deployment prerequisites.
Do not include working credentials or unrelated personal/customer data.

Do not open a public issue containing exploit details. Coordinate disclosure and
fix validation privately with the maintainer. A report should distinguish a
framework defect from an application trust boundary or unsafe deployment option.

## Continuous checks

The repository workflow (`.github/workflows/verify.yml`) runs existing framework, consumer,
backend, editor/client and security gates on changes and a weekly schedule.
Third-party actions are pinned to reviewed commits, workflow permissions are
read-only, and checked-out credentials are not persisted. Ephemeral CI services
use only runner-local test data; production secrets are not required.

`make security-check` uses explicitly selected installed tools and preserves the
actual scanner findings. It fails on affected function findings, tool/incomplete
output errors, and npm vulnerabilities. Module/package-only reports remain in
its evidence for review. Scans cannot prove the absence of unknown defects.
