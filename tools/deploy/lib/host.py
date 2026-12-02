"""Host filesystem/process boundary; test hosts inject paths and process results."""
from __future__ import annotations

from contextlib import contextmanager, nullcontext
import fcntl
import os
import re
import signal
from pathlib import Path
import stat
import subprocess
import socket
import sys
import time
import threading

from contracts import (ATTEMPT_HISTORY, DeployError, INSTANCE_STATUSES, PREFIX, SCHEMA, HOST_PATHS, atomic_write, atomic_json, check_path,
                       identity, instance_paths, now, parse_json, read_json, require, validate_attempt,
                       validate_registry, valid_timestamp, valid_uuid)

# Mutations queue behind one running deployment, backup or renewal. A deploy holds the
# host lock through unpack, backup, migration and readiness, which takes minutes on small hosts.
LOCK_WAIT_SECONDS = 600


class OperationTimeout(TimeoutError):
    """Interrupt blocking reads as well as checks between probes."""


class CommandTimeout(DeployError):
    """Host subprocess exceeded its timeout while preserving the DeployError contract."""


_observation = threading.local()


def current_observation():
    return getattr(_observation, "budget", None)


class ObservationBudget:
    """A worker owns blocking I/O until cancellation and cleanup have finished."""

    def __init__(self, deadline, inspections=None):
        self.deadline = deadline
        self.inspections = inspections
        self.cancelled = threading.Event()
        self.lock = threading.Lock()
        self.resources = set()

    def check(self):
        if self.cancelled.is_set() or time.monotonic() >= self.deadline:
            raise OperationTimeout("observation budget exhausted")

    def cancel(self):
        with self.lock:
            self.cancelled.set()
            for cancel in self.resources:
                cancel()

    @contextmanager
    def limit(self, seconds):
        previous = self.deadline
        self.deadline = min(previous, time.monotonic() + seconds)
        try:
            self.check()
            yield
            self.check()
        finally:
            self.deadline = previous

    @contextmanager
    def inspection(self, args):
        command = Path(args[0]).name
        local = command == "ss" or (command == "systemctl" and len(args) > 1 and args[1] in {
            "show", "is-enabled", "is-active", "is-failed", "list-units", "list-unit-files"})
        if self.inspections is None or not local:
            yield
            return
        while True:
            self.check()
            if self.inspections.acquire(timeout=min(.02, max(0, self.deadline - time.monotonic()))):
                break
        try:
            self.check()
            yield
        finally:
            self.inspections.release()

    @contextmanager
    def own(self, cancel):
        with self.lock:
            self.check()
            self.resources.add(cancel)
        try:
            yield
            self.check()
        finally:
            with self.lock:
                self.resources.remove(cancel)

    def __enter__(self):
        self.previous = current_observation()
        _observation.budget = self
        return self

    def __exit__(self, *exception):
        _observation.budget = self.previous


def resolve_addresses(hostname, timeout):
    """Own libc resolution in a child that is killed and reaped on timeout."""
    script = """import json, socket, sys
try:
    rows = socket.getaddrinfo(sys.argv[1], None, socket.AF_UNSPEC, socket.SOCK_STREAM)
except OSError:
    sys.exit(3)
if len(rows) > 64:
    sys.exit(2)
print(json.dumps([r[4][0] for r in rows]))
"""
    result = subprocess.run([sys.executable, '-I', '-c', script, hostname], stdout=subprocess.PIPE,
                            stderr=subprocess.DEVNULL, timeout=timeout, check=False)
    if result.returncode == 3:
        raise socket.gaierror('DNS resolution failed')
    result.check_returncode()
    require(len(result.stdout) <= 16384, 'dns_result', 'DNS result exceeds its observation bound.')
    return parse_json(result.stdout)


def _late_alarm(signum, frame):
    """An alarm still in flight from a finished budget must not end the process."""


