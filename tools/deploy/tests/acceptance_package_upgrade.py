#!/usr/bin/env python3
"""Permanent fresh-host acceptance for the PostgreSQL dpkg restore hook and shared-service diagnostics."""
import json
import os
from pathlib import Path
import signal
import stat
import subprocess
import sys
import time

sys.dont_write_bytecode = True
TOOLS = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(TOOLS / "lib"))
from acceptance_support import LAUNCHER, fixture, guard, request, wait_for
import postgres
import release

RECOVERY_TIMEOUT = 90
WAIT_AFTER_UNRELATED_SECONDS = 10
READY_ASSERT_TIMEOUT = 90
SYSTEMD_ETC_DIR = Path("/etc/systemd/system")
MARKER_PATH = Path(postgres.DPKG_HOOK_STATE_DIR) / "postgresql-was-active"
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
    for target, (expected_text, expected_mode) in postgres.dpkg_hook_files(pg_unit).items():
        path = host.paths.p(target)
        assert path.is_file() and not path.is_symlink(), f"Missing owned hook file: {target}"
        assert stat.S_IMODE(path.stat().st_mode) == expected_mode, f"Unexpected mode on {target}"
        assert path.read_text() == expected_text, f"Hook file bytes differ at {target}"


def _assert_apt_config_hooks():
    result = _exec(["apt-config", "dump"], timeout=30)
    assert result.returncode == 0, f"apt-config dump failed (rc={result.returncode})"
    dump = result.stdout
    expected_pre = f'DPkg::Pre-Invoke:: "{postgres.DPKG_HOOK_PATH} pre || true";'
    expected_post = f'DPkg::Post-Invoke:: "{postgres.DPKG_HOOK_PATH} post || true";'
    assert expected_pre in dump, "apt-config dump missing DPkg::Pre-Invoke hook"
    assert expected_post in dump, "apt-config dump missing DPkg::Post-Invoke hook"


def _assert_reinstall_recovers(host, major, pg_unit, label):
    before = _unit_snapshot(pg_unit)
    assert before["is_active"] == "active" and before["InvocationID"], f"{pg_unit} must be active before {label}"
    result = _exec(
        ["apt-get", "install", "--reinstall", "-y", f"postgresql-{major}"],
        env={"DEBIAN_FRONTEND": "noninteractive"},
        timeout=600,
    )
    assert result.returncode == 0, f"postgresql-{major} reinstall failed during {label} (rc={result.returncode})"

    def recovered():
        snap = _unit_snapshot(pg_unit)
        if (snap["is_active"] == "active" and int(snap["MainPID"] or 0) > 0
                and snap["InvocationID"] and snap["InvocationID"] != before["InvocationID"]):
            return snap
        return None

    after = wait_for(
        recovered,
        f"{pg_unit} did not restart into a new active invocation after {label} within {RECOVERY_TIMEOUT}s",
        timeout=RECOVERY_TIMEOUT,
    )
    assert not MARKER_PATH.exists(), f"dpkg hook marker remained after {label}"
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

    # Verify provisioning installed both owned files and (d) apt-config dump shows both hooks.
    _assert_hook_installed(host, pg_unit)
    _assert_apt_config_hooks()

    # (a) Reinstall postgresql-<major> stops the Foundry unit and the hook restores it with a new invocation.
    _assert_reinstall_recovers(host, major, pg_unit, "reinstall")

    # (b) Deliberate stop before unrelated package transaction stays stopped; (e) report/status flag it.
    stop_res = _exec(["systemctl", "stop", pg_unit], timeout=120)
    assert stop_res.returncode == 0, f"systemctl stop {pg_unit} failed"
    assert _unit_is_active(pg_unit) != "active", f"{pg_unit} remained active after deliberate stop"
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
        assert _unit_is_active(pg_unit) != "active", f"Unrelated reinstall ({unrelated_pkg}) started a stopped cluster"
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
        "PASS PostgreSQL package upgrade hook: reinstall recovery, masked umbrella, "
        "deliberate stop, apt-config dump and shared_service_inactive diagnostics",
        flush=True,
    )


def main():
    guard()
    host, project, profile, _ = fixture()
    verify(host, project, profile)


if __name__ == "__main__":
    main()
