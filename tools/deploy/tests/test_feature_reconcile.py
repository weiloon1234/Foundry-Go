"""ACTION=reconcile after an operation that ended in any phase: publish what it had reviewed, start nothing."""
from contextlib import contextmanager, nullcontext, redirect_stderr
import io
import json
import os
import shutil
import subprocess
import uuid
from unittest.mock import Mock, patch

from test_contracts import storage_fixture
from test_feature_wiring import (TOOLS, FeatureWiringFixture, admission, c, edge, feature_network, lifecycle, manager,
                                 operations, release, services, shared_directories, upgrades)
import feature_maintenance
import report
import runtime_config
from acceptance_steps import REFUSED, Steps, unmigrated
from test_release import backup_repository, configure_scheduled_backup

LIVE, FAILED, CORRECTED = (f"2026111{day}T000000Z-abcdef12" for day in (6, 7, 8))
SECRET, TOKEN = "FOUNDRY_SERVICE_SECRET__RELAY_TOKEN", "APP__TEST__TOKEN"


class PowerLoss(BaseException):
    """The executor and its cleanup are gone, as after a reset of the host."""


@contextmanager
def failing(owner, name, when=lambda *args, **options: True, error=c.DeployError("injected_failure", "Injected.")):
    """Fail the first matching call only, so that cleanup and reconciliation meet a working host."""
    original, spent = getattr(owner, name), []
    def call(*args, **options):
        if not spent and when(*args, **options):
            spent.append(True)
            raise error
        return original(*args, **options)
    with patch.object(owner, name, side_effect=call, **({"autospec": True} if isinstance(owner, type) else {})):
        yield


class ReconcileFixture(FeatureWiringFixture):
    def registered(self):
        return self.host.read_registry()["instances"][self.profile["instance_id"]]

    def request(self, action, **kwargs):
        # As the local command: the host's profile, whatever the last build has placed.
        entry = self.host.read_registry()["instances"].get(self.profile["instance_id"]) if self.host.paths.registry.exists() else None
        if entry is not None:
            self.profile = entry["profile"]
        return super().request(action, **kwargs)

    def build(self, version, **options):
        """The release before the failed one has a worker. The failed one drops it and adds a scheduler."""
        self.build_archive(version=version, independent=True, application_content=version.encode(),
                           **{"worker": version == LIVE, "scheduler": version != LIVE, **options})

    def live(self, *, public=False, configuration=None, **options):
        self.build(LIVE, public=public, **options)
        if public:
            self.configure_firewall()
        self.bootstrap(**({"secrets": {"configuration": configuration}} if configuration else {}))
        self.assertEqual(self.deploy()["status"], "healthy")

    def bootstrap(self, **arguments):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True, **arguments)

    def deploy(self, **arguments):
        return self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive), **arguments)

    def migrating(self, version):
        """This release has a pending migration. The one before it accepts the resulting schema."""
        run, applied = self.host.run, []
        def command(args, **options):
            result = run(args, **options)
            if "migrate" in args:
                applied.append(True)
            return result
        self.enterContext(patch.object(self.host, "run", side_effect=command))
        self.enterContext(patch.object(release, "migration_status",
                                       side_effect=lambda host, entry, path, **options: path.name == version and not applied))
        self.enterContext(patch.object(release.backup, "recovery_point", return_value="dump"))
        self.enterContext(patch.object(release.backup, "archive_migrated_release", return_value=[]))

    def command(self, *words, **options):
        """One failing application command."""
        return failing(self.host, "run", lambda args, **kwargs: set(words) <= set(args), **options)

    def second_revision(self, *error):
        """Fail between the environment file of a new configuration and its registry entry."""
        return failing(self.host, "journal", lambda registry, entry=None: entry is not None and entry["configuration_revision"] == 2, *error)

    def failed_deploy(self, failure):
        with failure, redirect_stderr(io.StringIO()):
            return self.refused("injected_failure", "activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))

    def reviewed(self, **secrets):
        """Review the built release with the secret it needs; return the arguments of its activation."""
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        plan = self.request("release-plan", **arguments, secrets={"configuration": secrets})
        return {**arguments, "plan_token": plan["plan_token"]}

    def refused(self, code, action, **arguments):
        with self.assertRaises(c.DeployError) as refusal:
            self.request(action, **arguments)
        self.assertEqual(refusal.exception.code, code)
        return refusal.exception.detail

    def store(self):
        return admission.AdmissionStore(self.host, self.profile["instance_id"])

    def state(self):
        return self.host.load_state(self.registered())

    def attempt(self):
        return self.state()["last_attempt"]

    def owner(self):
        return self.store().cleanup_records()[self.attempt()["operation_id"]]["status"]

    def running(self):
        return {identity.role for _, _, identity in self.host.running.values()}

    def configure(self, key, value):
        with patch.object(release.backup, "archive_keys"):
            return self.request("config-set", secrets={"configuration": {key: value}}, confirm=True)

    def setting(self, key):
        return c.parse_env((self.host.paths.instance_config(self.registered()["name"]) / "app.env").read_text()).get(key)

    def observable(self):
        """Every command that only looks answers for an instance that waits for its reconcile."""
        observed = self.request("status")
        self.assertEqual(observed["instance"].get("deployment_selection"), self.registered().get("deployment_selection"))
        self.assertTrue(all(row["ActiveState"] in ("active", "inactive") for item in observed["services"].values()
                            for row in item.get("copies", [item])), observed["services"])
        self.assertTrue(self.request("logs")["logs"])
        self.assertTrue(report.collect_report(self.host)["projects"][0]["instances"])
        return observed

    def program(self, role):
        inventory = lifecycle.load(self.host, self.registered())[2]
        return inventory.specs[inventory.identity(role)].executable

    @contextmanager
    def changed(self, name):
        """Somebody changes a file on the server, and puts it back."""
        path = self.host.paths.p(name)
        content, mode = path.read_bytes(), path.stat().st_mode
        def write(value):
            path.chmod(0o755)
            path.write_bytes(value)
            path.chmod(mode)
        write(content + b"changed")
        yield
        write(content)

    @contextmanager
    def deleted(self, name):
        path, aside = self.host.paths.p(name), self.host.paths.root / "deleted"
        mode = path.parent.stat().st_mode
        path.parent.chmod(0o755)
        path.rename(aside)
        yield
        aside.rename(path)
        path.parent.chmod(mode)

    def reboot(self, refusal="admission_pending", *, nginx=True):
        """A new kernel boot: every process and everything below /run is gone, and boot starts what it may."""
        self.host.running.clear()
        shutil.rmtree(self.host.paths.p(edge.RUNTIME) / self.profile["instance_id"])
        shutil.rmtree(self.store().runtime)
        self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), str(uuid.uuid4()))
        feature_network.prepare_boot(self.host)
        boot, opener = services.admission_units(self.profile["instance_id"])
        with patch.object(self.host, "nginx", nginx):
            self.run_coordinator(boot, refusal=None if nginx else refusal)
            self.run_coordinator(opener, refusal=refusal)

    def rollback(self, target):
        current = self.request("status")["live_version"]
        arguments = {"target": target, "expected_current": current, "operation_id": str(uuid.uuid4())}
        plan = self.request("release-plan", **arguments)
        return self.request("rollback", **arguments, plan_token=plan["plan_token"], confirm=True)

    def reconcile(self, version, *, unfinished=False, status="stopped"):
        """Reconcile, and prove that it published the release without a start or an application command."""
        before, started = len(self.host.commands), len(self.host.started)
        kept = dict(self.host.running)
        result = self.request("reconcile", confirm=True)
        self.assertEqual((result["status"], result["version"], result["release_unfinished"]), (status, version, unfinished))
        self.assertEqual(self.owner(), "complete")
        self.assertEqual(self.host.running, kept if status != "stopped" else {})
        self.assertEqual(len(self.host.started), started)
        for command in self.host.commands[before:]:
            self.assertFalse({"start", "restart", "migrate", "migrate:status", "db:seed", "down", "up"} & set(command), command)
        self.published(version)
        return result

    def published(self, version):
        """The registry, the live link, the units and their enablement all name one release."""
        entry = self.registered()
        _, selection, inventory, _ = lifecycle.load(self.host, entry)
        self.assertEqual(entry["deployment_selection"], c.record_document(selection))
        self.assertEqual(entry["profile"], inventory.profile.projection())
        self.assertEqual(entry["configuration_revision"], inventory.resolution.private_revision)
        self.assertEqual(release.current_version(self.host, entry), version)
        self.assertEqual(self.state()["current"]["version"], version)
        generations = services.installed_generations(self.host, entry)
        units = {unit: generation.resolution for unit, generation in generations.items() if "-admission-" not in unit}
        self.assertEqual(set(units), set(inventory.units.values()))
        origins = self.store()._retained_records(inventory.resolution)
        for name, unit in inventory.units.items():
            self.assertEqual(units[unit], origins.get(name, {}).get("resolution_id", inventory.resolution.id))
        self.assertEqual({unit for unit in self.host.enabled if unit in units},
                         {inventory.units[name] for name in c.unit_selection_identities(inventory.profile.instance_id, selection.enabled_roles)})
        self.assertFalse(any(unit in self.host.enabled for unit in self.host.enabled - set(units)
                             if unit.startswith(("foundry-http@", "foundry-worker@", "foundry-scheduler@", "foundry-app-"))))
        self.assertNotIn("network_selection", {item["code"] for item in report.collect_report(self.host)["problems"]})


class FailedDeployTests(ReconcileFixture):
    """A deploy that fails at each of its steps, and the way back to the release before it."""

    def failed_step(self, phase, failure):
        self.live(public=True)
        self.migrating(FAILED)
        self.build(FAILED, public=True)
        detail = self.failed_deploy(failure)
        self.assertIn(f"failed in phase {phase} and stopped its services", detail)
        self.assertIn("run ACTION=reconcile", detail)
        self.assertEqual((self.attempt()["phase"], self.owner(), self.running()), (phase, "closed", set()))
        self.observable()
        self.assertIn("ACTION=reconcile", self.refused("operation_cleanup_pending", "restart"))
        complete = phase in ("switch", "health")
        self.reconcile(FAILED, unfinished=not complete)
        self.assertTrue(self.request("reconcile", confirm=True)["unchanged"])
        if complete:
            self.assertEqual(self.request("restart")["status"], "healthy")
            self.assertEqual(self.running(), {"http", "relay", "scheduler"})
        else:
            self.assertIn("migrations and seeding", self.refused("release_unfinished", "restart"))
        self.assertEqual(self.rollback(LIVE)["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.published(LIVE)
        self.assertEqual((self.state()["previous"] or {}).get("version"), FAILED if complete else None)
        commands = len(self.host.commands)
        self.assertEqual(self.deploy()["status"], "healthy")
        # A deploy that ended before its seeding owes it still; a complete one is only selected again.
        self.assertEqual(any("db:seed" in command for command in self.host.commands[commands:]), not complete)
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})
        self.published(FAILED)

    def test_withdrawal(self):
        self.failed_step("validation", failing(feature_network, "withdraw"))

    def test_stop(self):
        self.failed_step("validation", failing(lifecycle, "stop_units"))

    def test_shared_directories(self):
        self.failed_step("validation", failing(shared_directories, "discard"))

    def test_closure(self):
        self.failed_step("validation", failing(feature_network, "close"))

    def test_redis_grants(self):
        self.failed_step("redis", failing(release, "widen_redis_grants"))

    def test_removal_of_a_dropped_role(self):
        self.failed_step("redis", failing(lifecycle, "remove_copy_runtime"))

    def test_unit_installation(self):
        self.failed_step("redis", failing(lifecycle, "install_units"))

    def test_migration(self):
        self.failed_step("migration", self.command("migrate"))

    def test_seeding(self):
        self.failed_step("seed", self.command("db:seed"))

    def test_selection_history(self):
        self.failed_step("switch", failing(lifecycle, "record_selection"))

    def test_live_link(self):
        self.failed_step("switch", failing(release, "switch_to"))

    def test_enablement(self):
        self.failed_step("switch", failing(lifecycle, "apply_enablement"))

    def test_start(self):
        self.failed_step("health", failing(self.host, "start"))


