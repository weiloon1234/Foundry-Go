# Recovering onto a replacement host

Rehearsal and takeover of an existing instance on an empty replacement server. Operators read it when a server is lost or a backup must be proven.

## Recovering onto a replacement host

Keep the existing project and environment profile. Download and decrypt the key
archive on your Mac, then extract it into a private directory. Keep the age private
identity outside that directory and off every server. Recovery reads the decrypted
files and streams them over SSH stdin. It never requests the age private identity.

Choose a new, empty Ubuntu server with the backup's PostgreSQL major: Ubuntu 24.04
provides PostgreSQL 16, and Ubuntu 26.04 provides PostgreSQL 18. Follow [Prepare a new server](deployment.md#prepare-a-new-server)
before recovery. The release must
match the server architecture and the restored schema. `RELEASE` accepts the same
retained version or `build` selection as deployment. In both modes, recovery runs
the selected release's own `migrate:status` and refuses pending migrations,
applied migrations unknown to the release, or changed/incomplete history. It
never runs migrations or seeds. Key archives record the running release's commit
in `recovery/instance.json`; a schema refusal names that commit. For an archive
without it, the commit is reported as unknown. After takeover, upgrade through
normal `make deploy`, which takes its own recovery point before migrations.

Before starting roles, recovery records the selected release.
Interrupted startup reuses that record for the same approved archive;
the instance is marked healthy only after readiness succeeds. No additional operator
step is required.

To prove the backup while the old server remains alive, run:

```sh
ENVIRONMENT=production ACTION=recover \
  RECOVER_HOST=replacement.example.com RECOVER_MODE=rehearsal \
  FOUNDRY_RECOVERY_DIR=/absolute/private/decrypted-backup \
  RELEASE=<retained-version> make bootstrap
```

`RECOVER_MODE` is required and has no default. Personal SSH prompts work as in
bootstrap. The replacement uses the profile's SSH port. Optional `TARGET_TIME`
selects a timestamp with timezone, such as `2026-11-03T07:55:00Z`. Without a target,
recovery selects the latest completed backup and replays available archived WAL.
A time target selects the last backup that completed at or before that time and
requires WAL through the target.

`recover-plan` is read-only. It rejects existing Foundry registries, resources and
accounts, unsupported operating systems, and missing or mismatched recovery
members. The plan binds the source archive, release, profile, mode, target and
framework bundle to a token. Apply first installs only the `pgbackrest` package
and its required dependencies through the existing guarded package installer.
It then uses `info` with a private temporary configuration to inspect the repository.

If no completed backup exists, or its PostgreSQL major differs from the target,
apply refuses before creating accounts, a registry, databases or other services.
It deletes the temporary credentials and records the refusal in
`/var/lib/foundry-recovery/operation.json`. The package transaction and journal
remain. Recreate the server on the matching Ubuntu release before trying again.

A **rehearsal** restores the database with archiving off, creates new local PKI and
Redis, and starts only HTTP on localhost. It does not issue a public certificate,
install backup timers, start workers or the scheduler, or write to the backup
repository. Its registry state is `rehearsal`; deploy and other mutations refuse
that state. The local profile keeps its original host. A rehearsal cannot be
promoted to takeover. Recreate the server to take over.

Before a **takeover**, stop the old server. Two servers archiving to the same
repository can corrupt recovery. Then run:

```sh
ENVIRONMENT=production ACTION=recover \
  RECOVER_HOST=replacement.example.com RECOVER_MODE=takeover \
  CONFIRM_OLD_SERVER_GONE=yes \
  FOUNDRY_RECOVERY_DIR=/absolute/private/decrypted-backup \
  RELEASE=<retained-version> make bootstrap
```

Without `CONFIRM_OLD_SERVER_GONE=yes`, takeover requires the typed confirmation
`OLD SERVER STOPPED`. `CONFIRM=yes` confirms the printed plan only; it does not
replace the old-server confirmation.

Takeover restores and promotes PostgreSQL, enables WAL archiving, and runs
`pgbackrest check`. It rebuilds local PKI, Redis ACLs, role units and nginx, and
issues a certificate using the recovered Cloudflare token. HTTP starts and passes
readiness before workers and the scheduler start. After all roles are ready,
the tool completes a full database backup and an encrypted key archive, then
enables the normal backup timers.

The instance UUID, database and role names, passwords, encryption keys, and
repository cipher passphrase survive recovery. The replacement gets a new host
UUID, cluster ownership token, CA and service certificates. Its registry records
`recovered_from`. On takeover success, the tool updates `host.address` and
`host.host_id` in the local environment profile. **Commit that profile change and
point DNS at the new server.** DNS is the remaining manual traffic-cutover step.

Repeat the same command with the same recovery folder and release to resume an
interrupted operation. Keep `.deploy/recovery/<instance UUID>.json`; it retains
the operation and replacement host UUIDs and the selected release archive. A
retry reuses that archive, including when the original command used `RELEASE=build`.
The marker is removed after confirmed success and the takeover profile update,
so a completed rehearsal can be followed by takeover on a new empty server.
Completed phases stay completed, and readiness is checked again before backup
and completion. An
active restore attaches to its existing systemd unit. A lost restore completion
record or an uncertain backup outcome never triggers an automatic new restore or
backup. Inspect the private recovery journal and the relevant service or backup
journal. Backup uncertainty uses the reconciliation commands documented in [backups](deployment-backups.md).
An unprovable restore requires recreating the target.

Recovery restores PostgreSQL and configuration. Redis starts empty. Attachments
remain in the existing application bucket; a database target older than attachment
cleanup grace can reference removed objects. Readiness and table comparisons do
not prove application-specific invariants, existing ciphertext decryption, or
large-database restore times. Verify those against representative application data
before routing production traffic.

Replacement-host recovery installs the current tool generation on an empty target. For existing
hosts, follow the [tool upgrade procedure](deployment-releases.md#tool-protocol-and-upgrades).

## Plan a move

When the old server still works, do most of the move before anybody waits for it. The site is
away from step 4 until step 8.

1. **Days before:** rehearse the recovery on a new server, as above. It proves the backup,
   the release and your age identity, and it shows how long your database takes to restore.
   Then recreate that server, because a rehearsal cannot become a takeover, and
   [prepare it](deployment.md#prepare-a-new-server) again.
2. **A day before:** lower the lifetime (TTL) of each DNS record that names the old server
   directly. A record that Cloudflare proxies needs no change: visitors keep the addresses of
   Cloudflare.
3. **While the site still serves:** take a full backup with
   `ENVIRONMENT=production ACTION=backup-run BACKUP_KIND=full make deploy`. Download and decrypt
   the `key_archive` that its receipt names. Do this before any `ACTION=down` or `ACTION=stop`:
   the archive of a [feature instance](host-capabilities.md) records which roles are paused or
   disabled, and the takeover leaves these roles off.
4. **In a quiet hour:** end the arrival of new work, but let the worker run:

   ```sh
   ENVIRONMENT=production ACTION=stop ROLE=scheduler make deploy
   ENVIRONMENT=production ACTION=stop ROLE=http make deploy
   ```

   A feature instance whose worker requires `http` refuses the second command with
   `service_dependents`, and nothing stops. Then leave HTTP running until the next step.
   `ACTION=down` does not help here, because a paused worker reserves no job.
5. Redis does not move. A job that is still in a queue is lost, and so is everything else that
   the application keeps only there. Look at each queue with the application's
   [`jobs stats`](jobs-operations.md). When none has a waiting, delayed, blocked or leased job,
   stop everything with `ENVIRONMENT=production ACTION=stop make deploy`. While HTTP runs, a
   visitor can still add a job in the last moment.
6. Wait two minutes. PostgreSQL sends its last changes to the backup storage up to one minute
   after they were made. Then power the old server off.
7. Run the takeover on the new server, without `TARGET_TIME`. It restores the newest backup and
   then every change that was archived after it.
8. Point DNS at the new server, and check the site. The certificate does not depend on this
   step, so you can do it as soon as the old server is off. Visitors then reach the new server
   when its release is ready, before the full backup at the end of the takeover is complete.

The [table of the commands](deployment-releases.md#what-visitors-see-during-a-command) has the
time of a takeover with an almost empty database.
