# Backups, restore drills and point-in-time recovery

What is backed up, schedules and retention, reconciliation of unknown outcomes, repository credential custody and restore drills. Operators read it when configuring or verifying backups.

## Backups

Backups cover PostgreSQL data (full/differential backups and WAL for point-in-time
recovery) and an age-encrypted key/config archive. Attachments remain in the
application's object storage and are not copied.
The database backup schedule and `ACTION=backup-run` do not capture Redis queues.

pgBackRest provides continuous WAL archiving for the dedicated Foundry cluster.
The cluster sets PostgreSQL's `archive_timeout` to one minute. This bounds how
long active WAL can wait for a segment switch. Recovery depends on which segments
reach the repository. A tool upgrade applies the setting to existing servers
with a reload.

Its S3 repository uses HTTPS with certificate verification, a distinct backup
bucket, and a server-generated repository encryption passphrase. The private
repository binding is `/etc/foundry/backup/repository.json`. pgBackRest reads its
credentials from `/etc/foundry/pgbackrest/foundry.conf`, owned by `foundry-postgres` with
mode 0600. Every instance sharing
the cluster must use the same repository and preserve its passphrase.

One pgBackRest repository path (`/foundry`) belongs to one cluster; a replacement
server either recovers that repository onto a new empty server with
`ACTION=recover` or gets an empty bucket. Until the host's shared backup record
exists in the registry, every `backup.configure` (and any pre-use destination
change) lists `/foundry` without decrypting it: an empty path proceeds; a
non-empty path with no saved repository settings refuses with
`backup_repository_not_empty` before writing `/etc/foundry/backup/repository.json`;
and a non-empty path with saved repository settings proceeds only if pgBackRest
reads its stanza metadata with this host's saved passphrase, otherwise refusing
with `backup_repository_not_empty` (naming the bucket and `/foundry`, directing
the operator to supply an empty bucket or, if the path holds a previous server's
backups, recover them onto a new empty server). A failed listing refuses
conservatively: first creation and reruns return `backup_repository_unhealthy`,
while a pre-use correction returns `backup_repository_conflict` (or
`backup_configuration_conflict` when recipients also change). Once the shared
backup record exists in the registry, later runs skip the listing. Encrypted key archives
under `keys/<instance-id>/` use unique UUIDv4 object names checked individually
on upload and are never auto-selected by listing, so objects left by another
host or instance do not collide with or block new archives.

The first successful deploy takes an initial full database backup and an encrypted
key/config archive when backups are configured and no backup has completed. This
runs after activation succeeds, for both standard and feature instances. Bootstrap
only configures backups and schedules. Feature archives include the selected
deployment.

The backup owner saves its operation UUID as `state.backup.initial_operation_id`
before starting. Retried deployments reuse that UUID. An uncertain outcome requires
explicit reconciliation as described below. A failed initial backup leaves the
deployment successful, records the backup attempt, and returns a `backup_missing`
warning. Once any backup completes, later deployments skip this initial backup.
Rollback does not trigger it.
Use `ACTION=status make deploy` and check `state.backup.last_complete_id` to verify
completion.

`ACTION=report make deploy` reports `backup_missing` when backups are configured
but no completed backup is recorded, with the command to create one
(`ACTION=backup-run BACKUP_KIND=full make deploy`).

The installed schedule runs a full database backup on Sunday at 02:00 UTC and
a differential backup daily at 05:00 UTC. If no base backup exists, the first
differential request takes a full backup. Each database run also archives each
configured instance's keys and configuration. These two timers use persistence
and up to ten minutes of jitter. Retention is cluster-wide and time-based. `repo1-retention-full-type=time` and
`repo1-retention-full=35` retain full backups for 35 days, with their differential
backups and required WAL, to cover at least 28 days of PITR. Per-instance bundle
counts never control expiration. Profiles may omit `backup_policy` or select
`interval_hours: 24`, `full_retention_days: 35`, and `pitr_days: 28`.

