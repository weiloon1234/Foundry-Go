# Bootstrap secrets and credential replacement

The private inputs bootstrap accepts and the actions that replace backup keys, age recipients and the Cloudflare DNS token. Operators read it when preparing a host or rotating a credential.

## Bootstrap prompts and secrets

The CLI creates project and instance UUIDs when their files do not exist. Its
public prompts collect the project slug, environment, canonical SSH hostname,
port, runtime environment, public domain, and certificate contact email. Host
inspection discovers the architecture. `deploy/topology.json` must already declare
the application's roles. Bootstrap prints the plan's findings, such as nginx edge,
firewall and tool-upgrade findings, and asks for confirmation before it applies
the digest-bound plan.

Secret prompts do not echo input. Automation supplies private file paths through
these environment variables:

| Variable | File contents |
| --- | --- |
| `FOUNDRY_SECRET_CLOUDFLARE_DNS_TOKEN_FILE` | Zone-scoped Cloudflare token |
| `FOUNDRY_SECRET_BACKUP_S3_FILE` | JSON object with `endpoint`, `region`, `bucket`, `access_key_id`, and `secret_access_key` |
| `FOUNDRY_SECRET_AGE_RECIPIENTS_FILE` | Nonempty JSON array of public age recipients |
| `FOUNDRY_SECRET_APP_STORAGE_FILE` | JSON object with `credentials` and `disks` tables |
| `FOUNDRY_SECRET_ENCRYPTION_FILE` | Optional JSON object with `key_id` and `key` |
| `FOUNDRY_SECRET_CONFIG_FILE` | JSON object of configuration keys and string values. `ACTION=config` takes 1 through 16 keys. Bootstrap takes up to 16 initial application settings, plus declared service secrets, which do not count toward that limit. Release review takes only declared service secrets |

The client sends these values in the JSON request on SSH stdin under `secrets`.
Values never belong in command arguments, tracked profiles, or release archives.
The server records bootstrap intake as root-only mode 0600
`/etc/foundry/instances/<name>/bootstrap-secrets.json`, bound to the instance UUID.
App-readable runtime values are separate from root-only control credentials.
Rerun `make bootstrap` with corrected private inputs while their consuming step
is unfinished: `app_storage` and `configuration` until `configuration`,
`backup_s3` and `age_recipients` until `backup`, and `cloudflare_dns_token` until
`certificate`. Only supplied inputs change. Encryption cannot be replaced through
bootstrap. Once a step completes, use `ACTION=config` or the corresponding
credential replacement command below; missing initialized secrets require recovery.
A rerun after a failed or interrupted apply asks again for the Cloudflare token,
application storage, backup and age inputs. Supply the same values for completed
steps: a different value is refused with `provision_conflict`.

A backup correction preserves the repository cipher passphrase and host/cluster
identity. It is refused if any instance completed `backup`, local history records
backup use or an unresolved attempt, or repository inspection cannot prove an empty
repository. Corrected credentials are inspected through a private temporary
pgBackRest configuration before replacing the selected settings. A destination
change must also prove the old destination empty. DNS correction preserves the
recorded zone and is refused if any instance in that zone completed `certificate`.
These guards prevent a failed new instance from overwriting shared working secrets.

Bootstrap also accepts initial application configuration that the first deploy
needs before any release exists, such as default-admin seed credentials
(`ADMINS__SEED__SUPERADMIN_PASSWORD`). The same key rules as `ACTION=config`
apply. Encryption and storage keys use their own inputs. Interactive bootstrap
asks for it once; leave it blank when the application needs none. Later changes
use `ACTION=config`.

A feature instance refuses `ACTION=config` with `no_release` until its first
release is active. When bootstrap missed a setting that this release requires,
deploy a first release that starts without the setting, for example with a
default in the project's configuration file, and set it afterwards.

When encryption input is absent, the server generates the key ID and 32-byte key
together. Key material uses canonical unpadded base64url. The initial previous-key
table is empty. Recovery identities for age remain in the operator's password
manager or offline custody, never on the production host.

## Credential replacement

A feature instance refuses `dns-token-rotate` with `capability_unavailable`.

All replacement actions require confirmation (`CONFIRM=yes` for reviewed
automation). Use the private input files above; never pass a credential value in
an argument. The host lock and affected instance locks serialize replacements
with deployments and bootstrap. Each affected root-only bootstrap record is
atomically updated, so a later bootstrap with no secrets keeps the replacement.
Do not leave old secret input files selected when rerunning bootstrap: explicit
stale values for completed steps are still refused.

| Action | Private input | Scope and verification |
| --- | --- | --- |
| `backup-keys-rotate` | `FOUNDRY_SECRET_BACKUP_S3_FILE` | Shared backup repository; `pgBackRest check` verifies the new keys |
| `backup-recipients-rotate` | `FOUNDRY_SECRET_AGE_RECIPIENTS_FILE` | Selected instance; immediately uploads and download-checks a fresh encrypted key archive |
| `dns-token-rotate` | `FOUNDRY_SECRET_CLOUDFLARE_DNS_TOKEN_FILE` | Every instance using the recorded Cloudflare zone; zone lookup and renewal dry-runs verify the token |

For example, after preparing a private replacement backup JSON file:

```sh
FOUNDRY_SECRET_BACKUP_S3_FILE=/private/path/backup.json \
  make deploy ENVIRONMENT=production ACTION=backup-keys-rotate
```

Backup key replacement accepts only the existing endpoint, region and bucket.
It preserves the repository cipher passphrase and host/cluster identity. A failed
check restores the previous settings and pgBackRest configuration. Success writes
a fresh recovery archive for every configured instance because those archives
contain repository credentials. A feature instance without a release has nothing to
archive yet. If archive refresh fails after replacement, the
command reports that the keys were replaced and archives remain incomplete;
inspect `ACTION=status` before explicitly retrying the same values.

Recipient replacement keeps old archives untouched. Download a fresh archive and
**prove decryption with the new identity before discarding the old identity**.
Keep identities needed for retained old archives. An archive upload failure leaves
the new recipients selected and reports incomplete archive refresh; inspect status
before retrying. Decryption identities remain off the production host.

DNS token replacement requires a token for the instance's recorded zone. The zone
`.ini` is shared by its instances and is replaced atomically. Renewal dry-runs use
`--no-random-sleep-on-renew`; failure restores the previous token. Repeat a
replacement that was cut off, or run it with another token: a failure then restores
the last token with which a dry-run passed.

Replace application R2 keys with `ACTION=config`, using
`FOUNDRY_SECRET_CONFIG_FILE` to supply `APP__SERVICES__CREDENTIALS` as a JSON string
(or its supported `_FILE` alias). The initial `app_storage` and `configuration`
bootstrap values can correct `app.env` until its `configuration` step completes.
Later applies preserve the selected file; a missing file after `configuration`
completes requires recovery instead of recreation from old bootstrap values.

The CLI reuses one SSH master per invocation, with a 120-second persistence window
and a private per-user control directory under `/tmp`. It closes the master when
the invocation finishes. Connection establishment gets three attempts with a
30-second timeout; keepalives tolerate eight missed replies. Commands are never
automatically replayed. When no connection was made (the address does not resolve, or
the connection is refused or times out), the tool says so, and this request was not
sent. Any other SSH exit 255 means the connection failed or dropped, and
a mutating command's outcome is unknown. Run `ACTION=status` before retrying;
follow the existing reconciliation procedure for an unresolved operation. A profile
without a `host_id` has no status yet: run the same command again.
