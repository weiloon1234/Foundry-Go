#!/usr/bin/env python3
"""Permanent fresh-host acceptance for the PostgreSQL dpkg restore hook and shared-service diagnostics."""
import json
import os
from pathlib import Path
import shutil
import signal
import stat
import subprocess
import sys
import time

sys.dont_write_bytecode = True
TOOLS = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(TOOLS / "lib"))
from acceptance_support import LAUNCHER, WORK, fixture, guard, request, wait_for
import postgres
import release

RECOVERY_TIMEOUT = 90
JOURNAL_WAIT_TIMEOUT = 15
WITHOUT_HOOK_STAY_STOPPED_SECONDS = 15
WAIT_AFTER_UNRELATED_SECONDS = 10
READY_ASSERT_TIMEOUT = 90
SYSTEMD_ETC_DIR = Path("/etc/systemd/system")
RUN_FOUNDRY_DIR = Path("/run/foundry")
MARKER_DIR = Path(postgres.DPKG_HOOK_STATE_DIR)
MARKER_PATH = MARKER_DIR / "postgresql-was-active"
UNRELATED_PACKAGE_CANDIDATES = ("libpq5", "libssl3t64", "libssl3", "libzstd1", "zlib1g")
CLEAN_ENV = {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8"}


def _exec(argv, *, env=None, input=None, timeout=300):
    # Clean environment: never inherit NEEDRESTART_SUSPEND or app credentials.
    run_env = dict(CLEAN_ENV)
    if env:
        run_env.update(env)
    process = subprocess.Popen(
        [str(item) for item in argv],
        stdin=subprocess.PIPE if input is not None else subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        errors="replace",
        start_new_session=True,
        env=run_env,
    )
    try:
        stdout, stderr = process.communicate(input=input, timeout=timeout)
    except BaseException:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        process.communicate()
        raise
    return subprocess.CompletedProcess(argv, process.returncode, stdout, stderr)


def _dpkg_installed(package):
    result = _exec(["dpkg-query", "-W", "-f=${Status}\n", package], timeout=30)
    return result.returncode == 0 and result.stdout.strip() == "install ok installed"


def _unit_show(unit, props):
    argv = ["systemctl", "show", unit, "--no-pager"]
    for prop in props:
        argv.extend(["-p", prop])
    result = _exec(argv, timeout=30)
    values = {prop: "" for prop in props}
    for line in result.stdout.splitlines():
        if "=" in line:
            key, val = line.split("=", 1)
            if key in values:
                values[key] = val
    return values


def _unit_is_active(unit):
    result = _exec(["systemctl", "is-active", unit], timeout=30)
    out = result.stdout.strip()
    return out.splitlines()[0].strip() if out else "unknown"


def _is_masked(unit, *, etc_dir=None):
    link = Path(SYSTEMD_ETC_DIR if etc_dir is None else etc_dir) / unit
    try:
        if link.is_symlink() and os.readlink(link) == "/dev/null":
            return True
    except OSError:
        pass
    enabled = _exec(["systemctl", "is-enabled", unit], timeout=30).stdout.strip()
    if enabled.startswith("masked"):
        return True
    return _unit_show(unit, ("LoadState",)).get("LoadState") == "masked"


def _unit_snapshot(unit):
    props = _unit_show(unit, ("LoadState", "ActiveState", "SubState", "MainPID", "InvocationID", "ExecMainStartTimestampMonotonic"))
    props["is_active"] = _unit_is_active(unit)
    return props


def _journal_cursor(unit):
    result = _exec(["journalctl", "-u", unit, "-n", "0", "--show-cursor", "--no-pager"], timeout=30)
    assert result.returncode == 0, f"journalctl --show-cursor failed for {unit} (rc={result.returncode})"
    for line in result.stdout.splitlines():
        if line.startswith("-- cursor:"):
            cursor = line.split(":", 1)[1].strip()
            if cursor:
                return cursor
    raise AssertionError(f"Could not obtain journal cursor for {unit}")


def _journal_after(unit, cursor):
    result = _exec(["journalctl", "-u", unit, f"--after-cursor={cursor}", "--no-pager"], timeout=30)
    assert result.returncode == 0, f"journalctl --after-cursor failed for {unit} (rc={result.returncode})"
    return [line for line in result.stdout.splitlines() if line.strip() and not line.startswith("-- No entries --")]


def _has_stop_event(lines):
    return [i for i, line in enumerate(lines)
            if "stopped " in line.lower() or "deactivated successfully" in line.lower()]


def _has_start_event(lines):
    return [i for i, line in enumerate(lines) if "started " in line.lower()]


def _require_all_ready(host, message):
    for name, inst in host.read_registry()["instances"].items():
        assert release.ready(host, inst, timeout=READY_ASSERT_TIMEOUT), f"{message}: {name}"


def _pick_unrelated_package():
    for pkg in UNRELATED_PACKAGE_CANDIDATES:
        if _dpkg_installed(pkg):
            return pkg
    raise AssertionError("No candidate unrelated library package is installed")


def _launcher_action(action, project, profile):
    payload = json.dumps(request(project, profile))
    result = _exec([LAUNCHER, action], input=payload, timeout=120)
    assert result.returncode == 0, f"Launcher {action} failed (rc={result.returncode})"
    return json.loads(result.stdout)


def _assert_hook_installed(host, pg_unit):
    for target, (expected_bytes, expected_mode) in postgres.dpkg_hook_files(pg_unit).items():
        path = host.paths.p(target)
        assert path.is_file() and not path.is_symlink(), f"Missing owned hook file: {target}"
        assert stat.S_IMODE(path.stat().st_mode) == expected_mode, f"Unexpected mode on {target}"
        assert path.read_bytes() == expected_bytes, f"Hook file raw bytes differ at {target}"


def _assert_apt_config_hooks(present=True):
    result = _exec(["apt-config", "dump"], timeout=30)
    assert result.returncode == 0, f"apt-config dump failed (rc={result.returncode})"
    dump = result.stdout
    expected_pre = f'DPkg::Pre-Invoke:: "{postgres.DPKG_HOOK_PATH} pre || true";'
    expected_post = f'DPkg::Post-Invoke:: "{postgres.DPKG_HOOK_PATH} post || true";'
    if present:
        assert expected_pre in dump, "apt-config dump missing DPkg::Pre-Invoke hook"
        assert expected_post in dump, "apt-config dump missing DPkg::Post-Invoke hook"
    else:
        assert expected_pre not in dump and expected_post not in dump, "apt-config dump still shows held-aside hook"


def _assert_marker_dir_and_run_foundry(host, run_foundry_mode_before):
    assert MARKER_DIR.is_dir() and not MARKER_DIR.is_symlink(), f"Missing private marker directory: {MARKER_DIR}"
    info = MARKER_DIR.lstat()
    assert stat.S_IMODE(info.st_mode) == 0o700, f"Marker directory mode is {oct(stat.S_IMODE(info.st_mode))}, expected 0o700"
    if host.paths.root == Path("/"):
        assert info.st_uid == 0, f"Marker directory uid is {info.st_uid}, expected 0"
    if run_foundry_mode_before is not None:
        assert RUN_FOUNDRY_DIR.is_dir() and not RUN_FOUNDRY_DIR.is_symlink(), f"{RUN_FOUNDRY_DIR} disappeared"
        after_mode = stat.S_IMODE(RUN_FOUNDRY_DIR.lstat().st_mode)
        assert after_mode == run_foundry_mode_before, (
            f"{RUN_FOUNDRY_DIR} mode changed from {oct(run_foundry_mode_before)} to {oct(after_mode)}"
        )


def _assert_without_hook_stays_stopped(host, major, pg_unit):
    apt_conf = host.paths.p(postgres.DPKG_HOOK_APT_CONF)
    held = WORK / "99foundry-postgresql.held"
    WORK.mkdir(mode=0o700, exist_ok=True)
    assert apt_conf.is_file() and not held.exists(), f"Unexpected apt hook state before contrast control: {apt_conf}"
    shutil.move(str(apt_conf), str(held))
    try:
        _assert_apt_config_hooks(present=False)
        before = _unit_snapshot(pg_unit)
        assert before["is_active"] == "active" and before["InvocationID"], f"{pg_unit} must be active before contrast control"
        cursor = _journal_cursor(pg_unit)
        result = _exec(
            ["apt-get", "install", "--reinstall", "-y", f"postgresql-{major}"],
            env={"DEBIAN_FRONTEND": "noninteractive"},
            timeout=600,
        )
        assert result.returncode == 0, f"postgresql-{major} reinstall failed during contrast control (rc={result.returncode})"
        wait_for(
            lambda: bool(_has_stop_event(_journal_after(pg_unit, cursor))),
            f"{pg_unit} was not stopped during contrast reinstall without the hook",
            timeout=JOURNAL_WAIT_TIMEOUT,
        )
        if WITHOUT_HOOK_STAY_STOPPED_SECONDS > 0:
            time.sleep(WITHOUT_HOOK_STAY_STOPPED_SECONDS)
        after = _unit_snapshot(pg_unit)
        assert after["is_active"] == "inactive" and after["ActiveState"] == "inactive", (
            f"Without the hook, {pg_unit} did not stay stopped: {after!r}"
        )
        assert after["InvocationID"] == before["InvocationID"], (
            f"Without the hook, {pg_unit} unexpectedly gained a new invocation"
        )
        journal_lines = _journal_after(pg_unit, cursor)
        assert not _has_start_event(journal_lines), (
            f"Without the hook, {pg_unit} unexpectedly started: {journal_lines!r}"
        )
    finally:
        if held.exists():
            shutil.move(str(held), str(apt_conf))
        if _unit_is_active(pg_unit) != "active":
            assert _exec(["systemctl", "start", pg_unit], timeout=120).returncode == 0, f"Failed to restart {pg_unit}"
    _assert_hook_installed(host, pg_unit)
    _assert_apt_config_hooks(present=True)
    _require_all_ready(host, "Fixture failed readiness after contrast control")


def _assert_reinstall_recovers(host, major, pg_unit, label):
    before = _unit_snapshot(pg_unit)
    assert before["is_active"] == "active" and before["InvocationID"], f"{pg_unit} must be active before {label}"
    before_mono = int(before["ExecMainStartTimestampMonotonic"] or 0)
    assert before_mono > 0, f"Missing ExecMainStartTimestampMonotonic before {label}"
    run_foundry_mode_before = stat.S_IMODE(RUN_FOUNDRY_DIR.lstat().st_mode) if RUN_FOUNDRY_DIR.exists() else None
    cursor = _journal_cursor(pg_unit)
    result = _exec(
        ["apt-get", "install", "--reinstall", "-y", f"postgresql-{major}"],
        env={"DEBIAN_FRONTEND": "noninteractive"},
        timeout=600,
    )
    assert result.returncode == 0, f"postgresql-{major} reinstall failed during {label} (rc={result.returncode})"

    def recovered():
        snap = _unit_snapshot(pg_unit)
        after_mono = int(snap["ExecMainStartTimestampMonotonic"] or 0)
        if not (snap["is_active"] == "active" and snap["ActiveState"] == "active"
                and int(snap["MainPID"] or 0) > 0
                and snap["InvocationID"] and snap["InvocationID"] != before["InvocationID"]
                and after_mono > before_mono):
            return None
        lines = _journal_after(pg_unit, cursor)
        stops, starts = _has_stop_event(lines), _has_start_event(lines)
        if stops and starts and starts[-1] > stops[0]:
            return snap
        return None

    after = wait_for(
        recovered,
        f"{pg_unit} did not stop and restart into a new active invocation after {label} within {RECOVERY_TIMEOUT}s",
        timeout=RECOVERY_TIMEOUT,
    )
    assert not MARKER_PATH.exists(), f"dpkg hook marker remained after {label}"
    _assert_marker_dir_and_run_foundry(host, run_foundry_mode_before)
    _require_all_ready(host, f"Fixture failed readiness after {label}")
    return before, after


def verify(host, project, profile):
    registry = host.read_registry()
    pg = registry["shared"]["postgresql"]
    major = int(pg["major"])
    pg_unit = pg["unit"]
    umbrella = "postgresql.service"
    start_conf = host.paths.p(pg["config_path"]) / "start.conf"

    assert start_conf.is_file(), f"Missing start.conf: {start_conf}"
    effective = next((line.strip() for line in start_conf.read_text().splitlines()
                      if line.strip() and not line.strip().startswith("#")), "")
    assert effective == "manual", f"Expected start.conf=manual, observed {effective!r}"

    # Verify provisioning installed both owned files (raw bytes) and (d) apt-config dump shows both hooks.
    _assert_hook_installed(host, pg_unit)
    _assert_apt_config_hooks(present=True)

    # Contrast control: with the apt fragment moved aside, reinstalling postgresql-<major> stops PG and leaves it down.
    _assert_without_hook_stays_stopped(host, major, pg_unit)

    # (a) With the hook restored, reinstalling postgresql-<major> stops PG and the hook restores a new active invocation.
    _assert_reinstall_recovers(host, major, pg_unit, "reinstall")

    # (b) Deliberate stop before unrelated package transaction stays confirmed inactive; (e) report/status flag it.
    stop_res = _exec(["systemctl", "stop", pg_unit], timeout=120)
    assert stop_res.returncode == 0, f"systemctl stop {pg_unit} failed"
    stopped_snap = _unit_snapshot(pg_unit)
    assert stopped_snap["is_active"] == "inactive" and stopped_snap["ActiveState"] == "inactive", stopped_snap
    stop_cursor = _journal_cursor(pg_unit)
    try:
        report_doc = _launcher_action("report", project, profile)
        assert report_doc["shared_services"]["postgresql"]["active"] == "inactive", report_doc["shared_services"]
        report_matches = [p for p in report_doc.get("problems", []) if p.get("code") == "shared_service_inactive"]
        assert any("postgresql" in p.get("detail", "") and pg_unit in p.get("detail", "")
                   and "inactive" in p.get("detail", "") for p in report_matches), report_doc.get("problems")

        status_doc = _launcher_action("status", project, profile)
        status_matches = [p for p in status_doc.get("problems", []) if p.get("code") == "shared_service_inactive"]
        assert any("postgresql" in p.get("detail", "") and pg_unit in p.get("detail", "")
                   and "inactive" in p.get("detail", "") for p in status_matches), status_doc.get("problems")

        unrelated_pkg = _pick_unrelated_package()
        unrelated_res = _exec(
            ["apt-get", "install", "--reinstall", "-y", unrelated_pkg],
            env={"DEBIAN_FRONTEND": "noninteractive"},
            timeout=300,
        )
        assert unrelated_res.returncode == 0, f"Unrelated reinstall ({unrelated_pkg}) failed"
        if WAIT_AFTER_UNRELATED_SECONDS > 0:
            time.sleep(WAIT_AFTER_UNRELATED_SECONDS)
        after_unrelated = _unit_snapshot(pg_unit)
        assert after_unrelated["is_active"] == "inactive" and after_unrelated["ActiveState"] == "inactive", (
            f"Unrelated reinstall ({unrelated_pkg}) left {pg_unit} in state {after_unrelated!r}"
        )
        assert after_unrelated["InvocationID"] == stopped_snap["InvocationID"], (
            f"Unrelated reinstall ({unrelated_pkg}) created a new invocation for stopped {pg_unit}"
        )
        assert after_unrelated["ExecMainStartTimestampMonotonic"] == stopped_snap["ExecMainStartTimestampMonotonic"], (
            f"Unrelated reinstall ({unrelated_pkg}) changed start timestamp of stopped {pg_unit}"
        )
        unrelated_journal = _journal_after(pg_unit, stop_cursor)
        assert not any("starting " in line.lower() or "started " in line.lower() for line in unrelated_journal), (
            f"Unrelated reinstall ({unrelated_pkg}) logged start for stopped {pg_unit}: {unrelated_journal!r}"
        )
        assert not MARKER_PATH.exists(), "dpkg hook marker exists after stopped-cluster transaction"
    finally:
        if _unit_is_active(pg_unit) != "active":
            assert _exec(["systemctl", "start", pg_unit], timeout=120).returncode == 0, f"Failed to start {pg_unit}"
    _require_all_ready(host, "Fixture failed readiness after restarting deliberately stopped cluster")

    # (c) With postgresql.service masked, (a) still holds; always restore mask baseline.
    baseline_umbrella_masked = _is_masked(umbrella)
    try:
        if not baseline_umbrella_masked:
            assert _exec(["systemctl", "mask", umbrella], timeout=60).returncode == 0, f"Failed to mask {umbrella}"
            assert _exec(["systemctl", "daemon-reload"], timeout=60).returncode == 0, "daemon-reload failed after mask"
        assert _is_masked(umbrella), f"{umbrella} is not masked"
        _assert_reinstall_recovers(host, major, pg_unit, "masked-umbrella reinstall")
    finally:
        if not baseline_umbrella_masked and _is_masked(umbrella):
            _exec(["systemctl", "unmask", umbrella], timeout=60)
            _exec(["systemctl", "daemon-reload"], timeout=60)
        if _unit_is_active(pg_unit) != "active":
            _exec(["systemctl", "start", pg_unit], timeout=120)
    assert _is_masked(umbrella) == baseline_umbrella_masked, "Failed to restore baseline postgresql.service mask state"
    assert _unit_is_active(pg_unit) == "active", f"{pg_unit} is not active after masked-umbrella cleanup"
    _require_all_ready(host, "Fixture failed readiness after masked-umbrella cleanup")
    print(
        "PASS PostgreSQL package upgrade hook: contrast control, reinstall recovery, masked umbrella, "
        "confirmed-inactive deliberate stop, marker dir 0700, apt-config dump and shared_service_inactive diagnostics",
        flush=True,
    )


def main():
    guard()
    host, project, profile, _ = fixture()
    verify(host, project, profile)


if __name__ == "__main__":
    main()
