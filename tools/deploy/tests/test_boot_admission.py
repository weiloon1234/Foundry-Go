"""Runtime refusal records, read-only boot observations and committed deploy health."""
from contextlib import redirect_stdout
from dataclasses import replace
import importlib.util
import io
import json
import os
import subprocess
import sys
import tempfile
import time
import unittest
import uuid
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from test_admission import helper
from test_contracts import fixture
from test_feature_wiring import FeatureWiringFixture, TOOLS, admission, c, feature_runtime
from test_host_capabilities import BOOT, INSTANCE, OLD
from test_manage import manager
from host import Host, OperationTimeout, Paths
import operations
import boot_admission as diag
import report


def refusal_process(root, phase, code, mode, baseline=None):
    """Run the frozen trampoline as a oneshot, with only its host paths and root identity mapped."""
    host = Host(Paths(root))
    pin = c.record_document(helper())
    entry = fixture()[2]
    entry["profile"]["instance_id"] = INSTANCE
    host.read_registry = lambda: {"instances": {INSTANCE: entry}}
    if baseline:
        spec = importlib.util.spec_from_file_location("feature_runtime", baseline)
        runtime = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(runtime)
        sys.modules["feature_runtime"] = runtime
    else:
        runtime = feature_runtime
    spec = importlib.util.spec_from_file_location("runtime_v1", TOOLS / "server/runtime_v1.py")
    trampoline = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(trampoline)
    trampoline.os = runtime.os = SimpleNamespace(**{**vars(os), "geteuid": lambda: 0})
    trampoline.ROOT = trampoline.PINS = Path(root) / "pins"
    trampoline.owned = lambda path: path
    trampoline.pin_directory = lambda path: None
    trampoline.Path = lambda name: host.paths.p(name) if str(name).startswith("/proc/") else Path(name)
    os.environ["INVOCATION_ID"] = pin["process"]["invocation_id"]
    launch = Path(root) / "launch.json"
    launch.write_text("{}")
    c.atomic_json(trampoline.PINS / INSTANCE / "http" / (os.environ["INVOCATION_ID"] + ".json"),
                  {"helper": pin, "launch_file": str(launch)})
    runtime.Host = lambda: host
    def action(*args):
        if code == "success":
            return 0
        if code == "unexpected":
            raise RuntimeError("token=private-canary")
        raise c.DeployError(code, "token=private-canary")
    runtime._run = action
    # Audit the actual OS calls, including process creation through subprocess.
    def audit(event, args):
        if event in ("os.fork", "os.forkpty", "os.posix_spawn", "subprocess.Popen", "os.system"):
            (Path(root) / "unexpected-call").write_text(event)
            raise AssertionError(event)
    sys.addaudithook(audit)
    record_failure = diag.record_failure
    def record(*args):
        with (Path(root) / "attempt").open("ab") as attempt:
            attempt.write((Path(root) / "stderr").read_bytes() + b"\0")
        def fail_replace(*args):
            raise OSError("private-canary")
        def fail_fsync(*args):
            (Path(root) / "unexpected-call").write_text("fsync")
            raise AssertionError("fsync")
        with patch.object(os, "fsync", side_effect=fail_fsync), patch.object(
                os, "replace", side_effect=fail_replace if mode == "error" else os.replace):
            return record_failure(*args)
    diag.record_failure = record
    sys.stderr.reconfigure(line_buffering=False, write_through=False)
    return trampoline.main([phase, INSTANCE, "http", "1", pin["resolution_id"],
                            pin["bundle_sha256"], pin["unit_spec_sha256"]])


class FailureRecordTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.host = Host(Paths(self.root))
        self.entry = fixture()[2]
        self.entry["profile"]["instance_id"] = INSTANCE
        admission.protected_directory(self.host, diag.failure_path(self.host, self.entry["name"], INSTANCE, "boot").parent, 0o700)
        self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), BOOT)

    def invoke(self, phase, code, mode="ok", unit=None, baseline=None):
        from services import admission_units
        name = unit or admission_units(INSTANCE)[int(phase == "open")]
        self.host.owned_write(self.host.paths.p("/proc/self/cgroup"), "0::/system.slice/" + name)
        attempt = self.root / "attempt"
        attempt.unlink(missing_ok=True)
        args = [sys.executable, "-B", "-c",
                "import sys; from test_boot_admission import refusal_process; "
                "sys.exit(refusal_process(*sys.argv[1:]))", str(self.root), phase, code, mode]
        if baseline:
            args.append(str(baseline))
        with (self.root / "stderr").open("wb") as err:
            result = subprocess.run(args, stdout=subprocess.PIPE, stderr=err, cwd=TOOLS / "tests", timeout=10)
        self.assertEqual(result.returncode, int(code != "success"))
        self.assertEqual(result.stdout, b"")
        self.assertFalse((self.root / "unexpected-call").exists())
        stderr = (self.root / "stderr").read_bytes()
        if code != "success" and baseline is None:
            self.assertEqual(attempt.read_bytes(), stderr + b"\0")
        else:
            self.assertFalse(attempt.exists())
        return stderr

    def test_trampoline_flushes_stderr_before_one_synchronous_write(self):
        for phase in ("boot", "open"):
            for code in ("boot_nginx_unavailable", "unexpected", "private-canary"):
                sanitized = code if c.valid_error_code(code) else "invalid_error_code"
                message = ("feature_runtime_refused: inspect the owned deployment journal" if code == "unexpected"
                           else f"feature_runtime_refused: {phase}: {sanitized}") + "\n"
                for mode in ("ok", "error"):
                    with self.subTest(phase=phase, code=code, mode=mode):
                        path = diag.failure_path(self.host, self.entry["name"], INSTANCE, phase)
                        path.unlink(missing_ok=True)
                        self.assertEqual(self.invoke(phase, code, mode), message.encode())
                        if mode == "error":
                            self.assertFalse(path.exists())
                            continue
                        record = c.read_json(path)
                        expected = "feature_runtime_failed" if code == "unexpected" else sanitized
                        self.assertEqual(record, {"instance_id": INSTANCE, "error_code": expected,
                                                  "failed_at": record["failed_at"], "boot_id": BOOT})
                        self.assertTrue(c.valid_timestamp(record["failed_at"]))
                        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
                        self.assertNotIn("private-canary", path.read_text())

    def test_exit_status_and_stderr_match_v0641(self):
        source = subprocess.run(["git", "show", "dd8db7bc:tools/deploy/lib/feature_runtime.py"], cwd=TOOLS,
                                capture_output=True)
        if source.returncode:
            self.skipTest("Historical v0.64.1 runtime unavailable in this checkout")
        baseline = self.root / "v0641_runtime.py"
        baseline.write_bytes(source.stdout)
        for phase in ("boot", "open"):
            for code in ("boot_nginx_unavailable", "unexpected"):
                expected = self.invoke(phase, code, baseline=baseline)
                for mode in ("ok", "error"):
                    with self.subTest(phase=phase, code=code, mode=mode):
                        self.assertEqual(self.invoke(phase, code, mode), expected)

    def test_unexpected_exception_propagates_to_trampoline(self):
        exc = RuntimeError("private-canary")
        for phase in ("boot", "open"):
            with patch.object(feature_runtime, "_run", side_effect=exc), \
                    patch.object(feature_runtime.atexit, "register", side_effect=OSError), self.assertRaises(RuntimeError) as propagated:
                feature_runtime.run(phase, {}, {})
            self.assertIs(propagated.exception, exc)

    def test_latest_failures_survive_success_reboot_and_name_reuse(self):
        for phase in ("boot", "open"):
            self.invoke(phase, phase + "_refused")
            self.assertEqual(self.invoke(phase, "success"), b"")
        self.host.paths.p("/proc/sys/kernel/random/boot_id").write_text(OLD)
        for phase in ("boot", "open"):
            record = c.read_json(diag.failure_path(self.host, self.entry["name"], INSTANCE, phase))
            self.assertEqual((record["error_code"], record["boot_id"]), (phase + "_refused", BOOT))
            self.assertIsNone(diag._failure(record, OLD))

    def test_delayed_writer_cannot_replace_recreated_instances_failure(self):
        from services import admission_units
        replacement = {**self.entry, "profile": {**self.entry["profile"], "instance_id": OLD}}
        registry = {"instances": {INSTANCE: self.entry}}
        name = self.entry["name"]
        group = self.host.paths.p("/proc/self/cgroup")
        publish = os.replace
        for phase in ("boot", "open"):
            with self.subTest(phase=phase), patch.object(self.host, "read_registry", return_value=registry):
                registry["instances"] = {INSTANCE: self.entry}
                self.host.owned_write(group, "0::/system.slice/" + admission_units(INSTANCE)[int(phase == "open")])
                current = diag.failure_path(self.host, name, OLD, phase)
                def reuse_name_then_resume(temp, destination):
                    registry["instances"] = {OLD: replacement}
                    group.write_text("0::/system.slice/" + admission_units(OLD)[int(phase == "open")])
                    with patch.object(os, "replace", publish):
                        diag.record_failure(self.host, phase, OLD, BOOT, "replacement_refusal")
                    before = current.read_bytes()
                    publish(temp, destination)
                    self.assertEqual(current.read_bytes(), before)
                with patch.object(os, "replace", side_effect=reuse_name_then_resume):
                    diag.record_failure(self.host, phase, INSTANCE, BOOT, "old_refusal")
                prior = diag.failure_path(self.host, name, INSTANCE, phase)
                self.assertEqual(c.read_json(prior)["error_code"], "old_refusal")
                with patch.object(diag, "_units", return_value={}):
                    observed, _ = diag.observe(self.host, replacement, time.monotonic() + 1)
                self.assertEqual(observed[phase]["last_failure"]["error_code"], "replacement_refusal")

    def test_wrong_cgroup_and_unprotected_parent_cannot_publish(self):
        for phase in ("boot", "open"):
            self.invoke(phase, "unexpected", unit="unrelated.service")
            path = diag.failure_path(self.host, self.entry["name"], INSTANCE, phase)
            self.assertFalse(path.exists())
            path.parent.chmod(0o777)
            self.invoke(phase, "unexpected")
            self.assertFalse(path.exists())