class wall_clock_budget:
    """Raise OperationTimeout in the block after `seconds` of wall-clock time.

    Linux deployment commands run bounded operations on their main thread. A socket
    timeout alone does not bound a peer that continuously drips response bytes.
    """

    def __init__(self, seconds):
        self.seconds = seconds
        self.closing = False

    def _restore(self):
        if self.closing:
            return
        self.closing = True
        signal.setitimer(signal.ITIMER_REAL, 0)
        # The default action would kill the process on an alarm generated before that call.
        handler = self.previous_handler
        signal.signal(signal.SIGALRM, handler if callable(handler) else _late_alarm)
        delay = 0
        if self.previous_timer[0]:
            # Preserve the caller's deadline and repeating interval. If its
            # deadline elapsed during collection, deliver it immediately after.
            delay = max(0.000001, self.previous_timer[0] - (time.monotonic() - self.started))
        signal.setitimer(signal.ITIMER_REAL, delay, self.previous_timer[1])

    def _exhausted(self, signum, frame):
        if self.closing:
            return
        # The alarm can land where Python would never call __exit__, so clean up first.
        self._restore()
        raise OperationTimeout("operation budget exhausted")

    def __enter__(self):
        self.previous_handler = signal.getsignal(signal.SIGALRM)
        self.previous_timer = signal.getitimer(signal.ITIMER_REAL)
        self.started = time.monotonic()
        signal.signal(signal.SIGALRM, self._exhausted)
        signal.setitimer(signal.ITIMER_REAL, self.seconds)
        return self

    def __exit__(self, *exception):
        self._restore()
        return False


class Paths:
    def __init__(self, root=Path("/")):
        self.root = Path(root).resolve()
        self.etc = self.p(HOST_PATHS["registry"]).parent
        self.state = self.p(HOST_PATHS["state"])
        self.tools = self.p(HOST_PATHS["tools"])
        self.registry = self.etc / "registry.json"

    def p(self, absolute):
        require(str(absolute).startswith("/") and ".." not in Path(absolute).parts, "unsafe_path", "Host paths must be absolute and bounded.")
        return self.root / str(absolute).lstrip("/")

    def instance_config(self, name):
        return self.p(instance_paths(name)["configuration"])

    def instance_state(self, name):
        return self.p(instance_paths(name)["state"])

    def opt(self, name):
        return self.p(instance_paths(name)["application"])

    def data(self, name):
        return self.p(instance_paths(name)["data"])


INTENT_DIRECTORIES = ("service-secret-intents", "configuration-intents")


def operation_trails(host):
    return host.paths.state / "feature-operations"


def retiring_operation_trails(host):
    return host.paths.state / "feature-operations-removing"


def revision_path(config_directory, identifier):
    return config_directory / ("revision-" + identifier + ".env")


class HistoryPaths:
    """Instance history layout and reserved locations used by request validation."""
    def __init__(self, host, name):
        self.opt = host.paths.opt(name)
        self.config = host.paths.instance_config(name)
        self.runtime = self.opt / "runtime"
        self.removing = self.opt / "runtime-removing"
        self.staging = self.opt / "operations"
        self.environment = self.config / "runtime"
        self.intents = tuple(self.config / name for name in INTENT_DIRECTORIES)
        self.trails = operation_trails(host)
        self.retiring = retiring_operation_trails(host)

    def revision(self, identifier):
        return revision_path(self.config, identifier)

    def revision_id(self, path):
        identifier = path.name.removeprefix("revision-").removesuffix(".env")
        return identifier if valid_uuid(identifier) and path == self.revision(identifier) else None

    def managed_location(self, host, path):
        from admission import OPERATION_PINS, RUNTIME_PINS
        for root in (self.trails, self.retiring, host.paths.p(RUNTIME_PINS) / OPERATION_PINS):
            if path.is_relative_to(root):
                return root
        # Compare layout components. An archive can belong to another instance,
        # including one that has no registry entry at the time of this request.
        for parent, roots in ((self.opt, (self.runtime, self.removing, self.staging)),
                              (self.config, (self.environment, *self.intents))):
            if path.is_relative_to(parent.parent):
                parts = path.relative_to(parent.parent).parts
                if len(parts) >= 2:
                    for root in roots:
                        if parts[1] == root.name:
                            return parent.parent / "<instance>" / root.name
                    if parent == self.config and Path(parts[1]).match("revision-*.env"):
                        return parent.parent / "<instance>" / "revision-*.env"
        for base, names in ((host.paths.state / "admission", ("operations", "cleanup", "generations", "retained")),
                            (host.paths.p("/run/foundry/admission"), ("operation-pins-removing",))):
            if path.is_relative_to(base):
                parts = path.relative_to(base).parts
                if len(parts) >= 2 and parts[1] in names:
                    return base / "<instance>" / parts[1]
        return None

    def input_location(self, host, supplied):
        # Check the route as it exists now. Activation reopens the archive and
        # checks its digest. A caller that replaces the pathname can make it fail.
        path = supplied.absolute()
        for _ in range(41):  # Linux permits at most 40 symbolic link traversals.
            if path.anchor == "//":
                raise ValueError("Ambiguous file input root.")
            current = Path(path.anchor)
            for index, name in enumerate(path.parts[1:], start=2):
                if name == "..":
                    current = current.parent
                    continue
                current /= name
                location = self.managed_location(host, current)
                if location is not None:
                    return location
                try:
                    mode = current.lstat().st_mode
                except FileNotFoundError:
                    continue
                if stat.S_ISLNK(mode):
                    path = current.parent / current.readlink() / Path(*path.parts[index:])
                    break
            else:
                return None
        raise ValueError("File input has too many symbolic links.")