class RecoveryPointTests(ReconcileFixture):
    """The recovery point before a migration is taken while the release before it still serves."""

    def pending(self):
        self.live(public=True)
        self.migrating(FAILED)
        self.build(FAILED, public=True)
        return dict(self.host.running), len(self.host.commands)

    def unchanged(self, running, commands):
        self.assertEqual(self.host.running, running)
        self.assertFalse([command for command in self.host.commands[commands:] if {"stop", "migrate", "db:seed"} & set(command)])
        self.assertEqual((self.state()["status"], self.state()["current"]["version"]), ("healthy", LIVE))
        self.published(LIVE)

    def test_a_failed_recovery_point_keeps_the_site_open(self):
        before = self.pending()
        for phase, owner, name in (("backup", release.backup, "recovery_point"), ("validation", release, "migration_status")):
            with self.subTest(name):
                with patch.object(feature_network, "withdraw", side_effect=AssertionError("the site was closed")):
                    detail = self.failed_deploy(failing(owner, name))
                self.unchanged(*before)
                self.assertEqual((self.attempt()["phase"], self.attempt()["outcome"], self.owner()), (phase, "failed", "complete"))
                self.assertEqual("Nothing was stopped or switched." in detail, phase == "backup")
                self.assertNotIn("ACTION=reconcile", detail)
                self.refused("operation_reconcile_unavailable", "reconcile", confirm=True)
        # Every command works at once, and the same release follows when the repository answers again.
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.deploy()["status"], "healthy")
        self.published(FAILED)

    def test_an_interrupted_recovery_point_keeps_the_site_open(self):
        running, commands = self.pending()
        with failing(release.backup, "recovery_point", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.deploy(operation_id=str(uuid.uuid4()))
        self.assertEqual((self.attempt()["phase"], self.attempt()["outcome"]), ("backup", "running"))
        self.observable()
        self.assertIn("ACTION=reconcile", self.refused("operation_cleanup_pending", "restart"))
        result = self.request("reconcile", confirm=True)
        self.assertEqual((result["status"], result["version"], result["release_unfinished"]), ("healthy", LIVE, False))
        self.unchanged(running, commands)
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.state()["previous"]["version"], LIVE)

    def test_a_cleanup_after_an_interrupted_recovery_point_stops_nothing(self):
        # The time limit of the operation ends its executor, and systemd runs the cleanup.
        running, commands = self.pending()
        with failing(release.backup, "recovery_point", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.deploy(operation_id=str(uuid.uuid4()))
        pin = self.host.operation_pin
        with patch.dict(os.environ, INVOCATION_ID=pin["invocation_id"]):
            self.assertEqual(operations.run("operation-cleanup", pin), 0)
        self.assertEqual((self.owner(), self.host.running), ("closed", running))
        self.request("reconcile", confirm=True)
        self.unchanged(running, commands)

    def test_a_reboot_during_the_recovery_point(self):
        self.pending()
        with failing(release.backup, "recovery_point", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.deploy(operation_id=str(uuid.uuid4()))
        self.reboot(refusal="operation_cleanup_pending")
        self.assertFalse(self.host.running)
        result = self.request("reconcile", confirm=True)
        self.assertEqual((result["status"], result["version"], result["release_unfinished"]), ("stopped", LIVE, False))
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.published(LIVE)

    def test_only_the_migration_and_the_seeding_run_while_the_site_is_closed(self):
        self.pending()
        steps, run = [], self.host.run
        def command(args, **options):
            steps.extend({"migrate:status", "migrate", "db:seed"} & set(args))
            return run(args, **options)
        def step(name):
            return lambda *arguments, **options: steps.append(name) or original[name](*arguments, **options)
        original = {"close": feature_network.close, "recovery point": lambda *arguments: "dump"}
        with patch.object(self.host, "run", side_effect=command), patch.object(feature_network, "close", side_effect=step("close")), \
                patch.object(release.backup, "recovery_point", side_effect=step("recovery point")):
            self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(steps[steps.index("recovery point"):], ["recovery point", "close", "migrate", "db:seed"])

    def end(self, role):
        """A role ends by itself, and systemd waits before it starts it again."""
        unit, process = next((unit, value[0]) for unit, value in self.host.running.items() if value[2].role == role)
        del self.host.running[unit]
        self.host.proc(process.pid, process.invocation_id, alive=False)
        self.host.owned_write(self.host.paths.p("/sys/fs/cgroup/system.slice/" + unit + "/cgroup.procs"), "")
        self.host.starting = unit

    def refused_start(self):
        """systemd starts the ended role again, and the open operation refuses it."""
        unit, self.host.starting = self.host.starting, None
        with redirect_stderr(io.StringIO()) as refused, self.assertRaises(c.DeployError):
            self.host.start(unit)
        self.assertIn("operation_cleanup_pending", refused.getvalue())

    def failed_start(self):
        """systemd gives the ended role up."""
        unit, self.host.starting = self.host.starting, None
        self.host.failed.add(unit)

    @contextmanager
    def during(self, *steps, error=None):
        def point(*arguments):
            for step in steps:
                step()
            if error:
                raise error
            return "dump"
        with patch.object(release.backup, "recovery_point", side_effect=point):
            yield

    def ends(self, role, error=None):
        return self.during(lambda: self.end(role), self.refused_start, error=error)

    def test_a_role_that_ends_during_a_failed_recovery_point_is_reported(self):
        self.pending()
        with self.ends("http", c.DeployError("injected_failure", "Injected.")):
            detail = self.failed_deploy(nullcontext())
        self.assertIn("But http ended meanwhile", detail)
        self.assertIn("Run ACTION=restart first.", detail)
        self.assertEqual((self.state()["status"], self.attempt()["outcome"], self.owner()), ("degraded", "failed", "complete"))
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.assertEqual(self.deploy()["status"], "healthy")

    def test_a_role_that_ends_during_the_recovery_point_starts_with_the_new_release(self):
        self.pending()
        with self.ends("http"):
            self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})
        self.published(FAILED)

    def test_a_role_that_waits_for_its_restart_starts_with_the_new_release(self):
        self.pending()
        self.end("http")
        with self.during(self.refused_start):
            self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})
        self.published(FAILED)

    def test_a_role_that_waits_for_its_restart_before_a_failed_recovery_point_is_reported(self):
        self.pending()
        self.end("relay")
        kept = dict(self.host.running)
        with self.during(self.refused_start, error=c.DeployError("injected_failure", "Injected.")):
            detail = self.failed_deploy(nullcontext())
        self.assertIn("But relay ended meanwhile", detail)
        self.assertEqual((self.state()["status"], self.attempt()["outcome"], self.owner()), ("degraded", "failed", "complete"))
        # A restart of this role alone keeps the site open.
        self.assertEqual(self.request("restart", role="relay")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.assertLessEqual(kept.items(), self.host.running.items())

    def test_a_role_that_still_waits_for_its_restart_when_the_recovery_point_fails_is_reported(self):
        self.pending()
        with self.during(lambda: self.end("http"), error=c.DeployError("injected_failure", "Injected.")):
            detail = self.failed_deploy(nullcontext())
        self.assertIn("But http ended meanwhile", detail)
        self.assertEqual((self.state()["status"], self.attempt()["outcome"]), ("failed", "failed"))
        self.host.starting = None  # The start came before the operation was closed.
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def test_a_role_that_ends_during_an_interrupted_recovery_point_needs_a_restart(self):
        self.pending()
        with self.ends("http", PowerLoss()), self.assertRaises(PowerLoss):
            self.deploy(operation_id=str(uuid.uuid4()))
        self.assertEqual((self.request("reconcile", confirm=True)["status"], self.running()), ("degraded", {"relay", "worker"}))
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def growing(self):
        """The next release adds a copy and leaves the first one running."""
        self.live(artifact_kind="none")
        self.migrating(FAILED)
        self.build(FAILED, artifact_kind="none", worker=True, scheduler=False, copies=2)

    def test_a_deploy_that_changes_some_roles_after_a_reboot_starts_every_role(self):
        self.growing()
        with failing(release.backup, "recovery_point", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.deploy(operation_id=str(uuid.uuid4()))
        self.reboot(refusal="operation_cleanup_pending")
        self.assertEqual(self.request("reconcile", confirm=True)["status"], "stopped")
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def test_a_role_that_the_deploy_does_not_change_ends_during_the_recovery_point(self):
        self.growing()
        for state, status, steps in (("inactive", "degraded", (self.refused_start,)), ("failed", "failed", (self.failed_start,)),
                                     ("activating", "failed", ())):
            with self.subTest(state):
                with self.during(lambda: self.end("relay"), *steps):
                    detail = self.refused("stale_plan", "activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
                self.assertIn("Nothing was stopped or switched. But relay ended meanwhile", detail)
                self.assertEqual((self.state()["status"], self.running(), self.owner()), (status, {"http", "worker"}, "complete"))
                self.host.starting = None
                self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.deploy()["status"], "healthy")

    def test_a_role_that_the_deploy_does_not_change_fails_before_a_stop_without_a_recovery_point(self):
        self.growing()
        def pending(*arguments, **options):
            self.end("relay")
            self.failed_start()
            return False
        with patch.object(release, "migration_status", side_effect=pending):
            self.refused("stale_plan", "activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertEqual((self.running(), self.owner()), ({"http", "worker"}, "complete"))
        # The next review sees the failed role, and its deploy starts it.
        self.assertEqual(self.deploy()["status"], "healthy")

    def test_a_first_release_with_a_migration_takes_no_recovery_point(self):
        self.build(FAILED)
        self.bootstrap()
        self.migrating(FAILED)
        with patch.object(release.backup, "recovery_point") as point:
            self.assertEqual(self.deploy()["status"], "healthy")
        point.assert_not_called()
        self.assertTrue(any("migrate" in command for command in self.host.commands))

    def test_a_deploy_without_a_migration_takes_no_recovery_point(self):
        self.live()
        self.build(FAILED)
        with patch.object(release.backup, "recovery_point") as point:
            self.assertEqual(self.deploy()["status"], "healthy")
        point.assert_not_called()

    def archived(self, upload=None):
        """Deploy a migration against a repository; return the release of every key archive and the warnings."""
        self.live()
        configure_scheduled_backup(self.host, *self.host.require_identity(self.project, self.registered()["profile"]))
        with patch.object(release.backup, "initial_backup", return_value=[]):
            self.build(FAILED)
            pending = patch.object(release, "migration_status", side_effect=lambda host, entry, path, **options: path.name == FAILED)
            names, snapshot = [], release.backup._feature_snapshot
            def archive(host, entry, files):
                value = snapshot(host, entry, files)
                names.append(value["deployment"]["release"])
                return value
            with pending, backup_repository(self.host, None, None), patch.object(release.backup, "_feature_snapshot", side_effect=archive), \
                    patch.object(release.backup, "_admin", return_value=Mock(stdout="0/1\n")), \
                    patch.object(release.backup, "upload_archive", side_effect=upload):
                result = self.deploy()
        self.assertEqual(result["status"], "healthy")
        # The bundle of this fixture is not an installed one, so the retention of old releases always warns here.
        return names, [warning for warning in result.get("warnings", []) if warning != "retention_incomplete"]

    def test_the_newest_key_archive_names_the_release_that_accepts_the_database(self):
        self.assertEqual(self.archived(), ([LIVE, FAILED], []))
        entry, state = self.registered(), self.state()
        recorded = state["backup"]
        self.assertEqual(recorded["database"]["restore_point"], "foundry_" + uuid.UUID(self.attempt()["operation_id"]).hex)
        self.assertEqual(recorded["last_complete_id"], self.attempt()["operation_id"])
        self.assertEqual(recorded["keys"]["deployment_sha256"], entry["deployment_selection"]["admission"]["deployment_sha256"])
        self.assertNotEqual(recorded["database"]["deployment_sha256"], recorded["keys"]["deployment_sha256"])
        self.assertEqual(release.backup.archive_migrated_release(self.host, entry), [])

    def test_a_failed_later_archive_changes_no_deploy(self):
        names, warnings = self.archived(upload=[None, c.DeployError("command_failed", "private-canary")])
        self.assertEqual((names, warnings), ([LIVE, FAILED], ["key_archive_outdated"]))
        self.assertEqual(self.request("status")["state"]["status"], "healthy")


class NextReleaseTests(ReconcileFixture):
    """What may follow a reconciled deploy."""

    def failed(self, failure, *, unfinished=True):
        self.live()
        self.migrating(FAILED)
        self.build(FAILED)
        self.failed_deploy(failure)
        self.reconcile(FAILED, unfinished=unfinished)

    def test_a_corrected_release(self):
        self.failed(self.command("migrate"))
        self.build(CORRECTED)
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})
        self.published(CORRECTED)
        # The release that never ran is not the one to go back to.
        self.assertEqual(self.state()["previous"]["version"], LIVE)
        self.refused("release_unfinished", "release-plan", target=FAILED, expected_current=CORRECTED, operation_id=str(uuid.uuid4()))
        self.assertEqual(self.rollback(LIVE)["status"], "healthy")

    @contextmanager
    def history(self, version, *, missing=None, pending=None):
        """What the status command of this release says of one migration. After a problem it ends with a failure."""
        origin, name = (missing or pending).split("/")
        key = {"origin": origin, "id": name}
        target = {"schema": "public", "migrations": [{"key": key, "state": "pending"}] if pending else [],
                  "problems": [{"code": "definition_missing", "key": key}] if missing else []}
        run = self.host.run
        def command(args, **options):
            if "migrate:status" not in args or version not in os.path.realpath(args[args.index("migrate:status") - 1]):
                return run(args, **options)
            result = subprocess.CompletedProcess(args, 1 if missing else 0, json.dumps({"targets": [target]}), "")
            return self.host.check_result(result, check=options.get("check", True))
        with patch.object(self.host, "run", side_effect=command):
            yield

    def test_a_rollback_past_an_applied_migration(self):
        """An earlier migration of the failed release was applied: the way on is a release that contains it."""
        self.failed(self.command("migrate"))
        with self.history(LIVE, missing="app/002_applied"):
            detail = self.refused("migration_reconciliation", "release-plan", target=LIVE, expected_current=FAILED,
                                  operation_id=str(uuid.uuid4()))
        self.assertIn("does not contain: app/002_applied. Deploy a release that contains them.", detail)
        self.published(FAILED)
        self.assertFalse(self.host.running)
        self.build(CORRECTED)
        self.assertEqual(self.deploy()["status"], "healthy")

    @contextmanager
    def answer(self, word, output):
        """The program of the release refuses this command."""
        run = self.host.run
        with patch.object(self.host, "run", side_effect=lambda args, **options: subprocess.CompletedProcess(args, 1, output, "")
                          if word in args else run(args, **options)):
            yield

    def test_the_steps_of_the_real_host_acceptance(self):
        versions = {"refused": "20261116T120000Z-abcdef12", "unmigrated": FAILED, "corrected": CORRECTED}
        remotes, refusals = {}, []
        self.live()
        self.migrating(FAILED)
        units = list(lifecycle.load(self.host, self.registered())[2].units.values())

        def build(label):
            self.build(versions[label])
            return versions[label]

        def request(action, label, options):
            review = {"operation_id": options.get("OPERATION")}
            try:
                if label == "deploy-refused":
                    with self.answer("--check-start", REFUSED):
                        return self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive), **review)
                if label == "deploy-unmigrated":
                    with self.answer("migrate", unmigrated()):
                        return self.deploy(**review)
                if action == "rollback":
                    with self.history(options["TARGET"], missing="deploy-acceptance/000002_added"):
                        return self.request("release-plan", target=options["TARGET"], expected_current=options["EXPECTED_CURRENT"], **review)
                if action == "deploy":
                    return self.deploy()
                with self.history(FAILED, pending="deploy-acceptance/000003_added"):
                    return self.request(action, confirm=True)
            except c.DeployError:
                refusals.append(label)
                raise

        def remote(name, command, **options):
            remotes[name] = command
            return 0, "\n\n".join(f"Id={unit}\nActiveState=active\nMainPID={self.host.running[unit][0].pid}"
                                  for unit in units if unit in command and unit in self.host.running)

        steps = Steps(self.host.paths.root, "feature", build=build, request=request, remote=remote)
        original = steps.read()
        steps.refused_start(units, LIVE)
        self.assertIn(versions["refused"] + "/artisan --check-start serve", remotes["repeat-refused"])
        self.assertEqual(steps.failed_migration(lambda label, version: self.request("status"), LIVE), CORRECTED)
        self.assertIn("/var/log/postgresql/postgresql-*-foundry.log", remotes["reason-unmigrated"])
        self.assertEqual(refusals, ["deploy-refused", "deploy-unmigrated", "restart-unmigrated", "rollback-unmigrated"])
        self.assertEqual(steps.read(), original)
        first, second = (steps.sources[label]["internal/app/builder.go"] for label in ("unmigrated", "corrected"))
        self.assertEqual(*(source.split('"000003_added"')[0] for source in (first, second)), "the corrected release keeps the migration that was applied")
        self.assertNotEqual(first, second)

    def test_one_failed_release_after_another(self):
        self.enterContext(patch.object(release, "ATTEMPT_HISTORY", 1))
        self.failed(self.command("migrate"))
        self.build(CORRECTED)
        self.failed_deploy(self.command("db:seed"))
        self.reconcile(CORRECTED, unfinished=True)
        for version in (FAILED, CORRECTED):
            self.refused("release_unfinished", "release-plan", target=version, expected_current=CORRECTED, operation_id=str(uuid.uuid4()))
        self.assertEqual(self.state()["previous"]["version"], LIVE)
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.state()["previous"]["version"], LIVE)
        self.assertEqual(lifecycle.unfinished_releases(self.host, self.registered()), {FAILED})

    def test_the_same_release_again(self):
        self.failed(self.command("migrate"))
        for failure in (self.command("db:seed"), None):
            commands = len(self.host.commands)
            if failure:
                self.failed_deploy(failure)
                self.reconcile(FAILED, unfinished=True)
            else:
                self.assertEqual(self.deploy()["status"], "healthy")
            self.assertTrue(any("migrate" in command or "db:seed" in command for command in self.host.commands[commands:]))
        self.published(FAILED)
        self.assertEqual(self.state()["previous"]["version"], LIVE)
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_only_a_deploy_or_a_rollback_runs_an_unfinished_release(self):
        self.failed(self.command("db:seed"))
        for action in ("restart", "stop", "down", "up"):
            for scope in ({}, {"role": "relay"}) if action in ("restart", "stop") else ({},):
                self.refused("release_unfinished", action, confirm=True, **scope)
        self.assertFalse(self.host.running)
        self.assertFalse(getattr(self.host, "maintenance_down", False), "a refused pause changes nothing")

    def test_repeating_the_live_release_keeps_it_ready_when_only_its_seeding_fails(self):
        self.live()
        self.failed_deploy(self.command("db:seed"))
        self.assertEqual(self.attempt()["phase"], "seed")
        self.reconcile(LIVE)
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.build(CORRECTED)
        self.deploy()
        self.assertEqual(self.state()["previous"]["version"], LIVE)

    def test_deliberately_disabled_roles_stay_disabled(self):
        self.live()
        self.request("stop", role="relay")
        self.request("stop", role="worker")
        self.migrating(FAILED)
        self.build(FAILED)
        self.failed_deploy(self.command("migrate"))
        self.reconcile(FAILED, unfinished=True)
        self.rollback(LIVE)
        self.assertEqual(self.running(), {"http"})
        self.published(LIVE)
        self.deploy()
        self.assertEqual(self.running(), {"http", "scheduler"})

    def paused(self, failure, *, unfinished, down):
        self.live()
        self.migrating(FAILED)
        self.request("down", confirm=True)
        self.assertEqual(self.running(), {"http"})
        # The application can also have ended its pause without the deploy command.
        self.host.maintenance_down = down
        self.build(FAILED)
        self.failed_deploy(failure)
        self.assertEqual(self.running(), set())
        self.observable()
        self.reconcile(FAILED, unfinished=unfinished)
        if unfinished:
            with patch.object(release.backup, "archive_keys"):
                self.refused("release_unfinished", "config-set", secrets={"configuration": {TOKEN: "stored"}}, confirm=True)
        self.assertEqual(self.host.maintenance_down, down, "reconcile changed the pause of the application")
        self.build(CORRECTED)
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.state()["previous"]["version"], LIVE)
        if down:
            self.assertEqual(self.running(), {"http"})
            self.request("up", confirm=True)
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})

    def test_a_paused_application(self):
        self.paused(self.command("migrate"), unfinished=True, down=True)

    def test_a_pause_that_ended_before_the_registry_changed(self):
        self.paused(failing(feature_network, "close"), unfinished=True, down=False)

    def test_a_pause_that_ended_before_the_start(self):
        self.paused(failing(self.host, "start"), unfinished=False, down=False)

    def first_release(self, failure, phase, *, secrets):
        self.migrating(FAILED)
        self.build(FAILED)
        self.bootstrap()
        self.build(FAILED, secrets=secrets)
        arguments = self.reviewed(**({SECRET: "review-canary"} if secrets else {}))
        with failure, patch.object(release.backup, "archive_keys"), redirect_stderr(io.StringIO()):
            self.refused("injected_failure", "activate", **arguments)
        self.assertEqual((self.attempt()["phase"], self.owner()), (phase, "closed"))
        self.observable()
        self.reconcile(FAILED, unfinished=phase == "migration")
        self.build(CORRECTED, secrets=secrets)
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})

    def test_a_first_release_that_fails_in_its_migration(self):
        self.first_release(self.command("migrate"), "migration", secrets=False)

    def test_a_first_release_with_a_reviewed_secret_that_does_not_start(self):
        self.first_release(failing(self.host, "start"), "health", secrets=True)

    def test_a_failed_redis_narrowing_does_not_block_the_next_release(self):
        self.live()
        self.build(FAILED)
        grants = release.reconcile_redis_grants
        with patch.object(release, "narrow_redis_grants", side_effect=lambda *arguments: ["redis_grants_not_narrowed"]):
            self.deploy()
        self.assertTrue(self.attempt()["redis_pending"])
        grants.reset_mock()
        self.build(CORRECTED)
        self.deploy()
        # Resume the pending change, widen for the new release, then narrow to it.
        self.assertEqual(grants.call_count, 3)
        self.assertFalse(self.attempt()["redis_pending"])