class BootObservationTests(FeatureWiringFixture):
    def setUp(self):
        super().setUp()
        self.id = self.profile["instance_id"]
        self.names = ("foundry-admission-" + self.id + ".service", "foundry-admission-open-" + self.id + ".service")
        self.rows = [("active", "success", "100"), ("inactive", "success", "101")]
        self.calls = []
        machine = self.host.run

        def systemctl(args, **kwargs):
            if args[:2] == ["systemctl", "show"] and list(args[2:4]) == list(self.names):
                self.calls.append(kwargs["timeout"])
                if isinstance(self.rows, Exception):
                    raise self.rows
                props = args[-1].removeprefix("--property=").split(",")
                blocks = []
                for name, (state, result, start) in zip(self.names, self.rows):
                    fields = {"Id": name, "LoadState": "loaded", "ActiveState": state, "Result": result,
                              "InvocationID": format(int(start), "032x") if int(start) else "",
                              "ExecMainStartTimestampMonotonic": start}
                    blocks.append("\n".join(f"{key}={fields[key]}" for key in props))
                return subprocess.CompletedProcess(args, 0, "\n\n".join(blocks), "")
            if args[:3] == ["systemctl", "list-units", "--state=failed"]:
                return subprocess.CompletedProcess(args, 0, "\n".join([f"z{n}.service" for n in range(32)] + [self.names[0]]), "")
            return machine(args, **kwargs)

        self.enterContext(patch.object(self.host, "run", side_effect=systemctl))
        self.enterContext(patch.object(manager, "os", wraps=os)).geteuid.return_value = 0
        self.report_os = self.enterContext(patch.object(report, "os", wraps=os))
        self.report_os.geteuid.return_value = 0
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.entry = self.host.require_identity(self.project, self.profile)[1]
        self.store = admission.AdmissionStore(self.host, self.id)

    def activate(self):
        result = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.profile = result["profile_update"]
        self.entry = self.host.require_identity(self.project, self.profile)[1]
        return result

    def test_deploy_health_and_completion_receipt(self):
        for i, (rows, status, code) in enumerate([
                (self.rows, "healthy", None),
                ([("failed", "exit-code", "101"), ("inactive", "success", "0")], "degraded", "boot_coordinator_failed"),
                ([("active", "success", "100"), ("failed", "timeout", "101")], "degraded", "boot_opener_failed"),
                (OSError("private-canary"), "healthy", None)]):
            with self.subTest(status=status):
                self.build_archive(version=f"2026111{4 + i}T000000Z-abcdef12")
                self.rows = rows
                result = self.activate()
                self.assertIs(result["ok"], True)
                self.assertNotIn("boot_admission", result)
                self.assertEqual(result["status"], status)
                self.assertEqual(result.get("problems", []), [{"code": code, "instance_id": self.id}] if code else [])
                state = self.host.load_state(self.entry)
                self.assertEqual((state["status"], state["last_attempt"]["outcome"]), ("healthy", "succeeded"))
                trail = operations.directory(self.host, state["last_attempt"]["operation_id"])
                receipt = c.read_json(trail / "result.json")
                self.assertEqual(receipt["status"], "healthy")
                self.assertNotIn("problems", receipt)
                self.assertEqual(c.read_json(trail / "complete.json")["result_sha256"], c.canonical_digest(receipt))
                if not code:
                    self.assert_fresh_retention_response(result, receipt)
                self.assertEqual(self.store._selection()[0].admission.disposition.value, "committed")
                self.store.require_cleanup_clear()

    def assert_fresh_retention_response(self, result, receipt):
        # This fixture calls the source manager, outside the registered bundle.
        self.assertEqual(result, {**receipt,
                                 "release_retention": {"removed": 0, "remaining_removable": None,
                                                       "detached": 0, "inventory_incomplete": True, "reason": "tools_changed"},
                                 "warnings": [*receipt.get("warnings", []), "retention_incomplete"]})

    def standalone_report(self):
        spec = importlib.util.spec_from_file_location("standalone_report", TOOLS / "server/report.py")
        command = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(command)
        output = io.StringIO()
        with patch.object(command, "Host", return_value=self.host), patch.object(sys, "argv", ["foundry-host-report"]), redirect_stdout(output):
            self.assertEqual(command.main(), 0)
        return json.loads(output.getvalue())

    def test_standalone_report_and_status_attribute_failed_unit_beyond_host_cap(self):
        self.assertNotIn("boot_admission", self.request("status"))
        self.assertNotIn("boot_admission", self.request("report")["projects"][0]["instances"][0])
        self.activate()
        self.rows[0] = ("failed", "exit-code", "100")
        record = {"error_code": "boot_nginx_unavailable", "failed_at": c.now(),
                  "boot_id": admission.boot_id(self.host)}
        c.atomic_json(diag.failure_path(self.host, self.entry["name"], self.id, "boot"), {**record, "instance_id": self.id}, mode=0o600)
        status = self.request("status")
        document = self.standalone_report()
        self.assertEqual(document["schema"], 2)
        observed = document["projects"][0]["instances"][0]["boot_admission"]
        self.assertEqual(observed, status["boot_admission"])
        self.assertEqual(observed["boot"], {"active_state": "failed", "result": "exit-code", "last_failure": record,
                                            "invocation_id": format(100, "032x"), "exec_main_start_timestamp_monotonic": "100"})
        self.assertEqual(observed["closure"]["state"], "current")
        self.assertEqual(len(document["host"]["failed_units"]), 32)
        self.assertNotIn(self.names[0], document["host"]["failed_units"])
        for problems in (status["problems"], document["problems"]):
            self.assertIn({"code": "boot_coordinator_failed", "instance_id": self.id}, problems)

    def test_standalone_nonroot_report_never_runs_observer(self):
        self.activate()
        self.rows[0] = ("failed", "exit-code", "100")
        self.report_os.geteuid.return_value = 1001
        with patch.object(report, "publish_boot_admission") as observer:
            document = self.standalone_report()
        observer.assert_not_called()
        self.assertNotIn("boot_admission", document["projects"][0]["instances"][0])
        self.assertFalse(any(p["code"].startswith("boot_") for p in document["problems"]))

    def test_freshness_and_current_problem_codes(self):
        self.activate()
        evidence = self.store.boot_closure()
        path = self.store.runtime / "boot.json"
        failure = diag.failure_path(self.host, self.entry["name"], self.id, "open")
        c.atomic_json(failure, {"instance_id": self.id, "error_code": "past_failure", "failed_at": c.now(), "boot_id": OLD})
        def check(state, *codes):
            observed, findings = diag.observe(self.host, self.entry, time.monotonic() + 1)
            self.assertEqual((observed["closure"]["state"], findings), (state, sorted(codes)))
            return observed
        self.assertEqual(check("current")["open"]["last_failure"]["error_code"], "past_failure")
        self.rows[1] = ("failed", "timeout", "101")
        check("current", "boot_opener_failed")
        self.rows[1] = ("inactive", "success", "0")
        for invalid in (replace(evidence, boot_id=OLD), replace(evidence, candidate_resolution_id=OLD),
                        replace(evidence, endpoints=()), replace(evidence, units=evidence.units[:1], endpoints=tuple(
                            e for e in evidence.endpoints if e.role == evidence.units[0].role))):
            with self.subTest(stale=invalid):
                self.store._write(path, invalid)
                check("stale", "boot_closure_stale")
        path.unlink()
        check("missing", "boot_closure_missing")
        self.rows[0] = ("inactive", "success", "0")
        check("missing")
        path.write_text("private-canary")
        check("invalid")
        self.store.record_boot_closure(evidence)
        failure.write_text('{"error_code":"private-canary"}')
        self.assertIsNone(check("current")["open"]["last_failure"])
        failure.unlink()
        self.assertIsNone(check("current")["open"]["last_failure"])
        with patch.object(admission.AdmissionStore, "_selection", side_effect=OSError("private-canary")):
            check("unknown")

    def test_scoped_restart_reads_current_retained_origin(self):
        self.activate()
        self.request("restart", role="http", operation_id=str(uuid.uuid4()))
        entry = self.host.require_identity(self.project, self.profile)[1]
        selected = entry["deployment_selection"]["selected_resolution_id"]
        self.assertEqual(self.request("status")["boot_admission"]["closure"]["state"], "current")
        (self.store.durable / "retained" / (selected + ".json")).unlink()
        self.assertEqual(self.request("status")["boot_admission"]["closure"]["state"], "stale")

    def test_existing_status_errors_still_raise_before_observer(self):
        import feature_maintenance
        import maintenance
        import release
        self.activate()
        for owner, method in ((feature_maintenance, "reconcile"), (release, "services"), (maintenance, "status")):
            with self.subTest(method=method), patch.object(owner, method, side_effect=c.DeployError("operation_cleanup", "private-canary")), \
                    patch.object(report, "publish_boot_admission") as observer, self.assertRaises(c.DeployError) as error:
                self.request("status")
            self.assertEqual(error.exception.code, "operation_cleanup")
            observer.assert_not_called()

    def test_dependency_blocked_opener_retains_prior_manager_start(self):
        self.activate()
        prior = self.request("status")["boot_admission"]["open"]
        self.rows[0] = ("failed", "exit-code", "200")
        status = self.request("status")
        self.assertEqual(status["boot_admission"]["open"], prior)
        self.assertEqual(prior, {"active_state": "inactive", "result": "success", "invocation_id": format(101, "032x"),
                                 "exec_main_start_timestamp_monotonic": "101", "last_failure": None})
        self.assertEqual(status["problems"], [{"code": "boot_coordinator_failed", "instance_id": self.id}])

    def test_observer_errors_are_additive(self):
        self.activate()
        with patch.object(diag, "observe", side_effect=RuntimeError("private-canary")):
            status = self.request("status")
            document = self.standalone_report()
        self.assertEqual(status["boot_admission"], {"state": "unknown"})
        self.assertNotIn("problems", status)
        self.assertEqual(document["projects"][0]["instances"][0]["boot_admission"], {"state": "unknown"})
        self.assertFalse(any(p["code"].startswith("boot_") for p in document["problems"]))

    def test_manager_deadline_allows_both_success_receipts(self):
        # The manager permits two more ticks. Each durable receipt costs one.
        # Spending those ticks on the unit query inside the owner would terminate
        # it at its next write, exactly as systemd expiry would.
        owner = False
        ticks = 0
        receipt_writes = []
        run_owner, write, run_host = operations.run, operations.atomic_json, self.host.run
        def run(action, pin):
            nonlocal owner
            owner = action == "operation"
            try:
                return run_owner(action, pin)
            finally:
                owner = False
        def manager(args, **kwargs):
            nonlocal ticks
            if list(args[:4]) == ["systemctl", "show", *self.names] and owner:
                ticks += 2
            return run_host(args, **kwargs)
        def receipt(path, value, *args, **kwargs):
            nonlocal ticks
            if owner and path.name in ("result.json", "complete.json"):
                ticks += 1
                if ticks > 2:
                    raise SystemExit(143)
                receipt_writes.append(path)
            return write(path, value, *args, **kwargs)
        with patch.object(operations, "run", side_effect=run), patch.object(operations, "atomic_json", side_effect=receipt), \
                patch.object(self.host, "run", side_effect=manager):
            self.assertTrue(self.activate()["ok"])
        self.assertEqual([p.name for p in receipt_writes], ["result.json", "complete.json"])
        saved, complete = map(c.read_json, receipt_writes)
        self.assertEqual(complete["result_sha256"], c.canonical_digest(saved))
        self.store.require_cleanup_clear()

    def test_terminated_response_probe_replays_stored_success(self):
        args = {"operation_id": str(uuid.uuid4()), "archive": str(self.archive), "archive_sha256": c.digest(self.archive)}
        args["plan_token"] = self.request("release-plan", **args)["plan_token"]
        trail = operations.directory(self.host, args["operation_id"])
        def terminate(*unused, **kwargs):
            self.assertTrue((trail / "result.json").is_file() and (trail / "complete.json").is_file())
            self.store.require_cleanup_clear()
            raise SystemExit(143)
        with patch.object(diag, "_units", side_effect=terminate), self.assertRaises(SystemExit):
            self.request("activate", **args)
        receipt = c.read_json(trail / "result.json")
        with patch.object(diag, "deploy_response") as probe:
            self.assertEqual(self.request("activate", **args), receipt)
        probe.assert_not_called()

    def test_slow_manager_returns_fresh_retention_response(self):
        completed = []
        def slow(*args, **kwargs):
            time.sleep(2)
            completed.append(True)
        with patch.object(report, "CHECK_TIMEOUT", .05), patch.object(diag, "_units", side_effect=slow):
            result = self.activate()
        self.assertEqual(completed, [])
        trail = operations.directory(self.host, self.host.load_state(self.entry)["last_attempt"]["operation_id"])
        self.assert_fresh_retention_response(result, c.read_json(trail / "result.json"))

    def test_slow_private_read_interrupts_status_and_report_keeps_all_existing_rows(self):
        self.activate()
        completed = []
        def slow(*args):
            time.sleep(2)
            completed.append(True)
        with patch.object(admission.AdmissionStore, "boot_closure", side_effect=slow), patch.object(report, "CHECK_TIMEOUT", .05):
            status = self.request("status")
            self.assertEqual(status["boot_admission"], {"state": "unknown"})
            self.assertNotIn("problems", status)
            registry = self.host.read_registry()
            registry["instances"][OLD] = {**self.entry, "profile": {**self.profile, "instance_id": OLD}}
            with patch.object(self.host, "read_registry", return_value=registry), patch.object(report, "REPORT_BUDGET", .2), \
                    patch.object(report, "instance_report", side_effect=lambda h, e, *a, **kw: {"instance_id": e["profile"]["instance_id"], "environment": "test"}), \
                    patch.object(diag, "observe", wraps=diag.observe) as observer:
                document = report.collect_report(self.host)
        self.assertEqual(completed, [])
        self.assertEqual(observer.call_count, 1)
        rows = document["projects"][0]["instances"]
        self.assertEqual({r["instance_id"] for r in rows}, {self.id, OLD})
        self.assertIn({"state": "unknown"}, [r.get("boot_admission") for r in rows])
        self.assertIn({"code": "report_budget_exhausted"}, document["problems"])

    def test_partial_manager_response_and_deadline(self):
        self.activate()
        self.rows = [("failed", "signal", "100")]
        self.calls.clear()
        observed, codes = diag.observe(self.host, self.entry, time.monotonic() + 0.9)
        self.assertEqual(len(self.calls), 1)
        self.assertLessEqual(self.calls[0], 0.9)
        self.assertEqual(codes, ["boot_coordinator_failed"])
        self.assertEqual(observed["boot"]["result"], "signal")
        self.assertIsNone(observed["open"]["active_state"])
        with self.assertRaises(OperationTimeout):
            diag.observe(self.host, self.entry, time.monotonic() - 1)
        self.assertEqual(len(self.calls), 1)