Bootstrap writes `APP__FEATURES__ATTACHMENTS__CONFIG__CLEANUP_GRACE=72h` with the
storage configuration; raise it through a configuration change when needed.
A database restore older than the application's attachment cleanup grace may
reference objects the application has already removed. Backups do not read or
require this setting.

`ACTION=backup-run` creates a completed receipt after the database backup and
age-encrypted key/config archive succeed. The receipt contains `backup_id`,
`pgbackrest_label`, `key_archive`, completion time, and configuration revision;
a recovery bundle also records its named `restore_point`. The archive contains
the instance configuration and referenced files, including active and retained
keys and repository recovery material. The archive includes
`recovery/instance.json`: the nonsecret registry entry with topology, profile,
allocations excluding UID and GID, and `release_commit` for the running release.
For standard recovery from an archive without this member, use
the application's `deploy/topology.json` and the HTTP port in `app.env`. Only public age recipients are stored
on the host. `rclone` uploads and verifies only the encrypted key/config archive.
`ACTION=backup-configure` accepts `backup_s3` and `age_recipients`; application
storage credentials remain part of bootstrap runtime configuration.

Before pending migrations, the lifecycle checks the latest full or differential
backup. If it is less than 24 hours and 40 minutes old, the lifecycle reuses it: the daily
backup starts up to ten minutes late and may need 30 minutes. Otherwise it
takes a differential, or a full when the repository has no base. It then creates
a named PostgreSQL restore point and forces WAL archival. Migrations do not
create an extra full backup each time.

A [feature instance](host-capabilities.md) does this while its site is open, so a backup
storage that does not answer ends the deploy and nothing else. The key archive of that point
describes the release that was running. After the deploy, the lifecycle archives the keys and
the deployment again, because a recovery of the migrated database needs the new release. When
that upload fails, the deploy still succeeds and returns the warning `key_archive_outdated`:
run `ACTION=backup-run make deploy` when the storage answers again. The next scheduled backup
does it too.

A bundle records its database point and key archive separately under its
operation UUID. Completed phases survive retries. Unknown outcomes require
explicit reconciliation. The host report considers a completed bundle fresh
when its database point is younger than the 24-hour backup interval plus ten
minutes of timer jitter and the 30-minute backup deadline, and its configuration
revision matches the current revision.
A new key archive cannot make an old database point fresh.

Each scheduled database run has a separate journal beneath
`/etc/foundry/backup/operations/`. A failed bundle retains its evidence and does
not block the next scheduled database backup or other instances' components.
Instance journals live beneath `/var/lib/foundry/private/instances/<name>/backups/`.
Use the registered bundle's `lib/backup.py` as root for explicit reconciliation:

```sh
python3 -I /usr/local/lib/foundry/current/lib/backup.py reconcile INSTANCE_UUID OPERATION_UUID
python3 -I /usr/local/lib/foundry/current/lib/backup.py reconcile-scheduled OPERATION_UUID
```

If the database outcome is unknown, inspect pgBackRest's inventory and append the
original completed label to the command. Reconciliation checks that label against
the recorded inventory and operation time window, then checks WAL availability.
It never takes another database backup under the unknown operation. A named
restore point with an unknown outcome remains unresolved because recreating the
same name would make recovery ambiguous. After investigating an unprovable outcome, append `--abandon` instead of a
label to preserve its evidence and prevent further reuse. Abandonment does not
claim rollback or absence of uploaded data. Start a new recovery operation. Unknown key or object uploads are copied and checked
again only during explicit reconciliation. Existing completed components remain
selected.

### Repository credential custody

The Foundry cluster and pgBackRest run as the dedicated `foundry-postgres` OS
account. PostgreSQL's `archive_command` invokes `pgbackrest archive-push` directly
as that account with the Foundry configuration, as `pgbackrest check` requires.
If the archive command cannot be rebound during
an upgrade, reconcile the pending upgrade to restore WAL archival. The shared distro `postgres` account receives no
repository credential access.