class ConfigurationTests(ReconcileFixture):
    def unconfigured(self, code, key, value):
        with self.assertRaises(c.DeployError) as refused:
            self.configure(key, value)
        self.assertEqual(refused.exception.code, code)
        return refused.exception.detail

    def test_a_setting_of_an_unfinished_release_is_stored_whatever_a_start_would_refuse(self):
        self.live()
        self.migrating(FAILED)
        self.build(FAILED)
        self.failed_deploy(self.command("db:seed"))
        self.reconcile(FAILED, unfinished=True)
        with self.changed(self.program("relay")):
            self.unconfigured("release_unfinished", TOKEN, "stored")
        self.assertEqual((self.setting(TOKEN), self.running()), ("stored", set()))

    def test_a_setting_that_the_seeder_needs_is_stored_without_a_start(self):
        self.live()
        self.migrating(FAILED)
        self.build(FAILED)
        self.failed_deploy(self.command("db:seed"))
        self.assertIn("ACTION=reconcile", self.unconfigured("reconciliation_required", TOKEN, "first"))
        self.reconcile(FAILED, unfinished=True)
        # However many operations follow, the release stays unfinished until a deploy completes it.
        self.enterContext(patch.object(release, "ATTEMPT_HISTORY", 1))
        self.enterContext(patch.object(admission, "ATTEMPT_HISTORY", 0))
        for value in ("first", "second"):
            detail = self.unconfigured("release_unfinished", TOKEN, value)
            self.assertIn("The settings are stored, and nothing was started", detail)
            self.assertIn(FAILED, detail)
            self.assertNotIn("ACTION=reconcile", detail)
            self.assertEqual((self.setting(TOKEN), self.owner(), self.running()), (value, "complete", set()))
            self.assertEqual((self.attempt()["outcome"], self.attempt()["error"]), ("failed_applied", "release_unfinished"))
            self.published(FAILED)
            self.observable()
            self.refused("release_unfinished", "restart")
        self.assertNotIn("deploy", {attempt["action"] for attempt in (*self.state()["history"], *self.store()._operations().values())})
        self.assertTrue(self.request("status")["release_unfinished"])
        self.reboot()
        self.assertFalse(self.host.running)
        commands = len(self.host.commands)
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertTrue(any("db:seed" in command for command in self.host.commands[commands:]))
        self.assertFalse(self.request("status")["release_unfinished"])
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})
        self.assertEqual((self.setting(TOKEN), self.state()["previous"]["version"]), ("second", LIVE))
        self.assertFalse((self.store().durable / "configuration-hold.json").exists())
        self.assertEqual(self.configure(TOKEN, "third")["status"], "healthy")

    def test_a_change_keeps_the_record_of_its_key_archive(self):
        self.live()
        configure_scheduled_backup(self.host, *self.host.require_identity(self.project, self.registered()["profile"]))
        with backup_repository(self.host):
            self.assertEqual(self.request("config-set", secrets={"configuration": {TOKEN: "new-canary"}}, confirm=True)["status"], "healthy")
        keys = self.state()["backup"]["keys"]
        self.assertEqual((keys["status"], keys["deployment_sha256"]),
                         ("complete", self.registered()["deployment_selection"]["admission"]["deployment_sha256"]))

    def test_the_release_before_it_can_follow_a_stored_setting(self):
        self.live()
        self.build(FAILED, copies=2)
        self.failed_deploy(self.command("db:seed"))
        self.reconcile(FAILED, unfinished=True)
        self.unconfigured("release_unfinished", TOKEN, "stored")
        self.assertEqual(self.rollback(LIVE)["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.assertEqual(self.setting(TOKEN), "stored")

    def test_a_setting_that_the_start_needs_starts_what_should_run(self):
        self.live(secrets=True, configuration={SECRET: "bootstrap-canary"})
        self.request("stop", role="worker")
        self.build(FAILED, secrets=True, worker=True)
        self.failed_deploy(failing(self.host, "start"))
        self.reconcile(FAILED)
        # One role reads this secret, but no role may keep the configuration of the failed deploy.
        self.assertEqual(self.configure(SECRET, "corrected-canary")["status"], "degraded")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})
        self.build(CORRECTED, secrets=True)
        self.deploy()
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})

    def reviewed_secret(self, phase, failure, *, unfinished=True):
        self.live()
        self.migrating(FAILED)
        self.build(FAILED, secrets=True)
        arguments = self.reviewed(**{SECRET: "review-canary"})
        with failure, redirect_stderr(io.StringIO()):
            self.refused("injected_failure", "activate", **arguments)
        self.assertEqual((self.attempt()["phase"], self.owner()), (phase, "closed"))
        self.observable()
        self.reconcile(FAILED, unfinished=unfinished)
        self.assertEqual(self.registered()["configuration_revision"], 2)
        self.assertEqual(set(runtime_config.service_secret_snapshot(self.host, self.registered())), {"relay-token"})
        self.assertEqual((self.deploy() if unfinished else self.request("restart"))["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})

    def test_a_reviewed_secret_before_its_first_write(self):
        self.reviewed_secret("configuration", failing(runtime_config, "select_service_secrets"))

    def test_a_reviewed_secret_after_the_environment(self):
        self.reviewed_secret("configuration", self.second_revision())

    def test_a_reviewed_secret_before_the_storage_selection(self):
        self.reviewed_secret("configuration", failing(c, "select_runtime_storage"))

    def test_a_reviewed_secret_and_a_failed_migration(self):
        self.reviewed_secret("migration", self.command("migrate"))

    def test_a_reviewed_secret_and_a_failed_key_archive(self):
        # Keys are archived after the seeding, so this release has everything it needs.
        self.reviewed_secret("backup", failing(release.backup, "archive_keys"), unfinished=False)

    def test_a_change_that_fails_before_its_publication_is_published(self):
        self.live()
        with failing(runtime_config, "publish_configuration_revision"):
            self.unconfigured("injected_failure", TOKEN, "new-canary")
        self.assertEqual((self.attempt()["phase"], self.owner()), ("configuration", "closed"))
        self.assertIsNone(self.setting(TOKEN))
        self.reconcile(LIVE)
        self.assertEqual(self.setting(TOKEN), "new-canary")
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_an_applied_change_leaves_startable_units(self):
        self.live()
        with failing(lifecycle, "install_units"):
            self.unconfigured("injected_failure", TOKEN, "new-canary")
        self.assertEqual((self.attempt()["outcome"], self.owner()), ("failed_applied", "complete"))
        self.published(LIVE)
        # Even when the unit files cannot be written at all, a correction is still possible.
        with patch.object(lifecycle, "install_units", side_effect=c.DeployError("injected_failure", "Injected.")):
            for value in ("first", "second"):
                self.unconfigured("injected_failure", TOKEN, value)
                self.assertEqual(self.owner(), "complete")
        self.configure(TOKEN, "corrected")
        self.published(LIVE)
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def test_a_conflicting_storage_binding_is_refused_before_anything_stops(self):
        self.live()
        running = dict(self.host.running)
        with failing(c, "runtime_storage", error=c.DeployError("storage_binding_conflict", "Injected.")):
            self.unconfigured("storage_binding_conflict", TOKEN, "new-canary")
        self.build(FAILED, secrets=True)
        arguments = self.reviewed(**{SECRET: "review-canary"})
        with failing(c, "runtime_storage", error=c.DeployError("storage_binding_conflict", "Injected.")):
            self.refused("storage_binding_conflict", "activate", **arguments)
        self.assertEqual(self.host.running, running)
        self.assertEqual(self.request("status")["state"]["status"], "healthy")
        self.configure(TOKEN, "new-canary")

    def test_a_configuration_that_opens_a_way_to_the_backups_is_refused_before_it_is_recorded(self):
        self.live()
        backup, state, revision = release.backup, self.state(), self.registered()["configuration_revision"]
        directory = self.host.paths.instance_config(self.registered()["name"])
        key, credentials = "APP__SERVICES__CREDENTIALS", json.dumps(storage_fixture()["credentials"])
        def installed(access):
            backup._write_private(self.host, self.host.paths.p(backup.REPOSITORY), {
                "endpoint": "https://backup.example.invalid", "region": "auto", "bucket": "backups",
                "access_key_id": access, "secret_access_key": "backup-secret", "cipher_pass": "c" * 48})
        self.host.owned_write(directory / "cloud.secret", credentials, mode=0o640)
        def files():
            return {path: path.read_bytes() for path in directory.rglob("*") if path.is_file()}
        before = files()
        installed("canary-access")
        # The fixture is a test instance, whose backups are nobody's data.
        with patch.object(backup, "keeps_real_data", return_value=True):
            for changes in ({key: credentials}, {key + "_FILE": str(directory / "cloud.secret")}):
                self.refused("backup_key_shared", "config-set", secrets={"configuration": changes}, confirm=True)
                self.assertEqual((self.state(), self.registered()["configuration_revision"]), (state, revision))
                self.assertEqual(self.store().cleanup_records().keys() - {state["last_attempt"]["operation_id"]}, set())
                self.assertEqual(before, files())
            # Another setting opens no way. Neither does this key when the backups have one of their own.
            self.configure(TOKEN, "new-canary")
            installed("own-access")
            with patch.object(release, "configuration_names", return_value={TOKEN, key, "APP__SERVICES__STORAGE__DISKS"}), \
                    patch.object(release, "probe_storage"):
                self.configure(key, credentials)
        self.assertEqual((self.setting(TOKEN), self.setting(key)), ("new-canary", credentials))

    def test_a_configuration_hold_does_not_survive_a_later_release(self):
        self.live()
        with failing(self.host, "start"), redirect_stderr(io.StringIO()):
            self.unconfigured("injected_failure", TOKEN, "held-canary")
        hold = self.store().durable / "configuration-hold.json"
        self.assertEqual(c.read_json(hold)["private_revision"], 2)
        self.build(FAILED, secrets=True)
        arguments = self.reviewed(**{SECRET: "review-canary"})
        with failing(self.host, "start"), patch.object(release.backup, "archive_keys"), redirect_stderr(io.StringIO()):
            self.refused("injected_failure", "activate", **arguments)
        self.assertTrue(hold.exists())
        self.reconcile(FAILED)
        self.assertFalse(hold.exists())
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})


