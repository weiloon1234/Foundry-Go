"""Runtime refusal records, read-only boot observations and committed deploy health."""
from contextlib import redirect_stderr, redirect_stdout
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


class FailureRecordTests(unittest.TestCase):
    def setUp(self):
        temp = self.enterContext(tempfile.TemporaryDirectory())
        self.host = Host(Paths(temp))
        self.entry = fixture()[2]
        self.entry["profile"]["instance_id"] = INSTANCE
        admission.protected_directory(self.host, diag.failure_path(self.host, self.entry, "boot").parent, 0o700)
        self.pin = c.record_document(helper())
        self.group = self.host.paths.p("/proc/self/cgroup")
        self.group.parent.mkdir(parents=True)
        boot = self.host.paths.p("/proc/sys/kernel/random/boot_id")
        boot.parent.mkdir(parents=True)
        boot.write_text(BOOT)
        self.enterContext(patch.object(self.host, "read_registry", return_value={"instances": {INSTANCE: self.entry}}))
        self.enterContext(patch.object(feature_runtime, "Host", return_value=self.host))
        self.enterContext(patch.object(feature_runtime, "os", wraps=os)).geteuid.return_value = 0

    def invoke(self, phase, error=None, *, unit=None):
        unit = unit or ("foundry-admission-" + ("open-" if phase == "open" else "") + INSTANCE + ".service")
        self.group.write_text("0::/system.slice/" + unit)
        output = io.StringIO()
        with patch.object(feature_runtime, "_run", side_effect=error, return_value=0), redirect_stderr(output):
            self.assertEqual(feature_runtime.run(phase, self.pin, {}), int(error is not None))
        self.assertNotIn("private-canary", output.getvalue())

    def test_typed_and_unexpected_failures_survive_success_and_reboot(self):
        for phase in ("boot", "open"):
            for error, code in ((c.DeployError("new_phase_code_" + phase, "token=private-canary"), "new_phase_code_" + phase),
                                (c.DeployError("private-canary", "private-canary"), "invalid_error_code"),
                                (RuntimeError("token=private-canary"), "feature_runtime_failed")):
                with self.subTest(phase=phase, code=code):
                    self.invoke(phase, error)
                    path = diag.failure_path(self.host, self.entry, phase)
                    record = c.read_json(path)
                    self.assertEqual(record, {"instance_id": INSTANCE, "error_code": code, "failed_at": record["failed_at"], "boot_id": BOOT})
                    self.assertTrue(c.valid_timestamp(record["failed_at"]))
                    self.assertNotIn("private-canary", path.read_text())
                    self.assertEqual(path.stat().st_mode & 0o777, 0o600)
                    with patch.object(diag, "record_failure") as writer:
                        self.invoke(phase)
                    writer.assert_not_called()
                    self.assertEqual(c.read_json(path), record)
            self.invoke(phase, c.DeployError(phase + "_last", "private-canary"))
        self.host.paths.p("/proc/sys/kernel/random/boot_id").write_text(OLD)
        for phase in ("open", "boot"):
            record = c.read_json(diag.failure_path(self.host, self.entry, phase))
            self.assertEqual((record["error_code"], record["boot_id"]), (phase + "_last", BOOT))

    def test_write_failure_preserves_each_phase_refusal(self):
        for phase in ("boot", "open"):
            with self.subTest(phase=phase), patch.object(diag, "atomic_json", side_effect=OSError("private-canary")) as write:
                self.invoke(phase, c.DeployError("admission_pending", "private-canary"))
                write.assert_called()
                self.assertFalse(diag.failure_path(self.host, self.entry, phase).exists())

    def test_same_name_new_uuid_cannot_read_prior_instance_history(self):
        self.invoke("boot", RuntimeError())
        path = diag.failure_path(self.host, self.entry, "boot")
        record = c.read_json(path)
        self.assertIsNone(diag._failure(record, OLD))
        self.assertEqual(diag._failure(record, INSTANCE)["error_code"], "feature_runtime_failed")

    def test_wrong_cgroup_and_unprotected_parent_cannot_publish(self):
        for phase in ("boot", "open"):
            self.invoke(phase, RuntimeError(), unit="unrelated.service")
            path = diag.failure_path(self.host, self.entry, phase)
            self.assertFalse(path.exists())
            path.parent.mkdir(parents=True, exist_ok=True)
            path.parent.chmod(0o777)
            self.invoke(phase, RuntimeError())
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
                (OSError("private-canary"), "healthy", None)]):
            with self.subTest(status=status):
                self.build_archive(version=f"2026111{4 + i}T000000Z-abcdef12")
                self.rows = rows
                result = self.activate()
                self.assertIs(result["ok"], True)
                self.assertEqual(result.get("boot_admission"), {"state": "unknown"} if isinstance(rows, Exception) else None)
                self.assertEqual(result["status"], status)
                self.assertEqual(result.get("problems", []), [{"code": code, "instance_id": self.id}] if code else [])
                state = self.host.load_state(self.entry)
                self.assertEqual((state["status"], state["last_attempt"]["outcome"]), (status, "succeeded"))
                self.assertEqual(self.store._selection()[0].admission.disposition.value, "committed")
                self.store.require_cleanup_clear()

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
        c.atomic_json(diag.failure_path(self.host, self.entry, "boot"), {**record, "instance_id": self.id}, mode=0o600)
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
        failure = diag.failure_path(self.host, self.entry, "open")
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

    def test_deploy_uses_only_manager_with_operation_time_left(self):
        self.calls.clear()
        with patch.object(diag.admission, "read_owned") as read, patch.dict(os.environ, {operations.DEADLINE_ENV: str(time.monotonic() + .3)}):
            self.assertEqual(operations.deploy_health(self.host, self.id), ("observed", []))
        read.assert_not_called()
        self.assertEqual(len(self.calls), 1)
        self.assertLessEqual(self.calls[0], .3)
        with patch.dict(os.environ, {operations.DEADLINE_ENV: str(time.monotonic() - 1)}):
            self.assertEqual(operations.deploy_health(self.host, self.id), ("unknown", []))
        self.assertEqual(len(self.calls), 1)
        completed = []
        def blocked(*args, **kwargs):
            time.sleep(2)
            completed.append(True)
        with patch.dict(os.environ, {operations.DEADLINE_ENV: str(time.monotonic() + .05)}), patch.object(self.host, "run", side_effect=blocked):
            self.assertEqual(operations.deploy_health(self.host, self.id), ("unknown", []))
        self.assertEqual(completed, [])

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
