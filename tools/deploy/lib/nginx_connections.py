"""Raise the number of connections that nginx accepts, as one reviewed change of its main configuration file.

nginx reads the number of a worker only from the events block of that file, and it accepts one such block. So no
file of our own can hold it. Nothing else in the file changes, and no number is ever lowered: other sites use them too.
"""
import difflib
import hashlib
import json
import re
import stat
import time

import capacity
import edge
from contracts import DeployError, check_path, require

MAIN = "/etc/nginx/nginx.conf"
# It lies beside the main file, so nginx resolves relative includes in the same way. It is also the record of a change
# that nginx has not loaded yet, until the reload is proven.
CANDIDATE = "/etc/nginx/foundry-nginx.conf.candidate"
MINIMUM, DEFAULT, MAXIMUM = 1024, 4096, 65536
RETRY = "Run ACTION=nginx-connections again."
WORD = re.compile(r"""\#[^\n]*|[{};]|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|(?:\$\{[^}]*\}|[^\s{};])+""", re.S)


def _refuse(detail):
    raise DeployError("nginx_connections_unverified", detail + f" Set the numbers in {MAIN} by hand.")


def _numbers(text):
    """Locate the statements at the top level and in the events block: name -> [(first word, its start, last word, its start)]."""
    found, context, words = {}, [], []
    for match in WORD.finditer(text):
        word = match[0]
        if word.startswith("#"):
            continue
        if word not in "{};":
            words.append((word, match.start()))
            continue
        if word == "}":
            if words or not context:
                _refuse(f"{MAIN} is not readable for this tool.")
            context.pop()
            continue
        if not words:
            _refuse(f"{MAIN} is not readable for this tool.")
        if context in ([], ["events"]):
            found.setdefault((*context, words[0][0]), []).append((*words[0], *words[-1], len(words)))
        if word == "{":
            context.append(words[0][0])
        words = []
    if words or context:
        _refuse(f"{MAIN} is not readable for this tool.")
    return found


def _value(found, name):
    """The one number of a directive with its place in the file, or None when the file does not set it."""
    statements = found.get(name, [])
    if not statements:
        return None
    _, _, number, start, words = statements[0]
    if len(statements) != 1 or words != 2 or not re.fullmatch(r"[1-9][0-9]{0,8}", number):
        _refuse(f"{MAIN} sets {name[-1]} in a way that this tool does not change.")
    return int(number), start, start + len(number)


def proposal(text, connections, open_files):
    """Return the changed text and both numbers before and after. open_files is the least limit of a running worker."""
    found = _numbers(text)
    accepted = _value(found, ("events", "worker_connections"))
    if accepted is None or len(found.get(("events",), [])) != 1:
        _refuse(f"{MAIN} has no events block with worker_connections.")
    wanted = max(accepted[0], connections)
    # A worker needs a file for each connection, and others for its logs, sockets and temporary files.
    files = max(open_files, 2 * wanted)
    changes = []
    if wanted != accepted[0]:
        changes.append((accepted[1], accepted[2], str(wanted)))
    limit = _value(found, ("worker_rlimit_nofile",))
    if limit is not None:
        files = max(files, limit[0])
        if limit[0] < files:
            changes.append((limit[1], limit[2], str(files)))
    elif files != open_files:
        start = found[("events",)][0][1]
        changes.append((start, start, f"worker_rlimit_nofile {files};\n"))
    for start, end, value in sorted(changes, reverse=True):
        text = text[:start] + value + text[end:]
    return text, {"worker_connections": accepted[0], "open_files": open_files}, {"worker_connections": wanted, "open_files": files}


def _workers(host):
    """Open-file limits of the workers that take new connections. One that shuts down keeps the limit it started with."""
    result = {}
    try:
        identities = edge._worker_identities(host)
    except DeployError:
        raise DeployError("nginx_observation", "No running nginx worker was found. Start nginx on the server first.") from None
    for pid, started in identities:
        try:
            title = host.paths.p(f"/proc/{pid}/cmdline").read_bytes()
            limits = host.paths.p(f"/proc/{pid}/limits").read_text()
        except (FileNotFoundError, ProcessLookupError):
            continue
        if b"shutting down" in title:
            continue
        match = re.search(r"^Max open files\s+([0-9]+)\s", limits, re.M)
        require(match is not None, "nginx_observation", "The open-file limit of an nginx worker is unavailable.")
        result[pid, started] = int(match[1])
    require(result, "nginx_observation", "No nginx worker takes new connections.")
    return result