class MaintenanceTests(ReconcileFixture):
    def test_a_command_that_the_application_refuses_changes_nothing(self):
        self.live(public=True)
        for action in ("down", "up"):
            with self.subTest(action):
                running = dict(self.host.running)
                with self.command(action):
                    self.refused("maintenance_unavailable", action, confirm=True)
                self.assertEqual(self.host.running, running)
                self.assertEqual((self.attempt()["outcome"], self.owner()), ("failed", "complete"))
                self.assertEqual(self.state()["status"], "healthy")
                if action == "down":
                    self.request("down", confirm=True)
        self.request("up", confirm=True)
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def failed_pause(self, failure, action):
        """A pause that failed before it reached the registry leaves every command usable."""
        self.live()
        with failure:
            self.refused("injected_failure", "down", confirm=True)
        self.assertEqual((self.attempt()["outcome"], self.owner()), ("failed", "complete"))
        self.published(LIVE)
        if action == "deploy":
            self.assertEqual(self.deploy()["version"], LIVE)
        else:
            self.assertTrue(self.request(action, confirm=True)["ok"])
        if action != "up":
            self.assertEqual(self.running(), {"http"}, "the application is still paused")
            self.request("up", confirm=True)
        self.assertEqual(self.request("status")["state"]["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def test_a_restart_follows_a_pause_that_failed_to_stop(self):
        self.failed_pause(failing(lifecycle, "stop_units"), "restart")

    def test_a_deploy_follows_a_pause_that_failed_to_close(self):
        self.failed_pause(failing(feature_network, "close"), "deploy")

    def test_an_up_follows_a_pause_that_failed_to_install(self):
        self.failed_pause(failing(lifecycle, "install_units"), "up")

    def test_an_unproven_closure_is_released_by_reconcile(self):
        self.live(public=True)
        with patch.object(feature_network, "close", side_effect=c.DeployError("network_backend_alive", "Still listening")):
            self.assertIn("did not prove", self.refused("network_backend_alive", "down", confirm=True))
            self.assertEqual(self.owner(), "pending")
            self.refused("network_backend_alive", "reconcile", confirm=True)
            self.assertEqual(self.owner(), "pending")
            # When the application ends its pause by itself, looking still works and changes nothing.
            self.host.maintenance_down = False
            self.observable()
            self.refused("operation_cleanup_pending", "restart")
            self.assertEqual((self.owner(), self.running()), ("pending", {"http"}))
            self.host.maintenance_down = True
        # The pause took effect: its background roles are stopped, as after a successful one.
        self.reconcile(LIVE, status="healthy")
        self.assertEqual(self.running(), {"http"})
        self.request("up", confirm=True)
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.assertEqual(self.request("status")["state"]["status"], "healthy")

    def test_a_pause_that_older_tools_left_unresolved_is_released(self):
        # They stopped the background roles of a pause that the application had refused.
        self.live()
        with self.command("down"):
            self.refused("maintenance_unavailable", "down", confirm=True)
        entry, store = self.registered(), self.store()
        state = self.host.load_state(entry)
        state["status"] = "failed"
        state["last_attempt"]["error"] = "maintenance_readiness"
        self.host.save_state(entry, state)
        store.record_operation(state["last_attempt"])
        path = store.durable / "cleanup" / (state["last_attempt"]["operation_id"] + ".json")
        c.atomic_json(path, {**c.read_json(path), "status": "pending"}, mode=0o600)
        inventory = lifecycle.load(self.host, entry)[2]
        self.host.run(["systemctl", "stop", inventory.units[inventory.identity("relay")]])
        self.reconcile(LIVE, status="degraded")
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})


