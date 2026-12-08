#!/usr/bin/env python3
"""Measurement-only real-package transaction probe on fresh disposable hosts.

Runs only when FOUNDRY_ACCEPTANCE_PACKAGE_MEASURE=1 is set. Records M0-M4
evidence (PostgreSQL manual vs auto start.conf, umbrella restart/masking,
deliberate stop + unrelated package reinstall, and Redis reinstall) without
failing on unexpected behavioral outcomes; asserts only evidence completeness
and fixture health recovery so later acceptance phases see expected state.
"""
from datetime import datetime, timezone
import os
from pathlib import Path
import pwd
import re
import signal
import stat
import subprocess
import sys
import time

sys.dont_write_bytecode = True
TOOLS = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(TOOLS / "lib"))
from acceptance_support import fixture, guard
import release

MEASURE_ENV = "FOUNDRY_ACCEPTANCE_PACKAGE_MEASURE"
WAIT_AFTER_APT_SECONDS = 60
WAIT_AFTER_UNRELATED_SECONDS = 10
WAIT_SETTLE_SECONDS = 2
MAINT_LINE_CAP = 120
REDIS_MAINT_LINE_CAP = 40
READY_PROBE_TIMEOUT = 15
READY_ASSERT_TIMEOUT = 90

MAINT_FUNCTIONS_PATH = Path("/usr/share/postgresql-common/maintscripts-functions")
DPKG_INFO_DIR = Path("/var/lib/dpkg/info")
SYSTEMD_ETC_DIR = Path("/etc/systemd/system")
POLICY_RC_D = Path("/usr/sbin/policy-rc.d")
OS_RELEASE = Path("/etc/os-release")
SYSTEMD_WANTS_DIRS = (
    Path("/run/systemd/generator/postgresql.service.wants"),
    Path("/run/systemd/generator.early/postgresql.service.wants"),
    Path("/run/systemd/generator.late/postgresql.service.wants"),
    Path("/etc/systemd/system/postgresql.service.wants"),
    Path("/lib/systemd/system/postgresql.service.wants"),
    Path("/usr/lib/systemd/system/postgresql.service.wants"),
)
UNRELATED_PACKAGE_CANDIDATES = ("libpq5", "libssl3t64", "libssl3", "libzstd1", "zlib1g")
CLEAN_ENV = {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8"}


def _now():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _log(message):
    print(f"[{_now()}] {message}", flush=True)


def _measure(stage, **fields):
    parts = [f"{key}={_token(value)}" for key, value in fields.items()]
    print(f"MEASURE {stage}: " + " ".join(parts), flush=True)


def _token(value):
    if isinstance(value, bool):
        return "yes" if value else "no"
    text = str(value).strip()
    if not text:
        return "none"
    return re.sub(r"\s+", ",", text)


def _exec(argv, *, env=None, timeout=300):
    # Clean environment: never inherit NEEDRESTART_SUSPEND or app credentials.
    run_env = dict(CLEAN_ENV)
    if env:
        run_env.update(env)
    process = subprocess.Popen(
        [str(item) for item in argv],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        errors="replace",
        start_new_session=True,
        env=run_env,
    )
    try:
        stdout, stderr = process.communicate(timeout=timeout)
    except BaseException:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        process.communicate()
        raise
    return subprocess.CompletedProcess(argv, process.returncode, stdout, stderr)


def _ubuntu_version(os_release=None):
    path = Path(OS_RELEASE if os_release is None else os_release)
    if not path.exists():
        return "unknown"
    fields = dict(line.split("=", 1) for line in path.read_text(errors="replace").splitlines() if "=" in line)
    return fields.get("VERSION_ID", "unknown").strip('"')


def _dpkg_version(package):
    result = _exec(["dpkg-query", "-W", "-f=${Status}\t${Version}\n", package], timeout=30)
    if result.returncode != 0:
        return "absent"
    parts = result.stdout.strip().split("\t")
    if len(parts) == 2 and parts[0] == "install ok installed" and parts[1]:
        return parts[1]
    return "absent"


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
    if out:
        return out.splitlines()[0].strip()
    err = result.stderr.strip()
    return err.splitlines()[0].strip() if err else "unknown"


def _unit_is_enabled(unit):
    result = _exec(["systemctl", "is-enabled", unit], timeout=30)
    out = result.stdout.strip()
    if out:
        return out.splitlines()[0].strip()
    err = result.stderr.strip()
    return err.splitlines()[0].strip() if err else "unknown"


def _is_masked(unit, *, is_template=False, etc_dir=None):
    link = Path(SYSTEMD_ETC_DIR if etc_dir is None else etc_dir) / unit
    try:
        if link.is_symlink() and os.readlink(link) == "/dev/null":
            return True
    except OSError:
        pass
    if _unit_is_enabled(unit).startswith("masked"):
        return True
    if not is_template and _unit_show(unit, ("LoadState",)).get("LoadState") == "masked":
        return True
    return False


def _unit_snapshot(unit):
    props = _unit_show(
        unit,
        (
            "LoadState",
            "ActiveState",
            "SubState",
            "UnitFileState",
            "MainPID",
            "InvocationID",
            "ExecMainStartTimestampMonotonic",
            "FragmentPath",
            "ExecStart",
            "RuntimeDirectory",
            "PIDFile",
        ),
    )
    props["is_active"] = _unit_is_active(unit)
    props["is_enabled"] = _unit_is_enabled(unit)
    return props


def _journal_cursor(unit):
    result = _exec(["journalctl", "-u", unit, "-n", "0", "--show-cursor", "--no-pager"], timeout=30)
    for line in result.stdout.splitlines():
        if line.startswith("-- cursor:"):
            return line.split(":", 1)[1].strip()
    return None


def _journal_since(unit, cursor, since_epoch, *, max_lines=80):
    if cursor:
        argv = ["journalctl", "-u", unit, f"--after-cursor={cursor}", "--no-pager", "-o", "short-iso"]
    else:
        argv = ["journalctl", "-u", unit, f"--since=@{int(since_epoch)}", "--no-pager", "-o", "short-iso"]
    result = _exec(argv, timeout=30)
    lines = [line for line in result.stdout.splitlines() if line.strip() and not line.startswith("-- No entries --")]
    if len(lines) > max_lines:
        half = max_lines // 2
        lines = lines[:half] + [f"... [{len(lines) - max_lines} journal lines omitted] ..."] + lines[-(max_lines - half):]
    return lines


def _did_stop(before, after_apt, after_wait, journal_lines):
    reasons = []
    if after_apt.get("ActiveState") != "active":
        reasons.append(f"after_apt_state={after_apt.get('ActiveState')}")
    if after_wait.get("ActiveState") != "active":
        reasons.append(f"after_wait_state={after_wait.get('ActiveState')}")
    for key in ("InvocationID", "ExecMainStartTimestampMonotonic", "MainPID"):
        if after_apt.get(key) and before.get(key) and after_apt.get(key) != before.get(key):
            reasons.append(f"after_apt_{key}_changed")
        elif after_wait.get(key) and before.get(key) and after_wait.get(key) != before.get(key):
            reasons.append(f"after_wait_{key}_changed")
    for line in journal_lines:
        low = line.lower()
        if "stopping " in low or "stopped " in low or "deactivated successfully" in low:
            reasons.append("journal_stop_event")
            break
    return bool(reasons), ",".join(reasons) if reasons else "none"


def _log_block(title, lines):
    _log(f"--- {title} ---")
    if not lines:
        print("  (empty)", flush=True)
        return
    for line in lines:
        print("  " + line, flush=True)


def _log_command_output(label, result, *, max_lines=80):
    combined = (result.stdout or "").splitlines()
    if result.stderr:
        combined.append("[stderr]")
        combined.extend(result.stderr.splitlines())
    if len(combined) > max_lines:
        half = max_lines // 2
        combined = combined[:half] + [f"... [{len(combined) - max_lines} output lines omitted] ..."] + combined[-(max_lines - half):]
    _log_block(f"{label} (rc={result.returncode})", combined)


def _start_conf_effective(text):
    for line in text.splitlines():
        stripped = line.strip()
        if stripped and not stripped.startswith("#"):
            return stripped
    return "empty"


def write_start_conf(path, content_bytes, uid, gid, mode):
    """Atomically write start.conf preserving exact owner and file mode."""
    target = Path(path)
    temp = target.with_name(target.name + ".measure-tmp")
    fd = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, mode)
    try:
        os.write(fd, content_bytes)
        os.fsync(fd)
    finally:
        os.close(fd)
    os.chmod(temp, mode)
    if os.geteuid() == 0:
        os.chown(temp, uid, gid)
    os.replace(temp, target)


