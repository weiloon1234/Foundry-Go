"""Public host-report contract and privacy regression fixtures; no services."""

import copy
from contextlib import nullcontext
from dataclasses import replace
import ipaddress
import json
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

import report
from contracts import atomic_json, instance_paths
from host import Host, Paths

HOST_ID = "10000000-0000-4000-8000-000000000001"
PROJECT_ID = "20000000-0000-4000-8000-000000000002"
INSTANCE_ID = "30000000-0000-4000-8000-000000000003"
SECRET = "REPORT_MUST_NOT_EXPOSE_THIS_SECRET"


def instance(name="abc-production", environment="production", instance_id=INSTANCE_ID, project_id=PROJECT_ID, project="abc"):
    from test_contracts import fixture
    from contracts import identity
    p, profile, entry = fixture(project, environment, project_id, HOST_ID)
    profile["instance_id"] = instance_id
    entry.update(identity(p, profile))
    entry["allocations"].update(http_port=8100, uid=None, gid=None)
    profile["public_env"] = {"VITE_TEST": SECRET}
    return entry


class FixturePaths:
    def __init__(self, root):
        self.root = root.resolve()

    def p(self, path):
        return self.root / path.lstrip("/")

    def opt(self, name):
        return self.p(instance_paths(name)["application"])

    def instance_config(self, name):
        return self.p(instance_paths(name)["configuration"])

    def data(self, name):
        return self.p(instance_paths(name)["data"])


class FixtureHost:
    check_result = Host.check_result

    def __init__(self, root):
        self.paths = FixturePaths(root)
        from test_contracts import registry
        self.registry = registry(instance())
        self.states = {INSTANCE_ID: {"schema": 1, "instance_id": INSTANCE_ID, "configuration_revision": 1, "status": "never_deployed", "current": None, "previous": None, "last_attempt": None, "history": [], "secret": SECRET}}
        proc = self.paths.p("/proc")
        proc.mkdir()
        (proc / "meminfo").write_text("MemTotal: 2048 kB\nMemAvailable: 1024 kB\n")
        (proc / "uptime").write_text("123.90 456.0\n")
        self.commands = []
        self.outputs = {}
        self.failures = {}

    def run(self, args, **kwargs):
        command = [str(item) for item in args]
        self.commands.append(command)
        if command[0] in self.failures:
            raise self.failures[command[0]]
        defaults = {"systemctl": "", "ss": "", "ufw": "Status: inactive\n",
                    "sshd": "passwordauthentication no\npermitrootlogin prohibit-password\n"}
        if "migrate:status" in command:
            return subprocess.CompletedProcess(command, 0, json.dumps({"targets": [{"schema": "public", "migrations": [],
                "disabled_pending": [{"key": {"origin": "feature", "id": "001"}, "state": "pending_feature_disabled"}]}]}), "")
        if command[:2] == ["systemctl", "is-enabled"]:
            return subprocess.CompletedProcess(command, 1, "disabled\n", "")
        output = self.outputs.get(tuple(command), self.outputs.get(command[0], defaults.get(command[0], "")))
        return subprocess.CompletedProcess(command, 0, output, "")

    def read_registry(self, missing=False):
        return copy.deepcopy(self.registry)

    def load_state(self, entry):
        return copy.deepcopy(self.states[entry["profile"]["instance_id"]])


class ReportTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.host = FixtureHost(Path(self.temporary.name))
        self.service = patch.object(report, "service", return_value={"load": "loaded", "active": "inactive", "substate": "dead"}).start()
        self.ready = patch.object(report, "readiness", return_value={"ready": True, "http_status": 200}).start()
        self.cert = patch.object(report, "certificate", return_value={"status": "unconfigured", "expires_at": None}).start()
        # The machine running these tests must not decide whether the fixture host looks low on disk.
        patch.object(report.shutil, "disk_usage", return_value=shutil._ntuple_diskusage(100 * 1024 ** 3, 50 * 1024 ** 3, 50 * 1024 ** 3)).start()
        self.addCleanup(patch.stopall)

    def item(self, result):
        return result["projects"][0]["instances"][0]

    def test_two_copy_readiness_uses_owned_receipts_and_reports_missing_copy(self):
        import admission
        import contracts as c
        import release
        import services
        from test_admission import helper
        from test_copies_ops import expanded_inventory
        inventory, entry = expanded_inventory()
        identities = inventory.copies("relay")
        host = Host(Paths(self.host.paths.root))
        store = admission.AdmissionStore(host, inventory.profile.instance_id)
        invocations = {identity: replace(helper("relay", invocation=str(identity.ordinal) * 32,
                          spec=c.canonical_digest(c.record_document(inventory.specs[identity]))), unit=identity)
                       for identity in identities}
        for invocation in invocations.values():
            path = store._receipt(invocation)
            path.parent.mkdir(parents=True, exist_ok=True)
            atomic_json(path, c.record_document(invocation), mode=0o600)

        def service(host, unit, **kwargs):
            identity = next(identity for identity in identities if inventory.units[identity] == unit)
            invocation = invocations[identity]
            return {"ActiveState": "active", "MainPID": str(invocation.process.pid),
                    "InvocationID": invocation.process.invocation_id}

        with patch.object(report, "role_service", side_effect=service), \
                patch.object(admission, "executor_alive", return_value=True), \
                patch.object(admission.AdmissionStore, "preparation", side_effect=lambda _: nullcontext()), \
                patch.object(release, "_matches_executable", return_value=True), \
                patch.object(services, "probe", return_value=True) as probe:
            for missing in (False, True):
                with self.subTest(missing=missing):
                    if missing:
                        store._receipt(invocations[identities[1]]).unlink()
                    observations = {identity: {"held": False, "enabled": True} for identity in identities}
                    problems = []
                    report.copy_report_details(host, entry, observations, (None, None, inventory),
                                               None, problems, time.monotonic() + 5)
                    self.assertEqual(observations[identities[0]]["readiness"], {"status": "ready", "ready": True})
                    if missing:
                        self.assertEqual(problems, [{"code": "copy_readiness_unverified",
                            "instance_id": inventory.profile.instance_id, "detail": "relay@2 is not verified ready."}])
                        self.assertEqual(observations[identities[1]]["admission"], "unverified")
                    else:
                        self.assertEqual(problems, [])
                        self.assertEqual(observations[identities[1]]["readiness"], {"status": "ready", "ready": True})
                        self.assertEqual(probe.call_count, 2)

    def test_several_copies_before_first_deploy_do_not_report_degraded(self):
        from test_contracts import registry
        from test_copies_ops import expanded_inventory
        inventory, _ = expanded_inventory()
        instance_id = inventory.profile.instance_id
        entry = instance(instance_id=instance_id)
        # expanded_inventory replaces the parsed counts only; the projected document keeps one copy.
        entry["profile"] = {**inventory.profile.projection(), "placement": dict(inventory.profile.placement)}
        entry["topology"] = {**inventory.topology.projection(), "sha256": inventory.topology.sha256}
        self.host.registry = registry(entry)
        self.host.states = {instance_id: {**self.host.states[INSTANCE_ID], "instance_id": instance_id}}
        result = report.collect_report(self.host)
        self.assertEqual(len(self.item(result)["services"]["relay"]["copies"]), 2)
        self.assertEqual(self.item(result)["status"], "never_deployed")
        self.assertNotIn({"code": "instance_degraded", "instance_id": instance_id}, result["problems"])

    def test_declared_network_reports_unknown_dhcp_owner_with_actionable_details(self):
        import listeners
        import release
        from test_services import inventory_fixture
        inventory, _, _ = inventory_fixture()
        socket = listeners.ObservedSocket(listeners.SocketIdentity("udp", 4, "10.0.2.15", 68), (42,))
        with patch.object(listeners, "observe_sockets", return_value=(socket,)), \
                patch.object(listeners, "process_members", return_value=frozenset()), \
                patch.object(release, "_process", return_value={"exe": "/private/secret/impostor"}), \
                patch.object(listeners, "_network_client") as verified:
            for known in (True, False):
                verified.return_value = known
                network = report.declared_network(self.host, inventory.profile, topology=inventory.topology,
                    host_claims=(), host_confinement={"sockets": (), "roles": []})
                self.assertEqual(len(network["unexpected_exposure"]), 0 if known else 1)
                if not known:
                    problems = []
                    report.listener_problem(problems, network["unexpected_exposure"][0])
                    self.assertEqual(problems, [{"code": "unexpected_public_listener",
                        "socket": {"transport": "udp", "family": 4, "address": "10.0.2.15", "port": 68},
                        "detail": "udp [10.0.2.15]:68; processes: impostor"}])
                    self.assertNotIn("/private/secret", json.dumps(network))

    def test_deferred_renewal_is_a_problem_with_detail(self):
        entry = self.host.registry["instances"][INSTANCE_ID]
        entry["certificate"]["renewal_deferred"] = {"checked_at": "2026-11-04T00:00:00Z", "detail": "Staging unreachable"}
        result = report.collect_report(self.host)
        self.assertFalse(result["complete"])
        self.assertIn("certificate_renewal_unverified", [p["code"] for p in result["problems"]])
        self.assertEqual("Staging unreachable", self.item(result)["certificate"]["renewal_deferred"]["detail"])
        self.cert.side_effect = OSError("unavailable")
        result = report.collect_report(self.host)
        problem = next(p for p in result["problems"] if p["code"] == "certificate_renewal_unverified")
        self.assertEqual("Staging unreachable", problem["detail"])

    def test_inactive_enabled_roles_warn_that_they_will_start_on_reboot(self):
        from topology import selected_units
        entry = self.host.registry["instances"][INSTANCE_ID]
        unit = next(iter(selected_units(entry, "http").values()))
        original = self.host.run
        def run(args, **kwargs):
            if args == ["systemctl", "is-enabled", unit]:
                return subprocess.CompletedProcess(args, 0, "enabled\n", "")
            return original(args, **kwargs)
        for status in ("stopped", "degraded"):
            self.host.states[INSTANCE_ID]["status"] = status
            with patch.object(self.host, "run", side_effect=run):
                result = report.collect_report(self.host)
            problem = next(item for item in result["problems"] if item["code"] == "stopped_role_enabled")
            self.assertIn("http", problem["detail"])
            self.assertIn("start on reboot", problem["detail"])
            self.assertIn("Run ACTION=stop ROLE=http again" if status == "degraded" else "Run ACTION=stop again", problem["detail"])
            self.assertFalse(result["complete"])
            self.assertTrue(self.item(result)["services"]["http"]["enabled"])
            result = report.collect_report(self.host)
            self.assertNotIn("stopped_role_enabled", [item["code"] for item in result["problems"]])

    def test_degraded_instance_reports_deliberately_inactive_roles(self):
        self.host.states[INSTANCE_ID].update(status="degraded", current={"version": "test"})
        result = report.collect_report(self.host)
        self.assertFalse(result["complete"])
        codes = [p["code"] for p in result["problems"]]
        self.assertIn("instance_degraded", codes)
        self.assertIn("role_inactive", codes)
        self.assertNotIn("instance_status_unknown", codes)

    def test_deliberately_stopped_instance_has_no_inactive_role_problem(self):
        self.host.states[INSTANCE_ID].update(status="stopped", current={"version": "test"})
        result = report.collect_report(self.host)
        self.assertNotIn("role_inactive", [p["code"] for p in result["problems"]])

    def test_before_first_deploy_has_stable_identity_and_no_secrets(self):
        before = copy.deepcopy((self.host.registry, self.host.states))
        files = {str(p): p.read_bytes() for p in self.host.paths.root.rglob("*") if p.is_file()}
        result = report.collect_report(self.host)
        self.assertTrue(result["complete"])
        self.assertEqual(result["schema"], 2)
        self.assertEqual(result["host"]["host_id"], HOST_ID)
        self.assertEqual(result["host"]["resources"]["memory_total_bytes"], 2097152)
        self.assertEqual(result["host"]["resources"]["uptime_seconds"], 123)
        self.assertEqual(self.item(result)["status"], "never_deployed")
        self.assertIsNone(self.item(result)["current_release"])
        self.assertNotIn(SECRET, json.dumps(result))
        self.assertEqual((self.host.registry, self.host.states), before)
        self.assertEqual(files, {str(p): p.read_bytes() for p in self.host.paths.root.rglob("*") if p.is_file()})

    def test_backup_freshness_projects_only_recorded_public_receipts(self):
        completed = report.dt.datetime.now(report.dt.timezone.utc) - report.dt.timedelta(hours=2)
        self.host.registry["instances"][INSTANCE_ID]["backup"] = {
            "destination_ref": "/etc/foundry/private-repository.json", "last_complete_id": "backup-1",
            "last_complete_at": completed.isoformat(), "last_attempt_outcome": "complete",
            "policy": {"interval_hours": 24, "full_retention_days": 35, "pitr_days": 28, "secret": SECRET},
            "database": {"status": "complete", "configuration_revision": self.host.registry["instances"][INSTANCE_ID].get("configuration_revision"),
                "database_point": {"status": "complete", "completed_at": completed.isoformat()},
                "key_archive": {"status": "complete"}},
            "credentials": {"secret": SECRET}, "configuration_sha256": SECRET}
        result = report.collect_report(self.host)
        backup = self.item(result)["backup"]
        self.assertEqual("backup-1", backup["last_complete_id"])
        self.assertTrue(backup["fresh"])
        self.assertGreaterEqual(backup["age_seconds"], 7200)
        self.assertNotIn(SECRET, json.dumps(result))
        self.assertNotIn("destination_ref", backup)

    def test_a_recent_backup_of_an_earlier_configuration_names_its_cause(self):
        completed = (report.dt.datetime.now(report.dt.timezone.utc) - report.dt.timedelta(hours=2)).isoformat()
        entry = self.host.registry["instances"][INSTANCE_ID]
        entry["configuration_revision"] = 6
        entry["backup"] = {
            "destination_ref": "configured", "last_complete_id": "backup-1", "last_complete_at": completed, "last_attempt_outcome": "complete",
            "database": {"status": "complete", "configuration_revision": 5, "key_archive": {"status": "complete"},
                         "database_point": {"status": "complete", "completed_at": completed}}}
        result = report.collect_report(self.host)
        self.assertFalse(self.item(result)["backup"]["fresh"])
        stale = [item for item in result["problems"] if item["code"] == "backup_stale"]
        self.assertEqual([{"code": "backup_stale", "instance_id": INSTANCE_ID, "detail": report.SUPERSEDED_BACKUP}], stale)
        self.assertIn("ACTION=backup-run", report.SUPERSEDED_BACKUP)
        entry["backup"]["database"]["configuration_revision"] = 6
        self.assertNotIn("backup_stale", [item["code"] for item in report.collect_report(self.host)["problems"]])
        # With another cause that detail would hide the real one: the schedule stopped, or the record is incomplete.
        old = (report.dt.datetime.now(report.dt.timezone.utc) - report.dt.timedelta(days=9)).isoformat()
        for name, change in {"old": lambda: (entry["backup"].update(last_complete_at=old), entry["backup"]["database"].update(configuration_revision=5)),
                             "no revision": lambda: (entry["backup"].update(last_complete_at=completed), entry["backup"]["database"].pop("configuration_revision"))}.items():
            with self.subTest(name=name):
                change()
                self.assertEqual([{"code": "backup_stale", "instance_id": INSTANCE_ID}],
                                 [item for item in report.collect_report(self.host)["problems"] if item["code"] == "backup_stale"])

    def test_stale_and_failed_backups_are_reported_without_repository_io(self):
        completed = report.dt.datetime.now(report.dt.timezone.utc) - report.dt.timedelta(days=2)
        self.host.registry["instances"][INSTANCE_ID]["backup"] = {
            "destination_ref": "configured", "last_complete_at": completed.isoformat(),
            "last_attempt_outcome": "failed", "policy": {"interval_hours": 24}}
        result = report.collect_report(self.host)
        self.assertFalse(self.item(result)["backup"]["fresh"])
        self.assertIn({"code": "backup_stale", "instance_id": INSTANCE_ID}, result["problems"])
        self.assertIn({"code": "backup_failed", "instance_id": INSTANCE_ID}, result["problems"])

    def test_missing_backup_reports_operator_full_backup_command(self):
        self.host.registry["instances"][INSTANCE_ID]["backup"] = {"destination_ref": "configured"}
        result = report.collect_report(self.host)
        self.assertIsNone(self.item(result)["backup"]["last_complete_id"])
        self.assertIn({"code": "backup_missing", "instance_id": INSTANCE_ID,
                       "detail": "No completed backup. Run ACTION=backup-run BACKUP_KIND=full make deploy."},
                      result["problems"])

    def test_only_a_root_report_names_storage_access_that_reaches_the_backups(self):
        self.host.registry["instances"][INSTANCE_ID]["provisioning"]["state"] = "ready"
        finding = {"code": "backup_key_shared", "instance_id": INSTANCE_ID, "detail": "Disk uploads uses the access key."}
        with patch("backup.shared_access", return_value=[(finding["code"], finding["detail"])]) as shared:
            with patch.object(report.os, "geteuid", return_value=1000):
                self.assertNotIn(finding, report.collect_report(self.host)["problems"])
            shared.assert_not_called()
            with patch.object(report.os, "geteuid", return_value=0):
                self.assertIn(finding, report.collect_report(self.host)["problems"])
                shared.side_effect = ValueError("not text")
                self.assertIn(("backup_access_unavailable", INSTANCE_ID),
                              [(problem["code"], problem.get("instance_id")) for problem in report.collect_report(self.host)["problems"]])
                self.host.registry["instances"][INSTANCE_ID]["provisioning"]["state"] = "failed"
                self.assertFalse(any(problem["code"].startswith("backup_") and "access" in problem["code"]
                                     for problem in report.collect_report(self.host)["problems"]))

    def test_missing_backup_finding_requires_configured_repository_and_no_receipt(self):
        for value in ({}, {"destination_ref": "configured", "last_complete_id": "completed-bundle"}):
            with self.subTest(backup=value):
                problems = []
                report.backup_freshness({"backup": value}, problems, INSTANCE_ID)
                self.assertNotIn("backup_missing", [item["code"] for item in problems])

    def test_invalid_backup_timestamp_cannot_claim_freshness(self):
        for timestamp in ("2026-01-01T00:00:00", "not-a-timestamp", "9999-01-01T00:00:00Z"):
            with self.subTest(timestamp=timestamp):
                problems = []
                result = report.backup_freshness({"backup": {"destination_ref": "configured", "last_complete_at": timestamp}}, problems, INSTANCE_ID)
                self.assertIsNone(result["age_seconds"])
                self.assertFalse(result["fresh"])
                self.assertIn({"code": "backup_state_invalid", "instance_id": INSTANCE_ID}, problems)

    def test_freshness_uses_database_interval_and_bundle_revision(self):
        clock = report.dt.datetime.now(report.dt.timezone.utc)
        entry = {"configuration_revision": 2, "backup": {"destination_ref": "configured", "last_complete_id": "bundle",
            "last_complete_at": clock.isoformat(),
            "database": {"status": "complete", "configuration_revision": 2, "completed_at": clock.isoformat(),
                "database_point": {"status": "complete", "completed_at": clock.isoformat()},
                "key_archive": {"status": "complete", "completed_at": clock.isoformat()}}}}
        maximum_age = report.BACKUP_FRESH_SECONDS
        for age, fresh in ((2 * 3600, True), (maximum_age - 60, True), (maximum_age + 60, False), (36 * 3600, False)):
            with self.subTest(age=age):
                point_time = (clock - report.dt.timedelta(seconds=age)).isoformat()
                entry["backup"]["database"]["database_point"]["completed_at"] = point_time
                result = report.backup_freshness(entry, [], INSTANCE_ID)
                self.assertEqual(result["fresh"], fresh)
                self.assertEqual(result["last_complete_at"], point_time)
        entry["backup"]["database"]["database_point"]["completed_at"] = clock.isoformat()
        entry["backup"]["database"]["configuration_revision"] = 1
        self.assertFalse(report.backup_freshness(entry, [], INSTANCE_ID)["fresh"])
        entry["backup"]["database"]["configuration_revision"] = 2
        for component in ("database_point", "key_archive"):
            with self.subTest(component=component):
                entry["backup"]["database"][component]["status"] = "running"
                self.assertFalse(report.backup_freshness(entry, [], INSTANCE_ID)["fresh"])
                entry["backup"]["database"][component]["status"] = "complete"
        for timestamp in ("not-a-timestamp", "2026-01-01T00:00:00", "9999-01-01T00:00:00Z", None):
            with self.subTest(timestamp=timestamp):
                entry["backup"]["database"]["database_point"]["completed_at"] = timestamp
                problems = []
                self.assertFalse(report.backup_freshness(entry, problems, INSTANCE_ID)["fresh"])
                self.assertIn({"code": "backup_state_invalid", "instance_id": INSTANCE_ID}, problems)

    def test_service_exposes_live_process_identity_and_restart_count(self):
        patch.stopall()
        with patch.object(report, "role_service", return_value={"LoadState": "loaded", "ActiveState": "active",
                "SubState": "running", "MainPID": "421", "NRestarts": "3", "exe": "/opt/foundry/apps/abc-production/releases/v1/artisan"}) as observe:
            result = report.service(self.host, "foundry-http@abc-production.service", time.monotonic() + 10)
        self.assertEqual(421, result["main_pid"])
        self.assertEqual(3, result["restarts"])
        self.assertEqual("/opt/foundry/apps/abc-production/releases/v1/artisan", result["exe"])
        observe.assert_called_once()

    def test_undeclared_worker_is_not_probed_or_reported(self):
        from topology import validate_topology
        self.host.registry["instances"][INSTANCE_ID]["topology"] = validate_topology({"schema": 1, "roles": [{"name": "http"}, {"name": "scheduler"}]})
        item = self.item(report.collect_report(self.host))
        self.assertEqual({"http", "scheduler"}, set(item["services"]))
        self.assertFalse(any("worker" in call.args[1] for call in self.service.call_args_list))

    def test_projects_group_multiple_environments(self):
        for name, env, iid, pid, project in [
            ("abc-staging", "staging", "30000000-0000-4000-8000-000000000004", PROJECT_ID, "abc"),
            ("other-prod", "prod", "30000000-0000-4000-8000-000000000005", "20000000-0000-4000-8000-000000000005", "other"),
        ]:
            self.host.registry["instances"][iid] = instance(name, env, iid, pid, project)
            self.host.states[iid] = {**self.host.states[INSTANCE_ID], "instance_id": iid}
        result = report.collect_report(self.host)
        self.assertEqual([p["project"] for p in result["projects"]], ["abc", "other"])
        self.assertEqual([i["environment"] for i in result["projects"][0]["instances"]], ["production", "staging"])

    def test_release_and_failure_projection_excludes_diagnostics(self):
        self.host.states[INSTANCE_ID].update({"status": "failed", "current": {"version": "v1", "commit": "abcdef", "secrets": SECRET}, "last_attempt": {"id": "attempt1", "outcome": "failed", "error": "migration_failed", "stdout": SECRET}, "history": [{"secret": SECRET}]})
        result = report.collect_report(self.host)
        self.assertEqual(self.item(result)["last_attempt"]["error_code"], "migration_failed")
        self.assertNotIn(SECRET, json.dumps(result))

    def test_healthy_state_needs_matching_active_release_and_readiness(self):
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running"}
        release_dir = self.host.paths.opt("abc-production") / "releases" / "v1"
        release_dir.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(release_dir)
        self.host.states[INSTANCE_ID].update({"status": "healthy", "current": {"version": "v1"}})
        self.service.return_value.update(main_pid=42, exe=str(release_dir / "artisan"))
        self.assertTrue(self.item(report.collect_report(self.host))["metadata_consistent"])
        self.ready.return_value = {"ready": False, "http_status": 503}
        result = report.collect_report(self.host)
        self.assertFalse(result["complete"])
        self.assertFalse(self.item(result)["metadata_consistent"])
        self.assertEqual(self.item(result)["status"], "unknown")
        self.assertEqual(self.item(result)["recorded_status"], "healthy")
        self.assertIn({"code": "instance_state_inconsistent", "instance_id": INSTANCE_ID}, result["problems"])

    def test_migration_status_readable_and_unavailable_detail_never_leaks_application_output(self):
        self.host.paths.instance_config("abc-production").mkdir(parents=True)
        (self.host.paths.instance_config("abc-production") / "app.env").write_text("")
        self.host.paths.data("abc-production").mkdir(parents=True)
        release_dir = self.host.paths.opt("abc-production") / "releases" / "v1"
        release_dir.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(release_dir)
        self.host.states[INSTANCE_ID].update(status="healthy", current={"version": "v1"})
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running",
                                     "main_pid": 42, "exe": str(release_dir / "artisan")}
        with patch.object(report.os, "geteuid", return_value=0), \
                patch.object(report.maintenance, "status", return_value={"down": False}):
            readable = report.collect_report(self.host)
        self.assertEqual({
            "pending": False,
            "targets": [{"schema": "public", "disabled_pending": [
                {"key": {"origin": "feature", "id": "001"}, "state": "pending_feature_disabled"}]}],
        }, self.item(readable)["migrations"])
        self.assertNotIn("migration_status_unavailable", [p["code"] for p in readable["problems"]])

        original_run = self.host.run
        def failing_migrations(args, **kwargs):
            if "migrate:status" in [str(item) for item in args]:
                return subprocess.CompletedProcess(args, 1, "stdout " + SECRET, "stderr " + SECRET)
            return original_run(args, **kwargs)

        with patch.object(report.os, "geteuid", return_value=0), \
                patch.object(report.maintenance, "status", return_value={"down": False}), \
                patch.object(self.host, "run", side_effect=failing_migrations):
            failed = report.collect_report(self.host)
        self.assertIsNone(self.item(failed)["migrations"])
        self.assertIn({
            "code": "migration_status_unavailable",
            "instance_id": INSTANCE_ID,
            "detail": "Run ACTION=migrate-status to see why.",
        }, failed["problems"])
        self.assertNotIn(SECRET, json.dumps(failed))

        def budget_exceeded(args, **kwargs):
            if "migrate:status" in [str(item) for item in args]:
                raise report.ReportBudgetExceeded("report budget exhausted")
            return original_run(args, **kwargs)

        with patch.object(report.os, "geteuid", return_value=0), \
                patch.object(report.maintenance, "status", return_value={"down": False}), \
                patch.object(self.host, "run", side_effect=budget_exceeded):
            timed_out = report.collect_report(self.host)
        self.assertIn({"code": "report_budget_exhausted"}, timed_out["problems"])
        self.assertNotIn("migration_status_unavailable", [p["code"] for p in timed_out["problems"]])

    def test_migration_and_maintenance_probes_use_application_limit_and_remaining_budget(self):
        import release
        from timing_support import ManualClock
        self.host.paths.instance_config("abc-production").mkdir(parents=True)
        (self.host.paths.instance_config("abc-production") / "app.env").write_text("")
        self.host.paths.data("abc-production").mkdir(parents=True)
        release_dir = self.host.paths.opt("abc-production") / "releases" / "v1"
        release_dir.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(release_dir)
        self.host.states[INSTANCE_ID].update(status="healthy", current={"version": "v1"})
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running",
                                     "main_pid": 42, "exe": str(release_dir / "artisan")}

        original_run = self.host.run
        recorded_timeouts = {}

        def capture_timeouts(args, **kwargs):
            command = [str(item) for item in args]
            if "migrate:status" in command:
                recorded_timeouts["migrate:status"] = kwargs["timeout"]
            elif "maintenance:status" in command:
                recorded_timeouts["maintenance:status"] = kwargs["timeout"]
                return subprocess.CompletedProcess(command, 0, '{"down":false}', "")
            elif command and command[0] in ("systemctl", "ss"):
                recorded_timeouts[command[0]] = kwargs["timeout"]
            return original_run(args, **kwargs)

        clock = ManualClock(1000.0)
        with patch.object(report, "time", clock), \
                patch.object(report.os, "geteuid", return_value=0), \
                patch.object(self.host, "run", side_effect=capture_timeouts):
            full_budget = report.collect_report(self.host)
        self.assertEqual(release.MIGRATION_REPORT_TIMEOUT, recorded_timeouts["migrate:status"])
        self.assertEqual(5.0, recorded_timeouts["migrate:status"])
        self.assertEqual(release.MIGRATION_REPORT_TIMEOUT, recorded_timeouts["maintenance:status"])
        self.assertEqual(report.CHECK_TIMEOUT, recorded_timeouts["systemctl"])
        self.assertEqual(report.CHECK_TIMEOUT, recorded_timeouts["ss"])
        self.assertEqual({"down": False}, self.item(full_budget)["maintenance"])
        self.assertNotIn("migration_status_unavailable", [p["code"] for p in full_budget["problems"]])

        # When less than 5 seconds remain in the report budget, both probes receive the smaller remaining budget.
        low_clock = ManualClock(2000.0)
        low_timeouts = {}

        def low_budget_run(args, **kwargs):
            command = [str(item) for item in args]
            if "migrate:status" in command:
                low_timeouts["migrate:status"] = kwargs["timeout"]
                low_clock.advance(1.0)
            elif "maintenance:status" in command:
                low_timeouts["maintenance:status"] = kwargs["timeout"]
                return subprocess.CompletedProcess(command, 0, '{"down":false}', "")
            return original_run(args, **kwargs)

        def slow_readiness(port, deadline):
            low_clock.advance(report.REPORT_BUDGET - 2.5)
            return {"ready": True, "http_status": 200}

        with patch.object(report, "time", low_clock), \
                patch.object(report.os, "geteuid", return_value=0), \
                patch.object(report, "readiness", side_effect=slow_readiness), \
                patch.object(self.host, "run", side_effect=low_budget_run):
            tight = report.collect_report(self.host)
        self.assertEqual(2.5, low_timeouts["migrate:status"])
        self.assertEqual(1.5, low_timeouts["maintenance:status"])
        self.assertNotIn("report_budget_exhausted", [p["code"] for p in tight["problems"]])

        # When no budget remains, remaining() raises ReportBudgetExceeded before running the probe.
        empty_clock = ManualClock(3000.0)
        called = []

        def empty_budget_run(args, **kwargs):
            command = [str(item) for item in args]
            if "migrate:status" in command:
                called.append("migrate:status")
            return original_run(args, **kwargs)

        def exhaust_readiness(port, deadline):
            empty_clock.advance(report.REPORT_BUDGET)
            return {"ready": True, "http_status": 200}

        with patch.object(report, "time", empty_clock), \
                patch.object(report.os, "geteuid", return_value=0), \
                patch.object(report, "readiness", side_effect=exhaust_readiness), \
                patch.object(self.host, "run", side_effect=empty_budget_run):
            exhausted = report.collect_report(self.host)
        self.assertEqual([], called)
        self.assertIn({"code": "report_budget_exhausted"}, exhausted["problems"])
        self.assertNotIn("migration_status_unavailable", [p["code"] for p in exhausted["problems"]])

    def test_migration_probe_taking_two_seconds_on_fake_clock_succeeds_in_report(self):
        from host import CommandTimeout
        from timing_support import ManualClock
        self.host.paths.instance_config("abc-production").mkdir(parents=True)
        (self.host.paths.instance_config("abc-production") / "app.env").write_text("")
        self.host.paths.data("abc-production").mkdir(parents=True)
        release_dir = self.host.paths.opt("abc-production") / "releases" / "v1"
        release_dir.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(release_dir)
        self.host.states[INSTANCE_ID].update(status="healthy", current={"version": "v1"})
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running",
                                     "main_pid": 42, "exe": str(release_dir / "artisan")}
        clock = ManualClock(4000.0)
        original_run = self.host.run

        def two_second_probe(args, **kwargs):
            command = [str(item) for item in args]
            if "migrate:status" in command:
                if kwargs["timeout"] < 2.0:
                    raise CommandTimeout("command_unavailable", "Required host command failed to start or exceeded its deadline.")
                clock.advance(2.0)
            return original_run(args, **kwargs)

        with patch.object(report, "time", clock), \
                patch.object(report.os, "geteuid", return_value=0), \
                patch.object(report.maintenance, "status", return_value={"down": False}), \
                patch.object(self.host, "run", side_effect=two_second_probe):
            result = report.collect_report(self.host)
        self.assertIsNotNone(self.item(result)["migrations"])
        self.assertIs(False, self.item(result)["migrations"]["pending"])
        self.assertNotIn("migration_status_unavailable", [p["code"] for p in result["problems"]])
        self.assertNotIn("report_budget_exhausted", [p["code"] for p in result["problems"]])

    def test_migration_probe_timeout_vs_other_failure_details_never_leak_application_text(self):
        from contracts import DeployError
        from host import CommandTimeout
        self.host.paths.instance_config("abc-production").mkdir(parents=True)
        (self.host.paths.instance_config("abc-production") / "app.env").write_text("")
        self.host.paths.data("abc-production").mkdir(parents=True)
        release_dir = self.host.paths.opt("abc-production") / "releases" / "v1"
        release_dir.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(release_dir)
        self.host.states[INSTANCE_ID].update(status="healthy", current={"version": "v1"})
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running",
                                     "main_pid": 42, "exe": str(release_dir / "artisan")}
        original_run = self.host.run

        def timeout_probe(args, **kwargs):
            if "migrate:status" in [str(item) for item in args]:
                raise CommandTimeout("command_unavailable", "timeout " + SECRET)
            return original_run(args, **kwargs)

        with patch.object(report.os, "geteuid", return_value=0), \
                patch.object(report.maintenance, "status", return_value={"down": False}), \
                patch.object(self.host, "run", side_effect=timeout_probe):
            timed_out = report.collect_report(self.host)
        self.assertIsNone(self.item(timed_out)["migrations"])
        self.assertIn({
            "code": "migration_status_unavailable",
            "instance_id": INSTANCE_ID,
            "detail": "The probe exceeded its 5-second limit. Run ACTION=migrate-status to see how long the command takes.",
        }, timed_out["problems"])
        self.assertNotIn(SECRET, json.dumps(timed_out))

        with patch.object(report, "MIGRATION_REPORT_TIMEOUT", 7.5), \
                patch.object(report.os, "geteuid", return_value=0), \
                patch.object(report.maintenance, "status", return_value={"down": False}), \
                patch.object(self.host, "run", side_effect=timeout_probe):
            custom_limit = report.collect_report(self.host)
        self.assertIn({
            "code": "migration_status_unavailable",
            "instance_id": INSTANCE_ID,
            "detail": "The probe exceeded its 7.5-second limit. Run ACTION=migrate-status to see how long the command takes.",
        }, custom_limit["problems"])

        def other_failure_probe(args, **kwargs):
            if "migrate:status" in [str(item) for item in args]:
                raise DeployError("command_failed", "failure " + SECRET)
            return original_run(args, **kwargs)

        with patch.object(report.os, "geteuid", return_value=0), \
                patch.object(report.maintenance, "status", return_value={"down": False}), \
                patch.object(self.host, "run", side_effect=other_failure_probe):
            failed = report.collect_report(self.host)
        self.assertIsNone(self.item(failed)["migrations"])
        self.assertIn({
            "code": "migration_status_unavailable",
            "instance_id": INSTANCE_ID,
            "detail": "Run ACTION=migrate-status to see why.",
        }, failed["problems"])
        self.assertNotIn(SECRET, json.dumps(failed))

        def maintenance_timeout(args, **kwargs):
            if "maintenance:status" in [str(item) for item in args]:
                raise CommandTimeout("command_unavailable", "timeout " + SECRET)
            return original_run(args, **kwargs)

        with patch.object(report.os, "geteuid", return_value=0), \
                patch.object(self.host, "run", side_effect=maintenance_timeout):
            maint_failed = report.collect_report(self.host)
        self.assertIsNone(self.item(maint_failed)["maintenance"])
        self.assertIn({"code": "maintenance_probe_unavailable", "instance_id": INSTANCE_ID}, maint_failed["problems"])
        self.assertNotIn("report_budget_exhausted", [p["code"] for p in maint_failed["problems"]])
        self.assertNotIn(SECRET, json.dumps(maint_failed))

    def test_live_maintenance_explains_not_ready_without_hiding_service_failure(self):
        self.host.paths.instance_config("abc-production").mkdir(parents=True)
        (self.host.paths.instance_config("abc-production") / "app.env").write_text("")
        self.host.paths.data("abc-production").mkdir(parents=True)
        patch.object(report.os, "geteuid", return_value=0).start()
        live = {"down": True, "since": "2026-11-11T00:00:00Z"}
        probe = patch.object(report.maintenance, "status", return_value=live).start()
        release_dir = self.host.paths.opt("abc-production") / "releases" / "v1"
        release_dir.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(release_dir)
        self.host.states[INSTANCE_ID].update(status="healthy", current={"version": "v1"})
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running",
                                     "main_pid": 42, "exe": str(release_dir / "artisan")}
        self.ready.return_value = {"ready": False, "http_status": 503}
        result = report.collect_report(self.host)
        item = self.item(result)
        self.assertTrue(item["metadata_consistent"])
        self.assertEqual("maintenance", item["readiness"]["status"])
        self.assertFalse(item["readiness"]["ready"])
        self.assertEqual(live, item["maintenance"])
        probe.assert_called_once()
        self.assertEqual((self.host, self.host.registry["instances"][INSTANCE_ID],
                          self.host.paths.opt("abc-production") / "current"), probe.call_args.args[:3])
        self.assertGreater(probe.call_args.args[3], 0)
        self.assertLessEqual(probe.call_args.args[3], report.MIGRATION_REPORT_TIMEOUT)
        self.assertNotIn("instance_state_inconsistent", [p["code"] for p in result["problems"]])
        self.ready.return_value = {"ready": False, "http_status": 500}
        item = self.item(report.collect_report(self.host))
        self.assertNotEqual(item["readiness"].get("status"), "maintenance")
        self.assertFalse(item["metadata_consistent"])
        self.ready.return_value = {"ready": False, "http_status": 503}
        self.service.return_value["active"] = "failed"
        self.assertFalse(self.item(report.collect_report(self.host))["metadata_consistent"])
        self.service.return_value["active"] = "active"
        probe.return_value = None
        item = self.item(report.collect_report(self.host))
        self.assertIsNone(item["maintenance"])
        self.assertFalse(item["metadata_consistent"])

    def test_non_root_report_only_warns_about_missing_maintenance_probe_when_not_ready(self):
        release_dir = self.host.paths.opt("abc-production") / "releases" / "v1"
        release_dir.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(release_dir)
        self.host.states[INSTANCE_ID].update(status="healthy", current={"version": "v1"})
        for ready in (True, False):
            self.ready.return_value = {"ready": ready, "http_status": 200 if ready else 503}
            with self.subTest(ready=ready), patch.object(report.os, "geteuid", return_value=1000), \
                    patch.object(report.maintenance, "status") as probe:
                result = report.collect_report(self.host)
            probe.assert_not_called()
            item = self.item(result)
            self.assertIsNone(item["maintenance"])
            self.assertNotEqual("maintenance", item["readiness"].get("status"))
            problems = [p for p in result["problems"] if p["code"] == "maintenance_probe_unavailable"]
            self.assertEqual(0 if ready else 1, len(problems))
            if problems:
                self.assertEqual("Run the report as root to distinguish maintenance from an outage.", problems[0]["detail"])

    def test_rehearsal_checks_http_only_and_normal_instances_keep_all_checks(self):
        entry = self.host.registry["instances"][INSTANCE_ID]
        release_dir = self.host.paths.opt("abc-production") / "releases" / "v1"
        release_dir.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(release_dir)
        self.host.states[INSTANCE_ID].update(status="healthy", current={"version": "v1"})
        healthy = {"load": "loaded", "active": "active", "substate": "running",
                   "main_pid": 42, "exe": str(release_dir / "artisan")}
        missing = {"load": "not-found", "active": "inactive", "substate": "dead"}
        self.service.side_effect = lambda host, unit, deadline: healthy if unit == next(iter(report.selected_units(entry, "http").values())) else missing
        self.cert.side_effect = OSError("no certificate")
        entry["provisioning"]["state"] = "rehearsal"
        result = report.collect_report(self.host)
        item = self.item(result)
        self.assertEqual("healthy", item["status"])
        self.assertTrue(item["metadata_consistent"])
        self.assertEqual({"http"}, set(item["services"]))
        self.assertFalse([p for p in result["problems"] if p.get("instance_id") == INSTANCE_ID])
        self.cert.assert_not_called()
        self.service.side_effect = None
        self.service.return_value = missing
        result = report.collect_report(self.host)
        self.assertEqual("unknown", self.item(result)["status"])
        self.assertIn({"code": "instance_state_inconsistent", "instance_id": INSTANCE_ID}, result["problems"])
        entry["provisioning"]["state"] = "ready"
        self.service.side_effect = lambda host, unit, deadline: healthy if unit == next(iter(report.selected_units(entry, "http").values())) else missing
        result = report.collect_report(self.host)
        self.assertIn({"code": "instance_state_inconsistent", "instance_id": INSTANCE_ID}, result["problems"])
        self.assertIn({"code": "certificate_check_unavailable", "instance_id": INSTANCE_ID}, result["problems"])

    def test_active_roles_must_match_selected_executable_and_have_a_live_pid(self):
        selected = self.host.paths.opt("abc-production") / "releases" / "v2"
        selected.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(selected)
        self.host.states[INSTANCE_ID].update({"status": "healthy", "current": {"version": "v2"}})
        healthy = {"load": "loaded", "active": "active", "substate": "running",
                   "main_pid": 42, "exe": str(selected / "artisan")}
        for role, field, value in (("scheduler", "exe", str(selected.parent / "v1" / "artisan")),
                                   ("http", "main_pid", None), ("worker", "main_pid", 0)):
            with self.subTest(role=role, field=field):
                self.service.reset_mock()
                def observed(host, unit, deadline):
                    return {**healthy, field: value} if unit.startswith("foundry-" + role + "@") else dict(healthy)
                self.service.side_effect = observed
                result = report.collect_report(self.host)
                item = self.item(result)
                self.assertEqual("unknown", item["status"])
                self.assertFalse(item["metadata_consistent"])
                self.assertIn({"code": "running_release_mismatch", "instance_id": INSTANCE_ID}, result["problems"])
                self.assertEqual(3, self.service.call_count)

    def test_unreadable_process_executable_is_unverified_without_claiming_a_mismatch(self):
        selected = self.host.paths.opt("abc-production") / "releases" / "v2"
        selected.mkdir(parents=True)
        (self.host.paths.opt("abc-production") / "current").symlink_to(selected)
        self.host.states[INSTANCE_ID].update({"status": "healthy", "current": {"version": "v2"}})
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running",
                                     "main_pid": 42, "exe": None}
        result = report.collect_report(self.host)
        item = self.item(result)
        self.assertFalse(item["metadata_consistent"])
        self.assertEqual("unknown", item["status"])
        self.assertEqual("healthy", item["recorded_status"])
        self.assertIn({"code": "running_release_unverified", "instance_id": INSTANCE_ID}, result["problems"])
        self.assertNotIn({"code": "running_release_mismatch", "instance_id": INSTANCE_ID}, result["problems"])
        self.service.return_value["exe"] = str(selected / "artisan")
        verified = self.item(report.collect_report(self.host))
        self.assertTrue(verified["metadata_consistent"])
        self.assertEqual("healthy", verified["status"])

    def test_missing_or_linked_release_directory_is_inconsistent_even_with_healthy_process(self):
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running"}
        application = self.host.paths.opt("abc-production")
        release_dir = application / "releases" / "v1"
        release_dir.parent.mkdir(parents=True)
        (application / "current").symlink_to(release_dir)
        self.host.states[INSTANCE_ID].update({"status": "healthy", "current": {"version": "v1"}})
        self.assertEqual(self.item(report.collect_report(self.host))["status"], "unknown")
        foreign = self.host.paths.root / "foreign-release"
        foreign.mkdir()
        release_dir.symlink_to(foreign)
        result = report.collect_report(self.host)
        self.assertEqual(self.item(result)["status"], "unknown")
        self.assertIn({"code": "instance_state_inconsistent", "instance_id": INSTANCE_ID}, result["problems"])

    def test_running_never_deployed_instance_marks_metadata_inconsistent(self):
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running"}
        result = report.collect_report(self.host)
        self.assertEqual(self.item(result)["recorded_status"], "never_deployed")
        self.assertFalse(self.item(result)["metadata_consistent"])
        self.assertIn({"code": "instance_state_inconsistent", "instance_id": INSTANCE_ID}, result["problems"])
        self.ready.assert_not_called()

    def test_probe_failure_keeps_partial_report_and_hides_exception(self):
        self.host.states[INSTANCE_ID]["status"] = "failed"
        self.service.side_effect = OSError(SECRET)
        self.ready.side_effect = TimeoutError(SECRET)
        result = report.collect_report(self.host)
        self.assertFalse(result["complete"])
        self.assertIsNone(self.item(result)["service"])
        self.assertIsNone(self.item(result)["readiness"])
        self.assertEqual(result["host"]["host_id"], HOST_ID)
        self.assertNotIn(SECRET, json.dumps(result))

    def test_missing_unit_is_not_reported_as_prepared_and_consistent(self):
        self.service.return_value = {"load": "not-found", "active": "inactive", "substate": "dead"}
        result = report.collect_report(self.host)
        self.assertEqual(self.item(result)["status"], "never_deployed")
        self.assertFalse(self.item(result)["metadata_consistent"])
        self.assertIn({"code": "instance_state_inconsistent", "instance_id": INSTANCE_ID}, result["problems"])

    def test_background_units_are_reported_and_required_for_prepared_state(self):
        def observed(host, unit, deadline):
            return {"load": "not-found" if "foundry-worker@" in unit else "loaded", "active": "inactive", "substate": "dead"}
        self.service.side_effect = observed
        item = self.item(report.collect_report(self.host))
        self.assertEqual(set(item["services"]), {"http", "worker", "scheduler"})
        self.assertEqual(item["service"]["load"], "loaded")
        self.assertEqual(item["services"]["worker"]["state"]["load"], "not-found")
        self.assertFalse(item["metadata_consistent"])

    def test_invalid_registry_never_probes_resources_from_it(self):
        self.host.registry["layout_version"] = 99
        result = report.collect_report(self.host)
        self.assertEqual(result["projects"], [])
        self.assertEqual(result["problems"], [{"code": "registry_unavailable"}])
        self.assertFalse(result["complete"])
        self.service.assert_not_called()

    def test_hostname_failure_keeps_inventory_available(self):
        with patch.object(report.socket, "gethostname", side_effect=OSError(SECRET)):
            result = report.collect_report(self.host)
        self.assertIsNone(result["host"]["hostname"])
        self.assertEqual(result["host"]["host_id"], HOST_ID)
        self.assertEqual(self.item(result)["instance_id"], INSTANCE_ID)
        self.assertIn({"code": "hostname_unavailable"}, result["problems"])
        self.assertNotIn(SECRET, json.dumps(result))

    def test_foreign_state_and_unsafe_instance_name_are_refused(self):
        self.host.states[INSTANCE_ID]["instance_id"] = "30000000-0000-4000-8000-000000000099"
        result = report.collect_report(self.host)
        self.assertEqual(self.item(result)["status"], "unknown")
        self.assertIn({"code": "instance_state_unavailable", "instance_id": INSTANCE_ID}, result["problems"])
        self.host.registry["instances"][INSTANCE_ID]["name"] = "../../etc"
        self.assertEqual(report.collect_report(self.host)["projects"], [])

    def test_failed_units_are_reported_and_bounded(self):
        units = [f"broken-{number}.service" for number in range(40)]
        self.host.outputs["systemctl"] = "".join(f"{unit} loaded failed failed\n" for unit in units)
        result = report.collect_report(self.host)
        self.assertEqual(units[:report.MAX_FAILED_UNITS], result["host"]["failed_units"])
        self.assertIn({"code": "units_failed"}, result["problems"])

    def test_failed_units_probe_failure_is_reported_without_exception(self):
        self.host.failures["systemctl"] = OSError(SECRET)
        result = report.collect_report(self.host)
        self.assertIsNone(result["host"]["failed_units"])
        self.assertIn({"code": "failed_units_unavailable"}, result["problems"])
        self.assertNotIn(SECRET, json.dumps(result))

    def test_public_listeners_exclude_loopback_and_flag_other_ports(self):
        self.host.outputs[("ss", "-H", "-ltnp", "-4")] = "".join((
            "LISTEN 0 4096 0.0.0.0:22 0.0.0.0:*\n",
            "LISTEN 0 4096 127.0.0.1:8100 0.0.0.0:*\n",
            "LISTEN 0 4096 0.0.0.0:8100 0.0.0.0:*\n",
        ))
        self.host.outputs[("ss", "-H", "-ltnp", "-6")] = "LISTEN 0 4096 [::]:443 [::]:*\nLISTEN 0 4096 [::1]:9000 [::]:*\n"
        result = report.collect_report(self.host)
        self.assertEqual([22, 443, 8100], result["host"]["network"]["public_listeners"])
        self.assertIn({"code": "unexpected_public_listener",
                       "socket": {"transport": "tcp", "family": 4, "address": "0.0.0.0", "port": 8100},
                       "detail": "tcp [0.0.0.0]:8100; processes: unknown"}, result["problems"])

    def test_ipv6_inventory_accepts_mapped_scoped_and_wildcard_addresses(self):
        # ss -6 filters AF_INET6 sockets; IPv4-mapped addresses retain that family.
        for raw, canonical in (("[::ffff:192.0.2.1]", "::ffff:c000:201"),
                               ("[fe80::1]%eth0", "fe80::1"), ("*", "::"), ("[::]", "::")):
            with self.subTest(address=raw):
                self.host.outputs[("ss", "-H", "-ltnp", "-6")] = f"LISTEN 0 4096 {raw}:9000 *:*\n"
                problems = []
                value = report.network(self.host, problems, time.monotonic() + 10)
                self.assertEqual(value["public_listeners"], [9000])
                self.assertEqual([p["code"] for p in problems], ["unexpected_public_listener"])
                self.assertEqual(problems[0]["socket"],
                                 {"transport": "tcp", "family": 6, "address": str(ipaddress.ip_address(canonical)), "port": 9000})

    def test_wildcard_listener_is_one_problem_across_host_and_feature_scans(self):
        import listeners
        self.host.outputs[("ss", "-H", "-ltnp", "-6")] = "LISTEN 0 4096 *:9000 *:*\n"
        result = report.collect_report(self.host)
        observed = listeners.parse_sockets("LISTEN 0 4096 [0:0:0:0:0:0:0:0]:9000 [::]:*\n", "tcp", 6)
        finding = listeners.ownership_findings((), observed, {})[0]
        finding["processes"] = ["later-owner-observation"]
        report.listener_problem(result["problems"], finding)
        problems = [item for item in result["problems"] if item["code"] == "unexpected_public_listener"]
        self.assertEqual(len(problems), 1)
        self.assertEqual(problems[0]["socket"], {"transport": "tcp", "family": 6, "address": "::", "port": 9000})
        # Same port on another family or transport remains a separate finding.
        report.listener_problem(result["problems"], {**finding, "transport": "udp"})
        report.listener_problem(result["problems"], {**finding, "family": 4, "address": "0.0.0.0"})
        self.assertEqual(len([item for item in result["problems"] if item["code"] == "unexpected_public_listener"]), 3)

    def test_scoped_loopback_listener_is_ignored(self):
        self.host.outputs[("ss", "-H", "-ltnp", "-4")] = "LISTEN 0 4096 127.0.0.53%lo:53 0.0.0.0:*\nLISTEN 0 4096 0.0.0.0:22 0.0.0.0:*\n"
        result = report.collect_report(self.host)
        self.assertEqual([22], result["host"]["network"]["public_listeners"])
        self.assertNotIn("unexpected_public_listener", [p["code"] for p in result["problems"]])

    def test_loopback_listeners_are_ignored(self):
        self.host.outputs[("ss", "-H", "-ltnp", "-4")] = "".join((
            "LISTEN 0 4096 127.0.0.1:8100 0.0.0.0:*\n",
            "LISTEN 0 4096 127.1.2.3:9000 0.0.0.0:*\n",
        ))
        self.host.outputs[("ss", "-H", "-ltnp", "-6")] = "LISTEN 0 4096 [::1]:9001 [::]:*\n"
        result = report.collect_report(self.host)
        self.assertEqual([], result["host"]["network"]["public_listeners"])
        self.assertNotIn("unexpected_public_listener", [p["code"] for p in result["problems"]])

    def test_network_probe_failure_is_reported_without_exception(self):
        self.host.failures["ss"] = OSError(SECRET)
        result = report.collect_report(self.host)
        self.assertIsNone(result["host"]["network"]["public_listeners"])
        self.assertIn({"code": "network_unavailable"}, result["problems"])
        self.assertNotIn(SECRET, json.dumps(result))

    def test_root_firewall_status_is_informational(self):
        with patch.object(report.os, "geteuid", return_value=0):
            for output, expected in (("Status: active\n", "active"), ("Status: inactive\n", "inactive")):
                with self.subTest(status=expected):
                    self.host.outputs["ufw"] = output
                    result = report.collect_report(self.host)
                    self.assertEqual(expected, result["host"]["network"]["firewall"])
                    self.assertNotIn({"code": "network_unavailable"}, result["problems"])

    def test_selected_instance_reports_only_proven_https_closure(self):
        self.host.states[INSTANCE_ID].update(status="healthy", current={"version": "v1"})
        self.host.outputs.update(ufw="Status: active", nft='{"nftables":[]}',
                                 iptables="iptables (legacy)", ip6tables="ip6tables (legacy)")
        drop = "*filter\n:INPUT DROP [0:0]\nCOMMIT"
        cdn = drop.replace("COMMIT", "-A INPUT -s 192.0.2.0/24 -p tcp --dport 443 -j ACCEPT\nCOMMIT")
        with patch.object(report.os, "geteuid", return_value=0):
            for v4, v6, expected in ((drop, drop, ("closed", "closed")), (cdn, drop, ("open", "closed")),
                                     (drop, "unparseable", ("closed", None))):
                self.host.outputs.update({"iptables-save": v4, "ip6tables-save": v6})
                result = report.collect_report(self.host)
                states = result["host"]["network"]["http_ports"]
                self.assertEqual((states["ipv4"]["443"], states["ipv6"]["443"]), expected)
                problems = [p for p in result["problems"] if p["code"] == "firewall_https_closed"]
                if expected == ("closed", "closed"):
                    self.assertEqual([p["instance_id"] for p in problems], [INSTANCE_ID])
                    self.assertIn("IPv4 TCP 443, IPv6 TCP 443", problems[0]["detail"])
                else:
                    self.assertFalse(problems)

    def test_closed_https_excludes_stopped_rehearsal_and_unselected_instances(self):
        drop = "*filter\n:INPUT DROP [0:0]\nCOMMIT"
        self.host.outputs.update({"ufw": "Status: active", "nft": '{"nftables":[]}',
                                  "iptables": "iptables (legacy)", "ip6tables": "ip6tables (legacy)",
                                  "iptables-save": drop, "ip6tables-save": drop})
        for phase, status, current in (("ready", "stopped", {"version": "v1"}),
                                       ("rehearsal", "healthy", {"version": "v1"}),
                                       ("ready", "never_deployed", None)):
            with self.subTest(phase=phase, status=status), patch.object(report.os, "geteuid", return_value=0):
                self.host.registry["instances"][INSTANCE_ID]["provisioning"]["state"] = phase
                self.host.states[INSTANCE_ID].update(status=status, current=current)
                result = report.collect_report(self.host)
                self.assertEqual(self.item(result)["recorded_status"], status)
                self.assertTrue(all(p["443"] == "closed" for p in result["host"]["network"]["http_ports"].values()))
                self.assertNotIn("firewall_https_closed", [p["code"] for p in result["problems"]])

    def test_firewall_probe_timeout_keeps_socket_observations(self):
        self.host.outputs.update({"ufw": "Status: active", "nft": '{"nftables":[]}',
                                  "iptables": "iptables (legacy)", "iptables-save": "*filter\n:INPUT DROP [0:0]\nCOMMIT"})
        for cmd in ("ufw", "nft", "iptables-save", "ip6tables-save"):
            with self.subTest(cmd=cmd), patch.object(report.os, "geteuid", return_value=0):
                self.host.failures = {cmd: report.CommandTimeout("command_unavailable", "command timed out")}
                result = report.collect_report(self.host)
                network = result["host"]["network"]
                self.assertEqual(network["public_listeners"], [])
                self.assertEqual(network["firewall"], None if cmd == "ufw" else "active")
                if cmd == "ufw":
                    self.assertIsNone(network["http_ports"])
                else:
                    self.assertIsNone(network["http_ports"]["ipv6"]["443"])
                    self.assertEqual(network["http_ports"]["ipv4"]["443"], "closed" if cmd == "ip6tables-save" else None)
                self.assertNotIn("firewall_https_closed", [p["code"] for p in result["problems"]])
                self.assertEqual(self.item(result)["instance_id"], INSTANCE_ID)

    def test_exhausted_firewall_budget_returns_partial_report_and_stops_probes(self):
        from timing_support import ManualClock
        clock = ManualClock(1000)
        original = self.host.run
        self.host.outputs.update(ufw="Status: active", nft='{"nftables":[]}')

        def consume_budget(args, **kwargs):
            response = original(args, **kwargs)
            if args[0] == "nft":
                clock.advance(report.REPORT_BUDGET)
            return response

        with patch.object(report.os, "geteuid", return_value=0), patch.object(report, "time", clock), \
                patch.object(self.host, "run", side_effect=consume_budget):
            result = report.collect_report(self.host)
        network = result["host"]["network"]
        self.assertEqual(network["public_listeners"], [])
        self.assertEqual(network["firewall"], "active")
        self.assertIsNone(network["http_ports"])
        self.assertIn({"code": "report_budget_exhausted"}, result["problems"])
        self.assertEqual(self.host.commands[-1], ["nft", "-j", "list", "ruleset"])

    def test_firewall_commands_share_one_check_timeout(self):
        from timing_support import ManualClock
        clock = ManualClock()
        self.host.outputs.update(ufw="Status: active", nft='{"nftables":[]}')
        original = self.host.run
        waits = []
        def slow_probe(args, **kwargs):
            if args[0] != "ss":
                seconds = kwargs["timeout"]
                waits.append((args[0], seconds))
                clock.advance(min(seconds, 0.375))
                if seconds < 0.375:
                    raise report.CommandTimeout("command_unavailable", "command timed out")
            return original(args, **kwargs)
        with patch.object(report, "time", clock), patch.object(report.os, "geteuid", return_value=0), \
                patch.object(self.host, "run", side_effect=slow_probe):
            network = report.network(self.host, [], clock.monotonic() + report.REPORT_BUDGET)
        self.assertEqual(waits, [("ufw", 1), ("nft", 0.625), ("iptables-save", 0.25)])
        self.assertEqual(network["http_ports"], {"ipv4": {"80": None, "443": None}, "ipv6": {"80": None, "443": None}})

    def test_missing_firewall_and_sshd_are_unknown_without_problem(self):
        self.host.failures.update({"ufw": OSError("missing"), "sshd": OSError("missing")})
        with patch.object(report.os, "geteuid", return_value=0):
            result = report.collect_report(self.host)
        self.assertIsNone(result["host"]["network"]["firewall"])
        self.assertEqual({"password_authentication": None, "root_login": None}, result["host"]["ssh"])
        self.assertNotIn({"code": "network_unavailable"}, result["problems"])
        self.assertNotIn({"code": "ssh_password_login"}, result["problems"])

    def test_nonroot_does_not_probe_firewall_or_ssh(self):
        with patch.object(report.os, "geteuid", return_value=1000):
            result = report.collect_report(self.host)
        self.assertIsNone(result["host"]["network"]["firewall"])
        self.assertEqual({"password_authentication": None, "root_login": None}, result["host"]["ssh"])
        self.assertFalse(any(command[0] in {"ufw", "sshd"} for command in self.host.commands))

    def test_ssh_password_authentication_is_reported(self):
        self.host.outputs["sshd"] = "passwordauthentication yes\npermitrootlogin yes\n"
        with patch.object(report.os, "geteuid", return_value=0):
            result = report.collect_report(self.host)
        self.assertEqual({"password_authentication": True, "root_login": "yes"}, result["host"]["ssh"])
        self.assertIn({"code": "ssh_password_login"}, result["problems"])

    def test_disabled_ssh_password_authentication_is_not_a_problem(self):
        self.host.outputs["sshd"] = "passwordauthentication no\npermitrootlogin prohibit-password\n"
        with patch.object(report.os, "geteuid", return_value=0):
            result = report.collect_report(self.host)
        self.assertEqual({"password_authentication": False, "root_login": "prohibit-password"}, result["host"]["ssh"])
        self.assertNotIn({"code": "ssh_password_login"}, result["problems"])

    def test_low_memory_adds_problem(self):
        self.host.paths.p("/proc/meminfo").write_text("MemTotal: 1000 kB\nMemAvailable: 99 kB\n")
        problems = []
        report.resources(self.host, problems, {})
        self.assertIn({"code": "memory_low"}, problems)

    def test_disk_low_uses_percentage_and_absolute_floor(self):
        for total, free in ((100, 5), (10, 1.5)):
            with self.subTest(total=total, free=free):
                usage = type("Usage", (), {"total": int(total * 1024 ** 3), "used": 0,
                                           "free": int(free * 1024 ** 3)})()
                problems = []
                with patch.object(report.shutil, "disk_usage", return_value=usage):
                    report.resources(self.host, problems, {})
                self.assertIn({"code": "disk_low"}, problems)

    def test_healthy_resources_do_not_report_low(self):
        usage = type("Usage", (), {"total": 100 * 1024 ** 3, "used": 50 * 1024 ** 3,
                                   "free": 50 * 1024 ** 3})()
        problems = []
        with patch.object(report.shutil, "disk_usage", return_value=usage):
            report.resources(self.host, problems, {})
        self.assertNotIn({"code": "disk_low"}, problems)
        self.assertNotIn({"code": "memory_low"}, problems)

    def test_certificate_status_and_expiry_problems(self):
        clock = report.dt.datetime.now(report.dt.timezone.utc)
        cases = (
            ({"status": "invalid", "expires_at": None}, "certificate_invalid"),
            ({"status": "valid", "expires_at": (clock + report.dt.timedelta(days=13)).isoformat()}, "certificate_expiring"),
            ({"status": "valid", "expires_at": (clock + report.dt.timedelta(days=15)).isoformat()}, None),
            ({"status": "unconfigured", "expires_at": None}, None),
        )
        for certificate, code in cases:
            with self.subTest(code=code):
                self.cert.return_value = certificate
                result = report.collect_report(self.host)
                for candidate in ("certificate_invalid", "certificate_expiring"):
                    item = {"code": candidate, "instance_id": INSTANCE_ID}
                    if candidate == code:
                        self.assertIn(item, result["problems"])
                    else:
                        self.assertNotIn(item, result["problems"])

    def test_probe_budget_and_invalid_port_do_not_open_connections(self):
        patch.stopall()
        with patch.object(report.urllib.request, "build_opener") as opener:
            with self.assertRaises(ValueError):
                report.readiness(80, report.time.monotonic() + 1)
            opener.assert_not_called()
        with patch.object(self.host, "run", create=True) as run:
            with self.assertRaises(TimeoutError):
                report.service(self.host, "nginx.service", report.time.monotonic() - 1)
            run.assert_not_called()

    def test_redirects_are_not_followed(self):
        handler = report.NoRedirect()
        self.assertIsNone(handler.redirect_request(None, None, 302, "", {}, "https://example.com"))

    def test_readiness_requires_bounded_exact_json_not_only_http_200(self):
        patch.stopall()
        response = MagicMock()
        response.status = 200
        response.__enter__.return_value = response
        with patch.object(report.urllib.request, "build_opener") as opener:
            opener.return_value.open.return_value = response
            for payload, expected in [
                (b'{"ready": true}', True), (b'{"status": "ready"}', False),
                (b'{"ready": "true"}', False), (b'{"status": "ready", "x": 1}', False),
                (b'{"status": "starting"}', False), (b'<html>Login</html>', False),
                (b'{"ready": false}', False), (b'{"ready": 1}', False),
                (b'{"ready": false, "ready": true}', False), (b'x' * 4097, False),
            ]:
                response.read.return_value = payload
                self.assertEqual(report.readiness(8100, report.time.monotonic() + 1), {"ready": expected, "http_status": 200})
                response.read.assert_called_with(4097)
            response.status = 503
            response.read.return_value = b'{"status": "ready"}'
            self.assertEqual(report.readiness(8100, report.time.monotonic() + 1), {"ready": False, "http_status": 503})

    def test_applied_config_failure_preserves_public_outcome(self):
        result = report.attempt({"outcome": "failed_applied", "secret": SECRET})
        self.assertEqual("failed_applied", result["outcome"])
        self.assertNotIn(SECRET, json.dumps(result))

    def test_attempt_error_accepts_machine_codes_only(self):
        self.assertEqual(report.attempt({"error": "readiness_failed"})["error_code"], "readiness_failed")
        self.assertIsNone(report.attempt({"error": {"code": "readiness_failed"}})["error_code"])
        self.assertIsNone(report.attempt({"error": "password=" + SECRET})["error_code"])

    def test_wall_clock_budget_interrupts_a_slow_drip_and_keeps_completed_instances(self):
        patch.stopall()
        self.host.states[INSTANCE_ID]["status"] = "failed"
        second_id = "30000000-0000-4000-8000-000000000004"
        self.host.registry["instances"][second_id] = instance("abc-staging", "staging", second_id)
        self.host.states[second_id] = {**self.host.states[INSTANCE_ID], "instance_id": second_id}
        response = MagicMock()
        response.status = 200
        response.__enter__.return_value = response
        reads = 0

        def drip(size):
            nonlocal reads
            reads += 1
            if reads == 1:
                return b'{"ready": true}'
            # Each byte arrives faster than the socket inactivity timeout, but
            # the full body would take seconds without a wall-clock deadline.
            for _ in range(size):
                time.sleep(0.005)
            return b'{"ready": true}'

        response.read.side_effect = drip
        with patch.object(report, "REPORT_BUDGET", 0.05), \
                patch.object(report, "service", return_value={"load": "loaded", "active": "active", "substate": "running"}), \
                patch.object(report, "certificate", return_value={"status": "unconfigured", "expires_at": None}), \
                patch.object(report.urllib.request, "build_opener") as opener:
            opener.return_value.open.return_value = response
            started = time.monotonic()
            result = report.collect_report(self.host)
            self.assertLess(time.monotonic() - started, 5)
        self.assertEqual(result["host"]["host_id"], HOST_ID)
        self.assertEqual([item["instance_id"] for item in result["projects"][0]["instances"]], [INSTANCE_ID])
        self.assertFalse(result["complete"])
        self.assertIn({"code": "report_budget_exhausted"}, result["problems"])
        self.assertNotIn(SECRET, json.dumps(result, allow_nan=False))

    def test_wall_clock_budget_survives_an_alarm_at_its_own_edges(self):
        # In a child: the fault this guards against kills the whole process.
        script = """
import random, signal, sys, time
sys.path.insert(0, sys.argv[1])
from host import OperationTimeout, wall_clock_budget
def work(seconds):
    start = time.perf_counter()
    while time.perf_counter() - start < seconds:
        pass
signal.signal(signal.SIGALRM, signal.SIG_DFL)
end = time.monotonic() + 2
while time.monotonic() < end:
    budget = random.uniform(0.00002, 0.0003)
    try:
        with wall_clock_budget(budget):
            try:
                with wall_clock_budget(budget * random.uniform(0.9, 1.0)):
                    work(budget * random.uniform(0.8, 1.2))
            except OperationTimeout:
                pass
    except OperationTimeout:
        pass
signal.raise_signal(signal.SIGALRM)
"""
        result = subprocess.run([sys.executable, "-I", "-B", "-c", script, str(Path(report.__file__).parent)],
                                capture_output=True, text=True, timeout=60)
        self.assertEqual(0, result.returncode, result.stderr[-400:])

    def test_wall_clock_budget_restores_previous_handler_and_timer(self):
        previous_handler = signal.getsignal(signal.SIGALRM)
        previous_timer = signal.getitimer(signal.ITIMER_REAL)
        handler = lambda signum, frame: None
        try:
            signal.signal(signal.SIGALRM, handler)
            signal.setitimer(signal.ITIMER_REAL, 10, 3)
            self.assertTrue(report.collect_report(self.host)["complete"])
            self.assertIs(signal.getsignal(signal.SIGALRM), handler)
            self.assertEqual(signal.getitimer(signal.ITIMER_REAL)[1], 3)
            with self.assertRaises(report.ReportBudgetExceeded):
                with report.wall_clock_budget(0.02):
                    time.sleep(1)
            self.assertIs(signal.getsignal(signal.SIGALRM), handler)
            delay, interval = signal.getitimer(signal.ITIMER_REAL)
            self.assertGreater(delay, 8)
            self.assertLess(delay, 10)
            self.assertEqual(interval, 3)
        finally:
            signal.setitimer(signal.ITIMER_REAL, 0)
            signal.signal(signal.SIGALRM, previous_handler)
            signal.setitimer(signal.ITIMER_REAL, *previous_timer)

    def test_real_host_reads_public_registry_without_touching_private_configuration(self):
        host = Host(Paths(self.host.paths.root))
        host.run = self.host.run
        atomic_json(host.paths.registry, self.host.registry)
        entry = self.host.registry["instances"][INSTANCE_ID]
        atomic_json(host.paths.instance_state(entry["name"]) / "state.json", self.host.states[INSTANCE_ID])
        private = host.paths.instance_config(entry["name"])
        private.mkdir(parents=True)
        (private / "app.env").write_text("PASSWORD=" + SECRET)
        (private / "app.env").chmod(0o600)
        files = {str(p): p.read_bytes() for p in host.paths.root.rglob("*") if p.is_file()}
        result = report.collect_report(host)
        self.assertTrue(result["complete"])
        self.assertEqual(self.item(result)["instance_id"], INSTANCE_ID)
        self.assertNotIn(SECRET, json.dumps(result))
        self.assertEqual(files, {str(p): p.read_bytes() for p in host.paths.root.rglob("*") if p.is_file()})

    def test_shared_service_diagnostics_report_inactive_failed_active_inflight_and_unavailable(self):
        self.host.registry["shared"] = {
            "postgresql": {"unit": "postgresql@16-foundry.service"},
            "redis": {"unit": "redis-server@foundry.service"},
            "nginx": {"unit": "nginx.service"},
        }
        states = {
            "postgresql@16-foundry.service": {"load": "loaded", "active": "inactive", "substate": "dead", "main_pid": 0, "restarts": 0, "exe": None},
            "redis-server@foundry.service": {"load": "loaded", "active": "failed", "substate": "failed", "main_pid": 0, "restarts": 1, "exe": None},
            "nginx.service": {"load": "loaded", "active": "active", "substate": "running", "main_pid": 100, "restarts": 0, "exe": "/usr/sbin/nginx"},
        }
        self.service.side_effect = lambda host, unit, deadline: states.get(unit, {"load": "loaded", "active": "inactive", "substate": "dead"})
        result = report.collect_report(self.host)
        self.assertFalse(result["complete"])
        self.assertEqual(result["shared_services"]["postgresql"]["active"], "inactive")
        self.assertEqual(result["shared_services"]["redis"]["active"], "failed")
        self.assertEqual(result["shared_services"]["nginx"]["active"], "active")
        self.assertIn({"code": "shared_service_inactive",
                       "detail": "postgresql (postgresql@16-foundry.service) is inactive (dead)."}, result["problems"])
        self.assertIn({"code": "shared_service_inactive",
                       "detail": "redis (redis-server@foundry.service) is failed (failed)."}, result["problems"])
        self.assertFalse(any("nginx" in p.get("detail", "") for p in result["problems"]))

        # In-flight activating state and active state emit no shared_service_inactive finding.
        states["postgresql@16-foundry.service"] = {"load": "loaded", "active": "activating", "substate": "start", "main_pid": 0, "restarts": 0, "exe": None}
        states["redis-server@foundry.service"] = {"load": "loaded", "active": "active", "substate": "running", "main_pid": 200, "restarts": 0, "exe": "/usr/bin/redis-server"}
        healthy = report.collect_report(self.host)
        self.assertTrue(healthy["complete"])
        self.assertEqual(healthy["problems"], [])

        # Probe failure records shared_service_check_unavailable naming service and unit.
        def failing_probe(host, unit, deadline):
            if unit == "postgresql@16-foundry.service":
                raise RuntimeError("private systemd stderr SECRET")
            return states.get(unit, {"load": "loaded", "active": "inactive", "substate": "dead"})
        self.service.side_effect = failing_probe
        unavailable = report.collect_report(self.host)
        self.assertIn({"code": "shared_service_check_unavailable",
                       "detail": "postgresql (postgresql@16-foundry.service) status could not be verified."},
                      unavailable["problems"])
        self.assertNotIn("SECRET", json.dumps(unavailable))

    def test_report_retains_observed_shared_service_rows_when_budget_expires_mid_loop(self):
        self.host.registry["shared"] = {
            "postgresql": {"unit": "postgresql@16-foundry.service", "state": "ready"},
            "redis": {"unit": "redis-server@foundry.service", "state": "ready"},
            "nginx": {"unit": "nginx.service"},
        }
        def expire_on_redis(host, unit, deadline):
            if unit == "postgresql@16-foundry.service":
                return {"load": "loaded", "active": "active", "substate": "running", "main_pid": 12, "restarts": 0, "exe": "/usr/lib/postgresql/16/bin/postgres"}
            if unit == "redis-server@foundry.service":
                raise report.ReportBudgetExceeded("budget expired during redis")
            return {"load": "loaded", "active": "active", "substate": "running", "main_pid": 13, "restarts": 0, "exe": "/usr/sbin/nginx"}
        self.service.side_effect = expire_on_redis
        result = report.collect_report(self.host)
        self.assertIsNotNone(result["shared_services"]["postgresql"])
        self.assertEqual(result["shared_services"]["postgresql"]["active"], "active")
        self.assertIsNone(result["shared_services"]["redis"])
        self.assertIn({"code": "report_budget_exhausted"}, result["problems"])

    def test_the_report_compares_possible_and_accepted_database_connections(self):
        import capacity
        self.assertIsNone(report.collect_report(self.host)["host"]["database_connections"])
        self.host.registry["shared"] = {"postgresql": {"unit": "postgresql@16-foundry.service", "state": "ready",
                                                       "capacity": {**capacity.postgres(4096), "max_connections": 40}}}
        self.service.return_value = {"load": "loaded", "active": "active", "substate": "running", "main_pid": 12, "restarts": 0, "exe": None}
        result = report.collect_report(self.host)
        roles = sum(len(report.instance_units(entry)) for entry in self.host.registry["instances"].values())
        self.assertEqual({"accepted": 37, "possible": 17 * roles}, result["host"]["database_connections"])
        self.assertFalse([item for item in result["problems"] if "connections" in item["code"]])

    def test_unready_shared_service_allocations_are_not_reported_inactive(self):
        self.host.registry["shared"] = {
            "postgresql": {"unit": "postgresql@16-foundry.service", "state": "preparing"},
            "redis": {"unit": "redis-server@foundry.service", "state": "installing"},
            "nginx": {"unit": "nginx.service", "owner": "foundry", "installed_by_foundry": True},
        }
        self.host.registry["instances"][INSTANCE_ID]["provisioning"] = {"state": "preparing", "completed_steps": []}
        self.service.return_value = {"load": "loaded", "active": "inactive", "substate": "dead", "main_pid": 0, "restarts": 0, "exe": None}
        result = report.collect_report(self.host)
        self.assertEqual(result["shared_services"]["postgresql"]["active"], "inactive")
        self.assertEqual(result["shared_services"]["redis"]["active"], "inactive")
        self.assertEqual(result["shared_services"]["nginx"]["active"], "inactive")
        self.assertFalse(any(p["code"] == "shared_service_inactive" for p in result["problems"]))


if __name__ == "__main__":
    unittest.main()