class OtherOperationTests(ReconcileFixture):
    def failed_rollback(self, failure):
        self.live()
        self.build(FAILED)
        self.deploy()
        with failure, self.assertRaises(c.DeployError):
            self.rollback(LIVE)
        self.assertEqual(self.owner(), "closed")
        # A rollback runs no migration and no seeding, so its release has everything it needs.
        self.reconcile(LIVE)
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.published(LIVE)

    def test_a_rollback_that_failed_to_stop(self):
        self.failed_rollback(failing(lifecycle, "stop_units"))

    def test_a_rollback_that_failed_to_switch(self):
        self.failed_rollback(failing(release, "switch_to"))

    def test_a_named_operation_keeps_the_other_units(self):
        self.live()
        for action, step in (("restart", "install_units"), ("stop", "record_selection")):
            with self.subTest(action):
                with failing(lifecycle, step):
                    self.refused("injected_failure", action, role="relay")
                self.assertEqual((self.owner(), self.running()), ("closed", {"http", "worker"}))
                self.reconcile(LIVE, status="degraded")
                relay = lifecycle.load(self.host, self.registered())[2]
                self.assertEqual(relay.units[relay.identity("relay")] in self.host.enabled, action == "restart")
                self.assertEqual(self.request("restart")["status"], "healthy")

    def test_a_stop_ends_stopped_and_disabled(self):
        self.live()
        with failing(lifecycle, "stop_units"):
            self.refused("injected_failure", "stop")
        self.reconcile(LIVE)
        self.assertFalse(self.host.enabled & set(lifecycle.load(self.host, self.registered())[2].units.values()))
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})


