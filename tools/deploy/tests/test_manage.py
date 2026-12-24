"""Public manager boundaries using temporary files and injected process results."""
import copy
import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from contracts import DeployError, HOST_PATHS, MAX_JSON, atomic_json
from host import Host, Paths
import upgrades
from test_contracts import fixture, registry

TOOLS = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("deployment_manager", TOOLS / "server/manage.py")
manager = importlib.util.module_from_spec(spec)
spec.loader.exec_module(manager)


class ManagerTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = Host(Paths(Path(temporary.name).resolve()))
        self.project, self.profile, self.entry = fixture()
        self.host.write_registry(registry(self.entry))
        self.request = {**upgrades.protocol_metadata(), "project": self.project, "profile": self.profile}

    def test_mutations_reject_newer_and_older_clients_before_commands(self):
        with patch.object(self.host, "run") as run:
            for generation, code in ((upgrades.protocol()["minimum_client_generation"] - 1, "client_too_old"), (upgrades.protocol()["generation"] + 1, "host_upgrade_required")):
                request = copy.deepcopy(self.request)
                request["client"]["generation"] = generation
                with self.assertRaises(DeployError) as error:
                    manager.execute(self.host, "stop", request)
                self.assertEqual(code, error.exception.code)
            run.assert_not_called()


    def test_below_floor_clients_are_rejected_for_every_action_except_hello(self):
        import release
        request = {**self.request, "client": {**self.request["client"], "generation": upgrades.protocol()["minimum_client_generation"] - 1}}
        before = self.host.paths.registry.read_bytes()
        with patch.object(self.host, "run") as run, \
                patch.object(release, "activate") as activate, \
                patch.object(release, "unpack_archive") as inspect:
            for action in set(manager.ACTIONS) - {"hello"}:
                with self.subTest(action=action), self.assertRaises(DeployError) as caught:
                    manager.execute(self.host, action, request)
                self.assertEqual("client_too_old", caught.exception.code)
            self.assertEqual(manager.execute(self.host, "hello", request)["client_generation"]["minimum"],
                             upgrades.protocol()["minimum_client_generation"])
            run.assert_not_called()
            activate.assert_not_called()
            inspect.assert_not_called()
        self.assertEqual(before, self.host.paths.registry.read_bytes())

    def test_reads_require_explicit_client_generation_and_protocol(self):
        for action in upgrades.READ_ACTIONS - {"hello"}:
            for field in ("client", "protocol"):
                request = {key: value for key, value in self.request.items() if key != field}
                with self.subTest(action=action, missing=field), self.assertRaises(DeployError) as caught:
                    manager.execute(self.host, action, request)
                self.assertEqual("invalid_request", caught.exception.code)

    def test_client_floor_precedes_feature_lifecycle_dispatch_and_ignores_the_stored_minimum(self):
        import release
        from test_host_capabilities import selection
        _, _, feature = fixture(project_slug="feature", host_id=self.entry["host_id"], port=8101)
        generation = upgrades.protocol()["generation"]
        feature["deployment_selection"] = {**selection(feature["profile"]["instance_id"]), "minimum_generation": generation}
        value = registry(self.entry, feature)
        value["tools"] = upgrades._active_record(TOOLS, upgrades.tool_bundle(TOOLS)[2], None)
        self.host.write_registry(value)
        request = {**self.request, "client": {**self.request["client"], "generation": generation},
                   "archive": "/staged/app.tar.gz", "archive_sha256": "a" * 64}
        with patch.object(release, "activate", return_value={"ok": True}) as activate:
            self.assertEqual({"ok": True}, manager.execute(self.host, "activate", request))
            activate.assert_called_once()
        old = upgrades.protocol()["minimum_client_generation"] - 1
        feature_request = {**self.request, "profile": feature["profile"],
                           "client": {**self.request["client"], "generation": old}}
        with patch.object(self.host, "run") as run:
            for action in ("status", "activate", "config-set", "restart", "rollback"):
                with self.subTest(action=action), self.assertRaises(DeployError) as caught:
                    manager.execute(self.host, action, feature_request)
                self.assertEqual(caught.exception.code, "client_too_old")
            run.assert_not_called()

    def test_unknown_mutation_fields_are_rejected(self):
        with self.assertRaises(DeployError) as error:
            manager.execute(self.host, "stop", {**self.request, "unreviewed": True})
        self.assertEqual("invalid_request", error.exception.code)
        with self.assertRaises(DeployError) as error:
            manager.execute(self.host, "release-plan", {**self.request, "topology": {"schema": 1}})
        self.assertEqual("invalid_request", error.exception.code)

    def test_standard_release_plan_refused_before_payload_lookup(self):
        import release

        request = {**self.request, "target": "20261101T000000Z-abcdef123456",
                   "expected_current": "20261101T010000Z-abcdef123456", "operation_id": str(uuid.uuid4())}
        before = {path: path.read_bytes() for path in self.host.paths.root.rglob("*") if path.is_file()}
        with patch.object(self.host, "run") as run, patch.object(release, "release_path") as lookup:
            with self.assertRaises(DeployError) as error:
                manager.execute(self.host, "release-plan", request)
            run.assert_not_called()
            lookup.assert_not_called()
        self.assertEqual("capability_unavailable", error.exception.code)
        self.assertEqual("Release plans require a feature instance. Use ACTION=rollback for a standard instance.",
                         error.exception.detail)
        self.assertEqual(before, {path: path.read_bytes() for path in self.host.paths.root.rglob("*") if path.is_file()})

    def test_standard_rollback_refuses_plan_token(self):
        import release

        request = {**self.request, "target": "20261101T000000Z-abcdef123456",
                   "expected_current": "20261101T010000Z-abcdef123456", "operation_id": str(uuid.uuid4()),
                   "plan_token": "a" * 64, "confirm": True}
        before = {path: path.read_bytes() for path in self.host.paths.root.rglob("*") if path.is_file()}
        with patch.object(self.host, "run") as run, patch.object(release, "release_path") as lookup:
            with self.assertRaises(DeployError) as error:
                manager.execute(self.host, "rollback", request)
            run.assert_not_called()
            lookup.assert_not_called()
        self.assertEqual("invalid_request", error.exception.code)
        self.assertEqual("Standard rollback takes no plan token. Use ACTION=rollback.", error.exception.detail)
        self.assertEqual(before, {path: path.read_bytes() for path in self.host.paths.root.rglob("*") if path.is_file()})

    def test_rotation_requires_and_dispatches_stable_operation_id(self):
        import release
        with self.assertRaises(DeployError) as missing:
            manager.execute(self.host, "keys-rotate", {**self.request, "confirm": True})
        self.assertEqual("invalid_operation", missing.exception.code)
        operation = str(uuid.uuid4())
        with patch.object(release, "keys_rotate", return_value={"ok": True}) as rotate:
            manager.execute(self.host, "keys-rotate", {**self.request, "confirm": True, "operation_id": operation})
        self.assertEqual((operation, None), rotate.call_args.args[-2:])

    def test_bound_host_mismatch_rejects_read_requests(self):
        request = copy.deepcopy(self.request)
        request["profile"]["host"]["host_id"] = str(uuid.uuid4())
        with self.assertRaises(DeployError) as error:
            manager.execute(self.host, "inspect", request)
        self.assertEqual("host_mismatch", error.exception.code)

    def test_sync_does_not_mutate_registry_or_adopt_local_profile(self):
        before = self.host.paths.registry.read_bytes()
        request = copy.deepcopy(self.request)
        request["profile"]["certbot_email"] = "new@example.invalid"
        response = manager.execute(self.host, "sync", request)
        self.assertEqual(self.profile, response["profile"])
        self.assertEqual(before, self.host.paths.registry.read_bytes())

    def test_real_bundle_installs_into_schema_two_registry_and_hello(self):
        from provision import new_registry
        self.host.paths.registry.unlink()
        value = new_registry(str(uuid.uuid4()), TOOLS)
        with self.host.lock("host"):
            upgrades.install_tools(self.host, value, TOOLS)
        loaded = self.host.read_registry()
        self.assertEqual(2, loaded["schema"])
        response = manager.execute(self.host, "hello", {})
        self.assertEqual({"major": 2, "minor": 0}, response["protocol"])
        self.assertEqual({"minimum": upgrades.protocol()["minimum_client_generation"], "maximum": upgrades.protocol()["generation"]}, response["client_generation"])
        self.assertEqual(loaded["tools"]["bundle_sha256"], response["tools"]["bundle_sha256"])

    def test_plan_apply_and_resume_finish_deletions_without_intent_in_real_child(self):
        from provision import new_registry
        self.host.paths.registry.unlink()
        value = new_registry(self.entry["host_id"], TOOLS)
        with self.host.lock('host'):
            installed = upgrades.install_tools(self.host, value, TOOLS)
        area = self.host.paths.p(HOST_PATHS['upgrade_deletions'])
        area.mkdir(mode=0o700)
        atomic_json(self.host.paths.p(HOST_PATHS['retired_tools']),
                    {'schema': 1, 'digests': ['a' * 64]}, 0o600)
        for action in ('tools-apply', 'upgrade-resume'):
            with self.subTest(action=action):
                queued = area / str(uuid.uuid4())
                queued.mkdir(mode=0o700)
                # A prior rmtree already removed intent.json; only deletion
                # ownership (the private directory) needs to survive.
                (queued / 'registry-before.json').write_text('{}')
                plan = manager.execute(self.host, 'tools-plan', self.request)
                self.assertEqual([queued.name], plan['prune_upgrade_journals'])
                result = manager.execute(self.host, action, {**self.request,
                    'operation_id': installed['operation_id'], 'plan_token': plan['plan_token']})
                self.assertEqual('unchanged', result['outcome'])
                self.assertEqual([queued.name], result['removed_upgrade_journals'])
                self.assertFalse(queued.exists())

    def test_selected_bundle_prunes_in_a_real_child_with_inherited_lock(self):
        from provision import new_registry
        value = new_registry(str(uuid.uuid4()), TOOLS)
        with self.host.lock("host"):
            upgrades.install_tools(self.host, value, TOOLS)
            leftover = self.host.paths.tools / "tools" / ("b" * 64)
            leftover.mkdir()
            (leftover / "old.py").write_text("# retired\n")
            result = upgrades.install_tools(self.host, self.host.read_registry(), TOOLS)
            self.assertEqual([leftover.name], result["removed_bundles"])
            self.assertFalse(leftover.exists())
            # The child's exit must not release the parent's shared lock description.
            import fcntl
            import os
            from contracts import HOST_PATHS
            descriptor = os.open(self.host.paths.p(HOST_PATHS["locks"]) / "host.lock", os.O_WRONLY)
            try:
                with self.assertRaises(BlockingIOError):
                    fcntl.flock(descriptor, fcntl.LOCK_EX | fcntl.LOCK_NB)
            finally:
                os.close(descriptor)
        self.assertIsNone(self.host.host_lock_fd)


    def test_backup_requests_dispatch_under_the_registered_identity(self):
        import backup
        operation = str(uuid.uuid4())
        with patch.object(backup, "run_backup", return_value={"backup_id": operation}) as run:
            result = manager.execute(self.host, "backup-run", {**self.request, "confirm": True,
                                     "operation_id": operation, "kind": "diff"})
        self.assertEqual(operation, result["backup_id"])
        self.assertEqual((operation, "diff"), run.call_args.args[-2:])
        with patch.object(backup, "restore_drill", return_value={"status": "complete"}) as restore:
            manager.execute(self.host, "restore-drill", {**self.request, "confirm": True, "backup_id": operation})
        self.assertEqual(operation, restore.call_args.args[-1])
        self.assertEqual({"target_time": None, "target_inclusive": True, "retain": False}, restore.call_args.kwargs)


    def test_role_is_validated_for_logs_restart_and_stop_before_commands(self):
        with patch.object(self.host, "run") as run:
            for action in ("logs", "restart", "stop"):
                for role in ("undeclared", [], None):
                    with self.assertRaises(DeployError) as error:
                        manager.execute(self.host, action, {**self.request, "role": role})
                    self.assertEqual("invalid_role", error.exception.code)
            run.assert_not_called()

    def test_logs_default_and_requested_lines_use_registered_units(self):
        from topology import selected_units
        for lines in (None, 1, 2000):
            for role in (None, "http"):
                request = {**self.request}
                if lines is not None:
                    request["lines"] = lines
                if role is not None:
                    request["role"] = role
                with self.subTest(lines=lines, role=role), \
                        patch.object(self.host, "run", return_value=subprocess.CompletedProcess([], 0, "fixture\n")) as run:
                    result = manager.execute(self.host, "logs", request)
                self.assertEqual({"instance": self.entry["name"], "logs": "fixture\n"}, result)
                units = selected_units(self.entry, role or "all").values()
                self.assertEqual(["journalctl", *[arg for unit in units for arg in ("--unit", unit)],
                                  f"--lines={lines if lines is not None else 100}", "--no-pager", "--output=short-iso"],
                                 run.call_args.args[0])
                self.assertEqual({"timeout": 15}, run.call_args.kwargs)

    def test_logs_rejects_non_integer_and_out_of_range_lines_before_commands(self):
        with patch.object(self.host, "run") as run:
            for lines in (0, -1, 2001, "100", "", None, True, False, 100.0, [], {}):
                with self.subTest(lines=lines), self.assertRaises(DeployError) as error:
                    manager.execute(self.host, "logs", {**self.request, "lines": lines})
                self.assertEqual("invalid_lines", error.exception.code)
            run.assert_not_called()

    def test_logs_request_fields_and_local_only_follow_are_rejected_before_commands(self):
        with patch.object(self.host, "run") as run:
            for action, fields in (("logs", {"follow": True}), ("logs", {"unreviewed": 1}),
                                   ("status", {"lines": 100}), ("stop", {"lines": 100}),
                                   ("hello", {"follow": False})):
                with self.subTest(action=action, fields=fields), self.assertRaises(DeployError) as error:
                    manager.execute(self.host, action, {**self.request, **fields})
                self.assertEqual("invalid_request", error.exception.code)
            run.assert_not_called()

    def _prepare_current_release(self, version="20261130T000000Z-abcdef123456", *, env_file=True):
        name = self.entry["name"]
        release_dir = self.host.paths.opt(name) / "releases" / version
        release_dir.mkdir(parents=True)
        (self.host.paths.opt(name) / "current").symlink_to("releases/" + version)
        self.host.paths.data(name).mkdir(parents=True)
        if env_file:
            config = self.host.paths.instance_config(name)
            config.mkdir(parents=True)
            (config / "app.env").write_text("APP__ENV=production\n")
        return release_dir, version

    def test_migrate_status_readable_returns_counts_pending_and_disabled_without_mutations(self):
        import release
        from timing_support import ManualClock
        release_dir, version = self._prepare_current_release()
        before_registry = self.host.paths.registry.read_bytes()
        payload = {
            "database": "primary",
            "targets": [
                {
                    "schema": "public",
                    "migrations": [
                        {"key": {"origin": "app", "id": "001"}, "state": "applied"},
                        {"key": {"origin": "app", "id": "002"}, "state": "applied"},
                        {"key": {"origin": "app", "id": "003"}, "state": "pending"},
                    ],
                    "disabled_pending": [
                        {"key": {"origin": "feature", "id": "001"}, "state": "pending_feature_disabled"},
                    ],
                },
            ],
        }
        clock = ManualClock(1000.0)

        def timed_run(*args, **kwargs):
            clock.advance(0.25)
            return subprocess.CompletedProcess([], 0, json.dumps(payload), "")

        with patch.object(release, "time", clock), \
                patch.object(self.host, "run", side_effect=timed_run) as run:
            result = manager.execute(self.host, "migrate-status", self.request)
        self.assertEqual({
            "instance": self.entry["name"],
            "live_version": version,
            "available": True,
            "pending": True,
            "targets": [{
                "schema": "public",
                "applied": 2,
                "pending": 1,
                "disabled_pending": [
                    {"key": {"origin": "feature", "id": "001"}, "state": "pending_feature_disabled"},
                ],
            }],
            "seconds": 0.25,
            "report_limit_seconds": release.MIGRATION_REPORT_TIMEOUT,
        }, result)
        self.assertNotIn("exceeds_report_limit", result)
        expected_link = self.host.paths.opt(self.entry["name"]) / "current"
        expected_env = str(self.host.paths.instance_config(self.entry["name"]) / "app.env")
        self.assertEqual([
            "runuser", "-u", self.entry["name"], "--", str(expected_link / "artisan"), "migrate:status",
            "--config", str(expected_link / "config/deploy.toml"), "--env-file", expected_env, "--database", "primary",
        ], run.call_args.args[0])
        self.assertEqual(90, run.call_args.kwargs["timeout"])
        self.assertIs(False, run.call_args.kwargs["check"])
        self.assertEqual("replace", run.call_args.kwargs["errors"])
        self.assertEqual(before_registry, self.host.paths.registry.read_bytes())
        self.assertFalse((self.host.paths.instance_state(self.entry["name"]) / "state.json").exists())

    def test_migrate_status_readable_reports_seconds_and_exceeds_report_limit_threshold(self):
        import release
        from timing_support import ManualClock
        self._prepare_current_release()
        payload = json.dumps({"database": "primary", "targets": [{"schema": "public", "migrations": []}]})
        cases = (
            (0.1234, 0.123, False),
            (2.0, 2.0, False),
            (5.0, 5.0, False),
            (5.0004, 5.0, False),
            (5.001, 5.001, True),
            (6.75, 6.75, True),
        )
        for elapsed, expected_seconds, expected_exceeds in cases:
            clock = ManualClock(2000.0)

            def timed_run(*args, **kwargs):
                clock.advance(elapsed)
                return subprocess.CompletedProcess([], 0, payload, "")

            with self.subTest(elapsed=elapsed), \
                    patch.object(release, "time", clock), \
                    patch.object(self.host, "run", side_effect=timed_run) as run:
                result = manager.execute(self.host, "migrate-status", self.request)
            self.assertEqual(90, run.call_args.kwargs["timeout"])
            self.assertIs(True, result["available"])
            self.assertEqual(expected_seconds, result["seconds"])
            self.assertEqual(release.MIGRATION_REPORT_TIMEOUT, result["report_limit_seconds"])
            if expected_exceeds:
                self.assertIs(True, result["exceeds_report_limit"])
            else:
                self.assertNotIn("exceeds_report_limit", result)

    def test_migrate_status_runs_exact_same_command_as_report_probe(self):
        import os
        import report
        import shutil
        self._prepare_current_release()
        proc = self.host.paths.p("/proc")
        proc.mkdir(parents=True, exist_ok=True)
        (proc / "meminfo").write_text("MemTotal: 2048 kB\nMemAvailable: 1024 kB\n")
        (proc / "uptime").write_text("123.90 456.0\n")
        payload = json.dumps({"database": "primary", "targets": [{"schema": "public", "migrations": []}]})
        recorded = []

        def fake_run(args, **kwargs):
            command = [str(item) for item in args]
            if "migrate:status" in command:
                recorded.append((command, dict(kwargs.get("env") or {}), str(kwargs.get("cwd"))))
                return subprocess.CompletedProcess(command, 0, payload, "")
            return subprocess.CompletedProcess(command, 0, "", "")

        with patch.object(self.host, "run", side_effect=fake_run), \
                patch.object(os, "geteuid", return_value=0), \
                patch.object(report, "service", return_value={"load": "loaded", "active": "active", "substate": "running"}), \
                patch.object(report, "readiness", return_value={"ready": True, "http_status": 200}), \
                patch.object(report, "certificate", return_value={"status": "unconfigured", "expires_at": None}), \
                patch.object(report.maintenance, "status", return_value={"down": False}), \
                patch.object(report.shutil, "disk_usage",
                             return_value=shutil._ntuple_diskusage(100 * 1024 ** 3, 50 * 1024 ** 3, 50 * 1024 ** 3)):
            report.collect_report(self.host)
            result = manager.execute(self.host, "migrate-status", self.request)
        self.assertIs(True, result["available"])
        self.assertEqual(2, len(recorded))
        self.assertEqual(recorded[0], recorded[1])

    def test_migrate_status_nonzero_exit_reports_exit_code_and_bounded_tails(self):
        import release
        from timing_support import ManualClock
        self._prepare_current_release()
        clock = ManualClock(3000.0)

        def timed_failure(*args, **kwargs):
            clock.advance(7.25)
            return subprocess.CompletedProcess(["runuser"], 3, "stdout line\n", "db connect refused\n")

        with patch.object(release, "time", clock), \
                patch.object(self.host, "run", side_effect=timed_failure):
            result = manager.execute(self.host, "migrate-status", self.request)
        self.assertIs(False, result["available"])
        self.assertEqual("command_failed", result["reason"])
        self.assertEqual("command_failed", result["code"])
        self.assertEqual(3, result["exit_code"])
        self.assertEqual("db connect refused\n", result["stderr"])
        self.assertEqual("stdout line\n", result["stdout"])
        self.assertEqual(7.25, result["seconds"])
        self.assertEqual(release.MIGRATION_REPORT_TIMEOUT, result["report_limit_seconds"])
        self.assertNotIn("exceeds_report_limit", result)

    def test_migrate_status_timeout_is_reported_as_timeout(self):
        import host as host_module
        self._prepare_current_release()
        from unittest.mock import MagicMock
        process = MagicMock(pid=99999)
        process.stdout = MagicMock()
        process.stderr = MagicMock()
        process.stdin = None
        process.communicate.side_effect = subprocess.TimeoutExpired(["runuser"], 90)
        with patch("host.subprocess.Popen", return_value=process), patch("host.os.killpg"):
            with self.assertRaises(host_module.CommandTimeout) as raised:
                self.host.run(["runuser"], timeout=90)
            self.assertIsInstance(raised.exception, DeployError)
            self.assertEqual("command_unavailable", raised.exception.code)
            self.assertEqual("Required host command failed to start or exceeded its deadline.", raised.exception.detail)
            result = manager.execute(self.host, "migrate-status", self.request)
        self.assertIs(False, result["available"])
        self.assertEqual("timeout", result["reason"])
        self.assertEqual("command_unavailable", result["code"])
        self.assertEqual("Required host command failed to start or exceeded its deadline.", result["detail"])
        self.assertNotIn("exit_code", result)
        self.assertIsInstance(result["seconds"], (int, float))
        self.assertEqual(5.0, result["report_limit_seconds"])
        self.assertNotIn("exceeds_report_limit", result)
        with patch("host.subprocess.Popen", side_effect=FileNotFoundError("runuser")):
            with self.assertRaises(DeployError) as start_err:
                self.host.run(["runuser"], timeout=90)
            self.assertNotIsInstance(start_err.exception, host_module.CommandTimeout)
            self.assertEqual("command_unavailable", start_err.exception.code)
            unavailable = manager.execute(self.host, "migrate-status", self.request)
        self.assertIs(False, unavailable["available"])
        self.assertEqual("command_unavailable", unavailable["reason"])
        self.assertEqual("command_unavailable", unavailable["code"])

    def test_migration_report_preserves_strict_command_journal_while_migrate_status_does_not(self):
        import release
        from unittest.mock import MagicMock
        release_dir, _ = self._prepare_current_release()
        journal_path = self.host.paths.root / "command-journal.json"
        process = MagicMock(pid=12345, returncode=1)
        process.stdout = MagicMock()
        process.stderr = MagicMock()
        process.stdin = None
        process.communicate.return_value = ("", "boom\n")
        with self.host.command_journal(journal_path), \
                patch("host.subprocess.Popen", return_value=process):
            diagnosis = manager.execute(self.host, "migrate-status", self.request)
            self.assertIs(False, diagnosis["available"])
            self.assertEqual("command_failed", diagnosis["reason"])
            self.assertFalse(journal_path.exists())
            with self.assertRaises(DeployError) as strict_err:
                release.migration_report(self.host, self.entry, release_dir)
            self.assertEqual("command_failed", strict_err.exception.code)
        records = json.loads(journal_path.read_text())
        self.assertEqual([{"command": "runuser", "subcommand": None, "units": [], "exit_status": 1}], records)

    def test_migrate_status_handles_lone_surrogates_and_undecodable_bytes(self):
        import release
        self._prepare_current_release()
        bounded = release._bound_problem_entry("\ud800" + "x" * 3000)
        self.assertIsInstance(bounded, str)
        self.assertTrue(bounded.startswith("\ufffd"))
        self.assertLessEqual(len(json.dumps(bounded, separators=(",", ":")).encode("utf-8")), 1024)
        raw_json = '{"database":"primary","targets":[{"schema":"public","migrations":[],"problems":["\\ud800' + ("x" * 3000) + '"]}]}'
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess(["runuser"], 0, raw_json, b"\xff\xfeerr")):
            result = manager.execute(self.host, "migrate-status", self.request)
        self.assertIs(False, result["available"])
        self.assertEqual("reconciliation_required", result["reason"])
        self.assertEqual("\ufffd\ufffderr", result["stderr"])
        entry = result["targets"][0]["problems"][0]
        self.assertTrue(entry.startswith("\ufffd"))
        self.assertLessEqual(len(json.dumps(entry, separators=(",", ":")).encode("utf-8")), 1024)

    def test_migration_report_preserves_main_error_codes_for_malformed_documents(self):
        import release
        release_dir, _ = self._prepare_current_release()
        cases = (
            ("non_dict_target", {"targets": ["x"]}, "migration_reconciliation"),
            ("missing_migrations", {"targets": [{"schema": "public"}]}, "migration_reconciliation"),
            ("invalid_disabled_before_later_problems", {
                "targets": [
                    {"schema": "public", "migrations": [], "disabled_pending": "bad"},
                    {"schema": "audit", "migrations": [], "problems": [{"code": "changed", "key": {"origin": "app", "id": "001"}}]},
                ],
            }, "migration_status"),
        )
        for label, payload, expected_code in cases:
            encoded = json.dumps(payload)
            with self.subTest(label=label), patch.object(
                    self.host, "run", return_value=subprocess.CompletedProcess(["runuser"], 0, encoded, "")):
                with self.assertRaises(DeployError) as caught:
                    release.migration_report(self.host, self.entry, release_dir)
                self.assertEqual(expected_code, caught.exception.code)
                diagnosis = manager.execute(self.host, "migrate-status", self.request)
                self.assertIs(False, diagnosis["available"])
                self.assertEqual("invalid_output", diagnosis["reason"])
                self.assertEqual(expected_code, diagnosis["code"])
                self.assertEqual(encoded, diagnosis["stdout"])

    def test_migrate_status_requires_root_on_real_host_root(self):
        import os
        root_host = Host(Paths(Path("/")))
        with patch.object(os, "geteuid", return_value=1000), \
                patch.object(root_host, "read_registry", return_value=registry(self.entry)), \
                patch.object(root_host, "run") as run:
            with self.assertRaises(DeployError) as caught:
                manager.execute(root_host, "migrate-status", self.request)
        self.assertEqual("root_required", caught.exception.code)
        run.assert_not_called()

    def test_migrate_status_worst_case_responses_fit_real_max_json(self):
        long_project, long_profile, long_entry = fixture(project_slug="a" * 15, environment="e" * 15)
        self.assertEqual(31, len(long_entry["name"]))
        self.host.write_registry(registry(long_entry))
        long_request = {**upgrades.protocol_metadata(), "project": long_project, "profile": long_profile}
        long_version = "20261130T000000Z-" + ("f" * 40)
        release_dir = self.host.paths.opt(long_entry["name"]) / "releases" / long_version
        release_dir.mkdir(parents=True)
        (self.host.paths.opt(long_entry["name"]) / "current").symlink_to("releases/" + long_version)
        self.host.paths.data(long_entry["name"]).mkdir(parents=True)
        config = self.host.paths.instance_config(long_entry["name"])
        config.mkdir(parents=True)
        (config / "app.env").write_text("APP__ENV=production\n")

        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess(
                ["runuser"], 1, '"' * 20000, '"' * 20000)):
            failed = manager.execute(self.host, "migrate-status", long_request)
        self.assertIs(False, failed["available"])
        self.assertEqual("command_failed", failed["reason"])
        self.assertEqual(8 * 1024, len(failed["stdout"].encode("utf-8")))
        self.assertEqual(8 * 1024, len(failed["stderr"].encode("utf-8")))
        self.assertLessEqual(len(json.dumps(failed, separators=(",", ":")).encode("utf-8")) + 1, MAX_JSON)

        long_schema = "s" * 63
        reconcile_payload = {
            "database": "primary",
            "targets": [{
                "schema": long_schema,
                "migrations": [],
                "problems": ['"' * 2000 for _ in range(80)],
            }],
        }
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess(
                ["runuser"], 0, json.dumps(reconcile_payload), '"' * 20000)):
            reconcile = manager.execute(self.host, "migrate-status", long_request)
        self.assertIs(False, reconcile["available"])
        self.assertEqual("reconciliation_required", reconcile["reason"])
        self.assertEqual(64, len(reconcile["targets"][0]["problems"]))
        self.assertLessEqual(len(json.dumps(reconcile, separators=(",", ":")).encode("utf-8")) + 1, MAX_JSON)

        migrations_payload = {
            "database": "primary",
            "targets": [{
                "schema": long_schema,
                "migrations": [{"key": {"origin": "o" * 128, "id": f"{i:03d}" + ("z" * 120)}, "state": '"' * 2000} for i in range(100)],
            }],
        }
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess(
                ["runuser"], 0, json.dumps(migrations_payload), '"' * 20000)):
            reconcile_migrations = manager.execute(self.host, "migrate-status", long_request)
        self.assertIs(False, reconcile_migrations["available"])
        self.assertEqual("reconciliation_required", reconcile_migrations["reason"])
        self.assertEqual(64, len(reconcile_migrations["targets"][0]["migrations"]))
        self.assertEqual(5.0, reconcile_migrations["report_limit_seconds"])
        self.assertLessEqual(len(json.dumps(reconcile_migrations, separators=(",", ":")).encode("utf-8")) + 1, MAX_JSON)

        import release
        from timing_support import ManualClock
        slow_clock = ManualClock(5000.0)
        readable_payload = {
            "database": "primary",
            "targets": [{
                "schema": long_schema,
                "migrations": [{"key": {"origin": "app", "id": f"{i:03d}"}, "state": "applied"} for i in range(100)],
                "disabled_pending": [],
            }],
        }

        def slow_readable(*args, **kwargs):
            slow_clock.advance(8.5)
            return subprocess.CompletedProcess(["runuser"], 0, json.dumps(readable_payload), "")

        with patch.object(release, "time", slow_clock), \
                patch.object(self.host, "run", side_effect=slow_readable):
            readable = manager.execute(self.host, "migrate-status", long_request)
        self.assertIs(True, readable["available"])
        self.assertEqual(8.5, readable["seconds"])
        self.assertEqual(5.0, readable["report_limit_seconds"])
        self.assertIs(True, readable["exceeds_report_limit"])
        self.assertLessEqual(len(json.dumps(readable, separators=(",", ":")).encode("utf-8")) + 1, MAX_JSON)

    def test_migrate_status_reconciliation_reports_unknown_state_migrations_within_shared_budget(self):
        self._prepare_current_release()
        single = {
            "database": "primary",
            "targets": [{
                "schema": "public",
                "migrations": [
                    {"key": {"origin": "app", "id": "001"}, "state": "applied"},
                    {"key": {"origin": "app", "id": "002"}, "state": "drifted", "definition": {"sql": ["SELECT 1"]}},
                ],
            }],
        }
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess(["runuser"], 0, json.dumps(single), "")):
            result = manager.execute(self.host, "migrate-status", self.request)
        self.assertIs(False, result["available"])
        self.assertEqual("reconciliation_required", result["reason"])
        self.assertEqual([{
            "schema": "public",
            "problems": [],
            "migrations": [{"key": {"origin": "app", "id": "002"}, "state": "drifted"}],
        }], result["targets"])

        many = {
            "database": "primary",
            "targets": [{
                "schema": "public",
                "migrations": [{"key": {"origin": "app", "id": f"{i:03d}"}, "state": "drifted"} for i in range(100)],
            }],
        }
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess(["runuser"], 0, json.dumps(many), "")):
            bounded = manager.execute(self.host, "migrate-status", self.request)
        self.assertEqual(64, len(bounded["targets"][0]["migrations"]))
        self.assertEqual({"key": {"origin": "app", "id": "063"}, "state": "drifted"}, bounded["targets"][0]["migrations"][-1])

        mixed = {
            "database": "primary",
            "targets": [{
                "schema": "public",
                "problems": [{"code": "changed", "key": {"origin": "app", "id": f"p{i:03d}"}} for i in range(40)],
                "migrations": [{"key": {"origin": "app", "id": f"m{i:03d}"}, "state": "changed"} for i in range(40)],
            }],
        }
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess(["runuser"], 0, json.dumps(mixed), "")):
            shared = manager.execute(self.host, "migrate-status", self.request)
        self.assertEqual(40, len(shared["targets"][0]["problems"]))
        self.assertEqual(24, len(shared["targets"][0]["migrations"]))

    def test_migrate_status_response_enforces_max_json_limit(self):
        import release
        self._prepare_current_release()
        with patch.object(release, "MAX_JSON", 32), \
                patch.object(self.host, "run", return_value=subprocess.CompletedProcess(["runuser"], 1, "", "err\n")), \
                self.assertRaises(DeployError) as caught:
            manager.execute(self.host, "migrate-status", self.request)
        self.assertEqual("migration_status_too_large", caught.exception.code)
        self.assertNotIn("err", caught.exception.detail)

    def test_migrate_status_invalid_output_reports_bounded_stdout_tail(self):
        self._prepare_current_release()
        for output in ("not json at all\n", json.dumps({"targets": []})):
            with self.subTest(output=output), patch.object(
                    self.host, "run", return_value=subprocess.CompletedProcess(["runuser"], 0, output, "warn\n")):
                result = manager.execute(self.host, "migrate-status", self.request)
            self.assertIs(False, result["available"])
            self.assertEqual("invalid_output", result["reason"])
            self.assertEqual(0, result["exit_code"])
            self.assertEqual(output, result["stdout"])
            self.assertEqual("warn\n", result["stderr"])

    def test_migrate_status_reconciliation_reports_bounded_target_problems(self):
        self._prepare_current_release()
        oversized_entry = {"code": "changed", "key": {"origin": "app", "id": "001"}, "detail": "x" * 2048}
        many_problems = [
            {"code": "changed", "key": {"origin": "app", "id": f"{i:03d}"}}
            for i in range(70)
        ]
        many_problems[0] = oversized_entry
        payload = {
            "database": "primary",
            "targets": [{
                "schema": "public",
                "migrations": [{"key": {"origin": "app", "id": "001"}, "state": "changed"}],
                "problems": many_problems,
            }],
        }
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess(["runuser"], 0, json.dumps(payload), "")):
            result = manager.execute(self.host, "migrate-status", self.request)
        self.assertIs(False, result["available"])
        self.assertEqual("reconciliation_required", result["reason"])
        self.assertEqual("migration_reconciliation", result["code"])
        self.assertEqual(0, result["exit_code"])
        self.assertNotIn("stdout", result)
        self.assertEqual(1, len(result["targets"]))
        self.assertEqual("public", result["targets"][0]["schema"])
        problems = result["targets"][0]["problems"]
        self.assertEqual(64, len(problems))
        self.assertLessEqual(len(json.dumps(problems[0], separators=(",", ":")).encode("utf-8")), 1024)
        self.assertEqual({"code": "changed", "key": {"origin": "app", "id": "001"}}, problems[1])
        # The status command itself ends with a failure after such a report.
        failed = subprocess.CompletedProcess(["runuser"], 1, json.dumps(payload), "conflict")
        with patch.object(self.host, "run", return_value=failed):
            rejected = manager.execute(self.host, "migrate-status", self.request)
        self.assertEqual(("reconciliation_required", 1, problems, "conflict"),
                         (rejected["reason"], rejected["exit_code"], rejected["targets"][0]["problems"], rejected["stderr"]))
        self.assertTrue(json.dumps(payload).endswith(rejected["stdout"]))

    def test_migrate_status_truncates_oversized_text_and_strips_control_characters(self):
        self._prepare_current_release()
        prefix = "OLD" * 4000
        dirty_tail = "line1\x00\x07\x1b[31m\tcol\r\nline2\x7f\x85end"
        raw_stderr = (prefix + dirty_tail).encode("utf-8") + b"\xff\xfe"
        raw_stdout = ("é" * 5000) + "\x00\x1bTAIL\tOK\n"
        with patch.object(self.host, "run", return_value=subprocess.CompletedProcess(["runuser"], 1, raw_stdout, raw_stderr)):
            result = manager.execute(self.host, "migrate-status", self.request)
        self.assertIs(False, result["available"])
        self.assertLessEqual(len(result["stderr"].encode("utf-8")), 8 * 1024)
        self.assertLessEqual(len(result["stdout"].encode("utf-8")), 8 * 1024)
        self.assertTrue(result["stderr"].endswith("line1[31m\tcol\nline2end\ufffd\ufffd"))
        self.assertTrue(result["stdout"].endswith("TAIL\tOK\n"))
        for text in (result["stderr"], result["stdout"]):
            for ch in ("\x00", "\x07", "\x1b", "\r", "\x7f", "\x85"):
                self.assertNotIn(ch, text)
            self.assertIn("\n", text)
            self.assertIn("\t", text)

    def test_migrate_status_missing_release_and_missing_environment_diagnose_cleanly(self):
        with patch.object(self.host, "run") as run:
            missing_release = manager.execute(self.host, "migrate-status", self.request)
        run.assert_not_called()
        self.assertIs(False, missing_release["available"])
        self.assertEqual("missing_release", missing_release["reason"])
        self.assertIsNone(missing_release["live_version"])
        self.assertEqual("no_release", missing_release["code"])
        _, version = self._prepare_current_release(env_file=False)
        with patch.object(self.host, "run") as run:
            missing_env = manager.execute(self.host, "migrate-status", self.request)
        run.assert_not_called()
        self.assertIs(False, missing_env["available"])
        self.assertEqual("missing_environment", missing_env["reason"])
        self.assertEqual(version, missing_env["live_version"])
        self.assertEqual("environment_missing", missing_env["code"])

    def test_migrate_status_rejects_unknown_request_fields_before_commands(self):
        self._prepare_current_release()
        with patch.object(self.host, "run") as run:
            for fields, expected_code in (
                ({"role": "http"}, "invalid_request"),
                ({"copy": 1}, "invalid_copy"),
                ({"lines": 10}, "invalid_request"),
                ({"follow": True}, "invalid_request"),
                ({"unreviewed": 1}, "invalid_request"),
            ):
                with self.subTest(fields=fields), self.assertRaises(DeployError) as error:
                    manager.execute(self.host, "migrate-status", {**self.request, **fields})
                self.assertEqual(expected_code, error.exception.code)
            run.assert_not_called()

    def test_logs_response_bound_counts_json_escaping_and_trailing_newline(self):
        envelope = len(json.dumps({"instance": self.entry["name"], "logs": ""}, separators=(",", ":")).encode()) + 1
        for character in ("a", '"', "\n", "é", "😀"):
            escaped_size = len(json.dumps(character)) - 2
            count = (MAX_JSON - envelope) // escaped_size
            for size, fits in ((count, True), (count + 1, False)):
                output = character * size
                with self.subTest(character=character, fits=fits), \
                        patch.object(self.host, "run", return_value=subprocess.CompletedProcess([], 0, output)):
                    if fits:
                        result = manager.execute(self.host, "logs", {**self.request, "lines": 2000})
                        self.assertEqual(output, result["logs"])
                        self.assertLessEqual(len(json.dumps(result, separators=(",", ":")).encode()) + 1, MAX_JSON)
                    else:
                        with self.assertRaises(DeployError) as error:
                            manager.execute(self.host, "logs", {**self.request, "lines": 1})
                        self.assertEqual("logs_too_large", error.exception.code)
                        self.assertNotIn(output[:100], error.exception.detail)

    def test_feature_maintenance_dispatches_to_owned_lifecycle(self):
        import feature_lifecycle
        from test_host_capabilities import declaration, profile
        from topology import validate_topology
        value = profile()
        self.profile.update(schema=3, placement=value["placement"], listeners=value["listeners"])
        self.entry["topology"] = validate_topology(declaration())
        registered = registry(self.entry)
        registered["tools"]["generation"] = upgrades.protocol()["generation"]
        self.host.write_registry(registered)
        for action in ("down", "up"):
            parameters = {"retry": 30} if action == "down" else {}
            with self.subTest(action=action), patch.object(feature_lifecycle, "request_operation", return_value={"ok": True}) as owner:
                self.assertEqual(manager.execute(self.host, action, {**self.request, "confirm": True, **parameters}), {"ok": True})
            self.assertEqual(owner.call_args.args[1], action)
            self.assertEqual(owner.call_args.kwargs["maintenance"], parameters)

    def test_maintenance_requires_confirmation_and_rejects_up_parameters(self):
        with patch.object(self.host, "run") as run:
            for action in ("down", "up"):
                with self.assertRaises(DeployError) as error:
                    manager.execute(self.host, action, self.request)
                self.assertEqual("confirmation_required", error.exception.code)
            for field in ("message", "retry", "allow", "except", "bypass"):
                with self.assertRaises(DeployError) as error:
                    manager.execute(self.host, "up", {**self.request, "confirm": True, field: None})
                self.assertEqual("invalid_request", error.exception.code)
            for values in ({"message": "bad\n"}, {"retry": True}, {"retry": 86401},
                           {"allow": ["not-an-ip"]}, {"except": ["get /health"]},
                           {"except": ["GET /a/../b"]}, {"bypass": "yes"}):
                with self.assertRaises(DeployError) as error:
                    manager.execute(self.host, "down", {**self.request, "confirm": True, **values})
                self.assertEqual("invalid_maintenance", error.exception.code)
            run.assert_not_called()

    def test_maintenance_requires_a_current_release(self):
        for action in ("down", "up"):
            with self.assertRaises(DeployError) as error:
                manager.execute(self.host, action, {**self.request, "confirm": True})
            self.assertEqual("no_release", error.exception.code)

    def test_status_reports_shared_service_inactive_and_unavailable_while_preserving_state(self):
        import feature_maintenance
        import release
        import report
        from test_host_capabilities import declaration, profile
        from topology import validate_topology

        registered = registry(self.entry)
        registered["tools"]["generation"] = upgrades.protocol()["generation"]
        registered["shared"] = {
            "postgresql": {"unit": "postgresql@16-foundry.service"},
            "redis": {"unit": "redis-server@foundry.service"},
            "nginx": {"unit": "nginx.service"},
        }
        self.host.write_registry(registered)
        atomic_json(self.host.paths.instance_state(self.entry["name"]) / "state.json", {
            "schema": 1, "instance_id": self.entry["profile"]["instance_id"],
            "configuration_revision": 1, "status": "healthy", "current": None,
            "previous": None, "last_attempt": None, "history": [],
        })

        # Active shared services -> no problems key.
        active = {"load": "loaded", "active": "active", "substate": "running", "main_pid": 100, "restarts": 0, "exe": "/bin/x"}
        with patch.object(report, "service", return_value=active), \
                patch.object(release, "services", return_value={}):
            ok = manager.execute(self.host, "status", self.request)
        self.assertEqual(ok["state"]["status"], "healthy")
        self.assertNotIn("problems", ok)

        # Inactive PostgreSQL -> preserves state.status=healthy and adds shared_service_inactive.
        def pg_down(host, unit, deadline):
            if unit == "postgresql@16-foundry.service":
                return {"load": "loaded", "active": "inactive", "substate": "dead", "main_pid": 0, "restarts": 0, "exe": None}
            return active
        with patch.object(report, "service", side_effect=pg_down), \
                patch.object(release, "services", return_value={}):
            down = manager.execute(self.host, "status", self.request)
        self.assertEqual(down["state"]["status"], "healthy")
        self.assertEqual(down["problems"], [{
            "code": "shared_service_inactive",
            "detail": "postgresql (postgresql@16-foundry.service) is inactive (dead).",
        }])

        # Probe unavailable -> adds shared_service_check_unavailable naming target.
        def pg_error(host, unit, deadline):
            if unit == "postgresql@16-foundry.service":
                raise RuntimeError("systemd probe error")
            return active
        with patch.object(report, "service", side_effect=pg_error), \
                patch.object(release, "services", return_value={}):
            unknown = manager.execute(self.host, "status", self.request)
        self.assertEqual(unknown["problems"], [{
            "code": "shared_service_check_unavailable",
            "detail": "postgresql (postgresql@16-foundry.service) status could not be verified.",
        }])

        # Feature instance still reconciles on status while reporting shared_service_inactive additively.
        value = profile()
        self.profile.update(schema=3, placement=value["placement"], listeners=value["listeners"])
        self.entry["topology"] = validate_topology(declaration())
        feat_reg = registry(self.entry)
        feat_reg["tools"]["generation"] = upgrades.protocol()["generation"]
        feat_reg["shared"] = {"postgresql": {"unit": "postgresql@16-foundry.service"}}
        self.host.write_registry(feat_reg)
        with patch.object(report, "service", side_effect=pg_down), \
                patch.object(release, "services", return_value={}), \
                patch.object(feature_maintenance, "reconcile", return_value=None) as reconcile:
            feat_status = manager.execute(self.host, "status", self.request)
        reconcile.assert_called_once()
        self.assertEqual(feat_status["problems"][0]["code"], "shared_service_inactive")