def validate_history_inputs(host, name, changes=None, archive=None, *, literal_key=None):
    paths = HistoryPaths(host, name)
    def check(value, code, key=None):
        if not isinstance(value, (str, Path)):
            return  # The input's normal reader reports its type.
        try:
            normalized = os.path.normpath(value)
            if normalized != os.fspath(value) or Path(normalized).anchor == "//":
                if key is not None and literal_key and literal_key(key):
                    return
                raise DeployError(code, "Supply a normalized file path with an unambiguous root.")
            location = paths.input_location(host, Path(normalized))
        except (OSError, ValueError, RuntimeError):
            if key is not None and literal_key and literal_key(key):
                return
            raise DeployError(code, "Cannot resolve the supplied file input.") from None
        if location is not None and not (key is not None and literal_key and literal_key(key)):
            label = "/" + str(location.relative_to(host.paths.root))
            raise DeployError(code, f"Supply a file outside cleanup-managed history at {label}.")
    if archive is not None:
        check(archive, "invalid_archive")
    for key, value in (changes.items() if isinstance(changes, dict) else ()):
        if isinstance(key, str) and key.endswith("_FILE") and isinstance(value, str) and Path(value).is_absolute():
            check(value, "invalid_configuration", key)


class Host:
    def __init__(self, paths=None):
        self.paths = paths or Paths()
        self.host_lock_fd = None
        self._command_journal_lock = threading.Lock()

    def run(self, args, input=None, env=None, timeout=30, check=True, cwd=None, pass_fds=(), errors=None):
        # No inherited application settings, sudo/session variables or proxy.
        environment = {"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8"}
        if env:
            environment.update(env)
        budget = current_observation()
        if budget:
            budget.check()
        with budget.limit(timeout) if budget else nullcontext():
            with budget.inspection(args) if budget else nullcontext():
                result = None
                try:
                    popen_kwargs = {"text": True,
                                    "stdin": subprocess.PIPE if input is not None else None,
                                    "stdout": subprocess.PIPE, "stderr": subprocess.PIPE,
                                    "env": environment, "cwd": cwd, "start_new_session": True, "pass_fds": pass_fds}
                    if errors is not None:
                        popen_kwargs["errors"] = errors
                    process = subprocess.Popen([str(a) for a in args], **popen_kwargs)
                    cancel_lock, cancelled = threading.Lock(), False
                    def cancel():
                        nonlocal cancelled
                        with cancel_lock:
                            if cancelled:
                                return
                            try:
                                os.killpg(process.pid, signal.SIGKILL)
                            except ProcessLookupError:
                                pass
                            cancelled = True
                    try:
                        with budget.own(cancel) if budget else nullcontext():
                            remaining = min(timeout, budget.deadline - time.monotonic()) if budget else timeout
                            stdout, stderr = process.communicate(input=input, timeout=max(.001, remaining))
                            result = subprocess.CompletedProcess(args, process.returncode, stdout, stderr)
                    except BaseException as error:
                        failed = (result is not None and check and result.returncode
                                  and not (cancelled and result.returncode == -signal.SIGKILL))
                        # A killed runuser/shell parent does not stop its descendants.
                        # Own the session until cancellation has killed the whole group.
                        cancel()
                        process.wait()
                        process.stdout.close()
                        process.stderr.close()
                        if process.stdin is not None:
                            process.stdin.close()
                        if not (isinstance(error, OperationTimeout) and failed):
                            raise
                except OperationTimeout:
                    raise
                except (OSError, subprocess.TimeoutExpired) as error:
                    if budget and isinstance(error, subprocess.TimeoutExpired):
                        budget.check()
                    if isinstance(error, subprocess.TimeoutExpired):
                        raise CommandTimeout("command_unavailable", "Required host command failed to start or exceeded its deadline.") from None
                    raise DeployError("command_unavailable", "Required host command failed to start or exceeded its deadline.") from None
            return self.check_result(result, check=check)

    @contextmanager
    def command_journal(self, path):
        previous = getattr(self, "_command_journal", None)
        lock = check_path(path.with_name(path.name + ".lock"), "file")
        fd = os.open(lock, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        self._command_journal = (path, fd)
        try:
            yield
        finally:
            self._command_journal = previous
            os.close(fd)

    def check_result(self, result, *, check=True):
        if check and result.returncode:
            command = Path(result.args[0]).name
            journal = getattr(self, "_command_journal", None)
            if journal is not None:
                # Arbitrary argv, output and environment can contain credentials.
                # Only systemctl's known verb/unit operands have diagnostic value.
                subcommand, units = None, []
                verbs = {"show", "start", "stop", "restart", "reload", "enable", "disable",
                         "is-enabled", "is-active", "is-failed", "reset-failed", "daemon-reload",
                         "list-units", "list-unit-files"}
                if command == "systemctl" and len(result.args) > 1 and result.args[1] in verbs:
                    subcommand = result.args[1]
                    operands = iter(result.args[2:])
                    for argument in operands:
                        if argument in ("-p", "--property", "--state", "--type"):
                            next(operands, None)
                        elif not argument.startswith("-") and re.fullmatch(r"[A-Za-z0-9_:.@\\-]{1,255}", argument):
                            units.append(argument)
                try:
                    self._record_command_failure(journal, {"command": command, "subcommand": subcommand,
                                                           "units": units, "exit_status": result.returncode})
                except OperationTimeout as error:
                    budget = current_observation()
                    reason = "observation cancelled" if budget and budget.cancelled.is_set() else "deadline expired"
                    raise DeployError("command_failed", f"Host operation failed ({command}); command journal entry was not recorded "
                                      f"({reason}). Inspect it privately on the host.") from error
                except (OSError, DeployError) as error:
                    raise DeployError("command_failed", f"Host operation failed ({command}); command journal persistence could not be confirmed. "
                                      "Inspect it privately on the host.") from error
            raise DeployError("command_failed", f"Host operation failed ({command}); inspect it privately on the host.")
        return result

    def _record_command_failure(self, journal, record):
        path, fd = journal
        budget = current_observation()
        deadline = min(time.monotonic() + 10, budget.deadline) if budget else time.monotonic() + 10

        def wait_seconds():
            if budget:
                budget.check()
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise OperationTimeout("command journal deadline expired")
            return min(.01, remaining)

        while not self._command_journal_lock.acquire(timeout=wait_seconds()):
            pass
        try:
            while True:
                wait_seconds()
                try:
                    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    if budget:
                        budget.cancelled.wait(wait_seconds())
                    else:
                        time.sleep(wait_seconds())
            try:
                wait_seconds()
                records = read_json(path) if path.exists() else []
                wait_seconds()
                atomic_json(path, [*records, record][-64:], mode=0o600)
            finally:
                fcntl.flock(fd, fcntl.LOCK_UN)
        finally:
            self._command_journal_lock.release()

    def check_control_directory(self, path):
        """Check a deployment-owned directory, without inspecting /tmp/test ancestors."""
        path = check_path(path, "directory")
        if path.exists():
            info = path.stat()
            require(not info.st_mode & 0o022 and (info.st_uid == 0 or self.paths.root != Path("/")),
                    "control_directory_ownership", "Deployment control directories must be root-owned and not writable by other users.")
        return path

    def read_registry(self, missing=False):
        self.check_control_directory(self.paths.etc)
        path = check_path(self.paths.registry, "file")
        if not path.exists() and missing:
            return None
        require(path.exists(), "registry_missing", "This server has not been bootstrapped.")
        info = path.stat()
        require(info.st_uid == 0 if self.paths.root == Path("/") else True, "registry_owner", "Registry must be owned by root.")
        require(stat.S_IMODE(info.st_mode) == 0o644, "registry_mode", "Registry must have mode 0644.")
        return validate_registry(read_json(path))

    def write_registry(self, registry):
        validate_registry(registry)
        from feature_network import check_registry_writer
        check_registry_writer(self, registry)
        atomic_json(self.paths.registry, registry)

    def owned_write(self, path, content, mode=0o644, owner="root", group="root"):
        """Publish final owner/group/mode before making a control file visible."""
        if self.paths.root != Path("/"):
            owner, group = os.geteuid(), os.getegid()
        return atomic_write(path, content, mode, owner=owner, group=group)

    def journal(self, registry, entry=None):
        """Persist one public transition, incrementing the registry revision once."""
        registry["revision"] += 1
        registry["updated_at"] = now()
        if entry is not None:
            entry["updated_at"] = registry["updated_at"]
            registry["instances"][entry["profile"]["instance_id"]] = entry
        self.write_registry(registry)

    @contextmanager
    def lock(self, name, timeout=LOCK_WAIT_SECONDS, *, capacity_transition=False):
        require(name == "host" or valid_uuid(name), "invalid_lock", "Invalid deployment lock name.")
        path = check_path(self.paths.p(HOST_PATHS["locks"]) / ("host.lock" if name == "host" else f"instances/{name}.lock"), "file")
        path.parent.mkdir(parents=True, exist_ok=True)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_NOFOLLOW, 0o600)
        try:
            deadline = time.monotonic() + timeout
            while True:
                try:
                    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    if time.monotonic() >= deadline:
                        raise DeployError("operation_locked", "Another operation holds this deployment lock; retry after it finishes.") from None
                    time.sleep(0.1)
            if name == "host" and not capacity_transition:
                # Recheck after acquiring the lock: a request may have passed
                # client validation before another process began resizing.
                from capacity import require_idle
                require_idle(self)
            if name == "host":
                self.host_lock_fd = fd
            yield
        finally:
            if name == "host":
                self.host_lock_fd = None
            os.close(fd)

    def require_identity(self, project, profile):
        expected = identity(project, profile)
        registry = self.read_registry()
        require(registry["host_id"] == profile["host"]["host_id"], "host_mismatch", "SSH reached a different host identity; no changes made.")
        entry = registry["instances"].get(profile["instance_id"])
        require(entry is not None and all(entry[k] == v for k, v in expected.items() if k != "allocations") and all(entry["allocations"][k] == v for k,v in expected["allocations"].items()), "identity_mismatch", "Instance identity differs from this profile; no changes made.")
        require(entry["profile"] == profile, "profile_drift", "Shared environment profile differs from the host; run bootstrap check first.")
        return registry, entry

    def _state_document(self, entry):
        for directory in (self.paths.state, self.paths.state / "instances", self.paths.instance_state(entry["name"])):
            self.check_control_directory(directory)
        path = check_path(self.paths.instance_state(entry["name"]) / "state.json", "file")
        if not path.exists():
            return {"schema": SCHEMA, "instance_id": entry["profile"]["instance_id"], "current": None, "previous": None,
                    "status": "never_deployed", "last_attempt": None, "history": [],
                    "configuration_revision": entry["configuration_revision"]}
        info = path.stat()
        require(stat.S_IMODE(info.st_mode) == 0o644 and (info.st_uid == 0 or self.paths.root != Path("/")),
                "state_ownership", "Deployment state must be root-owned with mode 0644.")
        return read_json(path)

    def current_attempt(self, entry):
        """Current release authority without opening completed configuration receipts."""
        state = self._state_document(entry)
        require(isinstance(state, dict) and state.get("schema") == SCHEMA and
                state.get("instance_id") == entry["profile"]["instance_id"] and "last_attempt" in state,
                "invalid_state", "Invalid instance release state.")
        if state["last_attempt"] is not None:
            validate_attempt(state["last_attempt"])
        return {"last_attempt": state["last_attempt"]}

    def load_state(self, entry):
        state = self.validate_state(entry, self._state_document(entry))
        if os.geteuid() == 0 or self.paths.root != Path("/"):
            from release import load_configuration_intents
            state = self.validate_state(entry, load_configuration_intents(self, entry, state))
        return state

    def validate_state(self, entry, state):
        # Load only at the operation boundary: release imports Host for deadlines,
        # while this validator reuses the existing manifest contract unchanged.
        from release import validate_manifest

        code, detail = "invalid_state", "Invalid deployment state; administrator reconciliation required."
        required = {"schema", "instance_id", "current", "previous", "status", "last_attempt", "history", "configuration_revision"}
        require(isinstance(state, dict) and required.issubset(state)
                and type(state["schema"]) is int and state["schema"] == SCHEMA and state["instance_id"] == entry["profile"]["instance_id"]
                and state["status"] in INSTANCE_STATUSES
                and type(state["configuration_revision"]) is int and state["configuration_revision"] >= 1
                and isinstance(state["history"], list) and len(state["history"]) <= ATTEMPT_HISTORY
                and ("updated_at" not in state or valid_timestamp(state["updated_at"])), code, detail)
        for key in ("current", "previous"):
            if state[key] is not None:
                try:
                    validate_manifest(state[key], entry, reviewed=entry.get("topology", {}).get("schema") == 2 or "deployment_selection" in entry)
                except (DeployError, TypeError):
                    raise DeployError(code, detail) from None
        if state["last_attempt"] is not None:
            validate_attempt(state["last_attempt"])
        for attempt in state["history"]:
            validate_attempt(attempt)
            require(attempt["outcome"] != "running", code, detail)
        return state

    def save_state(self, entry, state):
        self.validate_state(entry, state)
        state["updated_at"] = now()
        from release import persist_configuration_intents, public_state
        persist_configuration_intents(self, entry, state)
        atomic_json(self.paths.instance_state(entry["name"]) / "state.json", public_state(state))
