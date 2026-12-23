"""Unit tests for the permanent fresh-host PostgreSQL package-upgrade acceptance phase."""
from contextlib import ExitStack, redirect_stdout
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from host import Paths
import postgres
import acceptance_package_upgrade as phase


class FakeHostState:
    def __init__(self, root, *, major=16, umbrella_masked=False, emit_stop_journal=True):
        self.root = Path(root)
        self.paths = Paths(self.root)
        self.major = major
        self.pg_unit = f"postgresql@{major}-foundry.service"
        self.umbrella = "postgresql.service"
        self.pg_config = f"/etc/postgresql/{major}/foundry"
        cfg = self.paths.p(self.pg_config)
        cfg.mkdir(parents=True)
        (cfg / "start.conf").write_text("manual\n")
        for target, (raw_bytes, mode) in postgres.dpkg_hook_files(self.pg_unit).items():
            path = self.paths.p(target)
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(raw_bytes)
            path.chmod(mode)
        self.run_foundry = self.paths.p("/run/foundry")
        self.run_foundry.mkdir(parents=True, mode=0o755)
        self.run_foundry.chmod(0o755)
        self.marker_dir = self.paths.p(postgres.DPKG_HOOK_STATE_DIR)
        self.work_dir = self.paths.p("/var/lib/foundry-acceptance-f4a")
        self.work_dir.mkdir(parents=True, mode=0o700)
        self.etc_systemd = self.paths.p("/etc/systemd/system")
        self.etc_systemd.mkdir(parents=True, exist_ok=True)
        self.umbrella_masked = umbrella_masked
        self.emit_stop_journal = emit_stop_journal
        if umbrella_masked:
            (self.etc_systemd / self.umbrella).symlink_to("/dev/null")
        self.pg_active = True
        self.pg_pid = 1001
        self.pg_inv = 1
        self.pg_mono = 100000
        self.journal = []
        self.calls = []

    def _hook_active(self):
        return self.paths.p(postgres.DPKG_HOOK_APT_CONF).is_file()

    def exec(self, argv, *, env=None, input=None, timeout=300):
        self.calls.append((list(argv), dict(env or {})))
        cmd = argv[0]
        if cmd == "apt-config":
            out = (
                f'DPkg::Pre-Invoke:: "{postgres.DPKG_HOOK_PATH} pre || true";\n'
                f'DPkg::Post-Invoke:: "{postgres.DPKG_HOOK_PATH} post || true";\n'
            ) if self._hook_active() else ""
            return subprocess.CompletedProcess(argv, 0, out, "")
        if cmd == "dpkg-query":
            pkg = argv[-1]
            if pkg == "libpq5":
                return subprocess.CompletedProcess(argv, 0, "install ok installed\n", "")
            return subprocess.CompletedProcess(argv, 1, "", "")
        if cmd == "journalctl":
            if "--show-cursor" in argv:
                return subprocess.CompletedProcess(argv, 0, f"-- cursor: {len(self.journal)}\n", "")
            cursor = 0
            for arg in argv:
                if arg.startswith("--after-cursor="):
                    cursor = int(arg.split("=", 1)[1])
            return subprocess.CompletedProcess(argv, 0, "\n".join(self.journal[cursor:]) + "\n", "")
        if cmd == phase.LAUNCHER:
            action = argv[1]
            if action == "report":
                doc = {
                    "shared_services": {"postgresql": {"active": "active" if self.pg_active else "inactive", "substate": "running" if self.pg_active else "dead"}},
                    "problems": [] if self.pg_active else [{
                        "code": "shared_service_inactive",
                        "detail": f"postgresql ({self.pg_unit}) is inactive (dead).",
                    }],
                }
                return subprocess.CompletedProcess(argv, 0, json.dumps(doc), "")
            if action == "status":
                doc = {"state": {"status": "healthy"}}
                if not self.pg_active:
                    doc["problems"] = [{
                        "code": "shared_service_inactive",
                        "detail": f"postgresql ({self.pg_unit}) is inactive (dead).",
                    }]
                return subprocess.CompletedProcess(argv, 0, json.dumps(doc), "")
        if cmd == "systemctl":
            sub = argv[1]
            if sub == "show":
                unit = argv[2]
                if unit == self.pg_unit:
                    return subprocess.CompletedProcess(argv, 0, "\n".join([
                        "LoadState=loaded",
                        f"ActiveState={'active' if self.pg_active else 'inactive'}",
                        f"SubState={'running' if self.pg_active else 'dead'}",
                        f"MainPID={self.pg_pid if self.pg_active else 0}",
                        f"InvocationID=inv-{self.pg_inv}",
                        f"ExecMainStartTimestampMonotonic={self.pg_mono}",
                    ]) + "\n", "")
                if unit == self.umbrella:
                    return subprocess.CompletedProcess(argv, 0, f"LoadState={'masked' if self.umbrella_masked else 'loaded'}\n", "")
            if sub == "is-active":
                if argv[2] == self.pg_unit:
                    return subprocess.CompletedProcess(argv, 0 if self.pg_active else 3, "active\n" if self.pg_active else "inactive\n", "")
                return subprocess.CompletedProcess(argv, 3, "inactive\n", "")
            if sub == "is-enabled":
                if argv[2] == self.umbrella and self.umbrella_masked:
                    return subprocess.CompletedProcess(argv, 1, "masked\n", "")
                return subprocess.CompletedProcess(argv, 0, "enabled\n", "")
            if sub == "stop" and argv[2] == self.pg_unit:
                self.pg_active = False
                self.journal.append(f"host systemd[1]: Stopped {self.pg_unit} - Foundry PostgreSQL cluster.")
                return subprocess.CompletedProcess(argv, 0, "", "")
            if sub == "start" and argv[2] == self.pg_unit:
                self.pg_active = True
                self.pg_pid += 1
                self.pg_inv += 1
                self.pg_mono += 1000
                self.journal.append(f"host systemd[1]: Started {self.pg_unit} - Foundry PostgreSQL cluster.")
                return subprocess.CompletedProcess(argv, 0, "", "")
            if sub == "mask" and argv[2] == self.umbrella:
                self.umbrella_masked = True
                link = self.etc_systemd / self.umbrella
                if not link.is_symlink():
                    link.symlink_to("/dev/null")
                return subprocess.CompletedProcess(argv, 0, "", "")
            if sub == "unmask" and argv[2] == self.umbrella:
                self.umbrella_masked = False
                link = self.etc_systemd / self.umbrella
                if link.is_symlink():
                    link.unlink()
                return subprocess.CompletedProcess(argv, 0, "", "")
            if sub == "daemon-reload":
                return subprocess.CompletedProcess(argv, 0, "", "")
        if cmd == "apt-get":
            if f"postgresql-{self.major}" in argv:
                if self.pg_active:
                    if self.emit_stop_journal:
                        self.journal.append(f"host systemd[1]: Stopped {self.pg_unit} - Foundry PostgreSQL cluster.")
                    if self._hook_active():
                        self.marker_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
                        self.marker_dir.chmod(0o700)
                        self.pg_pid += 1
                        self.pg_inv += 1
                        self.pg_mono += 1000
                        self.journal.append(f"host systemd[1]: Started {self.pg_unit} - Foundry PostgreSQL cluster.")
                    else:
                        self.pg_active = False
                return subprocess.CompletedProcess(argv, 0, "Setting up postgresql\n", "")
            if "libpq5" in argv:
                return subprocess.CompletedProcess(argv, 0, "Setting up libpq5\n", "")
        raise AssertionError(f"Unexpected command: {argv}")