def _extract_shell_function(text, func_name):
    lines = text.splitlines()
    pattern = re.compile(rf"^(?:function\s+)?{re.escape(func_name)}\s*\(\s*\)")
    body = []
    capturing = False
    for line in lines:
        if not capturing:
            if pattern.match(line):
                capturing = True
                body.append(line)
                if line.rstrip().endswith("}") and "{" in line:
                    break
        else:
            body.append(line)
            if line.rstrip() == "}":
                break
    return body


def _cap_sections(sections, cap):
    """Emit (label, lines) sections bounded strictly to cap lines in total."""
    total = sum(1 + len(lines) for _, lines in sections)
    if total <= cap:
        emitted = []
        for label, lines in sections:
            emitted.append(f"=== {label} ({len(lines)} lines) ===")
            emitted.extend(lines)
        return emitted
    # Water-filling fair allocation across sections so none is starved.
    count = len(sections)
    budgets = [0] * count
    order = sorted(range(count), key=lambda idx: 1 + len(sections[idx][1]))
    remaining = cap
    for pos, idx in enumerate(order):
        left = count - pos
        needed = 1 + len(sections[idx][1])
        share = remaining // left
        alloc = min(needed, max(1, share))
        budgets[idx] = alloc
        remaining -= alloc
    emitted = []
    for idx, (label, lines) in enumerate(sections):
        budget = budgets[idx]
        if budget <= 0:
            continue
        emitted.append(f"=== {label} ({len(lines)} lines) ===")
        body_budget = budget - 1
        if len(lines) <= body_budget:
            emitted.extend(lines)
        elif body_budget >= 2:
            emitted.extend(lines[: body_budget - 1])
            emitted.append(f"... [truncated {len(lines) - (body_budget - 1)} lines to {cap}-line cap]")
        elif body_budget == 1:
            emitted.append(f"... [truncated {len(lines)} lines to {cap}-line cap]")
    assert len(emitted) <= cap, f"Maintainer script excerpt exceeded {cap} lines: {len(emitted)}"
    return emitted


