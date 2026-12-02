"""Runtime refusal records, read-only boot observations and committed deploy health."""
from contextlib import nullcontext, redirect_stderr, redirect_stdout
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
from pathlib import Path
from unittest.mock import patch

from test_admission import helper
from test_contracts import fixture
from test_feature_wiring import FeatureWiringFixture, TOOLS, admission, c, feature_runtime
from test_host_capabilities import BOOT, INSTANCE, OLD
from host import Host, Paths
import boot_admission as diag
import report


class FailureRecordTests(unittest.TestCase):
    def setUp(self):
        temp = self.enterContext(tempfile.TemporaryDirectory())
        self.host = Host(Paths(temp))
        self.entry = fixture()[2]
        self.entry["profile"]["instance_id"] = INSTANCE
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
                    self.assertEqual(record, {"error_code": code, "failed_at": record["failed_at"], "boot_id": BOOT})
                    self.assertTrue(c.valid_timestamp(record["failed_at"]))
                    self.assertNotIn("private-canary", path.read_text())
                    self.assertEqual(path.stat().st_mode & 0o777, 0o644)
                    self.invoke(phase)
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

    def test_older_invocation_cannot_overwrite_newer_failure(self):
        for phase in ("boot", "open"):
            with self.subTest(phase=phase):
                self.pin["process"]["start_ticks"] = 120
                self.invoke(phase, c.DeployError("later", "private-canary"))
                self.pin["process"]["start_ticks"] = 119
                self.invoke(phase, c.DeployError("earlier", "private-canary"))
                self.assertEqual(c.read_json(diag.failure_path(self.host, self.entry, phase))["error_code"], "later")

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
                blocks = [f"Id={name}\nLoadState=loaded\nActiveState={state}\nResult={result}\nExecMainStartTimestampMonotonic={start}"
                          for name, (state, result, start) in zip(self.names, self.rows)]
                return subprocess.CompletedProcess(args, 0, "\n\n".join(blocks), "")
            if args[:3] == ["systemctl", "list-units", "--state=failed"]:
                return subprocess.CompletedProcess(args, 0, "\n".join([f"z{n}.service" for n in range(32)] + [self.names[0]]), "")
            return machine(args, **kwargs)

        self.enterContext(patch.object(self.host, "run", side_effect=systemctl))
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
                (OSError("private-canary"), "unknown", "boot_admission_unavailable")]):
            with self.subTest(status=status):
                self.build_archive(version=f"2026111{4 + i}T000000Z-abcdef12")
                self.rows = rows
                result = self.activate()
                self.assertIs(result["ok"], True)
                self.assertEqual(result["status"], status)
                self.assertEqual(result.get("problems", []), [{"code": code, "instance_id": self.id}] if code else [])
                state = self.host.load_state(self.entry)
                self.assertEqual((state["status"], state["last_attempt"]["outcome"]), (status, "succeeded"))
                self.assertEqual(self.store._selection()[0].admission.disposition.value, "committed")
                self.store.require_cleanup_clear()

    def test_standalone_report_and_status_attribute_failed_unit_beyond_host_cap(self):
        self.assertNotIn("boot_admission", self.request("status"))
        self.assertNotIn("boot_admission", self.request("report")["projects"][0]["instances"][0])
        self.activate()
        self.rows[0] = ("failed", "exit-code", "100")
        record = {"error_code": "boot_nginx_unavailable", "failed_at": c.now(),
                  "boot_id": admission.boot_id(self.host)}
        c.atomic_json(diag.failure_path(self.host, self.entry, "boot"), record)
        status = self.request("status")
        spec = importlib.util.spec_from_file_location("standalone_report", TOOLS / "server/report.py")
        command = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(command)
        output = io.StringIO()
        # Private runtime belongs to root on a host. Exercise an inaccessible record on
        # non-root test runners, and explicitly deny its read when the runner itself is root.
        self.store.runtime.chmod(0)
        denied = patch.object(admission.AdmissionStore, "boot_closure", side_effect=PermissionError) if os.geteuid() == 0 else nullcontext()
        try:
            with patch.object(command, "Host", return_value=self.host), patch.object(sys, "argv", ["foundry-host-report"]), denied, \
                    patch.object(report, "os", wraps=os) as report_os, redirect_stdout(output):
                report_os.geteuid.return_value = 1001
                self.assertEqual(command.main(), 0)
        finally:
            self.store.runtime.chmod(0o700)
        document = json.loads(output.getvalue())
        self.assertEqual(document["schema"], 2)
        observed = document["projects"][0]["instances"][0]["boot_admission"]
        self.assertEqual(observed, status["boot_admission"])
        self.assertEqual(observed["boot"], {"active_state": "failed", "result": "exit-code", "last_failure": record})
        self.assertEqual(observed["closure"]["state"], "current")
        self.assertEqual(len(document["host"]["failed_units"]), 32)
        self.assertNotIn(self.names[0], document["host"]["failed_units"])
        for problems in (status["problems"], document["problems"]):
            self.assertIn({"code": "boot_coordinator_failed", "instance_id": self.id}, problems)

    def test_freshness_and_current_problem_codes(self):
        self.activate()
        evidence = self.store.boot_closure()
        path = self.store.runtime / "boot.json"
        failure = diag.failure_path(self.host, self.entry, "open")
        c.atomic_json(failure, {"error_code": "past_failure", "failed_at": c.now(), "boot_id": OLD})
        def check(state, *codes):
            observed, findings = diag.observe(self.host, self.entry)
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
        check("invalid", "boot_admission_unavailable")
        self.store.record_boot_closure(evidence)
        failure.write_text('{"error_code":"private-canary"}')
        self.assertIsNone(check("current", "boot_admission_unavailable")["open"]["last_failure"])
        failure.unlink()
        self.assertIsNone(check("current")["open"]["last_failure"])
        with patch.object(admission.AdmissionStore, "_selection", side_effect=OSError("private-canary")):
            check("unknown", "boot_admission_unavailable")

    def test_status_retains_phase_evidence_when_inventory_is_unreadable(self):
        self.activate()
        self.rows[1] = ("failed", "exit-code", "100")
        from test_feature_wiring import lifecycle
        with patch.object(lifecycle, "load", side_effect=c.DeployError("invalid_contract", "private-canary")):
            result = self.request("status")
        self.assertEqual(result["boot_admission"]["open"]["active_state"], "failed")
        self.assertIn({"code": "boot_opener_failed", "instance_id": self.id}, result["problems"])
        self.assertIsNone(result["admission_use"])
        self.assertNotIn("private-canary", json.dumps(result))

    def test_locked_publication_invalidates_summary_before_changing_private_closure(self):
        self.activate()
        evidence = self.store.boot_closure()
        write = self.store._write
        def write_private(path, value):
            self.assertEqual(self.store.boot_closure(), evidence)
            self.assertEqual(diag._public_closure(self.store, self.entry)["state"], "unknown")
            write(path, value)
        with self.store._lock(), patch.object(self.store, "_write", side_effect=write_private):
            self.store._record_boot_closure_locked(replace(evidence, id=OLD))
        self.assertEqual(diag._public_closure(self.store, self.entry)["state"], "current")
        with self.store._lock():
            self.store.invalidate_boot_closure_locked()
            self.assertEqual(diag._public_closure(self.store, self.entry)["state"], "unknown")
            self.assertFalse((self.store.runtime / "boot.json").exists())

    def test_old_writer_and_retired_runtime_invalidate_public_closure(self):
        self.activate()
        evidence = self.store.boot_closure()
        # Earlier bundles replace only the private file; the cold fixture retires the whole tree.
        self.store._write(self.store.runtime / "boot.json", replace(evidence, id=OLD))
        self.assertEqual(diag._public_closure(self.store, self.entry)["state"], "unknown")
        diag.refresh_projection(self.host, self.entry)
        self.assertEqual(diag._public_closure(self.store, self.entry)["state"], "current")
        self.store.runtime.rename(self.store.runtime.with_suffix(".retired"))
        self.store.runtime.mkdir(mode=0o700)
        self.assertEqual(diag._public_closure(self.store, self.entry)["state"], "unknown")

    def test_projection_backfill_and_interrupted_publication(self):
        self.activate()
        evidence = self.store.boot_closure()
        with patch.object(diag, "publish_projection"):
            self.store.record_boot_closure(replace(evidence, id=OLD))
        with patch.object(admission.AdmissionStore, "boot_closure", side_effect=PermissionError):
            self.assertEqual(diag.closure(self.store, self.entry)["state"], "unknown")
        diag.refresh_projection(self.host, self.entry)
        with patch.object(admission.AdmissionStore, "boot_closure", side_effect=PermissionError):
            self.assertEqual(diag.closure(self.store, self.entry)["state"], "current")
        (self.store.runtime / "boot.json").unlink()
        diag.refresh_projection(self.host, self.entry)
        with patch.object(admission.AdmissionStore, "boot_closure", side_effect=PermissionError):
            self.assertEqual(diag.closure(self.store, self.entry)["state"], "missing")

    def test_partial_manager_response_and_deadline(self):
        self.activate()
        self.rows = [("failed", "signal", "100")]
        self.calls.clear()
        observed, codes = diag.observe(self.host, self.entry, time.monotonic() + 0.9)
        self.assertEqual(len(self.calls), 1)
        self.assertLessEqual(self.calls[0], 0.9)
        self.assertEqual(codes, ["boot_admission_unavailable", "boot_coordinator_failed"])
        self.assertEqual(observed["boot"]["result"], "signal")
        self.assertIsNone(observed["open"]["active_state"])
        observed, codes = diag.observe(self.host, self.entry, time.monotonic() - 1)
        self.assertEqual(len(self.calls), 1)
        self.assertEqual(codes, ["boot_admission_unavailable"])
        self.assertEqual(observed["closure"]["state"], "unknown")
