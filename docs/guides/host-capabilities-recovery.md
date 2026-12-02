# Host capabilities: backup and replacement-host recovery

Backup coverage and replacement-host recovery for feature instances, including numbered copies. Operators read it when backing up or recovering a feature instance.

## Backup and replacement-host recovery

The backup owner archives PostgreSQL and the age-encrypted configuration tree.
Feature archives also retain the selected deployment, resolution, selection and
release declaration in `recovery/instance.json`. The canonical archived `app.env`
comes from the selected runtime resolution, including its effective HTTP allocation.
Recovery requires the environment, allocation metadata and resolution to agree;
the bootstrap environment does not override the selected port. Declared service-secret snapshots
must follow the configuration owner's contract beneath the instance configuration
tree: current values are root-owned 0640 for the isolated instance group, and the
secret index stays 0600. Recovery restores this access before runtime and storage
readers run, while leaving unreferenced historical snapshots private.
The archive reader checks their paths and the descriptor's identities. Immutable
configuration sources, binaries and artifacts still come from the retained release
archive. Keep that exact archive available off-host.

Backups record systemd's actual enabled roles, rather than the registry's cached
observation. Takeover preserves that enabled set and applicable maintenance holds;
held roles and their dependents stay stopped. An empty enabled set stays stopped.

A bundle's `status: complete` means its supported backup components succeeded.
`coverage.complete_instance_coverage` separately describes service-state coverage:

- `disposable` state is excluded and does not block coverage.
- `local-unprotected` produces `service_state_unprotected`, naming the role, and
  blocks complete coverage. Takeover refuses these roles until an explicit local
  state restoration contract exists. Acknowledging the state policy is not proof
  of restoration.
- `external` records its declared `recovery_owner`. Naming the owner delegates
  recovery of that state; it does not claim Foundry copied or restored it. Older
  declarations without an owner retain `service_state_external_owner_required`
  and cannot claim complete coverage.

Configuration-only receipts never claim complete instance coverage. Database
restore drills use an isolated PostgreSQL Unix socket, start no custom services,
and open no TCP or UDP listener. Their verification does not claim service-state
recovery, key decryption or application invariants.

Recovery rehearsal selects HTTP and its prerequisite closure. Custom roles outside
that closure remain stopped. An unsafe prerequisite refuses with
`recovery_rehearsal_dependency` and its role name. A custom HTTP prerequisite must
declare `recovery_rehearsal_safe: true`; the default is false. Built-in background
dependencies remain refused. Each selected custom role receives systemd
`IPAddressDeny=any` and `IPAddressAllow=localhost`. Its fixed runtime helper reads
back the effective unit policy and verifies attached ingress and egress cgroup BPF
programs before dispatch. Missing support, permissions or matching policy refuses
with `network_confinement`. Only IPv4/IPv6 loopback is allowed; public routes stay
closed. HTTP rehearsal behaves as for an ordinary application, and legacy rehearsal is
unchanged. The systemd policy follows the
[IP filtering contract](https://www.freedesktop.org/software/systemd/man/255/systemd.resource-control.html#IPAddressAllow=).

The recovery owner accepts the existing typed `RecoveryPublicBinding` through its
`recovery_public_binding` argument. It requires every source public listener,
unchanged hostname, port, transport and address families, explicit new addresses,
the source binding digest, source and target identities, deployment digest and
operation UUID. Rehearsal rejects this argument. The source descriptor remains
immutable; the effective replacement profile is separate, token-bound evidence.
For external DNS, after confirmed old-server stop and private takeover health, recovery emits exact
DNS-only A/AAAA instructions. `external_pending` and `external_observed` are
separate from host readiness. Recursive answers never prove provider ownership or
complete traffic cutover. Managed DNS follows the
[owned record cutover contract](host-capabilities-public-listeners.md#managed-cloudflare-dns).

Replacement recovery verifies the original archive/commit, installs its
packages and artifacts, proves the graph stopped with ingress closed, and restores
exact archived enablement and maintenance holds. Activation never migrates or
seeds restored data. It validates the schema and current credentials, then starts
the selected graph with admission checks and independent failed-start cleanup.
An empty enabled set stays stopped. Repeated completion checks freshly verify
release/configuration identity, process admission, private health and exposure.
An interrupted activation keeps its cleanup obligations and refuses blind replay.

For feature takeover with public listeners, set
`FOUNDRY_RECOVERY_PUBLIC_BINDING_FILE` to a JSON file containing the complete
`RecoveryPublicBinding` above. The client uses its operation and target-host UUIDs,
validates it against the archived metadata, and sends the identical object to plan
and apply. Resume with the same file and inputs. Successful takeover persists the
server's validated effective `profile_update`; rehearsal never saves a profile.
The original declaration stays in the archive, including after later backups.

## Back up and recover numbered copies

Backup `service_state` coverage has one entry per custom copy. Multi-copy entries
add `ordinal` and `persistent_state_paths`; singleton entries keep their existing
shape. Each copy receives its role's state policy. `local-unprotected` remains
unprotected, and external state still requires its declared recovery owner.

Takeover plans preserve each copy's enablement and holds. Recovery starts copies
in dependency order, after every required prerequisite copy is ready. A held
prerequisite also holds its dependent copies. Rehearsal includes all copies of
its selected safe prerequisite roles and keeps public exposure closed.

Restore drills report each numbered copy's state paths from the selected backup
with `restored: false`. Database PITR does not restore local service files or start
custom services. Disposable caches remain disposable; the drill does not claim
complete instance coverage.