def extract_maintscripts(major, *, cap=None, functions_path=None, dpkg_info_dir=None):
    """Extract stop_version/start_version and postgresql-<major> prerm/postinst within cap lines."""
    cap = MAINT_LINE_CAP if cap is None else cap
    sections = []
    fn_path = Path(MAINT_FUNCTIONS_PATH if functions_path is None else functions_path)
    info_dir = Path(DPKG_INFO_DIR if dpkg_info_dir is None else dpkg_info_dir)
    if fn_path.is_file():
        fn_text = fn_path.read_text(errors="replace")
        stop_body = _extract_shell_function(fn_text, "stop_version")
        start_body = _extract_shell_function(fn_text, "start_version")
        sections.append((f"{fn_path}:stop_version", stop_body or ["(function not found)"]))
        sections.append((f"{fn_path}:start_version", start_body or ["(function not found)"]))
    else:
        sections.append((str(fn_path), ["(file not found)"]))
    for script in (f"postgresql-{major}.prerm", f"postgresql-{major}.postinst"):
        path = info_dir / script
        if path.is_file():
            sections.append((str(path), path.read_text(errors="replace").splitlines()))
        else:
            sections.append((str(path), ["(file not found)"]))
    emitted = _cap_sections(sections, cap)
    present = {label: len(lines) for label, lines in sections if lines and not lines[0].startswith("(")}
    return emitted, present


def _extract_redis_maintscripts(*, cap=None, dpkg_info_dir=None):
    cap = REDIS_MAINT_LINE_CAP if cap is None else cap
    info_dir = Path(DPKG_INFO_DIR if dpkg_info_dir is None else dpkg_info_dir)
    sections = []
    for script in ("redis-server.prerm", "redis-server.postinst"):
        path = info_dir / script
        if path.is_file():
            sections.append((str(path), path.read_text(errors="replace").splitlines()))
        else:
            sections.append((str(path), ["(file not found)"]))
    return _cap_sections(sections, cap)


def _process_owner(pid):
    try:
        numeric = int(pid)
    except (TypeError, ValueError):
        return "none"
    if numeric <= 0:
        return "none"
    result = _exec(["ps", "-o", "user=", "-p", str(numeric)], timeout=15)
    if result.returncode == 0 and result.stdout.strip():
        return result.stdout.strip()
    try:
        return pwd.getpwuid(Path(f"/proc/{numeric}").stat().st_uid).pw_name
    except (OSError, KeyError):
        return "unknown"


def _postmaster_processes():
    result = _exec(["ps", "-eo", "pid=,ppid=,user=,args="], timeout=15)
    pg_procs = {}
    for line in result.stdout.splitlines():
        parts = line.strip().split(None, 3)
        if len(parts) < 4:
            continue
        pid_s, ppid_s, user, args = parts
        if not (pid_s.isdigit() and ppid_s.isdigit()):
            continue
        first = args.split(None, 1)[0]
        if first.endswith("/bin/postgres") or first == "postgres":
            pg_procs[int(pid_s)] = {"pid": int(pid_s), "ppid": int(ppid_s), "user": user, "args": args}
    return [proc for pid, proc in sorted(pg_procs.items()) if proc["ppid"] not in pg_procs]


def _pg_units(foundry_unit):
    result = _exec(
        ["systemctl", "list-units", "--all", "--plain", "--no-legend", "--no-pager", "postgresql@*.service"],
        timeout=30,
    )
    rows = []
    other_active = []
    for line in result.stdout.splitlines():
        parts = line.split(None, 4)
        if len(parts) >= 4:
            unit, load, active, sub = parts[:4]
            rows.append(f"{unit} load={load} active={active} sub={sub}")
            if unit != foundry_unit and active in ("active", "activating", "reloading"):
                other_active.append(unit)
    return rows, other_active


def _generated_wants(wants_dirs=None):
    found = []
    for directory in (SYSTEMD_WANTS_DIRS if wants_dirs is None else wants_dirs):
        path = Path(directory)
        if not path.is_dir():
            continue
        for entry in sorted(path.iterdir()):
            target = ""
            if entry.is_symlink():
                try:
                    target = "->" + os.readlink(entry)
                except OSError:
                    target = "->?"
            found.append(f"{entry}{target}")
    return found


