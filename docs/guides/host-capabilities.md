# Host capabilities

Foundry-Go deploys an application and custom services, single-instance or in numbered
copies. Hosts and clients must meet the floor in [tool protocol and upgrades](deployment-releases.md#tool-protocol-and-upgrades). The framework
installs declared distribution packages, verifies
pinned artifacts, prepares service-local configuration and bundle views, and
starts roles through admission in readiness order. Applications receive typed
bindings to private endpoints and executables. Public TCP uses nginx stream and
source-filtered UFW rules; opening follows whole-set health verification. Restart,
boot admission, reports, logs and whole-instance stop are integrated.

This guide describes topology schema 2 and profile schema 3. Topology schema 1
remains supported for ordinary applications. Systemd enablement
is authoritative. The application declarations and binding API are compatible.
Every feature in this guide is available to hosts and clients at the floor, including
outbound PROXY protocol, managed Cloudflare DNS, numbered copies, copy-scoped secrets,
and config trees. A deployment selection stores the protocol client floor as its
`minimum_generation`; only recovery compares that stored value with a generation: it refuses, with `host_upgrade_required`, an archive whose stored value is above the host tools generation.
Tools upgrades advance and verify the boot coordinator before publishing any of
these registry or profile shapes. A stale pin refuses application-state writes.
See the [deployment guide](deployment.md) for SSH setup, credentials, project
identity, HTTP certificates and the ordinary application release layout.

<a id="agent-entry"></a>
## Agent entry

- [Check capabilities and limitations](host-capabilities-operations.md#recipe-preview)
- [Declare the app and relay](host-capabilities-declarations.md#recipe-declarations)
- [Connect a Wayland compositor and consumer](host-capabilities-private-listeners.md#recipe-unix-sockets)
- [Load application bindings](host-capabilities-declarations.md#recipe-bindings)
- [Prepare and operate the host](host-capabilities-operations.md#recipe-host)
## Task files

Read the row for your task and the file it names. Each file works alone and links the others where it depends on them. Ordinary instances (topology schema 1) use the [deployment guide](deployment.md) alone.

| Task | File |
| --- | --- |
| What is supported or refused; server-action matrix; prepare and operate the host; maintenance holds | [host-capabilities-operations.md](host-capabilities-operations.md) |
| Recover a closed health failure; diagnose a helper refusal; start-receipt bounds | [host-capabilities-troubleshooting.md](host-capabilities-troubleshooting.md) |
| Back up and recover a feature instance onto a replacement host | [host-capabilities-recovery.md](host-capabilities-recovery.md) |
| Declare the app and relay; load bindings in the application | [host-capabilities-declarations.md](host-capabilities-declarations.md) |
| Look up a topology or profile field | [host-capabilities-reference.md](host-capabilities-reference.md) |
| Expose public TCP: PROXY v1, managed or external DNS, Docker NAT, one port per copy | [host-capabilities-public-listeners.md](host-capabilities-public-listeners.md) |
| Unix sockets; loopback-confined roles | [host-capabilities-private-listeners.md](host-capabilities-private-listeners.md) |
| Secret configuration templates; release-carried artifacts | [host-capabilities-service-files.md](host-capabilities-service-files.md) |
| Numbered copies | [host-capabilities-copies.md](host-capabilities-copies.md) |
| Shared file directories | [host-capabilities-shared-directories.md](host-capabilities-shared-directories.md) |
| Rehearse locally | [host-capabilities-rehearsal.md](host-capabilities-rehearsal.md) |

