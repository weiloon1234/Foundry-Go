"""A server command that ends before any one of its changes is finished by the same command again."""
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import uuid

import test_backup
import test_capacity
import test_certificates
import test_nginx_connections
import test_packages
import test_postgres
import test_redis_acl
import test_reserved_ports
import test_rotations
import test_upgrades
from interruption_support import Ended, Interruption, Snapshot, sweep
from test_backup import LABEL, backup
from test_capacity import capacity
from test_nginx_connections import nginx_connections
from test_rotations import certificates, runtime_config, upgrades
from contracts import DeployError


class ServerInterruptionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.folder = Path(temporary.name)

    def fixture(self, tests):
        fixture = tests()
        self.addCleanup(fixture.doCleanups)
        fixture.setUp()
        return fixture

    def sweep(self, host, command, recover, *others, **options):
        sweep(self, host, self.folder / uuid.uuid4().hex, command, recover, *others, **options)

    def rotation(self, action, name, value):
        """A server with two instances, and one request that replaces a credential of it."""
        fixture = self.fixture(test_rotations.RotationTests)
        host = fixture.host
        token = host.paths.p("/etc/foundry/cloudflare/zones/" + "a" * 32 + ".ini")
        entries = [fixture.entry] if name == "age_recipients" else list(fixture.registry["instances"].values())

        def used():
            """The keys that pgBackRest, the upload of an archive and Certbot would use now."""
            lines = dict(line.split("=", 1) for line in host.paths.p(backup.CONFIG).read_text().splitlines() if "=" in line)
            return (lines["repo1-s3-key-secret"], backup._repository_settings(host)["secret_access_key"], token.read_text().split()[-1])

        def replace(value=value):
            fixture.request(action, name, value)
            for entry in entries:
                self.assertEqual(value, runtime_config._read_bootstrap_secrets(host, entry)[name])
        return fixture, replace, used

    def rotated(self, action, name, value):
        fixture, replace, used = self.rotation(action, name, value)

        def again():
            replace()
            now = used()
            self.assertEqual(now[0], now[1])
            if name != "age_recipients":
                self.assertIn(value["secret_access_key"] if name == "backup_s3" else value, now)
            self.assertEqual([], list(fixture.host.paths.p("/etc/foundry/cloudflare/zones").glob("*.proven")))
        self.sweep(fixture.host, replace, again, fixture)

    def refused(self, action, name, value, other):
        """A second try with a key that does not work leaves one that worked, also after an interrupted first try."""
        fixture, replace, used = self.rotation(action, name, value)
        host, run, before = fixture.host, fixture.command, used()

        self.proven = False

        def accept(args, **options):
            result = run(args, **options)
            self.proven = self.proven or "pgbackrest" in args or args[0] == "certbot"
            return result

        def first():
            self.proven = False
            replace()

        def refuse(args, **options):
            if "pgbackrest" in args or args[0] == "certbot":
                raise DeployError("command_failed", "The provider refuses this key.")
            return run(args, **options)

        def fails():
            with patch.object(host, "run", refuse), self.assertRaises(DeployError):
                replace(other)
            now = used()
            self.assertEqual(now[0], now[1])
            self.assertIn(now, (before, after) if self.proven else (before,))
        start = Snapshot(host, self.folder / "start", fixture)
        replace()
        after = used()
        self.assertNotEqual(before, after)
        start.restore()
        host.run = accept
        self.sweep(host, first, fails, fixture)

    def accept_the_token(self):
        self.enterContext(patch.object(certificates, "_resolve_zone", return_value="a" * 32))
        self.enterContext(patch.object(certificates, "_identity_ready"))
        self.enterContext(patch.object(certificates, "_renewal_ready"))

    def test_backup_keys(self):
        self.accept_the_token()
        place = {"endpoint": "https://backup.example.invalid", "region": "auto", "bucket": "backups"}
        new = {**place, "access_key_id": "new-access", "secret_access_key": "new-secret"}
        self.rotated("backup-keys-rotate", "backup_s3", new)
        self.refused("backup-keys-rotate", "backup_s3", new, {**place, "access_key_id": "bad-access", "secret_access_key": "bad-secret"})

    def test_backup_recipients(self):
        self.rotated("backup-recipients-rotate", "age_recipients", ["age1" + "b" * 58])

    def test_dns_token(self):
        self.accept_the_token()
        self.rotated("dns-token-rotate", "cloudflare_dns_token", "new-token-canary-" * 3)
        self.refused("dns-token-rotate", "cloudflare_dns_token", "new-token-canary-" * 3, "bad-token-canary-" * 3)

    def test_capacity(self):
        fixture = self.fixture(test_capacity.TransitionTests)

        def again():
            result = fixture.apply()
            self.assertEqual(capacity.postgres(4096), result["capacity"]["postgresql"])
            self.assertEqual("complete", capacity._load(fixture.host)["phase"])
            self.assertEqual(result["capacity"], fixture.host.effective)
            self.assertEqual(result["capacity"], {name: fixture.host.read_registry()["shared"][name]["capacity"] for name in ("postgresql", "redis")})
        self.sweep(fixture.host, fixture.apply, again)

    def test_nginx_connections(self):
        for limit in (1024, 65536):
            with self.subTest(limit=limit):
                fixture = self.fixture(test_nginx_connections.NginxConnectionsTests)
                host = fixture.host(limit=limit)

                def change():
                    return nginx_connections.apply(host, 4096, nginx_connections.plan(host, 4096)["plan_token"])

                def again():
                    change()
                    self.assertTrue(nginx_connections.plan(host, 4096)["noop"])
                    self.assertIn("worker_connections 4096;", host.paths.p(nginx_connections.MAIN).read_text())
                    self.assertFalse(host.paths.p(nginx_connections.CANDIDATE).exists())
                    self.assertGreaterEqual(host.limit, 8192)
                    self.assertIn(["systemctl", "reload", "nginx"], host.commands)
                self.sweep(host, change, again)

    def test_tools(self):
        fixture = self.fixture(test_upgrades.UpgradeTests)
        fixture.install()
        candidate = fixture.root / "candidate"
        shutil.copytree(fixture.source, candidate)
        (candidate / "lib/candidate.py").write_text("# another bundle\n")
        later = fixture.root / "later"
        shutil.copytree(candidate, later)
        (later / "lib/later.py").write_text("# the update after it\n")
        host, operation, digest = fixture.host, str(uuid.uuid4()), upgrades.tool_bundle(candidate)[2]
        reviewed = upgrades.plan_upgrade(host, candidate)["plan_token"]

        def update():
            return upgrades.apply_upgrade(host, candidate, reviewed, operation)

        def again():
            update()
            self.assertEqual((digest, None), (host.registry["tools"]["bundle_sha256"], host.registry["tools"]["upgrade_operation"]))
            upgrades._installed(host, host.registry["tools"])
            self.assertEqual("tools/" + digest, str(host.paths.p(upgrades.HOST_PATHS["current"]).readlink()))
            self.assertEqual([digest], [path.name for path in (host.paths.tools / "tools").iterdir()])
            self.assertFalse(upgrades.plan_upgrade(host, candidate)["upgrade"])
            following = upgrades.plan_upgrade(host, later)
            self.assertEqual("succeeded", upgrades.apply_upgrade(host, later, following["plan_token"], str(uuid.uuid4()))["outcome"])
        # The files of a bundle are copied one by one in the same way: one of each folder stands for the others.
        self.sweep(host, update, again, moments=("registry-before", "intent.json", "host.py", "manage.py", "admission.service", "manifest.json",
                                                 "symlink", "replace current", "unlink", "prune"))

    def backups(self):
        fixture = self.fixture(test_backup.BackupTests)
        fixture.objects, fixture.stanza, fixture.labels, run = set(), None, [], fixture.run_command

        def simulated(args, **options):
            args = list(map(str, args))
            if "pgbackrest" not in args:
                return run(args, **options)
            config = Path(next(value.split("=", 1)[1] for value in args if value.startswith("--config="))).read_text()
            cipher = next(line for line in config.splitlines() if line.startswith("repo1-cipher-pass="))
            output = ""
            if args[-1] == "repo-ls":
                output = json.dumps({".": {"type": "path"}, **({"archive": {"type": "path"}} if fixture.stanza else {})})
            elif args[-1] == "stanza-create":
                self.assertIn(fixture.stanza, (None, cipher))
                fixture.stanza = cipher
            elif args[-1] == "info":
                self.assertEqual(fixture.stanza, cipher)
                output = json.dumps([{"name": backup.STANZA, "status": {"code": 0}, "backup": [
                    {"label": label, "type": "full", "timestamp": {"start": at, "stop": at}} for label, at in fixture.labels]}])
            elif args[-1] == "backup":
                import time
                fixture.labels = [*fixture.labels, (f"20261101-02000{len(fixture.labels)}F", int(time.time()))]
            else:
                self.assertIn(args[-1], ("check", "expire"))
            return subprocess.CompletedProcess(args, 0, output + "\n", "")
        fixture.host.run = simulated
        return fixture

    def test_first_setup_of_backups(self):
        fixture = self.backups()
        cluster, host = fixture._fresh_configure_fixture(), fixture.host
        identity = fixture.entry["profile"]["instance_id"]
        self.enterContext(patch.object(backup, "_cluster", return_value=cluster))
        self.enterContext(patch.object(backup.packages, "install_missing"))
        self.enterContext(patch.object(backup.postgres, "cluster_settings", side_effect=lambda *args: dict(cluster)))
        self.enterContext(patch.object(backup.postgres, "prepare"))

        def configure():
            registry = host.read_registry()
            backup.configure(host, registry, registry["instances"][identity])

        def again():
            configure()
            saved = host.read_registry()
            self.assertEqual(backup.STANZA, saved["shared"]["backup"]["stanza"])
            self.assertEqual(backup.CONFIG, saved["instances"][identity]["backup"]["destination_ref"])
            self.assertEqual([backup.CONFIG], ["/" + str(path.relative_to(host.paths.root)) for path in host.paths.p(backup.CONFIG_DIR).iterdir()
                                               if not path.name.startswith(".")])
            backup.run_backup(host, saved["instances"][identity], str(uuid.uuid4()))
        self.sweep(host, configure, again, fixture)

    def test_backup(self):
        fixture = self.backups()
        cluster, host = fixture.cluster(), fixture.host
        fixture.stanza = "repo1-cipher-pass=" + fixture.repository["cipher_pass"]
        backup._cluster_owned_directory(host, "/etc/foundry/pgbackrest") if not host.paths.p(backup.CONFIG_DIR).exists() else None
        backup._install_configuration(host, cluster)
        operation = str(uuid.uuid4())

        def run():
            return backup.run_backup(host, fixture.entry, operation)

        def again():
            journal = backup._operation_path(host, fixture.entry, operation)
            started = journal.exists() and json.loads(journal.read_text())["components"]
            if started and not backup._receipt_path(host, fixture.entry, operation).exists():
                try:
                    result = run()
                except DeployError as error:
                    self.assertEqual("backup_outcome_unknown", error.code)
                    if fixture.labels:
                        result = backup.reconcile_backup(host, fixture.entry, operation, fixture.labels[-1][0])
                    else:
                        result = backup.run_backup(host, fixture.entry, str(uuid.uuid4()))
            else:
                result = run()
            self.assertEqual("complete", result["status"])
            state = host.load_state(fixture.entry)["backup"]
            self.assertEqual(("complete", result["backup_id"]), (state["last_attempt_outcome"], state["last_complete_id"]))
            backup.run_backup(host, fixture.entry, str(uuid.uuid4()))
            self.assertEqual([], [path.name for path in host.paths.root.rglob("*") if path.name in ("keys.tar", "rclone.conf")])
        self.sweep(host, run, again, fixture)

    def test_credentials_of_a_new_instance(self):
        fixture = self.fixture(test_rotations.RotationTests)
        host, entry = fixture.host, fixture.entry
        folder = host.paths.instance_config(entry["name"])
        for path in folder.iterdir():
            if path.name != "secrets.json":
                path.unlink()
        entry["provisioning"].update(state="preparing", completed_steps=[])
        host.write_registry(fixture.registry)
        host.secrets = {"backup_s3": fixture.repository, "age_recipients": fixture.recipients, "cloudflare_dns_token": fixture.token}

        def setup():
            fixture.replay(fixture.project, fixture.profile)

        def again():
            setup()
            secrets, values = json.loads((folder / "secrets.json").read_text()), runtime_config.parse_env((folder / "app.env").read_text())
            self.assertIn(secrets["database_password"], "".join(values.values()))
            self.assertIn(secrets["redis_password"], "".join(values.values()))
            self.assertEqual("ready", host.read_registry()["instances"][entry["profile"]["instance_id"]]["provisioning"]["state"])
        self.sweep(host, setup, again, fixture)

    def test_restore_test(self):
        for retain in (False, True):
            with self.subTest(retain=retain):
                self.restore_test(retain)

    def restore_test(self, retain):
        fixture = self.backups()
        cluster, host, operation = fixture.cluster(), fixture.host, str(uuid.uuid4())
        backup._write_private(host, backup._receipt_path(host, fixture.entry, operation),
                              {"instance_id": fixture.entry["profile"]["instance_id"], "status": "complete", "pgbackrest_label": LABEL})
        fixture.running, simulated = set(), host.run

        def run(args, **options):
            args, output = list(map(str, args)), None
            if args[0] == "systemctl" and args[1] in ("start", "stop", "show", "is-failed"):
                unit = args[-1] if args[1] in ("start", "stop") else args[2]
                if args[1] == "start":
                    fixture.running = fixture.running | {unit}
                    if unit.endswith("-prepare.service"):
                        data = Path(host.paths.p(backup.postgres.CLUSTER_HOME + "/drills")) / unit.split("-")[2] / "data"
                        data.mkdir()
                        (data / "postgresql.auto.conf").write_text("restore_command = 'pgbackrest archive-get %f %p'\n")
                elif args[1] == "stop":
                    fixture.running = fixture.running - {unit}
                elif args[1] == "is-failed":
                    return subprocess.CompletedProcess(args, 1, "", "")
                elif args[1] == "show" and "ActiveState" in args[-1]:
                    active = unit in fixture.running
                    output = (f"LoadState=loaded\nActiveState={'active' if active else 'inactive'}\nSubState={'exited' if active else 'dead'}\n"
                              f"Result=success\nExecMainStatus=0\nMainPID=0\nControlGroup=\n")
            elif "psql" in args:
                output = fixture.entry["allocations"]["database"] + "\n100\n" if "pg_catalog" in options["input"] else "t\n"
            return simulated(args, **options) if output is None else subprocess.CompletedProcess(args, 0, output, "")
        host.run = run

        def restore():
            with patch.object(backup, "_cluster", return_value=cluster), patch.object(backup, "_info", return_value=[{"label": LABEL, "info": {"size": 1}}]), \
                    patch.object(backup, "_recovery_limits", return_value="max_connections = 100\n"):
                return backup.restore_drill(host, fixture.entry, operation, retain=retain)

        def again():
            result = restore()
            self.assertEqual(("complete", retain), (result["status"], result["retained"]))
            self.assertEqual("complete", host.load_state(fixture.entry)["backup"]["restore_drill"]["status"])
            self.assertEqual({result["unit"]} if retain else set(), fixture.running)
            self.assertEqual(retain, Path(result["data_path"]).exists())
            self.assertEqual(retain, Path(result["unit_path"]).exists())
        self.sweep(host, restore, again, fixture)

    def test_first_certificate(self):
        fixture = self.fixture(test_certificates.CertificateTests)
        host, identity, run = fixture.host, fixture.entry["profile"]["instance_id"], fixture.run_command
        fixture.entry["certificate"]["zone_ref"] = None
        host.write_registry(fixture.registry)
        host.owned_write(host.paths.instance_config(fixture.entry["name"]) / "bootstrap-secrets.json",
                         json.dumps({"instance_id": identity, "cloudflare_dns_token": "zone-private-token-" * 3}), mode=0o600)
        self.enterContext(patch.object(certificates, "_resolve_zone", return_value="a" * 32))
        self.enterContext(patch.object(certificates.packages, "install_missing"))

        def issue(args, **options):
            result = run(args, **options)
            if list(args[:2]) == ["certbot", "certonly"]:
                entry = host.read_registry()["instances"][identity]
                live, archive = (host.paths.p(f"{certificates.CONFIG_DIR}/{name}/{entry['profile']['domain']}") for name in ("live", "archive"))
                for folder in (live, archive):
                    folder.mkdir(parents=True)
                for name in ("cert", "chain", "privkey", "fullchain"):
                    (archive / (name + "1.pem")).write_text("fixture")
                    (live / (name + ".pem")).symlink_to(archive / (name + "1.pem"))
                host.owned_write(certificates._renewal_path(host, entry), "\n".join(
                    f"{name} = {live / name}.pem" for name in ("cert", "chain", "privkey", "fullchain"))
                    + "\n[renewalparams]\nauthenticator = dns-cloudflare\ndns_cloudflare_propagation_seconds = 60\n"
                    + f"dns_cloudflare_credentials = {certificates._credentials(host, entry)}\nrenew_hook = {certificates.RELOAD_HOOK}\n")
            return result
        host.run = issue

        def provision():
            registry = host.read_registry()
            certificates.provision(host, registry, registry["instances"][identity])

        def again():
            provision()
            entry = host.read_registry()["instances"][identity]
            self.assertEqual("ready", certificates.inspect(host, entry)["state"])
            self.assertIn("certificate", entry["provisioning"]["completed_steps"])
            self.assertIsNotNone(entry["certificate"]["last_renewal_check_at"])
            self.assertEqual(1, len([args for args, _ in fixture.calls if args[:2] == ["certbot", "certonly"]]))
        self.sweep(host, provision, again, fixture)

    def test_packages(self):
        for default in (False, True):
            with self.subTest(default=default):
                fixture = self.fixture(test_packages.PackageTransactionTests)
                host, packages = fixture.host, test_packages.packages
                host.new_main, name = default, "postgresql-16" if default else "new"
                host.candidates = {name: "1"}

                def again():
                    packages.install_missing(host, [name])
                    host.new_main, host.candidates = False, {**host.candidates, "later": "1"}
                    packages.install_missing(host, ["later"])
                    self.assertEqual(("complete", "restored"), tuple(packages._load(host)[key] for key in ("state", "policy_state")))
                    self.assertFalse(host.paths.p(packages.POLICY).exists())
                    self.assertEqual({package: test_packages.installed() for package in ("foreign", name, "later")}, host.inventory)
                    if default:
                        self.assertIn("\nmanual", host.paths.p("/etc/postgresql/16/main/start.conf").read_text())
                self.sweep(host, lambda: packages.install_missing(host, [name]), again)

    def test_reserved_ports(self):
        fixture = self.fixture(test_reserved_ports.ReservedPortTests)
        host, reserved_ports = fixture.host, test_reserved_ports.reserved_ports

        def install():
            reserved_ports.install(host, fixture.registry)

        def again():
            host.commands = []
            install()
            self.assertTrue(fixture.path.exists())
            self.assertEqual([["systemctl", "daemon-reload"], ["systemctl", "enable", "--now", reserved_ports.UNIT]], host.commands)
        self.sweep(host, install, again)

    def test_postgresql(self):
        fixture = self.fixture(test_postgres.PostgreSQLTests)
        host, postgres = fixture.host, test_postgres.postgres
        host.write_registry(fixture.registry)
        self.enterContext(patch.object(postgres.packages, "install_missing"))
        self.enterContext(patch.object(postgres, "_verify_settings"))
        self.enterContext(patch.object(postgres, "_psql", return_value=subprocess.CompletedProcess([], 0, "0\n", "")))
        run = host.run

        def created(args, **options):
            result = run(args, **options)
            if args[0] == "pg_createcluster":
                host.clusters = f"16 foundry 55432 down foundry-postgres {postgres.CLUSTER_HOME}/16/foundry /var/log/postgresql/foundry.log\n"
            elif args[0] == "pg_dropcluster":
                host.clusters = ""
            elif list(args[:2]) == ["systemctl", "start"]:
                host.clusters = host.clusters.replace(" down ", " online ")
            return result
        host.run = created

        def prepare():
            registry = host.read_registry()
            postgres.prepare(host, registry)

        def again():
            prepare()
            self.assertEqual("ready", host.read_registry()["shared"]["postgresql"]["state"])
        start = Snapshot(host, self.folder / "start")
        self.sweep(host, prepare, again)

        # The next try removes the unfinished cluster first, and can end before any one of its changes too.
        def leave():
            with self.assertRaises(Ended), Interruption(host, created_at).watch():
                prepare()
        start.restore()
        whole = Interruption(host)
        with whole.watch():
            prepare()
        created_at = next(number for number, label in enumerate(whole.changes, 1) if "pg_createcluster" in label) + 1
        start.restore()
        leave()
        self.sweep(host, prepare, again)

    def test_redis(self):
        fixture = self.fixture(test_redis_acl.RedisServicePreparationTests)
        host, redis_acl = fixture.host, test_redis_acl.redis_acl
        host.saved_registry = fixture.registry

        def prepare():
            import copy
            redis_acl.prepare(host, copy.deepcopy(host.saved_registry))

        def again():
            prepare()
            self.assertEqual("ready", host.saved_registry["shared"]["redis"]["state"])
            self.assertTrue(host.active)
        self.sweep(host, prepare, again)


if __name__ == "__main__":
    unittest.main()