def _verify_foundry_unit_identity(pg, snap, baseline_fragment):
    major = pg["major"]
    expected_exec = f"/usr/bin/pg_ctlcluster --skip-systemctl-redirect {major} foundry start"
    expected_owner = pg["cluster_owner"]
    runtime_dir = Path(pg["socket_directory"])
    pid_file = runtime_dir / "postmaster.pid"
    owner = _process_owner(snap.get("MainPID"))
    runtime_exists = runtime_dir.is_dir()
    pid_file_text = ""
    pid_file_matches = False
    if pid_file.is_file():
        lines = pid_file.read_text(errors="replace").splitlines()
        if lines:
            pid_file_text = lines[0].strip()
            pid_file_matches = bool(snap.get("MainPID")) and pid_file_text == str(snap.get("MainPID"))
    same_unit = (
        snap.get("ActiveState") == "active"
        and snap.get("FragmentPath") == baseline_fragment
        and expected_exec in snap.get("ExecStart", "")
        and owner == expected_owner
        and runtime_exists
        and pid_file_matches
    )
    return {
        "same_unit": same_unit,
        "fragment_path": snap.get("FragmentPath", ""),
        "exec_start": snap.get("ExecStart", ""),
        "owner": owner,
        "runtime_dir": str(runtime_dir),
        "runtime_dir_exists": runtime_exists,
        "runtime_dir_prop": snap.get("RuntimeDirectory", ""),
        "pid_file": str(pid_file),
        "pid_file_prop": snap.get("PIDFile", ""),
        "pid_file_first_line": pid_file_text,
        "pid_file_matches": pid_file_matches,
    }


def _run_pg_transaction(host, entry, pg, unit, path_name, argv, baseline_fragment):
    before = _unit_snapshot(unit)
    cursor = _journal_cursor(unit)
    t_start = time.time()
    _log(f"Running {path_name}: {' '.join(argv)}")
    result = _exec(argv, env={"DEBIAN_FRONTEND": "noninteractive"}, timeout=600)
    t_after_apt = time.time()
    _log_command_output(f"txn {path_name}", result)
    after_apt = _unit_snapshot(unit)
    _log(
        f"Right after {path_name} ({t_after_apt - t_start:.1f}s): "
        f"active={after_apt['ActiveState']}/{after_apt['SubState']} "
        f"pid={after_apt['MainPID']} invocation={after_apt['InvocationID']}"
    )
    if WAIT_AFTER_APT_SECONDS > 0:
        _log(f"Waiting {WAIT_AFTER_APT_SECONDS}s without manual intervention...")
        time.sleep(WAIT_AFTER_APT_SECONDS)
    after_wait = _unit_snapshot(unit)
    journal_lines = _journal_since(unit, cursor, t_start)
    _log_block(f"journal {unit} ({path_name})", journal_lines)
    stopped, stop_reason = _did_stop(before, after_apt, after_wait, journal_lines)
    active_after_60s = after_wait.get("is_active") == "active"
    ready_after = release.ready(host, entry, timeout=READY_PROBE_TIMEOUT)
    identity = _verify_foundry_unit_identity(pg, after_wait, baseline_fragment)
    postmasters = _postmaster_processes()
    pg_unit_rows, other_active = _pg_units(unit)
    lsclusters = _exec(["pg_lsclusters", "--no-header"], timeout=30)
    _log_block(f"pg_lsclusters after {path_name}", lsclusters.stdout.splitlines())
    _log_block(f"postgresql@ units after {path_name}", pg_unit_rows)
    _log_block(
        f"postmasters after {path_name} (count={len(postmasters)})",
        [f"pid={p['pid']} ppid={p['ppid']} user={p['user']} args={p['args']}" for p in postmasters],
    )
    _log(
        f"Unit identity ({path_name}): same_unit={identity['same_unit']} "
        f"fragment={identity['fragment_path']} owner={identity['owner']} "
        f"runtime_dir={identity['runtime_dir']}({identity['runtime_dir_exists']}) "
        f"runtime_prop={identity['runtime_dir_prop']} pid_file={identity['pid_file']} "
        f"pid_file_prop={identity['pid_file_prop']} pid_file_val={identity['pid_file_first_line']} "
        f"exec={identity['exec_start']}"
    )
    return {
        "path": path_name,
        "rc": result.returncode,
        "before": before,
        "after_apt": after_apt,
        "after_wait": after_wait,
        "stopped": stopped,
        "stop_reason": stop_reason,
        "active_after_60s": active_after_60s,
        "ready": ready_after,
        "identity": identity,
        "invocation_changed": bool(
            before.get("InvocationID")
            and after_wait.get("InvocationID")
            and before["InvocationID"] != after_wait["InvocationID"]
        ),
        "extra_postmaster": len(postmasters) > 1,
        "distro_instance_active": bool(other_active),
        "other_active_units": other_active,
        "journal_lines": journal_lines,
    }


def _require_all_ready(host, message):
    for name, inst in host.read_registry()["instances"].items():
        assert release.ready(host, inst, timeout=READY_ASSERT_TIMEOUT), f"{message}: {name}"


def _pick_unrelated_package():
    for pkg in UNRELATED_PACKAGE_CANDIDATES:
        if _dpkg_version(pkg) != "absent":
            return pkg
    raise AssertionError("No candidate unrelated library package is installed for M3(b)")