def _plan(host, connections):
    require(type(connections) is int and MINIMUM <= connections <= MAXIMUM, "invalid_connections",
            f"CONNECTIONS is a number from {MINIMUM} to {MAXIMUM}.")
    registry = host.read_registry()
    capacity._eligible(host, registry, change="the connections of nginx")
    path = check_path(host.paths.p(MAIN), "file")
    require(path.exists(), "nginx_connections_unverified", f"{MAIN} does not exist.")
    try:
        text = path.read_bytes().decode()
    except UnicodeError:
        _refuse(f"{MAIN} is not UTF-8 text.")
    workers = _workers(host)
    changed, current, proposed = proposal(text, connections, min(workers.values()))
    unfinished = check_path(host.paths.p(CANDIDATE), "file").exists()
    reload = changed != text or unfinished or current["open_files"] < proposed["open_files"]
    value = {"host_id": registry["host_id"], "file": MAIN, "sha256": hashlib.sha256(text.encode()).hexdigest(),
             "workers": len(workers), "current": current, "proposed": proposed,
             "change": [line.rstrip("\n") for line in difflib.unified_diff(
                 text.splitlines(keepends=True), changed.splitlines(keepends=True), MAIN, MAIN, n=1)],
             "reload": reload, "noop": not reload,
             "message": "nginx already accepts as many connections." if not reload else
                        "nginx reloads for every site of this server. Open connections stay. A visitor whose request "
                        "nginx passes on uses two connections."}
    value["plan_token"] = hashlib.sha256(json.dumps(value, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    return value, changed


def plan(host, connections):
    return _plan(host, connections)[0]


def _publish(host, content, sha256):
    """nginx checks the new text before it replaces the file, so the server never keeps one that nginx refuses."""
    path, candidate = check_path(host.paths.p(MAIN), "file"), check_path(host.paths.p(CANDIDATE), "file")
    info, unfinished, accepted, unchanged = path.stat(), candidate.exists(), False, False
    host.owned_write(candidate, content, mode=0o600)
    try:
        host.run(["nginx", "-t", "-q", "-c", CANDIDATE], timeout=10)
        accepted = True
        # An administrator or a package update does not take our lock.
        unchanged = hashlib.sha256(path.read_bytes()).hexdigest() == sha256
    except (DeployError, OSError):
        pass
    # After an earlier unproven reload the candidate stays: the file still has numbers that nginx has not loaded.
    if not (accepted and unchanged or unfinished):
        candidate.unlink()
    require(accepted, "nginx_connections_refused", f"nginx refused the new numbers. {MAIN} is unchanged. Run nginx -t on the server: "
            "another file of its configuration can be invalid, or set the same directive.")
    require(unchanged, "plan_stale", f"{MAIN} changed in the meantime. " + RETRY)
    host.owned_write(path, content, mode=stat.S_IMODE(info.st_mode), owner=info.st_uid, group=info.st_gid)


def _load(host):
    """Reload nginx and return the limits of its workers once no earlier worker takes new connections."""
    try:
        previous = edge._validate_reload(host)
    except (DeployError, OSError):
        raise DeployError("nginx_reload_unverified", f"nginx refuses its configuration or does not run, so it has not loaded the numbers in {MAIN}. "
                          "Run nginx -t on the server and correct what it names. " + RETRY) from None
    try:
        edge._reload_workers(host, previous)
        deadline = time.monotonic() + 10
        while set(previous) & set(workers := _workers(host)):
            require(time.monotonic() < deadline, "nginx_reload_unverified", "An earlier worker still takes connections.")
            time.sleep(0.05)
        return workers
    except (DeployError, OSError):
        raise DeployError("nginx_reload_unverified", f"It is not proven that nginx loaded the numbers in {MAIN}. "
                          "Look at /var/log/nginx/error.log on the server. " + RETRY) from None


def apply(host, connections, plan_token):
    require(isinstance(plan_token, str) and re.fullmatch(r"[0-9a-f]{64}", plan_token),
            "plan_stale", "Review nginx-connections-plan and supply its plan token.")
    with host.lock("host"):
        approved, content = _plan(host, connections)
        require(approved["plan_token"] == plan_token, "plan_stale", "The nginx configuration changed. " + RETRY)
        if approved["noop"]:
            return {"ok": True, "noop": True, **approved["proposed"]}
        if approved["change"]:
            _publish(host, content, approved["sha256"])
        workers = _load(host)
        check_path(host.paths.p(CANDIDATE), "file").unlink(missing_ok=True)
        lowest = min(workers.values())
        require(lowest >= approved["proposed"]["open_files"], "nginx_open_files",
                f"nginx loaded the new numbers, but the server lets a worker open only {lowest} files, so it accepts fewer "
                "connections. Look for RLIMIT_NOFILE in /var/log/nginx/error.log.")
        return {"ok": True, "noop": False, "workers": len(workers), **approved["proposed"]}