class InterruptedOperationTests(ReconcileFixture):
    """The executor and its cleanup end together, so only the durable records are left."""

    def interrupted(self, failure, action="activate", **arguments):
        if action == "activate":
            arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), **arguments}
        with failure, redirect_stderr(io.StringIO()), self.assertRaises(PowerLoss):
            self.request(action, operation_id=str(uuid.uuid4()), **arguments)
        [record] = [value for value in self.store().cleanup_records().values() if value["status"] != "complete"]
        self.observable()
        self.assertIn("ACTION=reconcile", self.refused("operation_cleanup_pending", "restart", confirm=True))
        return record

    def deploy_that_never_began(self, failure, status):
        self.live()
        self.build(FAILED)
        running = dict(self.host.running)
        record = self.interrupted(failure)
        self.assertEqual(record["status"], status)
        result = self.request("reconcile", confirm=True)
        self.assertEqual((result["status"], result["version"], result["release_unfinished"]), ("healthy", LIVE, False))
        self.assertEqual(self.host.running, running)
        state = self.state()
        self.assertEqual((state["current"]["version"], state["previous"], state["status"]), (LIVE, None, "healthy"))
        self.published(LIVE)
        return record["operation_id"], running

    def test_a_deploy_before_its_first_change(self):
        self.deploy_that_never_began(failing(operations, "bind_transition", error=PowerLoss()), "armed")
        self.assertEqual(self.deploy()["status"], "healthy")

    def test_a_deploy_that_systemd_had_not_accepted(self):
        operation, running = self.deploy_that_never_began(failing(operations, "launch", error=PowerLoss()), "reserved")
        # A start that systemd delivers late finds a released owner and changes nothing.
        pin = {**c.read_json(operations.directory(self.host, operation) / "owner.json"),
               "boot_id": admission.boot_id(self.host), "invocation_id": "f" * 32}
        with patch.dict(os.environ, INVOCATION_ID="f" * 32), self.assertRaises(c.DeployError):
            operations.run("operation", pin)
        self.assertEqual(self.host.running, running)

    def test_a_deploy_that_never_began_on_an_unfinished_release(self):
        self.live()
        self.migrating(FAILED)
        self.build(FAILED)
        self.failed_deploy(self.command("migrate"))
        self.reconcile(FAILED, unfinished=True)
        self.build(CORRECTED)
        self.interrupted(failing(operations, "bind_transition", error=PowerLoss()))
        result = self.request("reconcile", confirm=True)
        self.assertEqual((result["status"], result["version"], result["release_unfinished"]), ("stopped", FAILED, True))
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.state()["previous"]["version"], LIVE)

    def ends_stopped(self, phase, failure):
        self.live(public=True)
        self.migrating(FAILED)
        self.build(FAILED, public=True)
        self.interrupted(failure)
        complete = phase == "health"
        self.reconcile(FAILED, unfinished=not complete)
        self.assertEqual(self.attempt()["phase"], phase)
        self.assertEqual((self.request("restart") if complete else self.rollback(LIVE))["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler" if complete else "worker"})

    def test_a_deploy_between_the_selection_writes(self):
        self.ends_stopped("validation", failing(admission.AdmissionStore, "_write", lambda store, path, value:
            path.name == "resolution.json" and value.id != self.registered()["deployment_selection"]["selected_resolution_id"], PowerLoss()))

    def test_a_first_release_between_the_selection_writes(self):
        self.build(FAILED)
        self.bootstrap()
        self.interrupted(failing(admission.AdmissionStore, "_write", lambda store, path, value: path.name == "resolution.json", PowerLoss()))
        result = self.request("reconcile", confirm=True)
        self.assertEqual((result["status"], result["version"], result["release_unfinished"]), ("never_deployed", None, False))
        self.build(CORRECTED)
        self.assertEqual(self.deploy()["status"], "healthy")

    def test_a_record_that_was_being_written(self):
        """atomic_write leaves its temporary file behind when the process dies before the rename."""
        self.live()
        self.migrating(FAILED)
        self.build(FAILED)
        operation = self.interrupted(self.command("migrate", error=PowerLoss()))["operation_id"]
        directories = [self.store().durable / name for name in ("operations", "cleanup")]
        for directory in directories:
            c.atomic_json(directory / f".{operation}.json.a1_b2c3d", {}, mode=0o600)
        self.observable()
        for directory in directories:
            unknown = directory / f"{operation}.json.a1_b2c3d"
            c.atomic_json(unknown, {}, mode=0o600)
            self.refused("admission_journal" if directory.name == "operations" else "operation_cleanup", "reconcile", confirm=True)
            unknown.unlink()
        self.reconcile(FAILED, unfinished=True)
        self.assertEqual(self.deploy()["status"], "healthy")

    def unrecorded(self, outcome):
        """The executor dies after the state has the result and before the journal has it."""
        return failing(admission.AdmissionStore, "record_operation", lambda store, attempt: attempt["outcome"] == outcome, PowerLoss())

    def test_a_result_that_the_journal_does_not_have(self):
        self.live()
        with failing(operations, "bind_transition"):
            self.interrupted(self.unrecorded("failed"), "config-set", secrets={"configuration": {TOKEN: "first"}}, confirm=True)
        self.assertEqual(self.request("reconcile", confirm=True)["status"], "healthy")
        with failing(self.host, "start"):
            self.interrupted(self.unrecorded("failed_applied"), "config-set", secrets={"configuration": {TOKEN: "second"}}, confirm=True)
        self.request("reconcile", confirm=True)
        self.configure(TOKEN, "third")
        with failing(lifecycle, "stop_units"):
            self.interrupted(self.unrecorded("failed"), "down", confirm=True)
        # Only the executor died: its cleanup completes the pause, and the opposite command follows.
        pin = self.host.operation_pin
        with patch.dict(os.environ, INVOCATION_ID=pin["invocation_id"]):
            self.assertEqual(operations.run("operation-cleanup", pin), 0)
        self.request("up", confirm=True)
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_a_reconcile_that_ends_before_its_journal(self):
        self.live()
        self.build(FAILED)
        self.interrupted(failing(operations, "bind_transition", error=PowerLoss()))
        with self.unrecorded("failed"), self.assertRaises(PowerLoss):
            self.request("reconcile", confirm=True)
        self.assertEqual(self.request("reconcile", confirm=True)["status"], "healthy")
        self.assertEqual(self.deploy()["status"], "healthy")

    def test_a_journal_that_older_tools_left_behind(self):
        # Their cleanup released the operation, and the next deploy refused only after it had stopped everything.
        self.live()
        with failing(operations, "bind_transition"):
            self.refused("injected_failure", "restart")
        earlier = {**self.attempt(), "outcome": "running", "finished_at": None, "error": None}
        self.store().record_operation(earlier)
        self.build(FAILED)
        self.assertEqual(self.deploy()["status"], "healthy")
        # The same on a host where that next deploy has already failed.
        self.build(CORRECTED)
        self.failed_deploy(failing(self.host, "start"))
        self.store().record_operation(earlier)
        self.reconcile(CORRECTED)
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_a_deploy_before_its_closure(self):
        self.ends_stopped("validation", failing(feature_network, "close", error=PowerLoss()))

    def test_a_deploy_in_its_migration(self):
        self.ends_stopped("migration", self.command("migrate", error=PowerLoss()))

    def test_a_deploy_before_its_start(self):
        self.ends_stopped("health", failing(self.host, "start", error=PowerLoss()))

    def test_a_deploy_after_its_commit(self):
        self.ends_stopped("health", failing(release, "narrow_redis_grants", error=PowerLoss()))

    def test_a_deploy_before_its_receipt(self):
        self.ends_stopped("health", failing(operations, "atomic_json", lambda path, *rest, **options:
                                            path.name == "complete.json", PowerLoss()))

    def test_a_pause_before_its_first_stop(self):
        self.pause(failing(admission.AdmissionStore, "begin", error=PowerLoss()), "up")

    def test_a_pause_that_the_next_command_completes(self):
        self.pause(failing(lifecycle, "stop_units", error=PowerLoss()), "status")

    def pause(self, failure, action):
        self.live()
        self.interrupted(failure, "down", confirm=True)
        self.assertTrue(self.host.maintenance_down)
        self.assertTrue(self.request("reconcile", confirm=True)["cleanup_reconciled"])
        self.request(action, confirm=True)
        if action == "status":
            self.assertEqual(self.running(), {"http"})
            self.request("up", confirm=True)
        self.assertEqual(self.request("status")["state"]["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.published(LIVE)

    def test_a_configuration_change(self):
        self.live()
        self.interrupted(self.second_revision(PowerLoss()), "config-set",
                         secrets={"configuration": {TOKEN: "new-canary"}}, confirm=True)
        self.reconcile(LIVE)
        self.assertEqual(self.setting(TOKEN), "new-canary")
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_a_reconcile_that_stops_at_any_step_continues(self):
        self.live(public=True)
        self.migrating(FAILED)
        self.build(FAILED, public=True)
        self.failed_deploy(failing(feature_network, "withdraw"))
        for owner, name in ((shared_directories, "discard"), (lifecycle, "select_deployment"), (lifecycle, "extend_redis_grants"),
                            (lifecycle, "record_removed_copy_enablement"), (lifecycle, "remove_copy_runtime"), (lifecycle, "install_units"),
                            (release, "switch_to"), (lifecycle, "apply_enablement"), (release, "finish"),
                            (admission.AdmissionStore, "cleanup_status")):
            with self.subTest(name), patch.object(owner, name, side_effect=c.DeployError("injected_failure", "Injected.")):
                self.refused("injected_failure", "reconcile", confirm=True)
            self.assertEqual((self.owner(), self.running()), ("closed", set()))
        self.reconcile(FAILED, unfinished=True)
        self.assertEqual(self.rollback(LIVE)["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def reboot_before_reconcile(self, failure, error, *, unfinished):
        self.live(public=True)
        self.migrating(FAILED)
        self.build(FAILED, public=True)
        with failure, redirect_stderr(io.StringIO()), self.assertRaises(error):
            self.deploy()
        self.reboot()
        self.observable()
        self.reconcile(FAILED, unfinished=unfinished)
        self.reboot()
        self.assertEqual((self.deploy() if unfinished else self.request("restart"))["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})

    def test_a_reboot_after_a_failed_migration(self):
        self.reboot_before_reconcile(self.command("migrate"), c.DeployError, unfinished=True)

    def test_a_reboot_in_the_start(self):
        self.reboot_before_reconcile(failing(self.host, "start", error=PowerLoss()), PowerLoss, unfinished=False)

    def rebooted_before_its_first_change(self):
        """Boot starts nothing for an unresolved operation, also when that operation had stopped nothing."""
        self.live()
        self.build(FAILED)
        with failing(operations, "bind_transition", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.deploy()
        self.reboot(refusal="operation_cleanup_pending")
        self.assertEqual(self.running(), set())
        self.reconcile(LIVE)

    def test_a_deploy_after_a_reboot_starts_every_role(self):
        self.rebooted_before_its_first_change()
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})

    def test_a_configuration_change_after_a_reboot_starts_every_role(self):
        self.rebooted_before_its_first_change()
        self.assertEqual(self.configure(TOKEN, "corrected")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def test_a_partial_change_after_a_reboot_names_the_step_before_it(self):
        self.rebooted_before_its_first_change()
        for action, arguments in (("restart", {"role": "relay"}), ("stop", {"role": "relay"}), ("down", {"confirm": True}), ("up", {"confirm": True})):
            with self.subTest(action):
                self.assertIn("plain ACTION=restart", self.refused("admission_pending", action, **arguments))
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def stopped_before_a_boot_without_nginx(self, **options):
        self.live(**options)
        self.request("stop")
        self.reboot(refusal="boot_nginx_unavailable", nginx=False)

    def test_a_change_of_one_role_of_a_stopped_instance_after_a_boot_without_nginx_names_the_step_before_it(self):
        self.stopped_before_a_boot_without_nginx()
        for action in ("restart", "stop"):
            self.assertIn("plain ACTION=stop", self.refused("admission_pending", action, role="relay"))
        self.assertEqual((self.request("stop")["status"], self.running()), ("stopped", set()))
        self.request("restart", role="relay")
        self.assertEqual(self.running(), {"relay"})

    def test_a_pause_of_a_stopped_instance_after_a_boot_without_nginx(self):
        self.stopped_before_a_boot_without_nginx()
        for action, paused in (("down", True), ("up", False)):
            self.request(action, confirm=True)
            self.assertEqual((self.host.maintenance_down, self.running()), (paused, set()))

    def paused_with_a_stopped_http_role(self):
        self.live(worker=False)
        self.request("stop", role="http")
        self.request("down", confirm=True)

    def ends_the_pause(self):
        self.assertEqual((self.request("up", confirm=True)["status"], self.running()), ("degraded", {"relay"}))

    def test_the_end_of_a_pause_after_a_boot_without_nginx_starts_only_what_it_held(self):
        self.paused_with_a_stopped_http_role()
        self.reboot(refusal="boot_nginx_unavailable", nginx=False)
        self.ends_the_pause()

    def ends_the_pause_at_the_second_try(self, **boot):
        self.paused_with_a_stopped_http_role()
        self.reboot(**boot)
        with failing(self.host, "start"), redirect_stderr(io.StringIO()):
            self.refused("injected_failure", "up", confirm=True)
        self.ends_the_pause()

    def test_the_end_of_a_pause_can_be_repeated_after_a_failed_start(self):
        self.ends_the_pause_at_the_second_try(refusal=None)

    def test_the_end_of_a_pause_can_be_repeated_after_a_failed_start_and_a_boot_without_nginx(self):
        self.ends_the_pause_at_the_second_try(refusal="boot_nginx_unavailable", nginx=False)

    def test_an_interrupted_pause_after_a_boot_without_nginx_can_be_repeated(self):
        self.stopped_before_a_boot_without_nginx()
        with failing(admission.AdmissionStore, "commit", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.request("down", confirm=True)
        self.request("reconcile", confirm=True)
        self.request("down", confirm=True)
        self.assertEqual((self.host.maintenance_down, self.running()), (True, set()))

    def test_an_interrupted_end_of_a_pause_can_be_repeated_after_the_next_boot(self):
        self.paused_with_a_stopped_http_role()
        self.reboot(refusal=None)
        with failing(self.host, "start", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.request("up", confirm=True)
        self.reboot(refusal="admission_pending")
        self.request("reconcile", confirm=True)
        self.ends_the_pause()

    def test_a_pause_that_stops_no_role_works_after_a_boot_without_nginx(self):
        self.stopped_before_a_boot_without_nginx(maintenance="serve", worker=False)
        self.request("down", confirm=True)
        self.assertTrue(self.host.maintenance_down)
        self.request("up", confirm=True)
        self.assertFalse(self.host.maintenance_down)
        self.assertEqual(self.running(), set())

    def test_a_service_secret_of_a_stopped_instance_after_a_boot_without_nginx(self):
        self.stopped_before_a_boot_without_nginx(secrets=True, configuration={SECRET: "bootstrap-canary"})
        self.assertEqual((self.configure(SECRET, "corrected-canary")["status"], self.running()), ("stopped", set()))
        self.request("restart", role="relay")
        self.assertEqual(self.running(), {"relay"})

    def test_a_stopped_role_stays_stopped_after_a_reboot(self):
        self.live()
        self.request("stop", role="relay")
        self.build(FAILED)
        with failing(operations, "bind_transition", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.deploy()
        self.reboot(refusal="operation_cleanup_pending")
        self.reconcile(LIVE)
        self.assertEqual(self.deploy()["status"], "degraded")
        self.assertEqual(self.running(), {"http", "scheduler"})

    def test_a_deploy_after_a_boot_without_nginx_starts_every_role(self):
        self.live()
        self.reboot(refusal="boot_nginx_unavailable", nginx=False)
        self.build(CORRECTED)
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})

    def copy_after_a_boot_without_nginx(self):
        """The next release adds a second relay and changes no other unit."""
        self.reboot(refusal="boot_nginx_unavailable", nginx=False)
        self.build(CORRECTED, artifact_kind="none", worker=True, scheduler=False, copies=2)
        return self.deploy()["status"], {(identity.role, identity.ordinal) for _, _, identity in self.host.running.values()}

    def test_a_deploy_that_changes_some_roles_after_a_boot_without_nginx_starts_every_role(self):
        self.live(artifact_kind="none")
        self.assertEqual(self.copy_after_a_boot_without_nginx(), ("healthy", {("http", 1), ("relay", 1), ("relay", 2), ("worker", 1)}))

    def test_a_deploy_that_changes_some_roles_after_a_boot_without_nginx_keeps_a_stopped_role(self):
        self.live(artifact_kind="none")
        self.request("stop", role="relay")
        self.assertEqual(self.copy_after_a_boot_without_nginx(), ("degraded", {("http", 1), ("relay", 2), ("worker", 1)}))

    def rebooted_with_only_held_roles(self):
        """Boot had nothing to start: the pause holds the only role that is enabled."""
        self.live(worker=False)
        self.request("stop", role="http")
        self.request("down", confirm=True)
        self.reboot(refusal=None)
        self.assertEqual(self.running(), set())

    def test_an_up_after_a_reboot_with_only_held_roles(self):
        self.rebooted_with_only_held_roles()
        self.request("up", confirm=True)
        self.assertEqual(self.running(), {"relay"})

    def test_a_pause_that_the_application_ended_after_a_reboot_with_only_held_roles(self):
        self.rebooted_with_only_held_roles()
        self.host.maintenance_down = False
        self.request("status")
        self.assertEqual(self.running(), {"relay"})

    def paused_reboot(self, down, action):
        """A reboot in a change of the maintenance state leaves the roles and the application apart."""
        self.live()
        if not down:
            self.request("down", confirm=True)
        with failing(admission.AdmissionStore, "begin", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.request("down" if down else "up", confirm=True)
        self.assertEqual(self.host.maintenance_down, down)
        self.reboot(refusal="operation_cleanup_pending")
        self.observable()
        self.reconcile(LIVE)
        self.observable()
        self.assertTrue(self.deploy() if action == "deploy" else self.request(action))
        self.assertEqual(self.running(), {"http"} if down else {"http", "relay", "worker"})
        self.assertEqual(self.request("status")["state"]["status"], "healthy")
        if down:
            self.request("up", confirm=True)
            self.assertEqual(self.running(), {"http", "relay", "worker"})

    def test_a_restart_after_a_reboot_in_a_pause(self):
        self.paused_reboot(True, "restart")

    def test_a_deploy_after_a_reboot_in_a_pause(self):
        self.paused_reboot(True, "deploy")

    def test_a_restart_after_a_reboot_at_the_end_of_a_pause(self):
        self.paused_reboot(False, "restart")

    def test_a_deploy_after_a_reboot_at_the_end_of_a_pause(self):
        self.paused_reboot(False, "deploy")


class RefusedInTimeTests(ReconcileFixture):
    """What an operation would refuse after its stop is refused before it, while the application still runs."""

    def refused_while_running(self, code, text, *commands):
        running = dict(self.host.running)
        for command in commands:
            action, _, role = command.partition(" ")
            with self.subTest(command):
                with self.assertRaises(c.DeployError) as refusal:
                    self.deploy() if action == "deploy" else self.configure(TOKEN, "changed") if action == "config" else self.request(
                        action, **({"role": role} if role else {}), **({"confirm": True} if action in ("down", "up") else {}))
                self.assertEqual((refusal.exception.code, self.host.running), (code, running))
                self.assertIn(text, refusal.exception.detail)

    def test_a_unit_override_that_an_administrator_wrote(self):
        self.live()
        self.build(CORRECTED, worker=True, scheduler=False)
        override = "/etc/systemd/system/foundry-worker@abc-production.service.d"
        self.host.owned_write(self.host.paths.p(override) / "override.conf", "[Service]\nLimitNOFILE=65536\n")
        self.refused_while_running("provision_conflict", override, "deploy", "config", "restart", "restart relay", "stop relay", "down")
        shutil.rmtree(self.host.paths.p(override))
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.deploy()["status"], "healthy")

    def test_a_program_of_the_release_that_changed_on_disk(self):
        self.live()
        application, relay = self.program("http"), self.program("relay")
        with self.changed(application):
            self.refused_while_running("service_executable", application, "restart", "restart relay", "restart worker", "down")
        with self.changed(relay):
            self.refused_while_running("service_executable", relay, "restart", "restart relay", "restart worker", "config")
            # A stop starts nothing. The new record still names the reviewed program, not the one on disk.
            self.assertEqual(self.request("stop", role="relay")["status"], "degraded")
            self.refused_while_running("service_executable", relay, "restart relay", "restart")
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_a_release_with_another_version_of_a_program_that_changed_on_disk(self):
        self.live()
        with self.changed(self.program("relay")):
            self.build(CORRECTED, artifact_version="2", worker=True, scheduler=False)
            self.assertEqual(self.deploy()["status"], "healthy")

    def test_a_program_that_a_role_only_binds(self):
        self.live(artifact_kind="bound")
        inventory = lifecycle.load(self.host, self.registered())[2]
        bound = next(value.path for value in inventory.specs[inventory.identity("http")].bindings.executables if value.name == "relay-cli")
        with self.changed(bound):
            self.refused_while_running("service_executable", bound, "restart", "config")
            self.assertEqual(self.request("restart", role="relay")["status"], "healthy")  # Nothing that starts uses it.
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_a_configuration_file_of_the_release_that_changed_on_disk(self):
        self.live(templates=True, secrets=True, configuration={SECRET: "x" * 20})
        source = "deploy/files/private.yaml"
        with self.changed(lifecycle.absolute(self.host, release.release_path(self.host, self.registered(), LIVE) / source)):
            self.refused_while_running("service_config_source", source, "restart", "restart relay")
            self.refused_while_running("release_conflict", source, "config")
            self.assertEqual(self.request("restart", role="worker")["status"], "healthy")
            self.request("down", confirm=True)
            self.refused_while_running("service_config_source", source, "up")
        self.assertEqual(self.request("up", confirm=True)["status"], "healthy")

    def test_a_package_upgrade_under_a_role_that_keeps_running(self):
        self.live(artifact_kind="none", maintenance="continue")
        program, matches = self.host.paths.p("/usr/bin/jq"), release._matches_executable
        self.host.owned_write(program, program.read_bytes() + b"upgraded", 0o755)
        self.refused_while_running("service_executable", "run a plain ACTION=restart", "restart worker", "down")
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual(self.request("restart", role="worker")["status"], "healthy")
        # A package can bring the same program in a new file, and the role still runs the old one.
        with patch.object(release, "_matches_executable", side_effect=lambda observed, path: path != program and matches(observed, path)):
            self.refused_while_running("service_executable", "Run a plain ACTION=restart first", "restart worker", "down")

    def test_a_package_upgrade_before_a_server_restart(self):
        self.live(artifact_kind="none")
        program = self.host.paths.p("/usr/bin/jq")
        self.host.owned_write(program, program.read_bytes() + b"upgraded", 0o755)
        self.reboot("service_executable")  # The site stays closed.
        self.assertEqual(self.request("restart")["status"], "healthy")

    def mounted_file(self):
        root = self.host.paths.opt(self.registered()["name"]) / "artifacts"
        return "/" + next(path for path in sorted(root.rglob("*")) if path.is_file()).relative_to(self.host.paths.root).as_posix()

    def test_a_deleted_file_of_the_release_is_named(self):
        self.live(artifact_kind="bundle")
        application, member = self.program("http"), self.mounted_file()
        with self.deleted(member):
            self.refused_while_running("service_bundle", member, "restart", "restart worker", "config", "down")
        with self.deleted(application):
            self.refused_while_running("service_executable", application, "restart", "down")
            self.refused_while_running("release_conflict", "artisan", "config")
        with self.deleted(application.removesuffix("artisan") + "manifest.json"):
            self.refused_while_running("release_conflict", "manifest.json", "config")
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_a_mounted_file_of_an_artifact_that_changed_on_disk(self):
        self.live(artifact_kind="bundle")
        member = self.mounted_file()
        with self.changed(member):
            self.refused_while_running("service_bundle", member, "restart", "restart relay", "restart worker", "stop relay", "config", "down")
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_paths_that_the_installation_refuses(self):
        self.live()
        with patch.object(shared_directories, "prepare", side_effect=c.DeployError("shared_directory_owner", "Drifted.")):
            self.refused_while_running("shared_directory_owner", "Drifted.", "restart", "restart relay", "stop relay", "config", "down")
        self.build(CORRECTED, worker=True, scheduler=False)
        with patch.object(shared_directories, "check_discard", side_effect=c.DeployError("shared_directory_owner", "Drifted.")):
            self.refused_while_running("shared_directory_owner", "Drifted.", "deploy")
        for unit in services.admission_units(self.profile["instance_id"]):
            path = self.host.paths.p("/etc/systemd/system/" + unit)
            content = path.read_text()
            path.unlink()
            path.symlink_to("/dev/null")
            with redirect_stderr(io.StringIO()):  # The cleanup of old records skips what it cannot read.
                self.refused_while_running("unsafe_path", "symlink", "restart", "restart relay", "stop relay", "config", "down")
            path.unlink()
            path.write_text(content)
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_an_operation_without_room_for_its_runtime_record_is_refused_before_anything_stops(self):
        self.live()
        with patch.object(admission, "MAX_RUNTIME_RESOLUTIONS", 1):
            self.refused_while_running("network_inventory", "bound 1", "restart", "restart relay", "stop relay", "down")
        self.assertEqual(self.request("restart")["status"], "healthy")

    def unfollowed(self):
        """Why the services do not follow an application that paused or resumed itself, as status tells it."""
        return "".join(item["detail"] for item in self.request("status").get("problems", ()) if item["code"] == "maintenance_not_followed")

    def test_a_pause_that_failed_between_two_stops_is_reported_and_its_cleanup_stops_the_rest(self):
        self.live()
        self.host.maintenance_down = True
        between = lambda args, **options: args[:2] == ["systemctl", "stop"] and len(self.host.running) == 2
        with failing(self.host, "run", between), redirect_stderr(io.StringIO()):
            self.refused("injected_failure", "status")
        self.assertEqual(self.running(), {"http"})
        self.assertEqual((self.unfollowed(), self.running()), ("", {"http"}))

    def test_a_pause_that_was_recorded_but_not_carried_out_is_reported_and_repeated(self):
        self.live()
        self.host.maintenance_down = True
        with failing(admission.AdmissionStore, "begin"):
            self.refused("injected_failure", "status")
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        with failing(admission.AdmissionStore, "begin", error=PowerLoss()), self.assertRaises(PowerLoss):
            self.request("status")
        self.request("reconcile", confirm=True)
        self.assertEqual(self.running(), {"http", "relay", "worker"})
        self.assertEqual(self.unfollowed(), "")
        self.assertEqual(self.running(), {"http"})

    def test_a_stop_of_one_role_does_not_hide_a_pause_that_was_not_followed(self):
        self.live(scheduler=True)
        application = self.program("http")
        with self.changed(application):
            self.host.maintenance_down = True
            self.assertIn(application, self.unfollowed())
            self.request("stop", role="worker")
            self.assertEqual(self.running(), {"http", "relay", "scheduler"})
            self.assertIn(application, self.unfollowed())
        self.assertEqual(self.unfollowed(), "")
        self.assertEqual(self.running(), {"http"})
        self.request("up", confirm=True)
        self.assertEqual(self.running(), {"http", "relay", "scheduler"})

    def test_a_stop_of_one_role_does_not_count_a_pause_that_was_only_recorded(self):
        self.live()
        self.host.maintenance_down = True
        with failing(admission.AdmissionStore, "begin"):
            self.refused("injected_failure", "status")
        with self.changed(self.program("http")):
            self.request("stop", role="worker")
            self.assertEqual(self.running(), {"http", "relay"})
            self.assertNotEqual(self.unfollowed(), "")
        self.assertEqual(self.unfollowed(), "")
        self.assertEqual(self.running(), {"http"})

    def test_a_stop_of_one_role_does_not_hide_a_resume_that_was_not_followed(self):
        self.live()
        self.request("down", confirm=True)
        relay = self.program("relay")
        with self.changed(relay):
            self.host.maintenance_down = False
            self.assertIn(relay, self.unfollowed())
            self.request("stop", role="relay")
            self.assertEqual(self.running(), {"http"})
            self.assertEqual(self.unfollowed(), "")  # Nothing that has to start needs this program now.
        self.assertEqual(self.running(), {"http", "worker"})
        # A stop never starts another role, so it leaves the resume to the next command also when nothing is refused.
        self.request("restart")
        self.request("down", confirm=True)
        self.host.maintenance_down = False
        self.request("stop", role="relay")
        self.assertEqual(self.running(), {"http"})
        self.request("up", confirm=True)
        self.assertEqual(self.running(), {"http", "worker"})

    def failed_restart(self, role):
        with failing(self.host, "start"), redirect_stderr(io.StringIO()):
            self.refused("injected_failure", "restart", role=role)
        self.request("reconcile", confirm=True)
        self.assertEqual(self.unfollowed(), "")

    def test_a_pause_after_a_failed_restart_of_one_role_is_reported(self):
        self.live()
        self.failed_restart("relay")
        self.host.maintenance_down = True
        self.assertIn("Run a plain ACTION=restart", self.unfollowed())
        self.assertEqual(self.running(), {"http", "worker"})
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual((self.unfollowed(), self.running()), ("", {"http"}))

    def test_a_resume_after_a_failed_restart_of_one_role_is_reported(self):
        self.live(maintenance="continue")
        self.request("down", confirm=True)
        self.failed_restart("relay")
        self.host.maintenance_down = False
        self.assertIn("Run a plain ACTION=restart", self.unfollowed())
        self.assertEqual(self.running(), {"http"})
        self.assertEqual(self.request("restart")["status"], "healthy")
        self.assertEqual((self.unfollowed(), self.running()), ("", {"http", "relay", "worker"}))

    def test_status_does_not_name_a_pause_or_a_resume_while_no_role_runs(self):
        self.live()

        def restart():
            with failing(self.host, "start"), redirect_stderr(io.StringIO()):
                self.refused("injected_failure", "restart")
            self.request("reconcile", confirm=True)

        def config():
            with failing(self.host, "start"), redirect_stderr(io.StringIO()), self.assertRaises(c.DeployError):
                self.configure(TOKEN, "changed")

        def stop():
            with failing(feature_network, "withdraw", error=PowerLoss()), redirect_stderr(io.StringIO()), self.assertRaises(PowerLoss):
                self.request("stop")
            self.request("reconcile", confirm=True)

        for operation, repair in ((restart, lambda: self.request("restart")), (config, lambda: self.configure(TOKEN, "corrected")),
                                  (stop, lambda: self.request("restart"))):
            for paused in (False, True):
                with self.subTest(operation=operation.__name__, paused=paused):
                    if paused:
                        self.request("down", confirm=True)
                    operation()
                    self.assertEqual(self.running(), set())
                    self.host.maintenance_down = not paused
                    self.assertEqual(self.unfollowed(), "")
                    self.assertEqual(repair()["status"], "healthy")
                    self.assertEqual((self.unfollowed(), self.running()), ("", {"http"} if not paused else {"http", "relay", "worker"}))
                    self.host.maintenance_down = False
                    self.assertEqual(self.unfollowed(), "")

    def test_status_does_not_name_a_pause_that_has_no_role_to_stop(self):
        self.live()
        self.request("stop", role="worker")
        self.failed_restart("relay")
        self.assertEqual(self.running(), {"http"})
        self.host.maintenance_down = True
        self.assertEqual(self.unfollowed(), "")
        self.assertEqual(self.request("restart", role="all")["status"], "healthy")

    def test_status_does_not_name_a_resume_that_has_no_role_to_start(self):
        self.live()
        self.request("down", confirm=True)
        for role in ("relay", "worker"):
            self.request("stop", role=role)
        with self.changed(self.program("http")):
            self.host.maintenance_down = False
            self.assertEqual((self.unfollowed(), self.running()), ("", {"http"}))

    def test_status_answers_when_a_failed_operation_left_nothing_to_compare(self):
        self.live()
        self.failed_restart("relay")
        self.host.maintenance_down = True
        self.assertNotEqual(self.unfollowed(), "")
        record = self.store().durable / "maintenance.json"
        with self.changed(f"/{record.relative_to(self.host.paths.root)}"):
            self.assertRaises(c.DeployError, feature_maintenance.record, self.host, self.registered())
            self.assertEqual(self.unfollowed(), "")
        self.assertNotEqual(self.unfollowed(), "")

    def test_status_names_what_systemd_does_not_answer(self):
        self.live(scheduler=True)
        self.request("down", confirm=True)
        self.host.maintenance_down = False
        run = self.host.run

        def missing(args, **options):
            if args[:2] == ["systemctl", "is-enabled"] and "worker" in args[2]:
                return subprocess.CompletedProcess(args, 4, "not-found\n", "")
            return run(args, **options)

        with patch.object(self.host, "run", side_effect=missing):
            for _ in range(2):
                self.assertIn("service_enablement", self.unfollowed())
                self.assertEqual(self.running(), {"http"})
        self.assertEqual((self.unfollowed(), self.running()), ("", {"http", "relay", "scheduler", "worker"}))
        self.request("stop", role="scheduler")
        self.failed_restart("relay")
        self.assertEqual(self.running(), {"http", "worker"})
        self.host.maintenance_down = True
        service = release.service

        def unanswered(host, unit, **options):
            if "worker" in unit:
                raise c.DeployError("service_inspection", "Cannot inspect the service.")
            return service(host, unit, **options)

        with patch.object(release, "service", side_effect=unanswered):
            self.assertIn("Run a plain ACTION=restart", self.unfollowed())

    def test_status_does_not_repeat_what_another_command_repairs_meanwhile(self):
        self.live(maintenance="continue")
        self.request("down", confirm=True)
        self.failed_restart("relay")
        self.host.maintenance_down = False
        observe, stop, compared = release.services, lifecycle.stop_units, []

        def stop_units(*args, **options):
            compared.append(feature_maintenance.unfollowed(self.host, self.registered(), {"down": False}, observed, None))
            return stop(*args, **options)

        def repaired(host, entry):
            nonlocal observed
            observed = observe(host, entry)
            with patch.object(release, "services", observe), patch.object(lifecycle, "stop_units", stop_units):
                self.assertEqual(self.request("restart")["status"], "healthy")
            return observed

        observed, attempts = None, len(self.state()["history"])
        self.assertNotEqual(self.unfollowed(), "")
        with patch.object(release, "services", repaired):
            self.assertEqual(self.unfollowed(), "")
        self.assertEqual(len(self.state()["history"]), attempts + 1)
        self.assertEqual((set(compared), self.running()), ({None}, {"http", "relay", "worker"}))

    def test_a_command_does_not_wait_for_the_application_once_more_after_a_failed_operation(self):
        self.live()
        with failing(self.host, "start"), redirect_stderr(io.StringIO()):
            self.refused("injected_failure", "restart", role="relay")
        self.host.maintenance_down = True
        for reconciled in (False, True):
            if reconciled:
                self.request("reconcile", confirm=True)
            for action, expected in (("status", 1), ("logs", 0)):
                with self.subTest(action=action, reconciled=reconciled), \
                        patch.object(self.host, "run", wraps=self.host.run) as run:
                    self.request(action)
                    self.assertEqual(sum("maintenance:status" in call.args[0] for call in run.call_args_list), expected)
        self.assertNotEqual(self.unfollowed(), "")

    def test_a_deploy_after_a_resume_starts_a_held_role_that_it_does_not_change(self):
        self.live(artifact_kind="none")
        self.request("down", confirm=True)
        self.host.maintenance_down = False
        self.build(CORRECTED, artifact_kind="none", worker=True, scheduler=False, copies=2)
        self.assertEqual(self.deploy()["status"], "healthy")
        self.assertEqual(len(self.host.running), 4)

    def test_a_pause_that_cannot_be_followed_does_not_block_the_other_commands(self):
        self.live()
        application, running = self.program("http"), dict(self.host.running)
        with self.changed(application):
            self.host.maintenance_down = True  # The application has paused itself.
            self.assertTrue(self.request("status")["maintenance"]["down"])
            self.assertEqual(self.host.running, running)
            self.refused_while_running("service_executable", application, "down", "restart")
            self.build(CORRECTED, worker=True, scheduler=False)
            self.assertEqual(self.deploy()["status"], "healthy")
            self.assertEqual(self.running(), {"http"})

    def test_only_a_deploy_follows_a_first_deploy_that_failed_before_its_release_was_registered(self):
        self.build(LIVE)
        self.bootstrap()
        self.failed_deploy(failing(feature_network, "withdraw"))
        self.assertNotIn("deployment_selection", self.registered())
        self.refused_while_running("no_release", "no active release", "restart", "stop", "down", "up", "config")
        self.assertEqual(self.deploy()["status"], "healthy")


class SurroundingsTests(ReconcileFixture):
    def stuck(self, **options):
        self.live()
        self.migrating(FAILED)
        self.build(FAILED, **options)
        self.failed_deploy(failing(feature_network, "withdraw"))

    def test_new_tools_can_be_installed_before_the_reconcile(self):
        self.stuck()
        with self.updated_tools() as bundle:
            self.reconcile(FAILED, unfinished=True)
            self.assertEqual(self.installed_bundles(), {bundle})
            self.assertEqual(self.rollback(LIVE)["status"], "healthy")

    def test_new_tools_can_be_installed_between_the_selection_writes(self):
        self.live()
        self.build(FAILED)
        with failing(admission.AdmissionStore, "_write", lambda store, path, value: path.name == "resolution.json", PowerLoss()), \
                self.assertRaises(PowerLoss):
            self.deploy()
        with self.updated_tools() as bundle:
            self.assertNotIn(bundle, self.installed_bundles())
            self.reconcile(FAILED, unfinished=True)
            self.assertEqual(self.installed_bundles(), {bundle})
            self.assertEqual(self.deploy()["status"], "healthy")

    def installed_bundles(self):
        return {value.bundle for value in services.installed_generations(self.host, self.registered()).values()}

    @contextmanager
    def updated_tools(self):
        candidate = self.host.paths.root / "candidate"
        shutil.copytree(TOOLS, candidate, ignore=shutil.ignore_patterns("__pycache__"))
        changed = candidate / "lib/services.py"
        changed.write_text(changed.read_text() + "\n# reviewed upgrade fixture\n")
        plan = upgrades.plan_upgrade(self.host, candidate)
        self.assertEqual(upgrades.apply_upgrade(self.host, candidate, plan["plan_token"], str(uuid.uuid4()))["outcome"], "succeeded")
        self.envelope = upgrades.protocol_metadata(candidate)
        with patch.object(manager, "__file__", str(candidate / "server/manage.py")), \
                patch.object(lifecycle, "__file__", str(candidate / "lib/feature_lifecycle.py")):
            yield upgrades.tool_bundle(candidate)[2]

    def test_a_registry_that_older_tools_left_half_changed(self):
        """Their cleanup registered the selection of the failed deploy, and kept the topology of the release before it."""
        self.stuck()
        registry = self.host.read_registry()
        entry = registry["instances"][self.profile["instance_id"]]
        entry["deployment_selection"] = c.record_document(self.store()._selection()[0])
        self.host.journal(registry, entry)
        self.observable()
        self.reconcile(FAILED, unfinished=True)
        self.assertEqual(self.rollback(LIVE)["status"], "healthy")
        self.assertEqual(self.running(), {"http", "relay", "worker"})

    def test_a_commit_that_older_tools_closed(self):
        # Their cleanup stopped and closed the units but left the selection committed, in the registry as well.
        self.live()
        self.build(FAILED)
        self.failed_deploy(failing(release, "narrow_redis_grants"))
        registry, path = self.host.read_registry(), self.store().durable / "selection.json"
        committed = c.read_json(path)
        committed["admission"]["disposition"] = "committed"
        c.atomic_json(path, committed, mode=0o600)
        entry = registry["instances"][self.profile["instance_id"]]
        entry["deployment_selection"] = committed
        self.host.journal(registry, entry)
        self.reconcile(FAILED)
        self.assertEqual(self.request("restart")["status"], "healthy")

    def test_the_local_command_accepts_a_placement_that_the_failed_release_changes(self):
        from test_local import cli
        self.live()
        self.build(FAILED, copies=2)
        local = json.loads(json.dumps(self.profile))
        self.host.owned_write(self.host.paths.root / "deploy/topology.json", json.dumps(self.topology.projection()))
        self.failed_deploy(failing(feature_network, "withdraw"))
        self.assertNotEqual(self.registered()["profile"], local)
        calls = []
        def request(action, request, *rest):
            calls.append(action)
            return manager.execute(self.host, action, {**request, **self.envelope})
        ssh = Mock()
        ssh.request.side_effect = request
        with patch.object(cli, "SSH", return_value=ssh), patch.object(cli, "ROOT", self.host.paths.root), \
                patch.object(cli, "confirm"), patch.object(cli, "say"), patch.object(cli, "display") as display, \
                patch.object(cli, "save_profile") as save:
            for action, expected in (("status", ["sync", "status"]), ("logs", ["sync", "status", "logs"]),
                                     ("reconcile", ["sync", "status", "reconcile", "status"])):
                with self.subTest(action), patch.dict(os.environ, ACTION=action):
                    calls.clear()
                    cli.deploy(self.project, json.loads(json.dumps(local)), {})
                    self.assertEqual(calls, expected)
        self.assertTrue(display.call_args.args[0]["release_unfinished"])
        self.assertEqual(self.registered()["profile"], local)
        save.assert_not_called()

    def test_reconcile_refuses_a_host_recovery_and_more_than_one_operation(self):
        self.stuck()
        path = operations.directory(self.host, self.attempt()["operation_id"]) / "request.json"
        original = path.read_bytes()
        c.atomic_json(path, {**c.read_json(path), "action": "recover-activate"}, mode=0o600)
        self.assertIn("host recovery", self.refused("operation_reconcile_unavailable", "reconcile", confirm=True))
        path.write_bytes(original)
        other = str(uuid.uuid4())
        self.store().cleanup_status(other, "f" * 32, "closed")
        self.refused("operation_cleanup_pending", "reconcile", confirm=True)
        self.store().cleanup_status(other, "f" * 32, "complete")
        self.reconcile(FAILED, unfinished=True)

    def test_a_running_operation_is_never_reconciled(self):
        self.live()
        self.build(FAILED)
        seen = []
        def inside(*arguments, **options):
            # The operation holds both locks; without them its live unit still refuses.
            unit = services.unit_state
            with patch.object(services, "unit_state", side_effect=lambda host, name: {**unit(host, name), **(
                    {"ActiveState": "active", "MainPID": "4242", "ControlGroup": ""} if name.startswith("foundry-operation-") else {})}), \
                    self.assertRaises(c.DeployError) as refused:
                operations.reconcile(self.host, self.host.read_registry(), self.registered())
            seen.append(refused.exception.code)
            raise c.DeployError("injected_failure", "Injected.")
        with patch.object(feature_maintenance, "publish_markers", side_effect=inside):
            self.refused("injected_failure", "activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertEqual(seen, ["feature_stop_unverified"])
        self.assertEqual(self.running(), {"http", "relay", "worker"})