def measure(host, entry):
    registry = host.read_registry()
    pg = registry["shared"]["postgresql"]
    redis_info = registry["shared"]["redis"]
    major = int(pg["major"])
    pg_unit = pg["unit"]
    redis_unit = redis_info["unit"]
    umbrella = "postgresql.service"
    template = "postgresql@.service"
    main_unit = f"postgresql@{major}-main.service"
    start_conf = Path(pg["config_path"]) / "start.conf"
    baseline_fragment = f"/etc/systemd/system/{pg_unit}"

    # ------------------------------------------------------------------
    # M0: Baseline
    # ------------------------------------------------------------------
    _log("=== M0: Baseline ===")
    ubuntu_ver = _ubuntu_version()
    pg_pkg_ver = _dpkg_version(f"postgresql-{major}")
    pg_common_ver = _dpkg_version("postgresql-common")
    pg_client_ver = _dpkg_version(f"postgresql-client-{major}")
    redis_pkg_ver = _dpkg_version("redis-server")
    redis_tools_ver = _dpkg_version("redis-tools")
    needrestart_ver = _dpkg_version("needrestart")
    policy_present = POLICY_RC_D.exists() or POLICY_RC_D.is_symlink()

    assert pg_pkg_ver != "absent", f"Missing package postgresql-{major}"
    assert pg_common_ver != "absent", "Missing package postgresql-common"
    assert pg_client_ver != "absent", f"Missing package postgresql-client-{major}"
    assert start_conf.is_file(), f"Missing start.conf: {start_conf}"

    start_stat = start_conf.stat()
    baseline_start_bytes = start_conf.read_bytes()
    baseline_start_uid = start_stat.st_uid
    baseline_start_gid = start_stat.st_gid
    baseline_start_mode = stat.S_IMODE(start_stat.st_mode)
    baseline_start_value = _start_conf_effective(baseline_start_bytes.decode("utf-8", errors="replace"))

    foundry_base = _unit_snapshot(pg_unit)
    umbrella_base = _unit_snapshot(umbrella)
    main_base = _unit_snapshot(main_unit)
    template_enabled = _unit_is_enabled(template)
    foundry_masked = _is_masked(pg_unit)
    umbrella_masked = _is_masked(umbrella)
    template_masked = _is_masked(template, is_template=True)
    main_masked = _is_masked(main_unit)
    baseline_ready = release.ready(host, entry, timeout=READY_ASSERT_TIMEOUT)

    _log(
        f"Packages: postgresql-{major}={pg_pkg_ver} postgresql-common={pg_common_ver} "
        f"postgresql-client-{major}={pg_client_ver} redis-server={redis_pkg_ver} "
        f"redis-tools={redis_tools_ver} needrestart={needrestart_ver} "
        f"policy-rc.d={'present' if policy_present else 'absent'}"
    )
    _log(
        f"start.conf ({start_conf} uid={baseline_start_uid} gid={baseline_start_gid} "
        f"mode={oct(baseline_start_mode)}): {baseline_start_bytes.decode('utf-8', errors='replace').strip()!r}"
    )
    main_start_conf = Path(f"/etc/postgresql/{major}/main/start.conf")
    if main_start_conf.is_file():
        _log(f"main start.conf ({main_start_conf}): {main_start_conf.read_text(errors='replace').strip()!r}")
    _log(
        f"Units: {pg_unit} active={foundry_base['is_active']} enabled={foundry_base['is_enabled']} "
        f"masked={foundry_masked} pid={foundry_base['MainPID']} invocation={foundry_base['InvocationID']} "
        f"exec_start_mono={foundry_base['ExecMainStartTimestampMonotonic']} fragment={foundry_base['FragmentPath']}"
    )
    _log(
        f"Umbrella {umbrella}: active={umbrella_base['is_active']} enabled={umbrella_base['is_enabled']} "
        f"load={umbrella_base['LoadState']} masked={umbrella_masked}"
    )
    _log(
        f"Template {template}: enabled={template_enabled} masked={template_masked}; "
        f"Main {main_unit}: active={main_base['is_active']} enabled={main_base['is_enabled']} masked={main_masked}"
    )
    pg_rows, _ = _pg_units(pg_unit)
    _log_block("baseline postgresql@ units", pg_rows)
    maint_lines, maint_present = extract_maintscripts(major, cap=MAINT_LINE_CAP)
    _log_block(f"maintainer scripts (total {len(maint_lines)}/{MAINT_LINE_CAP} lines)", maint_lines)

    assert foundry_base["is_active"] == "active" and int(foundry_base["MainPID"] or 0) > 0, "Foundry PG not active at baseline"
    assert foundry_base["InvocationID"], "Missing baseline InvocationID"
    assert foundry_base["ExecMainStartTimestampMonotonic"], "Missing baseline ExecMainStartTimestampMonotonic"
    assert baseline_ready, "Fixture instance is not ready at M0 baseline"
    assert maint_present, "Failed to read any PostgreSQL maintainer scripts at M0"

    _measure(
        "M0 baseline",
        ubuntu=ubuntu_ver,
        major=major,
        pg_pkg=pg_pkg_ver,
        pg_common=pg_common_ver,
        pg_client=pg_client_ver,
        start_conf=baseline_start_value,
        foundry=f"{foundry_base['is_active']}/{foundry_base['is_enabled']}",
        umbrella=f"{umbrella_base['is_active']}/{umbrella_base['is_enabled']}",
        umbrella_masked=umbrella_masked,
        template_masked=template_masked,
        main=f"{main_base['is_active']}/{main_base['is_enabled']}",
        pid=foundry_base["MainPID"],
        invocation=foundry_base["InvocationID"],
        ready=baseline_ready,
        policy_rc_d="present" if policy_present else "absent",
        needrestart=needrestart_ver,
    )

    # ------------------------------------------------------------------
    # M1: start.conf = manual
    # ------------------------------------------------------------------
    _log("=== M1: Package transaction with start.conf=manual ===")
    m1_paths = (
        ("reinstall", ["apt-get", "install", "--reinstall", "-y", f"postgresql-{major}"]),
        (
            "reinstall-common-and-server",
            ["apt-get", "install", "--reinstall", "-y", "postgresql-common", f"postgresql-{major}"],
        ),
        ("dpkg-reconfigure", ["dpkg-reconfigure", "-f", "noninteractive", f"postgresql-{major}"]),
    )
    chosen_path_name, chosen_argv = m1_paths[0]
    m1_stopped_result = None
    for path_name, argv in m1_paths:
        res = _run_pg_transaction(host, entry, pg, pg_unit, path_name, argv, baseline_fragment)
        if res["stopped"]:
            chosen_path_name, chosen_argv = path_name, argv
            m1_stopped_result = res
            _measure(
                "M1 manual",
                stopped=True,
                active_after_60s=res["active_after_60s"],
                ready=res["ready"],
                path=path_name,
                rc=res["rc"],
                invocation_before=res["before"]["InvocationID"],
                invocation_after=res["after_wait"]["InvocationID"],
            )
            break
        _measure(
            "M1 manual",
            outcome="INCONCLUSIVE",
            path=path_name,
            stopped=False,
            active_after_60s=res["active_after_60s"],
            ready=res["ready"],
            rc=res["rc"],
        )
    if m1_stopped_result is None:
        _measure(
            "M1 manual",
            outcome="INCONCLUSIVE",
            path="none",
            stopped=False,
            active_after_60s=_unit_is_active(pg_unit) == "active",
            ready=release.ready(host, entry, timeout=READY_PROBE_TIMEOUT),
        )

    # Explicit start + required readiness before M2 (asserted per brief).
    start_res = _exec(["systemctl", "start", pg_unit], timeout=120)
    assert start_res.returncode == 0, f"Explicit start of {pg_unit} after M1 failed (rc={start_res.returncode})"
    after_m1_recovery = _unit_snapshot(pg_unit)
    assert after_m1_recovery["is_active"] == "active", f"{pg_unit} not active after M1 explicit start"
    _require_all_ready(host, "Fixture failed readiness after M1 explicit start")
    _measure(
        "M1 recovery",
        started=True,
        active=True,
        ready=True,
        invocation=after_m1_recovery["InvocationID"],
    )

    # ------------------------------------------------------------------
    # M2 + M3: start.conf = auto (always restore start.conf and masks in finally)
    # ------------------------------------------------------------------
    try:
        _log("=== M2: Simulate start.conf=auto and repeat stopping transaction ===")
        write_start_conf(start_conf, b"auto\n", baseline_start_uid, baseline_start_gid, baseline_start_mode)
        assert _start_conf_effective(start_conf.read_text(errors="replace")) == "auto", "Failed to write auto to start.conf"
        reload_res = _exec(["systemctl", "daemon-reload"], timeout=60)
        assert reload_res.returncode == 0, f"systemctl daemon-reload failed (rc={reload_res.returncode})"

        foundry_deps = _unit_show(pg_unit, ("Wants", "WantedBy", "PartOf", "After"))
        umbrella_deps = _unit_show(umbrella, ("Wants", "WantedBy", "PartOf", "After"))
        gen_wants = _generated_wants()
        _log(f"Systemd view {pg_unit}: {foundry_deps}")
        _log(f"Systemd view {umbrella}: {umbrella_deps}")
        _log_block("generated/configured postgresql.service.wants", gen_wants)
        _measure(
            "M2 systemd-view",
            foundry_wantedby=foundry_deps["WantedBy"] or "none",
            foundry_partof=foundry_deps["PartOf"] or "none",
            umbrella_wants=umbrella_deps["Wants"] or "none",
            generated_wants=",".join(gen_wants) if gen_wants else "none",
        )

        m2 = _run_pg_transaction(host, entry, pg, pg_unit, chosen_path_name, chosen_argv, baseline_fragment)
        _measure(
            "M2 auto",
            path=chosen_path_name,
            stopped=m2["stopped"],
            active_after_60s=m2["active_after_60s"],
            same_unit=m2["identity"]["same_unit"],
            invocation_changed=m2["invocation_changed"],
            ready=m2["ready"],
            extra_postmaster=m2["extra_postmaster"],
            distro_instance_active=m2["distro_instance_active"],
            owner=m2["identity"]["owner"],
            pid_file_matches=m2["identity"]["pid_file_matches"],
            rc=m2["rc"],
        )

        # Ensure PG is running before M3(a) so umbrella restart is observable.
        if _unit_is_active(pg_unit) != "active":
            _log(f"{pg_unit} was inactive after M2; starting explicitly before M3(a)")
            _exec(["systemctl", "start", pg_unit], timeout=120)

        # --------------------------------------------------------------
        # M3(a): systemctl restart postgresql.service
        # --------------------------------------------------------------
        _log("=== M3(a): systemctl restart postgresql.service with start.conf=auto ===")
        m3a_before = _unit_snapshot(pg_unit)
        m3a_cursor = _journal_cursor(pg_unit)
        m3a_start = time.time()
        m3a_res = _exec(["systemctl", "restart", umbrella], timeout=120)
        _log_command_output(f"systemctl restart {umbrella}", m3a_res)
        if WAIT_SETTLE_SECONDS > 0:
            time.sleep(WAIT_SETTLE_SECONDS)
        m3a_after = _unit_snapshot(pg_unit)
        m3a_journal = _journal_since(pg_unit, m3a_cursor, m3a_start)
        _log_block(f"journal {pg_unit} (M3a)", m3a_journal)
        m3a_restarted = bool(
            m3a_before.get("InvocationID")
            and m3a_after.get("InvocationID")
            and m3a_before["InvocationID"] != m3a_after["InvocationID"]
        )
        _measure(
            "M3a umbrella-restart",
            umbrella_rc=m3a_res.returncode,
            restarted=m3a_restarted,
            active=m3a_after.get("is_active") == "active",
            invocation_before=m3a_before["InvocationID"],
            invocation_after=m3a_after["InvocationID"],
        )
        if _unit_is_active(pg_unit) != "active":
            _exec(["systemctl", "start", pg_unit], timeout=120)

        # --------------------------------------------------------------
        # M3(b): deliberate stop + unrelated package reinstall
        # --------------------------------------------------------------
        _log("=== M3(b): deliberate stop + unrelated package reinstall ===")
        stop_res = _exec(["systemctl", "stop", pg_unit], timeout=120)
        assert stop_res.returncode == 0, f"systemctl stop {pg_unit} failed (rc={stop_res.returncode})"
        assert _unit_is_active(pg_unit) != "active", f"{pg_unit} remained active after deliberate stop"
        unrelated_pkg = _pick_unrelated_package()
        m3b_cursor = _journal_cursor(pg_unit)
        m3b_start = time.time()
        m3b_res = _exec(
            ["apt-get", "install", "--reinstall", "-y", unrelated_pkg],
            env={"DEBIAN_FRONTEND": "noninteractive"},
            timeout=300,
        )
        _log_command_output(f"M3b reinstall {unrelated_pkg}", m3b_res)
        if WAIT_AFTER_UNRELATED_SECONDS > 0:
            time.sleep(WAIT_AFTER_UNRELATED_SECONDS)
        m3b_after = _unit_snapshot(pg_unit)
        m3b_journal = _journal_since(pg_unit, m3b_cursor, m3b_start)
        _log_block(f"journal {pg_unit} (M3b)", m3b_journal)
        m3b_started = m3b_after.get("is_active") == "active"
        _measure(
            "M3b deliberate-stop-reinstall",
            pkg=unrelated_pkg,
            rc=m3b_res.returncode,
            started_stopped_cluster=m3b_started,
            active_after=m3b_started,
        )
        if not m3b_started:
            start_m3b = _exec(["systemctl", "start", pg_unit], timeout=120)
            assert start_m3b.returncode == 0, f"Failed to restart {pg_unit} before M3(c)"

        # --------------------------------------------------------------
        # M3(c): mask postgresql.service and repeat M2 transaction
        # --------------------------------------------------------------
        _log("=== M3(c): mask postgresql.service and repeat M2 transaction ===")
        if not umbrella_masked:
            mask_res = _exec(["systemctl", "mask", umbrella], timeout=60)
            assert mask_res.returncode == 0, f"systemctl mask {umbrella} failed (rc={mask_res.returncode})"
            _exec(["systemctl", "daemon-reload"], timeout=60)
        assert _is_masked(umbrella), f"{umbrella} is not masked for M3(c)"
        _log(
            f"M3(c) masked umbrella state: {_unit_show(umbrella, ('LoadState', 'ActiveState', 'SubState'))}; "
            f"foundry deps: {_unit_show(pg_unit, ('Wants', 'WantedBy', 'PartOf', 'After'))}"
        )
        m3c = _run_pg_transaction(host, entry, pg, pg_unit, chosen_path_name, chosen_argv, baseline_fragment)
        _measure(
            "M3c masked-umbrella",
            path=chosen_path_name,
            baseline_masked=umbrella_masked,
            stopped=m3c["stopped"],
            active_after_60s=m3c["active_after_60s"],
            same_unit=m3c["identity"]["same_unit"],
            invocation_changed=m3c["invocation_changed"],
            ready=m3c["ready"],
            extra_postmaster=m3c["extra_postmaster"],
            distro_instance_active=m3c["distro_instance_active"],
            rc=m3c["rc"],
        )
    finally:
        _log("=== M3 cleanup: restoring start.conf, masks, and PostgreSQL health ===")
        write_start_conf(start_conf, baseline_start_bytes, baseline_start_uid, baseline_start_gid, baseline_start_mode)
        if not umbrella_masked and _is_masked(umbrella):
            _exec(["systemctl", "unmask", umbrella], timeout=60)
        _exec(["systemctl", "daemon-reload"], timeout=60)
        # Stop any unexpected non-baseline distro cluster instance left running so later checks see baseline.
        _, stray_pg = _pg_units(pg_unit)
        for stray in stray_pg:
            if stray == main_unit and main_base.get("is_active") == "active":
                continue
            _log(f"Stopping unexpected active distro PostgreSQL unit for cleanup: {stray}")
            _exec(["systemctl", "stop", stray], timeout=60)
        if _unit_is_active(pg_unit) != "active":
            _exec(["systemctl", "start", pg_unit], timeout=120)

    restored_start = _start_conf_effective(start_conf.read_text(errors="replace"))
    restored_umbrella_masked = _is_masked(umbrella)
    assert start_conf.read_bytes() == baseline_start_bytes, "Failed to restore baseline start.conf"
    assert restored_umbrella_masked == umbrella_masked, "Failed to restore baseline postgresql.service mask state"
    assert _unit_is_active(pg_unit) == "active", f"{pg_unit} is not active after M3 cleanup"
    _require_all_ready(host, "Fixture failed readiness after M3 cleanup")
    _measure(
        "M3 cleanup",
        start_conf=restored_start,
        umbrella_masked=restored_umbrella_masked,
        pg_active=True,
        ready=True,
    )

    # ------------------------------------------------------------------
    # M4: Redis reinstall
    # ------------------------------------------------------------------
    _log("=== M4: Redis package reinstall ===")
    redis_before = _unit_snapshot(redis_unit)
    stock_redis_before = _unit_snapshot("redis-server.service")
    _log(
        f"Redis baseline: {redis_unit} active={redis_before['is_active']} pid={redis_before['MainPID']} "
        f"invocation={redis_before['InvocationID']}; stock redis-server.service "
        f"active={stock_redis_before['is_active']} load={stock_redis_before['LoadState']} "
        f"enabled={stock_redis_before['is_enabled']}"
    )
    _log_block("redis-server maintainer scripts (bounded)", _extract_redis_maintscripts(cap=REDIS_MAINT_LINE_CAP))
    m4_cursor = _journal_cursor(redis_unit)
    m4_start = time.time()
    m4_pkgs = ["redis-server"] + (["redis-tools"] if redis_tools_ver != "absent" else [])
    m4_res = _exec(
        ["apt-get", "install", "--reinstall", "-y", *m4_pkgs],
        env={"DEBIAN_FRONTEND": "noninteractive"},
        timeout=600,
    )
    _log_command_output("M4 redis reinstall", m4_res)
    m4_after_apt = _unit_snapshot(redis_unit)
    if WAIT_AFTER_APT_SECONDS > 0:
        _log(f"Waiting {WAIT_AFTER_APT_SECONDS}s after Redis reinstall without manual intervention...")
        time.sleep(WAIT_AFTER_APT_SECONDS)
    m4_after_wait = _unit_snapshot(redis_unit)
    m4_journal = _journal_since(redis_unit, m4_cursor, m4_start)
    _log_block(f"journal {redis_unit} (M4)", m4_journal)
    m4_stopped, _ = _did_stop(redis_before, m4_after_apt, m4_after_wait, m4_journal)
    m4_active = m4_after_wait.get("is_active") == "active"
    stock_redis_active = _unit_is_active("redis-server.service") == "active"
    m4_ready = release.ready(host, entry, timeout=READY_PROBE_TIMEOUT)
    m4_inv_changed = bool(
        redis_before.get("InvocationID")
        and m4_after_wait.get("InvocationID")
        and redis_before["InvocationID"] != m4_after_wait["InvocationID"]
    )
    _measure(
        "M4 redis",
        stopped=m4_stopped,
        active_after_60s=m4_active,
        invocation_changed=m4_inv_changed,
        stock_redis_active=stock_redis_active,
        ready=m4_ready,
        rc=m4_res.returncode,
    )
    if stock_redis_active and stock_redis_before.get("is_active") != "active":
        _log("Stopping unexpected active stock redis-server.service for cleanup")
        _exec(["systemctl", "stop", "redis-server.service"], timeout=60)
    if not m4_active:
        _log(f"{redis_unit} was inactive after M4; starting explicitly to leave fixture healthy")
        assert _exec(["systemctl", "start", redis_unit], timeout=120).returncode == 0
    _require_all_ready(host, "Fixture failed readiness after M4 cleanup")
    _log("PASS package upgrade measurement M0-M4 complete; fixture healthy and baseline restored")


def main():
    if os.environ.get(MEASURE_ENV) != "1":
        return
    guard()
    host, _, _, entry = fixture()
    measure(host, entry)


if __name__ == "__main__":
    main()
