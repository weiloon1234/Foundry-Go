"""Unit tests for acceptance_package_upgrade measurement logic and cleanup."""
from contextlib import ExitStack, redirect_stdout
import io
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, patch

import acceptance_package_upgrade as measure_mod


class FakeSystemState:
    """Stateful fake systemd/dpkg environment exercising real measure() logic."""

    def __init__(self, root, *, major=16, umbrella_masked=False, reinstall_stops=True, auto_recovers=True,
                 masked_auto_recovers=False, umbrella_restart_restarts=True, unrelated_starts_stopped=False,
                 redis_stops=False):
        self.root = Path(root)
        self.major = major
        self.pg_unit = f"postgresql@{major}-foundry.service"
        self.redis_unit = "redis-server@foundry.service"
        self.umbrella = "postgresql.service"
        self.template = "postgresql@.service"
        self.main_unit = f"postgresql@{major}-main.service"
        self.pg_config = self.root / f"etc/postgresql/{major}/foundry"
        self.pg_config.mkdir(parents=True)
        self.start_conf = self.pg_config / "start.conf"
        self.start_conf.write_bytes(b"manual\n")
        self.start_conf.chmod(0o644)
        self.socket_dir = self.root / "run/foundry/postgresql"
        self.socket_dir.mkdir(parents=True)
        self.pid_file = self.socket_dir / "postmaster.pid"
        self.etc_systemd = self.root / "etc/systemd/system"
        self.etc_systemd.mkdir(parents=True)
        self.gen_wants = self.root / "run/systemd/generator/postgresql.service.wants"
        self.gen_wants.mkdir(parents=True)
        self.os_release = self.root / "etc/os-release"
        self.os_release.parent.mkdir(parents=True, exist_ok=True)
        self.os_release.write_text('ID=ubuntu\nVERSION_ID="24.04"\n')
        self.maint_functions = self.root / "usr/share/postgresql-common/maintscripts-functions"
        self.maint_functions.parent.mkdir(parents=True)
        self.maint_functions.write_text(
            "#!/bin/sh\n"
            "stop_version() {\n"
            "    pg_ctlcluster $1 foundry stop\n"
            "}\n"
            "start_version() {\n"
            "    systemctl start postgresql.service\n"
            "}\n"
        )
        self.dpkg_info = self.root / "var/lib/dpkg/info"
        self.dpkg_info.mkdir(parents=True)
        (self.dpkg_info / f"postgresql-{major}.prerm").write_text("#!/bin/sh\nstop_version 16\n")
        (self.dpkg_info / f"postgresql-{major}.postinst").write_text("#!/bin/sh\nstart_version 16\n")
        (self.dpkg_info / "redis-server.prerm").write_text("#!/bin/sh\n# redis prerm\n")
        (self.dpkg_info / "redis-server.postinst").write_text("#!/bin/sh\n# redis postinst\n")

        self.reinstall_stops = reinstall_stops
        self.auto_recovers = auto_recovers
        self.masked_auto_recovers = masked_auto_recovers
        self.umbrella_restart_restarts = umbrella_restart_restarts
        self.unrelated_starts_stopped = unrelated_starts_stopped
        self.redis_stops = redis_stops

        self.pg_active = True
        self.pg_pid = 1001
        self.pg_inv = 1
        self.pg_mono = 100000
        self.pid_file.write_text(f"{self.pg_pid}\n/var/lib/foundry/postgresql/16/foundry\n")

        self.redis_active = True
        self.redis_pid = 2001
        self.redis_inv = 1
        self.redis_mono = 200000

        self.umbrella_masked = umbrella_masked
        if umbrella_masked:
            (self.etc_systemd / self.umbrella).symlink_to("/dev/null")
        self.calls = []
        self.journal = {self.pg_unit: [], self.redis_unit: []}

    def _start_conf_val(self):
        return measure_mod._start_conf_effective(self.start_conf.read_text())

    def _bump_pg(self, active=True):
        self.pg_active = active
        if active:
            self.pg_pid += 1
            self.pg_inv += 1
            self.pg_mono += 5000
            self.pid_file.write_text(f"{self.pg_pid}\n/var/lib/foundry/postgresql/16/foundry\n")
            self.journal[self.pg_unit].append("2026-12-08T00:00:02+0000 host systemd[1]: Started Foundry PostgreSQL cluster.")
        else:
            self.journal[self.pg_unit].append("2026-12-08T00:00:01+0000 host systemd[1]: Stopped Foundry PostgreSQL cluster.")

    def _sync_wants(self):
        link = self.gen_wants / self.pg_unit
        if self._start_conf_val() == "auto" and not self.umbrella_masked:
            if not link.is_symlink():
                link.symlink_to(f"/etc/systemd/system/{self.pg_unit}")
        elif link.is_symlink():
            link.unlink()

    def exec(self, argv, *, env=None, timeout=300):
        self.calls.append((list(argv), dict(env or {})))
        cmd = argv[0]
        if cmd == "dpkg-query":
            pkg = argv[-1]
            versions = {
                f"postgresql-{self.major}": "16+257build1.1",
                "postgresql-common": "257build1.1",
                f"postgresql-client-{self.major}": "16.4-0ubuntu0.24.04.1",
                "redis-server": "5:7.0.15-1ubuntu0.24.04.1",
                "redis-tools": "5:7.0.15-1ubuntu0.24.04.1",
                "libpq5": "16.4-0ubuntu0.24.04.1",
            }
            if pkg in versions:
                return subprocess.CompletedProcess(argv, 0, f"install ok installed\t{versions[pkg]}\n", "")
            return subprocess.CompletedProcess(argv, 1, "", f"dpkg-query: no packages found matching {pkg}\n")

        if cmd == "systemctl":
            sub = argv[1]
            if sub == "show":
                unit = argv[2]
                return subprocess.CompletedProcess(argv, 0, self._show(unit), "")
            if sub == "is-active":
                unit = argv[2]
                if unit == self.pg_unit:
                    return subprocess.CompletedProcess(argv, 0 if self.pg_active else 3, "active\n" if self.pg_active else "inactive\n", "")
                if unit == self.redis_unit:
                    return subprocess.CompletedProcess(argv, 0 if self.redis_active else 3, "active\n" if self.redis_active else "inactive\n", "")
                if unit == self.umbrella:
                    st = "inactive" if self.umbrella_masked else "active"
                    return subprocess.CompletedProcess(argv, 0 if st == "active" else 3, st + "\n", "")
                return subprocess.CompletedProcess(argv, 3, "inactive\n", "")
            if sub == "is-enabled":
                unit = argv[2]
                if unit == self.umbrella and self.umbrella_masked:
                    return subprocess.CompletedProcess(argv, 1, "masked\n", "")
                if unit == self.pg_unit:
                    return subprocess.CompletedProcess(argv, 0, "enabled\n", "")
                if unit == self.umbrella:
                    return subprocess.CompletedProcess(argv, 0, "enabled\n", "")
                if unit == self.template:
                    return subprocess.CompletedProcess(argv, 0, "disabled\n", "")
                return subprocess.CompletedProcess(argv, 1, "static\n", "")
            if sub == "daemon-reload":
                self._sync_wants()
                return subprocess.CompletedProcess(argv, 0, "", "")
            if sub == "start":
                unit = argv[2]
                if unit == self.pg_unit:
                    self._bump_pg(True)
                elif unit == self.redis_unit:
                    self.redis_active = True
                return subprocess.CompletedProcess(argv, 0, "", "")
            if sub == "stop":
                unit = argv[2]
                if unit == self.pg_unit:
                    self._bump_pg(False)
                return subprocess.CompletedProcess(argv, 0, "", "")
            if sub == "restart" and argv[2] == self.umbrella:
                if self.umbrella_masked:
                    return subprocess.CompletedProcess(argv, 1, "", "Failed to restart postgresql.service: Unit postgresql.service is masked.\n")
                if self.umbrella_restart_restarts and self._start_conf_val() == "auto":
                    self._bump_pg(False)
                    self._bump_pg(True)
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
            if sub == "list-units":
                state = "active" if self.pg_active else "inactive"
                out = f"{self.pg_unit} loaded {state} running Foundry PostgreSQL cluster\n"
                return subprocess.CompletedProcess(argv, 0, out, "")

        if cmd == "journalctl":
            unit = argv[2]
            if "--show-cursor" in argv:
                return subprocess.CompletedProcess(argv, 0, f"-- cursor: c{len(self.journal.get(unit, []))}\n", "")
            return subprocess.CompletedProcess(argv, 0, "\n".join(self.journal.get(unit, [])) + "\n", "")

        if cmd == "apt-get":
            pkgs = argv[4:]
            if f"postgresql-{self.major}" in pkgs:
                should_stop = self.reinstall_stops or ("postgresql-common" in pkgs)
                if should_stop:
                    self._bump_pg(False)
                    if self._start_conf_val() == "auto":
                        recover = self.masked_auto_recovers if self.umbrella_masked else self.auto_recovers
                        if recover:
                            self._bump_pg(True)
                return subprocess.CompletedProcess(argv, 0, "Setting up postgresql\n", "")
            if "libpq5" in pkgs:
                if self.unrelated_starts_stopped and not self.pg_active:
                    self._bump_pg(True)
                return subprocess.CompletedProcess(argv, 0, "Setting up libpq5\n", "")
            if "redis-server" in pkgs:
                if self.redis_stops:
                    self.redis_active = False
                    self.journal[self.redis_unit].append("2026-12-08T00:00:05+0000 host systemd[1]: Stopped Foundry shared Redis.")
                return subprocess.CompletedProcess(argv, 0, "Setting up redis-server\n", "")

        if cmd == "dpkg-reconfigure":
            self._bump_pg(False)
            return subprocess.CompletedProcess(argv, 0, "", "")

        if cmd == "ps":
            if "-p" in argv:
                return subprocess.CompletedProcess(argv, 0, "foundry-postgres\n", "")
            if self.pg_active:
                out = (
                    f"{self.pg_pid} 1 foundry-postgres /usr/lib/postgresql/{self.major}/bin/postgres -D /var/lib/foundry/postgresql/{self.major}/foundry\n"
                    f"{self.pg_pid + 10} {self.pg_pid} foundry-postgres /usr/lib/postgresql/{self.major}/bin/postgres: checkpointer\n"
                )
            else:
                out = ""
            return subprocess.CompletedProcess(argv, 0, out, "")

        if cmd == "pg_lsclusters":
            status = "online" if self.pg_active else "down"
            return subprocess.CompletedProcess(argv, 0, f"{self.major} foundry 55432 {status} foundry-postgres /var/lib/foundry/postgresql/{self.major}/foundry /var/log/pg.log\n", "")

        raise AssertionError(f"Unexpected command in fake system: {argv}")

    def _show(self, unit):
        if unit == self.pg_unit:
            active = "active" if self.pg_active else "inactive"
            sub = "running" if self.pg_active else "dead"
            pid = str(self.pg_pid) if self.pg_active else "0"
            wanted_by = "multi-user.target postgresql.service" if self._start_conf_val() == "auto" else "multi-user.target"
            part_of = "postgresql.service" if self._start_conf_val() == "auto" else ""
            return "\n".join([
                "LoadState=loaded",
                f"ActiveState={active}",
                f"SubState={sub}",
                "UnitFileState=enabled",
                f"MainPID={pid}",
                f"InvocationID=inv-pg-{self.pg_inv}",
                f"ExecMainStartTimestampMonotonic={self.pg_mono}",
                f"FragmentPath=/etc/systemd/system/{self.pg_unit}",
                f"ExecStart={{ path=/usr/bin/pg_ctlcluster ; argv[]=/usr/bin/pg_ctlcluster --skip-systemctl-redirect {self.major} foundry start }}",
                "RuntimeDirectory=foundry/postgresql",
                "PIDFile=/run/foundry/postgresql/postmaster.pid",
                "Wants=",
                f"WantedBy={wanted_by}",
                f"PartOf={part_of}",
                "After=network.target",
            ]) + "\n"
        if unit == self.umbrella:
            load = "masked" if self.umbrella_masked else "loaded"
            active = "inactive" if self.umbrella_masked else "active"
            wants = self.pg_unit if (self._start_conf_val() == "auto" and not self.umbrella_masked) else ""
            return "\n".join([
                f"LoadState={load}",
                f"ActiveState={active}",
                "SubState=exited",
                f"UnitFileState={'masked' if self.umbrella_masked else 'enabled'}",
                "MainPID=0",
                "InvocationID=inv-umbrella-1",
                "ExecMainStartTimestampMonotonic=50000",
                "FragmentPath=/usr/lib/systemd/system/postgresql.service",
                "ExecStart=/bin/true",
                "RuntimeDirectory=",
                "PIDFile=",
                f"Wants={wants}",
                "WantedBy=multi-user.target",
                "PartOf=",
                "After=network.target",
            ]) + "\n"
        if unit == self.redis_unit:
            active = "active" if self.redis_active else "inactive"
            return "\n".join([
                "LoadState=loaded",
                f"ActiveState={active}",
                "SubState=running",
                "UnitFileState=enabled",
                f"MainPID={self.redis_pid if self.redis_active else 0}",
                f"InvocationID=inv-redis-{self.redis_inv}",
                f"ExecMainStartTimestampMonotonic={self.redis_mono}",
                f"FragmentPath=/etc/systemd/system/{self.redis_unit}",
                "ExecStart=/usr/bin/redis-server /etc/foundry/redis/redis.conf",
                "RuntimeDirectory=",
                "PIDFile=",
            ]) + "\n"
        return "\n".join([
            "LoadState=not-found",
            "ActiveState=inactive",
            "SubState=dead",
            "UnitFileState=",
            "MainPID=0",
            "InvocationID=",
            "ExecMainStartTimestampMonotonic=0",
            "FragmentPath=",
            "ExecStart=",
            "RuntimeDirectory=",
            "PIDFile=",
        ]) + "\n"