class AcceptancePackageUpgradeTests(unittest.TestCase):
    def _run(self, fake, *, recovery_timeout=5, journal_timeout=1):
        host = Mock()
        host.paths = fake.paths
        entry = {"name": "abc-acceptance", "allocations": {"http_port": 18080}}
        host.read_registry.return_value = {
            "shared": {
                "postgresql": {
                    "major": fake.major,
                    "unit": fake.pg_unit,
                    "config_path": fake.pg_config,
                    "cluster_owner": "foundry-postgres",
                },
            },
            "instances": {"abc-acceptance": entry},
        }
        buf = io.StringIO()
        with ExitStack() as stack:
            stack.enter_context(patch.object(phase, "_exec", side_effect=fake.exec))
            stack.enter_context(patch.object(phase, "WAIT_AFTER_UNRELATED_SECONDS", 0))
            stack.enter_context(patch.object(phase, "WITHOUT_HOOK_STAY_STOPPED_SECONDS", 0))
            stack.enter_context(patch.object(phase, "RECOVERY_TIMEOUT", recovery_timeout))
            stack.enter_context(patch.object(phase, "JOURNAL_WAIT_TIMEOUT", journal_timeout))
            stack.enter_context(patch.object(phase, "WORK", fake.work_dir))
            stack.enter_context(patch.object(phase, "SYSTEMD_ETC_DIR", fake.etc_systemd))
            stack.enter_context(patch.object(phase, "RUN_FOUNDRY_DIR", fake.run_foundry))
            stack.enter_context(patch.object(phase, "MARKER_DIR", fake.marker_dir))
            stack.enter_context(patch.object(phase, "MARKER_PATH", fake.marker_dir / "postgresql-was-active"))
            stack.enter_context(patch.object(phase, "request", return_value={"project": {}, "profile": {}}))
            stack.enter_context(patch.object(phase, "unready_instances",
                                             side_effect=lambda h, timeout: [] if fake.pg_active else ["instance"]))
            with redirect_stdout(buf):
                phase.verify(host, {}, {})
        return buf.getvalue()

    def test_verify_passes_contrast_and_all_assertions_and_restores_unmasked_umbrella(self):
        with tempfile.TemporaryDirectory() as tmp:
            fake = FakeHostState(tmp, umbrella_masked=False)
            out = self._run(fake)
            self.assertIn("PASS PostgreSQL package upgrade hook", out)
            self.assertFalse(fake.umbrella_masked)
            self.assertTrue(fake.pg_active)
            self.assertTrue(fake.paths.p(postgres.DPKG_HOOK_APT_CONF).is_file())
            self.assertEqual(fake.marker_dir.stat().st_mode & 0o777, 0o700)
            self.assertEqual(fake.run_foundry.stat().st_mode & 0o777, 0o755)
            # 4 apt-get transactions: contrast control (without hook), reinstall with hook, unrelated libpq5, masked umbrella.
            apt_calls = [(argv, env) for argv, env in fake.calls if argv[0] == "apt-get"]
            self.assertEqual(len(apt_calls), 4)
            for _, env in apt_calls:
                self.assertNotIn("NEEDRESTART_SUSPEND", env)
                self.assertEqual(env.get("DEBIAN_FRONTEND"), "noninteractive")

    def test_verify_fails_when_reinstall_never_stopped_unit_and_restores_held_fragment(self):
        with tempfile.TemporaryDirectory() as tmp:
            fake = FakeHostState(tmp, umbrella_masked=False, emit_stop_journal=False)
            with self.assertRaisesRegex(AssertionError, "not stopped"):
                self._run(fake, journal_timeout=0.3)
            # Held-aside apt fragment must be restored in finally even on contrast failure.
            self.assertTrue(fake.paths.p(postgres.DPKG_HOOK_APT_CONF).is_file())
            self.assertTrue(fake.pg_active)

    def test_verify_preserves_preexisting_umbrella_mask_and_restores_on_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            fake = FakeHostState(tmp, umbrella_masked=True)
            self._run(fake)
            self.assertTrue(fake.umbrella_masked)
            self.assertFalse(any(argv[:2] == ["systemctl", "unmask"] for argv, _ in fake.calls))

        with tempfile.TemporaryDirectory() as tmp:
            fake = FakeHostState(tmp, umbrella_masked=False)
            original = fake.exec
            def fail_masked_reinstall(argv, **kwargs):
                if argv[0] == "apt-get" and f"postgresql-{fake.major}" in argv and fake.umbrella_masked:
                    return subprocess.CompletedProcess(argv, 1, "", "apt failed")
                return original(argv, **kwargs)
            fake.exec = fail_masked_reinstall
            with self.assertRaises(AssertionError):
                self._run(fake)
            self.assertFalse(fake.umbrella_masked)
            self.assertTrue(fake.pg_active)


if __name__ == "__main__":
    unittest.main()