Repository credentials and the encryption passphrase stay in private files.
They are absent from process arguments and environments. Restore drills use the
same pgBackRest configuration. Root-run rclone commands use temporary mode-0600
configuration files. The encrypted off-host key archive includes the repository
recovery material.

The tool upgrade itself rebinds the owned backup services and timers and the
live `archive_command`. When backups are configured, its plan lists a PostgreSQL reload
if the archive command changes, the cluster lacks `archive_timeout`, the HBA
policy changes, or its publication is unfinished. The plan and PostgreSQL
preparation share these comparisons; the plan token binds this
effect. The upgrade verifies systemd's loaded commands and PostgreSQL's live
setting before clearing the upgrade operation. If the rebind fails, the upgrade
stays pending. Resume it with the original bundle.

### Who can delete the backups

The server itself deletes old backups, so its storage key has the right to delete. Root on
the server, and everybody who has this key, can delete the database backups and the key
archives. Encryption keeps them from reading the archives, not from deleting them.

- Keep to the [rules for the backup bucket](deployment-storage.md): one for each server, apart
  from the files of the application. Give the server a key that reaches only the objects of
  that bucket, never one that can also change the settings of a bucket.
- Lock the objects below `keys/` at the storage provider, for example with a
  [bucket lock](https://developers.cloudflare.com/r2/buckets/bucket-locks/) of Cloudflare R2.
  The tool writes each of them once, under a name of its own, and never changes or deletes one.
  A key that reaches only objects cannot lift the lock. You cannot delete a locked object
  earlier either, so choose the time of the lock with care.
- Do not lock `/foundry`, the path of the pgBackRest repository. pgBackRest writes
  `backup.info` again after each backup and deletes expired backups, and a lock refuses both.
- For the database, keep a second copy that this server cannot reach. Let another machine
  copy the bucket with a key that can only read, into a storage with a different key, and
  keep some earlier states there: a plain mirror also deletes what was deleted here. A
  provider with versioning and object lock can keep the earlier states in the bucket itself.
  Reading them needs [`repo-target-time`](https://pgbackrest.org/configuration.html) of
  pgBackRest 2.54 or later, which the recovery of Foundry does not set.
- To recover from the second copy, put the objects into an empty bucket under the same names,
  and the address, the name and the key of that bucket into
  `recovery/pgbackrest-repository.json` of the decrypted key archive. Then follow
  [the recovery](deployment-recovery.md).

The Foundry tools set up neither the lock nor the second copy, and their tests do not cover
them. Rehearse the recovery from the second copy before you rely on it.

### PITR and restore drills

`ACTION=restore-drill BACKUP_ID=<completed UUID>` restores into a newly owned
`/var/lib/foundry/postgresql/drills/<drill ID>/` cluster. Optional `TARGET_TIME`
selects a timestamp with timezone for PITR, such as `2026-11-02T07:55:00Z`. Without a timestamp, the drill uses
the receipt's named pre-migration point or its first consistent recovery point.
The drill pauses WAL replay at the selected target and checks the database
catalog. Its PostgreSQL instance listens only on a private Unix socket and uses
peer authentication as `foundry-postgres`; it has no TCP listener or app roles running.

The drill persists its identity, paths, target, and phase before allocation.
Retries with the same backup and target options reattach to that drill. The
restore command and PostgreSQL replay each use a named systemd service. The
drill uses a fresh configuration, HBA, and service unit. It cannot overwrite
live data or start application schedulers. Successful temporary resources are
removed only after both services have stopped, their main PIDs are zero, and
their cgroups contain no processes. Retained or failed drills preserve their
paths and phases for inspection. Interrupted restore allocation can be retried
only after proving process exit for those same owned resources.

Database drill success does not establish business invariants, age decryption,
or an atomic snapshot across database and objects. Recovery acceptance must
retrieve and decrypt the key archive with an operator-held age identity, verify
its members, and replay a timestamp-bounded row change. Keep the release artifact and operator recovery identities independently
recoverable. Use [replacement-host recovery](deployment-recovery.md) to rebuild a managed server.
The drill does not rebind host identity or change traffic routing.