class AcceptancePackageUpgradeTests(unittest.TestCase):
    def test_main_is_noop_without_env_flag(self):
        with patch.dict(os.environ, {}, clear=True), \
                patch.object(measure_mod, "guard") as guard, \
                patch.object(measure_mod, "fixture") as fixture:
            measure_mod.main()
        guard.assert_not_called()
        fixture.assert_not_called()

    def test_extract_maintscripts_enforces_120_line_cap_and_extracts_functions(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            fn = root / "maintscripts-functions"
            fn.write_text(
                "other() {\n  echo skip\n}\n"
                "stop_version() {\n" + "".join(f"  echo stop {i}\n" for i in range(60)) + "}\n"
                "start_version() {\n" + "".join(f"  echo start {i}\n" for i in range(60)) + "}\n"
            )
            info = root / "info"
            info.mkdir()
            (info / "postgresql-16.prerm").write_text("#!/bin/sh\n" + "".join(f"echo prerm {i}\n" for i in range(50)))
            (info / "postgresql-16.postinst").write_text("#!/bin/sh\n" + "".join(f"echo postinst {i}\n" for i in range(50)))
            lines, present = measure_mod.extract_maintscripts(16, cap=120, functions_path=fn, dpkg_info_dir=info)
            self.assertLessEqual(len(lines), 120)
            self.assertEqual(len(present), 4)
            text = "\n".join(lines)
            self.assertIn("stop_version()", text)
            self.assertIn("start_version()", text)
            self.assertNotIn("echo skip", text)
            self.assertIn("postgresql-16.prerm", text)
            self.assertIn("postgresql-16.postinst", text)

    def test_write_start_conf_preserves_mode_atomically(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "start.conf"
            path.write_bytes(b"manual\n")
            path.chmod(0o640)
            st = path.stat()
            measure_mod.write_start_conf(path, b"auto\n", st.st_uid, st.st_gid, 0o640)
            self.assertEqual(path.read_bytes(), b"auto\n")
            self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o640)
            self.assertFalse(path.with_name("start.conf.measure-tmp").exists())

    def _run_measure(self, fake):
        host = Mock()
        entry = {"name": "abc-acceptance", "allocations": {"http_port": 18080}}
        host.read_registry.return_value = {
            "shared": {
                "postgresql": {
                    "major": fake.major,
                    "unit": fake.pg_unit,
                    "config_path": str(fake.pg_config),
                    "socket_directory": str(fake.socket_dir),
                    "cluster_owner": "foundry-postgres",
                },
                "redis": {"unit": fake.redis_unit},
            },
            "instances": {"abc-acceptance": entry},
        }
        buf = io.StringIO()
        with ExitStack() as stack:
            stack.enter_context(patch.object(measure_mod, "_exec", side_effect=fake.exec))
            stack.enter_context(patch.object(measure_mod, "WAIT_AFTER_APT_SECONDS", 0))
            stack.enter_context(patch.object(measure_mod, "WAIT_AFTER_UNRELATED_SECONDS", 0))
            stack.enter_context(patch.object(measure_mod, "WAIT_SETTLE_SECONDS", 0))
            stack.enter_context(patch.object(measure_mod, "MAINT_FUNCTIONS_PATH", fake.maint_functions))
            stack.enter_context(patch.object(measure_mod, "DPKG_INFO_DIR", fake.dpkg_info))
            stack.enter_context(patch.object(measure_mod, "SYSTEMD_ETC_DIR", fake.etc_systemd))
            stack.enter_context(patch.object(measure_mod, "SYSTEMD_WANTS_DIRS", (fake.gen_wants,)))
            stack.enter_context(patch.object(measure_mod, "OS_RELEASE", fake.os_release))
            stack.enter_context(patch.object(measure_mod, "POLICY_RC_D", fake.root / "usr/sbin/policy-rc.d"))
            stack.enter_context(patch.object(measure_mod.release, "ready", side_effect=lambda h, e, timeout=90: fake.pg_active and fake.redis_active))
            with redirect_stdout(buf):
                measure_mod.measure(host, entry)
        return buf.getvalue()

    def test_full_measurement_flow_with_inconclusive_fallback_and_restored_baseline(self):
        with tempfile.TemporaryDirectory() as tmp:
            fake = FakeSystemState(
                tmp,
                umbrella_masked=False,
                reinstall_stops=False,
                auto_recovers=True,
                masked_auto_recovers=False,
                umbrella_restart_restarts=True,
                unrelated_starts_stopped=False,
                redis_stops=False,
            )
            output = self._run_measure(fake)
            measure_lines = [line for line in output.splitlines() if line.startswith("MEASURE ")]
            joined = "\n".join(measure_lines)
            self.assertIn("MEASURE M0 baseline:", joined)
            self.assertIn("MEASURE M1 manual: outcome=INCONCLUSIVE path=reinstall stopped=no", joined)
            self.assertIn("MEASURE M1 manual: stopped=yes active_after_60s=no ready=no path=reinstall-common-and-server", joined)
            self.assertIn("MEASURE M1 recovery: started=yes active=yes ready=yes", joined)
            self.assertIn("MEASURE M2 systemd-view:", joined)
            self.assertIn("MEASURE M2 auto: path=reinstall-common-and-server stopped=yes active_after_60s=yes same_unit=yes invocation_changed=yes ready=yes extra_postmaster=no distro_instance_active=no owner=foundry-postgres pid_file_matches=yes", joined)
            self.assertIn("MEASURE M3a umbrella-restart: umbrella_rc=0 restarted=yes active=yes", joined)
            self.assertIn("MEASURE M3b deliberate-stop-reinstall: pkg=libpq5 rc=0 started_stopped_cluster=no active_after=no", joined)
            self.assertIn("MEASURE M3c masked-umbrella: path=reinstall-common-and-server baseline_masked=no stopped=yes active_after_60s=no", joined)
            self.assertIn("MEASURE M3 cleanup: start_conf=manual umbrella_masked=no pg_active=yes ready=yes", joined)
            self.assertIn("MEASURE M4 redis: stopped=no active_after_60s=yes", joined)
            # Baseline start.conf and unmasked umbrella must be restored.
            self.assertEqual(fake.start_conf.read_bytes(), b"manual\n")
            self.assertFalse(fake.umbrella_masked)
            # Ensure NEEDRESTART_SUSPEND was never injected into apt-get calls.
            apt_calls = [(argv, env) for argv, env in fake.calls if argv[0] == "apt-get"]
            self.assertTrue(apt_calls)
            for _, env in apt_calls:
                self.assertNotIn("NEEDRESTART_SUSPEND", env)
                self.assertEqual(env.get("DEBIAN_FRONTEND"), "noninteractive")

    def test_preserves_preexisting_baseline_umbrella_mask(self):
        with tempfile.TemporaryDirectory() as tmp:
            fake = FakeSystemState(tmp, umbrella_masked=True, reinstall_stops=True, masked_auto_recovers=False)
            output = self._run_measure(fake)
            self.assertIn("umbrella_masked=yes", output)
            self.assertIn("MEASURE M3c masked-umbrella: path=reinstall baseline_masked=yes", output)
            self.assertIn("MEASURE M3 cleanup: start_conf=manual umbrella_masked=yes pg_active=yes ready=yes", output)
            # Must NOT unmask a preexisting baseline mask.
            self.assertTrue(fake.umbrella_masked)
            self.assertFalse(any(argv[:2] == ["systemctl", "unmask"] for argv, _ in fake.calls))

    def test_cleanup_restores_start_conf_and_mask_on_mid_m3_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            fake = FakeSystemState(tmp, umbrella_masked=False, reinstall_stops=True)
            original_exec = fake.exec

            def fail_in_m3c(argv, *, env=None, timeout=300):
                if argv[0] == "apt-get" and f"postgresql-{fake.major}" in argv and fake.umbrella_masked:
                    raise RuntimeError("simulated apt failure during M3(c)")
                return original_exec(argv, env=env, timeout=timeout)

            fake.exec = fail_in_m3c
            with self.assertRaisesRegex(RuntimeError, "simulated apt failure"):
                self._run_measure(fake)
            self.assertEqual(fake.start_conf.read_bytes(), b"manual\n")
            self.assertFalse(fake.umbrella_masked)
            self.assertTrue(fake.pg_active)


if __name__ == "__main__":
    unittest.main()
