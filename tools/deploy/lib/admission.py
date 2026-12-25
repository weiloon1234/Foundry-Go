"""Feature start authority. Enablement and network exposure have separate owners.

Unresolved independent operation cleanup denies validation and ordinary starts.
Feature helper bundles remain retained until selective lifetime integration.
No start helper acquires the host lock. Writers take the short instance lock;
readers hold it shared, then serialize claims with a short per-unit lock.
"""
from contextlib import contextmanager
from dataclasses import dataclass, replace
import errno
import fcntl
from itertools import islice
import os
import re
import shutil
from fractions import Fraction
from collections import Counter
import stat
import sys
from pathlib import Path
import time

from host import HistoryPaths, INTENT_DIRECTORIES, retiring_operation_trails, revision_path
from contracts import (ATTEMPT_HISTORY, AdmissionDisposition, ClosureEvidence, ClosureStage, DeployError,
                       DeploymentSelection, HelperInvocation, RuntimeResolution,
                       UnitIdentity, ValidationPermit, atomic_json, atomic_write, contract_uuid, read_json,
                       record_document, require, unfinished_write, valid_uuid, validate_attempt)

VALIDATION_PHASES = frozenset({"health"})
TERMINAL_OUTCOMES = frozenset({"succeeded", "failed", "failed_applied", "reconciled"})
MAX_PERMITS = 128
MAX_ADMITTED_INVOCATIONS = 64
MAX_BASES_REAPED = 64
MAX_ENTRIES = 4096
# Shared trails span many instances; a generation names one spec/bundle pair, not one release.
REFERENCE_CEILING = 262144
MAX_OPERATION_RECORDS = 1024
MAX_PRIVATE_INTENTS = 128
MAX_RUNTIME_RESOLUTIONS = 256
GENERATION_FILE = re.compile(r"[a-f0-9]{64}-[a-f0-9]{64}\.json")
# Each family has this many mutation attempts. Cheap checks precede the attempt.
MAX_REMOVALS_PER_PASS = 32
PASS_SECONDS = 15
OWNER_STATUSES = ("reserved", "armed", "pending", "closed", "complete")
# Reason codes of a history pass that could not finish; the bound refusals name them (no paths, the client shows no stderr).
HISTORY_REASONS = {
    "pass_limit": f"cleanup removes at most {MAX_REMOVALS_PER_PASS} items per bounded directory and starts no removal after {PASS_SECONDS} seconds",
    "coordination_busy": "start coordination was busy",
    "inventory_incomplete": "the reference inventory reached its safety ceiling or could not be completed",
    "evidence_refused": "an operation, release or selection record was refused",
    "filesystem_error": "a filesystem error prevented removal",
    "unsafe_removal": "this Python cannot remove history safely",
}
# server/runtime_v1.py spells the same path: the trampoline imports nothing before pinning.
# A unit test keeps the two equal.
RUNTIME_PINS = "/run/foundry/runtime-pins"
# The operation pins live in this subdirectory of RUNTIME_PINS; runtime_v1.py spells it too (same unit test).
OPERATION_PINS = "operations"
RECEIPT_ENTRY = re.compile(r"[a-f0-9]{32}\.json")
VIEW_ENTRY = re.compile(r"(\.reaping-)?([a-f0-9]{32})")
CURRENT_VIEW = re.compile(r"invocations/([a-f0-9]{32})")


def protected_path(host, path, kind):
    """Control ancestry is never writable by the service account."""
    path = Path(path)
    for part in (*reversed(path.parents), path):
        try:
            info = os.lstat(part)
        except FileNotFoundError:
            continue
        require(not stat.S_ISLNK(info.st_mode), "unsafe_path", "A deployment control path is a symlink; administrator review required.")
        if part == path:
            require((stat.S_ISDIR if kind == "directory" else stat.S_ISREG)(info.st_mode),
                    "unsafe_path", "Deployment path has an unexpected file type.")
        if part != host.paths.root and part.is_relative_to(host.paths.root):
            require(not info.st_mode & 0o022 and (info.st_uid == 0 or host.paths.root != Path("/")),
                    "admission_ownership", "Admission evidence must be owned and protected.")
    return path


def read_owned(host, path, parser):
    path = protected_path(host, path, "file")
    require(_mode(path) is not None, "admission_missing", "Required admission evidence is missing.")
    return parser(read_json(path))


def protected_directory(host, path, mode=0o755):
    """Persist every new ancestry link, not only the final file's parent."""
    path = protected_path(host, path, "directory")
    missing, parent = [], path
    while not parent.exists():
        missing.append(parent)
        parent = parent.parent
    for directory in reversed(missing):
        try:
            directory.mkdir(mode=0o700)
        except FileExistsError:
            protected_path(host, directory, "directory")
            continue
        fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            uid, gid = (0, 0) if host.paths.root == Path("/") else (os.geteuid(), os.getegid())
            os.fchown(fd, uid, gid)
            os.fchmod(fd, mode if directory == path else 0o755)
            os.fsync(fd)
        finally:
            os.close(fd)
        fd = os.open(directory.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)
    return path


def boot_id(host):
    return contract_uuid(host.paths.p("/proc/sys/kernel/random/boot_id").read_text().strip())


def executor_alive(host, expected, *, strict=False):
    """Reject reuse, zombies and a different systemd invocation; never format proc data."""
    root = host.paths.p("/proc") / str(expected.pid)
    try:
        before = (root / "stat").read_text()
        fields = before[before.rfind(")") + 2:].split()
        environment = (root / "environ").read_bytes()
        after = (root / "stat").read_text()
        after_fields = after[after.rfind(")") + 2:].split()
        return (fields[0] not in ("Z", "X") and after_fields[0] not in ("Z", "X") and
                int(fields[19]) == int(after_fields[19]) == expected.start_ticks and
                b"INVOCATION_ID=" + expected.invocation_id.encode() in environment.split(b"\0"))
    except (FileNotFoundError, ProcessLookupError):
        return False
    except OSError:
        if strict:
            raise
        return False
    except (ValueError, IndexError):
        require(not strict, "admission_journal", "Cannot inspect invocation process identity.")
        return False


def _fsync_directory(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def reference_entries(host, directory, checkpoint=None, *, bounded=True):
    """Stream names with bounded memory and fail closed on an incomplete large inventory."""
    directory = protected_path(host, directory, "directory")
    try:
        listing = os.scandir(directory)
    except FileNotFoundError:
        return
    with listing:
        for index, item in enumerate(listing):
            if checkpoint and index % 128 == 0:
                checkpoint()
            require(not bounded or index < REFERENCE_CEILING, "history_inventory_limit", "Reference inventory exceeds its safety ceiling.")
            yield Path(item.path)


def rename_for_removal(host, source, parent):
    """Retire the whole namespace entry atomically before touching its contents."""
    source = protected_path(host, source, "directory")
    parent = protected_directory(host, parent, 0o700)
    target = parent / source.name
    require(_mode(target) is None and source.stat().st_dev == parent.stat().st_dev,
            "admission_obstructed", "Removal destination is obstructed or on another filesystem.")
    source.rename(target)
    _fsync_directory(parent)
    _fsync_directory(source.parent)
    return target


def _entries(directory):
    """Bounded listing; a missing directory is empty."""
    if _mode(directory) is None:
        return []
    result = []
    for path in directory.iterdir():
        result.append(path)
        require(len(result) <= MAX_ENTRIES, "admission_journal",
                "Start records exceed their inventory bound; a host boot clears them.")
    return sorted(result)


def _mode(path):
    """File mode of an entry listed a moment ago; None when a concurrent start already renamed or removed it."""
    try:
        return os.lstat(path).st_mode
    except FileNotFoundError:
        return None


def _warn(line):
    sys.stderr.write(line + "\n")


def views_removable():
    """A root removal must never follow a link planted in a service-owned directory."""
    return bool(getattr(shutil.rmtree, "avoids_symlink_attacks", False))


def remove_tree(path):
    """Remove one directory tree below a root-owned parent; a path that is already gone is done.

    Staged trees can be sealed read-only, so every real directory is made writable first. A link or a file
    at the top is never followed or removed.
    """
    require(views_removable(), "admission_unsafe_removal", "This Python cannot remove directory trees safely.")
    try:
        top = os.lstat(path).st_mode
    except FileNotFoundError:
        return
    require(stat.S_ISDIR(top), "admission_obstructed", "A record path is a link or a file and is left alone.")
    def writable(directory, *, dir_fd=None):
        if os.chmod in os.supports_follow_symlinks and (dir_fd is None or os.chmod in os.supports_dir_fd):
            os.chmod(directory, 0o700, dir_fd=dir_fd, follow_symlinks=False)
        else:
            fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=dir_fd)
            try:
                os.fchmod(fd, 0o700)
            finally:
                os.close(fd)
    writable(path)
    # Resolve children against the opened parent even if a traversed name is replaced.
    for _, children, _, parent in os.fwalk(path, follow_symlinks=False):
        for name in children:
            if stat.S_ISDIR(os.stat(name, dir_fd=parent, follow_symlinks=False).st_mode):
                writable(name, dir_fd=parent)
    shutil.rmtree(path)
    _fsync_directory(path.parent)


def completed_release(attempt):
    """The release whose migrations and seeding this attempt proves complete, or None.

    A deploy reaches these phases only after both. A configuration change passes them for any release."""
    if attempt.get("phase") in ("switch", "health") and attempt.get("action") != "config":
        return attempt.get("release")
    return None


def history_pins(entry, state, keep):
    """Operation ids history cleanup never removes, besides the selected one: requested, last attempt, recovered-from."""
    pins = set(keep)
    for value in ((state.get("last_attempt") or {}).get("operation_id"), (entry.get("recovered_from") or {}).get("operation_id")):
        if value:
            pins.add(value)
    return frozenset(pins)


@dataclass(frozen=True)
class UnitRecords:
    """The one classification of a unit's start records, shared by reaper, preflight and use."""
    unit: object
    receipts: dict
    pins: dict
    views: dict
    currents: dict
    debris: tuple
    reapable: frozenset
    blocked: bool
    bases: tuple = ()
    named: frozenset = frozenset()

    def view_paths(self, identifier):
        return self.views.get(identifier, ())


@dataclass(frozen=True)
class HistoryOperation:
    identifier: str
    key: tuple
    attempt: object
    journal: bool
    owner: bool
    pinned: bool


@dataclass(frozen=True)
class HistoryRecords:
    """The one classification of an instance's operation history, shared by the pass, the bounds and use.

    `operations` holds every operation id found in `operations/` and `cleanup/`. `removable` is the finished
    ones older than the newest ATTEMPT_HISTORY, oldest first. `review_trails` are this instance's trails that
    belong to no journal or owner; `removable_trails` the unpinned ones beyond the newest ATTEMPT_HISTORY.
    `outcomes` gives the permit classifier each journal's outcome (an unreadable journal never reads as terminal).
    """
    operations: dict
    removable: tuple
    review_trails: tuple
    removable_trails: tuple
    outcomes: dict
    unreadable: int
    stray: dict
    complete: bool

    def counts(self, family):
        """(used, reclaimable) files of `journal` or `owner` records: what the next pass keeps and what it can remove."""
        gone = {item.identifier for item in self.removable}
        files = [item for item in self.operations.values() if (item.journal if family == "journal" else item.owner)]
        reclaimable = sum(1 for item in files if item.identifier in gone)
        return len(files) - reclaimable + self.stray[family], reclaimable


@dataclass(frozen=True)
class IntentRecords:
    count: int
    candidates: tuple

    def removable(self, keep):
        return tuple(item for item in self.candidates if item[1].stem not in keep)

    def usage(self, keep):
        reclaimable = len(self.removable(keep)) if keep is not None else 0
        return _block(self.count - reclaimable, reclaimable, MAX_PRIVATE_INTENTS)


@dataclass(frozen=True)
class RuntimeDirectories:
    launches: dict  # id -> launch.json mtime in nanoseconds
    unfinished: set

    def usage(self, kept):
        used = len(self.launches.keys() & kept)
        return _block(used, len(self.launches) - used, MAX_RUNTIME_RESOLUTIONS)


@dataclass(frozen=True)
class ResolutionRecords:
    kept: set
    removable: tuple
    generations: dict
    retained: set


class PartialListing(list):
    """A directory listing whose unread suffix may contain references."""


class HistoryDeadline(Exception):
    """The shared monotonic deadline elapsed between inventory phases."""


class HistoryPass:
    """One deadline across scan and removal phases, with an attempt budget per family."""
    def __init__(self, clock):
        self.clock = clock
        self.deadline = clock() + PASS_SECONDS
        self.reasons = set()
        self.notes = set()
        self.failed = 0
        self.attempts = Counter()
        self.references_complete = True

    def failure(self, error):
        self.failed += 1
        if isinstance(error, OSError):
            self.reasons.add("filesystem_error")
        elif isinstance(error, DeployError) and error.code == "admission_unsafe_removal":
            self.reasons.add("unsafe_removal")
        elif isinstance(error, DeployError) and error.code == "history_inventory_limit":
            self.reasons.add("inventory_incomplete")
        elif isinstance(error, DeployError) and error.code == "admission_busy":
            self.reasons.add("coordination_busy")
        else:
            self.reasons.add("evidence_refused")
            if isinstance(error, DeployError) and error.code == "admission_obstructed":
                self.notes.add("a link or file where a record directory belongs was left alone")

    def checkpoint(self, *, reserve=0):
        if self.clock() + reserve >= self.deadline:
            self.reasons.add("pass_limit")
            raise HistoryDeadline

    def room(self, slots):
        if any(self.attempts[slot] >= MAX_REMOVALS_PER_PASS for slot in slots):
            self.reasons.add("pass_limit")
            return False
        return True

    def attempt(self, slots, remove, item):
        self.checkpoint()
        self.attempts.update(slots)
        try:
            require(views_removable(), "admission_unsafe_removal", "This Python cannot remove history safely.")
            remove(item)
        except (OSError, DeployError) as error:
            self.failure(error)

    def remove(self, slot, items, remove):
        for item in items:
            if not self.room((slot,)):
                break
            self.attempt((slot,), remove, item)


class AdmissionStore:
    def __init__(self, host, instance_id):
        self.host = host
        self.instance_id = contract_uuid(instance_id)
        self._pass = None
        self.retiring_trails = retiring_operation_trails(host) / self.instance_id
        self.durable = host.paths.state / "admission" / self.instance_id
        self.runtime = host.paths.p("/run/foundry/admission") / self.instance_id

    @contextmanager
    def _lock(self, name="selection", *, shared=False):
        path = protected_path(self.host, self.runtime / (name + ".lock"), "file")
        protected_directory(self.host, path.parent, 0o700)
        fd = os.open(path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        try:
            deadline = time.monotonic() + 10
            while True:
                try:
                    fcntl.flock(fd, (fcntl.LOCK_SH if shared else fcntl.LOCK_EX) | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    require(time.monotonic() < deadline, "admission_busy", "Start coordination is busy; retry after reconciliation.")
                    time.sleep(.01)
            yield
        finally:
            os.close(fd)

    def _write(self, path, record):
        protected_path(self.host, path, "file")
        protected_directory(self.host, path.parent, 0o700)
        atomic_json(path, record_document(record), mode=0o600)

    def record_operation(self, attempt):
        """Lifecycle journal handoff, retaining every unresolved operation."""
        validate_attempt(attempt)
        operation = contract_uuid(attempt.get("operation_id"))
        with self._lock():
            self.require_journal_slot(operation)
            path = protected_path(self.host, self.durable / "operations" / (operation + ".json"), "file")
            protected_directory(self.host, path.parent, 0o700)
            atomic_json(path, attempt, mode=0o600)

    def _require_record_slot(self, path, code, noun):
        if _mode(path) is None:
            directory = protected_path(self.host, path.parent, "directory")
            try:
                with os.scandir(directory) as listing:
                    count = sum(1 for _ in listing)
            except FileNotFoundError:
                return
            require(count < MAX_OPERATION_RECORDS, code, self._bound_refusal(noun, count))

    def require_journal_slot(self, operation):
        self._require_record_slot(self.durable / "operations" / (contract_uuid(operation) + ".json"),
                                  "admission_journal", "operation records")

    def require_owner_slot(self, operation):
        self._require_record_slot(self.durable / "cleanup" / (contract_uuid(operation) + ".json"),
                                  "operation_cleanup", "cleanup owners")

    def _read_operation(self, path):
        """One journal, validated; None when it vanished since it was listed."""
        operation = contract_uuid(path.stem)
        try:
            attempt = read_owned(self.host, path, validate_attempt)
        except FileNotFoundError:
            return None
        except DeployError as error:
            if error.code == "admission_missing" and _mode(path) is None:
                return None
            raise
        require(attempt.get("operation_id") == operation, "admission_journal", "Operation identity mismatch.")
        return attempt

    def _read_owner(self, path):
        """One cleanup owner, validated; None when it vanished since it was listed."""
        try:
            value = read_owned(self.host, path, lambda v: v)
        except FileNotFoundError:
            return None
        except DeployError as error:
            if error.code == "admission_missing" and _mode(path) is None:
                return None
            raise
        require(isinstance(value, dict) and valid_uuid(value.get("operation_id")) and path.name == value["operation_id"] + ".json" and
                value.get("schema") == 1 and value.get("status") in OWNER_STATUSES and
                isinstance(value.get("invocation_id"), str) and re.fullmatch(r"[a-f0-9]{32}", value["invocation_id"]),
                "operation_cleanup", "Invalid cleanup evidence.")
        return value

    def _operations(self):
        directory = protected_path(self.host, self.durable / "operations", "directory")
        require(directory.exists(), "admission_journal", "Admission requires operation evidence.")
        paths = [path for path in directory.iterdir() if not unfinished_write(path)]
        require(len(paths) <= MAX_OPERATION_RECORDS, "admission_journal", self._bound_refusal("operation records", len(paths)))
        result = {}
        for path in paths:
            require(path.suffix == ".json", "admission_journal", "Unknown operation evidence.")
            attempt = self._read_operation(path)
            if attempt is not None:
                result[path.stem] = attempt
        return result

    def cleanup_status(self, operation, invocation, status):
        require(status in OWNER_STATUSES and
                isinstance(invocation, str) and re.fullmatch(r"[a-f0-9]{32}", invocation),
                "operation_cleanup", "Invalid cleanup owner state.")
        with self._lock():
            path = self.durable / "cleanup" / (contract_uuid(operation) + ".json")
            if _mode(path) is None:
                self.require_owner_slot(operation)
                if status == "reserved":
                    self.require_journal_slot(operation)
            else:
                prior = read_owned(self.host, path, lambda v: v)
                require(prior["invocation_id"] == invocation or prior["status"] == "reserved" and prior["invocation_id"] == "0" * 32,
                        "operation_cleanup", "Cleanup invocation cannot change.")
            protected_directory(self.host, path.parent, 0o700)
            atomic_json(path, {"schema": 1, "operation_id": operation, "invocation_id": invocation, "status": status}, mode=0o600)

    def cleanup_records(self):
        directory = protected_path(self.host, self.durable / "cleanup", "directory")
        if not directory.exists():
            return {}
        paths = [path for path in directory.iterdir() if not unfinished_write(path)]
        require(len(paths) <= MAX_OPERATION_RECORDS, "operation_cleanup", self._bound_refusal("cleanup owners", len(paths)))
        records = {}
        for path in paths:
            value = self._read_owner(path)
            if value is not None:
                records[value["operation_id"]] = value
        return records

    def unresolved_cleanup(self):
        """Cleanup owners that refuse every other operation of the instance until they are complete."""
        return tuple(value for value in self.cleanup_records().values() if value["status"] != "complete")

    def require_cleanup_clear(self, validation_operation=None):
        for value in self.unresolved_cleanup():
            require(value["status"] in ("reserved", "armed") and value["operation_id"] == validation_operation,
                    "operation_cleanup_pending", "An earlier operation of this instance is running, or ended without proving its result, "
                    "so nothing else can start. Inspect ACTION=status. When no operation is running, run ACTION=reconcile.")

    # Durable request history and its reference inventory, scoped to this instance.

    def _reasons(self):
        return vars(self.host).setdefault("history_reasons", {})

    def history_reason(self):
        """Why the last history pass of this instance in this process could not finish; None when it did."""
        return self._reasons().get(self.instance_id)

    def history_failed(self, reason, details=""):
        self._reasons()[self.instance_id] = reason
        if reason != "pass_limit":
            _warn(f"admission_history_incomplete: {HISTORY_REASONS[reason]}; {details}the bound is checked against what remains")

    def _bound_refusal(self, noun, count):
        return self._bound_detail(count, MAX_OPERATION_RECORDS, noun, f"the newest {ATTEMPT_HISTORY} finished operations and pinned operations")

    def _listed(self, directory):
        """At most MAX_ENTRIES entries of a directory that may be absent or change underneath; never refuses."""
        try:
            directory = protected_path(self.host, directory, "directory")
            paths = list(islice(directory.iterdir(), MAX_ENTRIES + 1))
        except FileNotFoundError:
            return []
        if len(paths) > MAX_ENTRIES:
            warning = "admission_history_truncated: a history directory exceeds its inventory bound; only part of it was examined"
            if self._pass:
                self._pass.notes.add(warning)
            else:
                _warn(warning)
            return PartialListing(sorted(paths[:MAX_ENTRIES]))
        return sorted(paths)

    @staticmethod
    def _identifier(name, suffix):
        """The UUID a record name spells, or None for any other name."""
        if not name.endswith(suffix):
            return None
        try:
            return contract_uuid(name[:len(name) - len(suffix)])
        except DeployError:
            return None

    def _history_file(self, path, reader):
        """(record, mtime) of a regular file; (None, None) when it vanished; (False, None) when it cannot be trusted."""
        try:
            info = os.lstat(path)
            if not stat.S_ISREG(info.st_mode):
                return False, None
            value = reader(path)
        except FileNotFoundError:
            return None, None
        except DeployError as error:
            if error.code == "admission_missing" and _mode(path) is None:
                return None, None
            return False, None
        except (KeyError, TypeError, ValueError):
            return False, None
        return (None, None) if value is None else (value, info.st_mtime)

    def _selected_operation(self):
        """(operation id or None, readable): a selection that exists but cannot be read pins everything."""
        try:
            selection = read_owned(self.host, self.durable / "selection.json", DeploymentSelection.parse)
        except FileNotFoundError:
            return None, True
        except DeployError as error:
            return None, error.code == "admission_missing" and _mode(self.durable / "selection.json") is None
        except (KeyError, TypeError, ValueError, OSError):
            return None, False
        return selection.admission.operation_id, True

    def begun(self, operation):
        """Whether admission moved to this operation. Before that, an operation has stopped nothing and changed no route."""
        selected, readable = self._selected_operation()
        return selected == operation or not readable

    def trail_instance(self, entry, identifier, trail):
        """Instance claiming this host-wide trail, or None when it cannot be attributed.

        A foreign claim takes precedence over local evidence, including local staging
        left over from an earlier use of the same operation ID.
        """
        from operations import staging
        local_claim = False
        for name, instance in (("owner.json", lambda v: v["instance_id"]),
                               ("request.json", lambda v: v["profile"]["instance_id"]),
                               ("release-plan.json", lambda v: v["launch"]["profile"]["instance_id"]),
                               ("prepared-release.json", lambda v: v["manifest"]["instance_id"] if "manifest" in v else None)):
            path = trail / name
            if _mode(path) is None:
                continue
            try:
                claimed = instance(read_owned(self.host, path, lambda v: v))
            except DeployError as error:
                if error.code != "admission_missing" or _mode(path) is not None:
                    raise
                continue
            except FileNotFoundError:
                continue
            except (KeyError, TypeError, ValueError):
                raise DeployError("admission_journal", "Operation trail ownership is unreadable.") from None
            if claimed is None and name == "prepared-release.json":
                continue
            if contract_uuid(claimed) != self.instance_id:
                return claimed
            local_claim = True
        if local_claim:
            return self.instance_id
        stage = staging(self.host, entry, identifier)
        if stat.S_ISDIR(_mode(stage) or 0):
            protected_path(self.host, stage, "directory")
            return self.instance_id
        return None

    def history(self, entry, pins=frozenset(), *, unreadable=False, reviews=True):
        """Classify every operation of this instance: pinned or finished, ranked newest last.

        Never calls the refusing listings, tolerates entries that vanish, skips links and names outside the
        grammar, and lists at most MAX_ENTRIES entries per directory. `pins` are the ids that stay besides the
        selected one (see history_pins); `unreadable` pins everything.
        """
        selected, readable = self._selected_operation()
        unreadable = unreadable or not readable
        complete = readable and not unreadable
        journals, owners, stray, bad = {}, {}, {"journal": 0, "owner": 0}, 0
        for family, directory, store, reader in (("journal", "operations", journals, self._read_operation),
                                                 ("owner", "cleanup", owners, self._read_owner)):
            paths = self._listed(self.durable / directory)
            complete &= not isinstance(paths, PartialListing)
            unreadable |= isinstance(paths, PartialListing)
            for path in paths:
                identifier = self._identifier(path.name, ".json")
                if identifier is None:
                    stray[family] += 1
                    continue
                value, mtime = self._history_file(path, reader)
                if value is False:
                    bad += 1
                    complete = False
                if value is not None:
                    store[identifier] = (value, mtime)
        outcomes = {identifier: value if value is not False else {"outcome": "unreadable"}
                    for identifier, (value, _) in journals.items()}
        operations = {}
        for identifier in sorted(journals.keys() | owners.keys()):
            attempt, started = journals.get(identifier, (None, None))
            owner, written = owners.get(identifier, (None, None))
            attempt, owner = attempt or None, owner or None
            stamp = attempt["started_at"] if attempt else time.strftime(
                "%Y-%m-%dT%H:%M:%SZ", time.gmtime(written if written is not None else (started or 0)))
            operations[identifier] = HistoryOperation(
                identifier, (stamp, identifier), attempt, identifier in journals, identifier in owners,
                unreadable or identifier in pins or identifier == selected
                or (identifier in journals and attempt is None) or (identifier in owners and owner is None)
                or bool(attempt and attempt["outcome"] not in TERMINAL_OUTCOMES)
                or bool(owner and owner["status"] != "complete"))
        finished = sorted((item for item in operations.values() if not item.pinned), key=lambda item: item.key)
        removable = tuple(finished[:max(len(finished) - ATTEMPT_HISTORY, 0)])
        records = HistoryRecords(operations, removable, (), (), outcomes, bad, stray, complete)
        return self._review_history(entry, records, pins) if reviews else records

    def _review_history(self, entry, records, pins, *, checkpoint=None):
        from operations import root
        selected, readable = self._selected_operation()
        complete = records.complete and readable
        if self._pass and records.complete and not readable:
            self._pass.failure(DeployError("admission_selection", "Cannot read the selected operation."))
        reviews = []
        try:
            for path in reference_entries(self.host, root(self.host), checkpoint):
                identifier = self._identifier(path.name, "")
                if identifier is None or identifier in records.operations:
                    continue
                try:
                    info = os.lstat(path)
                    if stat.S_ISDIR(info.st_mode) and self.trail_instance(entry, identifier, path) == self.instance_id:
                        reviews.append((info.st_mtime, identifier))
                except FileNotFoundError:
                    continue
                except (DeployError, OSError) as error:
                    complete = False
                    if self._pass:
                        self._pass.failure(error)
        except HistoryDeadline:
            complete = False
        except (DeployError, OSError) as error:
            complete = False
            if self._pass:
                self._pass.failure(error)
        reviews = tuple(identifier for _, identifier in sorted(reviews))
        # Every witnessed newer review proves the same lower bound even if the
        # shared listing was interrupted. Incomplete local ownership proves less.
        old = reviews[:max(len(reviews) - ATTEMPT_HISTORY, 0)] if records.complete and readable else ()
        return replace(records, review_trails=reviews, removable_trails=tuple(
            i for i in old if i not in pins and i != selected), complete=complete)

    def _complete_listing(self, directory):
        paths = self._listed(directory)
        require(not isinstance(paths, PartialListing), "admission_journal", "Incomplete history inventory; references are retained.")
        return paths

    def _trail_references(self, entry, history):
        """Read only trails attributable to this instance that still exist after history removal."""
        from operations import directory
        require(history.complete, "admission_journal", "History references are incomplete.")
        owned = set(history.operations)
        owned.update(history.review_trails)
        # An interrupted recovery can have recovery.json before its owner or request.
        recovered = (entry.get("recovered_from") or {}).get("operation_id")
        if recovered:
            owned.add(contract_uuid(recovered))
        service, configuration, resolutions = set(), set(), set()
        for index, identifier in enumerate(owned):
            if self._pass and index % 128 == 0:
                self._pass.checkpoint()
            trail = directory(self.host, identifier)
            if _mode(trail) is None:
                continue
            owner = self.trail_instance(entry, identifier, trail)
            if owner is not None and owner != self.instance_id:
                continue
            for name in ("release-plan", "request", "transition", "recovery"):
                path = protected_path(self.host, trail / (name + ".json"), "file")
                value, _ = self._history_file(path, lambda p: read_owned(self.host, p, lambda v: v))
                if value is None:
                    continue
                require(isinstance(value, dict), "admission_journal", "Invalid operation trail reference.")
                if name == "release-plan":
                    public = value["public"]
                    service.add(contract_uuid(public["private_intent_id"]))
                    if public.get("configuration_intent_id"):
                        configuration.add(contract_uuid(public["configuration_intent_id"]))
                    resolutions.add(contract_uuid(public["candidate_resolution"]))
                elif name == "request" and value.get("configuration_intent"):
                    configuration.add(contract_uuid(value["configuration_intent"]))
                elif name == "transition":
                    transition = value["transition"]
                    resolutions.update(contract_uuid(transition[key]) for key in ("candidate_resolution_id", "old_resolution_id"))
                elif name == "recovery":
                    resolutions.add(contract_uuid(value["resolution_id"]))
        return service, configuration, resolutions

    def intents(self, directory):
        paths = self._complete_listing(directory)
        removable = []
        for path in paths:
            identifier = self._identifier(path.name, ".json")
            if identifier is None:
                continue
            try:
                info = os.lstat(path)
            except FileNotFoundError:
                continue
            if stat.S_ISREG(info.st_mode):
                removable.append((info.st_mtime_ns, path))
        return IntentRecords(len(paths), tuple(sorted(removable)))

    def _bound_detail(self, count, bound, noun, keeps):
        reason = self.history_reason()
        detail = f" ({HISTORY_REASONS[reason]})" if reason else ""
        return (f"The instance holds {count} {noun} (bound {bound}); cleanup runs on new reviews and operation requests "
                f"and keeps {keeps}{detail}.")

    def require_intent_capacity(self, directory, code):
        count = self.intents(directory).count
        require(count < MAX_PRIVATE_INTENTS, code, self._bound_detail(count, MAX_PRIVATE_INTENTS, directory.name,
                "in-flight intents and intents referenced by retained operations and reviews"))

    def require_launch_slot(self, entry):
        count = len(self.runtime_resolutions(entry).launches)
        if count < MAX_RUNTIME_RESOLUTIONS:
            return
        if entry.get("recovered_from") and entry["provisioning"]["state"] != "ready":
            raise DeployError("network_inventory", f"Recovery holds {count} runtime resolutions (bound {MAX_RUNTIME_RESOLUTIONS}). "
                              "Pending recovery has no in-place cleanup action. Recreate the replacement server and repeat recovery on the empty target.")
        raise DeployError("network_inventory", self._bound_detail(count, MAX_RUNTIME_RESOLUTIONS, "runtime resolutions",
                          "selected and referenced resolutions and one renderer of the on-disk site"))

    def _uuid_directories(self, directory):
        return [path for path in self._complete_listing(directory)
                if self._identifier(path.name, "") and stat.S_ISDIR(_mode(path) or 0)]

    def runtime_resolutions(self, entry):
        launches, unfinished = {}, set()
        # Loaded listener reservations must remain readable at every physical count.
        directory = HistoryPaths(self.host, entry["name"]).runtime
        for path in reference_entries(self.host, directory, self._pass.checkpoint if self._pass else None, bounded=False):
            if not self._identifier(path.name, "") or not stat.S_ISDIR(_mode(path) or 0):
                continue
            try:
                info = os.lstat(path / "launch.json")
            except FileNotFoundError:
                unfinished.add(path.name)
                continue
            if stat.S_ISREG(info.st_mode):
                launches[path.name] = info.st_mtime_ns
        return RuntimeDirectories(launches, unfinished)

    def _resolution_keep(self, entry, runtime, referenced):
        import listeners
        selected_ids, unit_sources = set(), set()
        origins = {}
        selected = None
        selections = []
        path = protected_path(self.host, self.durable / "selection.json", "file")
        selection, _ = self._history_file(path, lambda p: read_owned(self.host, p, DeploymentSelection.parse))
        require(selection is not False, "admission_selection", "Invalid durable selection.")
        if selection is not None:
            selections.append(selection)
        if entry.get("deployment_selection"):
            selections.append(DeploymentSelection.parse(entry["deployment_selection"]))
        for selection in selections:
            require(selection.instance_id == self.instance_id, "admission_selection", "Foreign selection.")
            selected = selection.selected_resolution_id
            for identifier in (selected, selection.previous_resolution_id):
                if identifier is None:
                    continue
                selected_ids.add(identifier)
                retained = self._retained_origins(identifier)
                unit_sources.update(retained.values())
                if identifier == selected:
                    origins.update(retained)
        for path in self._complete_listing(self.host.paths.p(RUNTIME_PINS) / self.instance_id):
            if stat.S_ISDIR(_mode(path) or 0):
                unit = UnitIdentity.from_record_key(self.instance_id, path.name)
                unit_sources.update(self._scan(unit, origins.get(unit, selected), strict_liveness=True).named)
        from services import unit_generations
        on_disk, loaded = unit_generations(self.host, entry, checkpoint=self._pass.checkpoint if self._pass else None)
        installed = set(on_disk.values()) | set(loaded.values())
        unit_sources.update(ref.resolution for ref in installed)
        unit_sources.update(selected_ids)
        keep = unit_sources | referenced
        if runtime.launches:
            site = listeners.feature_site(self.host, entry)
            if _mode(site) is not None:
                text = site.read_text()
                # Prefer any existing keep; otherwise the newest exact renderer, then highest ID.
                ranked = sorted(runtime.launches, key=lambda i: (i in keep, runtime.launches[i], i), reverse=True)
                for identifier in ranked:
                    if self._pass:
                        self._pass.checkpoint()
                    inventory = listeners._feature_inventory(self.host, entry, identifier, missing=True)
                    matches = inventory is not None and listeners.renders_site(entry, inventory, text)
                    if matches:
                        keep.add(identifier)
                        break
        return selected_ids, unit_sources, keep, {ref.filename for ref in installed}

    def resolutions(self, entry, referenced, *, runtime=None):
        paths = HistoryPaths(self.host, entry["name"])
        runtime = runtime or self.runtime_resolutions(entry)
        env = paths.environment
        auxiliary = {path.name for path in self._uuid_directories(env)}
        retained = {identifier for path in self._complete_listing(self.durable / "retained")
                    if (identifier := self._identifier(path.name, ".json")) and stat.S_ISREG(_mode(path) or 0)}
        auxiliary.update(retained)
        generations = {}
        for path in reference_entries(self.host, self.durable / "generations", self._pass.checkpoint if self._pass else None):
            if self._pass:
                self._pass.checkpoint()
            if GENERATION_FILE.fullmatch(path.name) and stat.S_ISREG(_mode(path) or 0):
                record, _ = self._history_file(path, lambda p: read_owned(self.host, p, lambda v: contract_uuid(v["resolution_id"])))
                require(record is not False, "admission_journal", "Invalid unit generation.")
                if record:
                    generations.setdefault(record, []).append(path)
        auxiliary.update(generations)
        present = runtime.launches.keys() | runtime.unfinished
        selected, sources, keep, installed_files = self._resolution_keep(entry, runtime, set(referenced))
        orphan = {i for i in auxiliary if _mode(paths.runtime / i) is None}
        # A missing launch can still be referenced by a review. Only selections need
        # retained records, and only unit sources need generation records.
        stale = (orphan & (retained - selected)) | (orphan & (generations.keys() - sources))
        removable = sorted(((present | orphan) - keep) | stale, key=lambda i: (runtime.launches.get(i, -1), i))
        generations = {i: [p for p in paths if p.name not in installed_files] for i, paths in generations.items() if i not in sources}
        return ResolutionRecords(keep, tuple(removable), generations, retained - selected)

    def _unlink_record(self, path):
        if _mode(path) is not None:
            protected_path(self.host, path, "file").unlink()
            _fsync_directory(path.parent)

    def _remove_resolution(self, entry, records, identifier):
        for path in records.generations.get(identifier, ()):
            self._unlink_record(path)
        if identifier not in records.kept or identifier in records.retained:
            self._unlink_record(self.durable / "retained" / (identifier + ".json"))
        if identifier in records.kept:
            return
        paths = HistoryPaths(self.host, entry["name"])
        remove_tree(protected_path(self.host, paths.environment / identifier, "directory"))
        source = protected_path(self.host, paths.runtime / identifier, "directory")
        if _mode(source) is not None:
            remove_tree(rename_for_removal(self.host, source, paths.removing))

    def _finish_trail(self, entry, pending):
        from operations import staging
        self._remove_tree(self.runtime / "operation-pins-removing" / pending.name)
        self._remove_tree(staging(self.host, entry, pending.name))
        self._remove_tree(pending)

    def _remove_operation(self, entry, item):
        from operations import directory, staging
        identifier = item.identifier
        pending = self.retiring_trails / identifier
        trail = directory(self.host, identifier)
        local = False
        if _mode(trail) is not None:
            protected_path(self.host, trail, "directory")
            owner = self.trail_instance(entry, identifier, trail)
            require(owner is not None, "admission_journal", "An operation trail has unknown ownership.")
            local = owner == self.instance_id
        if _mode(pending) is not None:
            self._finish_trail(entry, pending)
        if local:
            pin = self.host.paths.p(RUNTIME_PINS) / OPERATION_PINS / identifier
            if _mode(pin) is not None:
                rename_for_removal(self.host, pin, self.runtime / "operation-pins-removing")
            pending = rename_for_removal(self.host, trail, self.retiring_trails)
            self._finish_trail(entry, pending)
        require(_mode(self.retiring_trails / identifier) is None, "admission_obstructed", "Trail removal is unfinished.")
        # A pin without its trail has no proven owner. Only local records may be removed.
        self._remove_tree(staging(self.host, entry, identifier))
        with self._lock():
            if item.owner:
                self._unlink_record(self.durable / "cleanup" / (identifier + ".json"))
            if item.journal:
                self._unlink_record(self.durable / "operations" / (identifier + ".json"))

    def _remove_review(self, entry, identifier):
        from operations import directory
        pending = rename_for_removal(self.host, directory(self.host, identifier), self.retiring_trails)
        self._finish_trail(entry, pending)

    def _remove_intent(self, item):
        for path, _ in self._intent_targets(item):
            self._unlink_record(path)

    def _history_targets(self, entry, identifier, *, operation=False):
        """Cheap eligibility checks precede both rename and the removal-attempt budget."""
        from operations import directory, staging
        stage = staging(self.host, entry, identifier)
        trail = directory(self.host, identifier)
        paths = [(stage, "directory")]
        if operation:
            paths.extend((path, "directory") for path in (self.retiring_trails / identifier,
                         self.runtime / "operation-pins-removing" / identifier))
        if _mode(trail) is not None:
            protected_path(self.host, trail, "directory")
            owner = self.trail_instance(entry, identifier, trail)
            require(owner is not None, "admission_obstructed", "Cannot attribute an operation trail.")
            if not operation and owner != self.instance_id:
                return []
            if owner == self.instance_id:
                paths.append((trail, "directory"))
                paths.append((self.runtime / "operation-pins-removing" / identifier, "directory"))
                if operation:
                    paths.append((self.host.paths.p(RUNTIME_PINS) / OPERATION_PINS / identifier, "directory"))
        if operation:
            paths.extend((self.durable / name / (identifier + ".json"), "file") for name in ("operations", "cleanup"))
        return paths

    def _eligible(self, paths):
        present = False
        for path, kind in paths:
            mode = _mode(path)
            if mode is None:
                continue
            require((stat.S_ISDIR if kind == "directory" else stat.S_ISREG)(mode),
                    "admission_obstructed", "A removal target is obstructed.")
            protected_path(self.host, path, kind)
            present = True
        return present

    def _intent_targets(self, item):
        _, path = item
        paths = [(path, "file")]
        if path.parent.name == "configuration-intents":
            paths.insert(0, (revision_path(path.parent.parent, path.stem), "file"))
        return paths

    def _resolution_targets(self, layout, records, identifier):
        paths = [(path, "file") for path in records.generations.get(identifier, ())]
        if identifier not in records.kept or identifier in records.retained:
            paths.append((self.durable / "retained" / (identifier + ".json"), "file"))
        if identifier not in records.kept:
            paths.extend(((layout.environment / identifier, "directory"), (layout.runtime / identifier, "directory")))
        return paths

    def _orphan_revisions(self, paths):
        result = []
        for path in reference_entries(self.host, paths.config, self._pass.checkpoint if self._pass else None):
            if not path.name.startswith("revision-"):
                continue
            identifier = paths.revision_id(path)
            if identifier and _mode(paths.intents[1] / (identifier + ".json")) is None:
                try:
                    info = os.lstat(path)
                except FileNotFoundError:
                    continue
                if stat.S_ISREG(info.st_mode):
                    result.append((info.st_mtime_ns, path))
        return result

    def _eligible_item(self, targets):
        # A known obstruction is a complete observation. An inspection error is not.
        try:
            return self._eligible(targets)
        except DeployError as error:
            if error.code != "admission_obstructed":
                raise
            self._pass.failure(error)
            return False

    def _compact_operations(self, entry, records, fold):
        budget = self._pass
        slots = ("journal", "owner")
        counts = {slot: sum(records.counts(slot)) for slot in slots}
        fullest = max(slots, key=counts.get)
        both_full = min(counts.values()) >= MAX_OPERATION_RECORDS
        # An operation holding both files spends one attempt against each directory.
        ranked = sorted(records.removable, key=lambda item: (not getattr(item, fullest),
                        both_full and not (item.journal and item.owner)))
        planned = Counter()
        candidates, versions = [], set()
        for item in ranked:
            budget.checkpoint()
            occupied = tuple(slot for slot in slots if getattr(item, slot))
            if any(planned[slot] >= MAX_REMOVALS_PER_PASS for slot in occupied):
                budget.reasons.add("pass_limit")
                if all(planned[slot] >= MAX_REMOVALS_PER_PASS for slot in slots):
                    break
                continue
            try:
                if not self._eligible_item(self._history_targets(entry, item.identifier, operation=True)):
                    continue
            except (DeployError, OSError) as error:
                budget.references_complete = False
                budget.failure(error)
                continue
            candidates.append((occupied, item))
            planned.update(occupied)
            if item.attempt and completed_release(item.attempt):
                versions.add(item.attempt["release"])
        if candidates:
            require(views_removable(), "admission_unsafe_removal", "This Python cannot remove history safely.")
        if versions:
            fold(versions)
        for occupied, item in candidates:
            budget.attempt(occupied, lambda item: self._remove_operation(entry, item), item)
        return {item.identifier for _, item in candidates}

    def _compact_local(self, entry, records, fold):
        from operations import staging
        budget = self._pass
        attempted = self._compact_operations(entry, records, fold)
        for pending in self._uuid_directories(self.retiring_trails):
            budget.checkpoint()
            if pending.name in attempted:
                continue
            item = records.operations.get(pending.name)
            occupied = tuple(k for k in ("journal", "owner") if item and getattr(item, k)) or ("reviews",)
            targets = [(p, "directory") for p in (pending, staging(self.host, entry, pending.name),
                       self.runtime / "operation-pins-removing" / pending.name)]
            try:
                if budget.room(occupied) and self._eligible_item(targets):
                    budget.attempt(occupied, lambda p: self._finish_trail(entry, p), pending)
            except (DeployError, OSError) as error:
                budget.failure(error)

    def _compact_reviews(self, entry, records):
        budget = self._pass
        for identifier in records.removable_trails:
            budget.checkpoint()
            if not budget.room(("reviews",)):
                break
            try:
                if self._eligible_item(self._history_targets(entry, identifier)):
                    budget.attempt(("reviews",), lambda i: self._remove_review(entry, i), identifier)
            except (DeployError, OSError) as error:
                budget.references_complete = False
                budget.failure(error)

    def _eligible_batch(self, items, targets):
        ready = []
        for item in items:
            self._pass.checkpoint()
            if self._eligible_item(targets(item)):
                ready.append(item)
        return ready

    def _compact_private(self, entry, history, paths, detached):
        budget = self._pass
        intents = [self.intents(path) for path in paths.intents]
        runtime = self.runtime_resolutions(entry)
        orphans = self._orphan_revisions(paths)
        if not (runtime.launches or runtime.unfinished or orphans or any(group.candidates for group in intents)
                or any(_mode(path) is not None for path in (paths.environment, self.durable / "retained",
                                                            self.durable / "generations", paths.removing))):
            return
        service, configuration, referenced = self._trail_references(entry, history)
        budget.checkpoint()
        pressure = {name: Fraction(group.count, MAX_PRIVATE_INTENTS) for name, group in zip(INTENT_DIRECTORIES, intents)}
        pressure["resolutions"] = Fraction(len(runtime.launches), MAX_RUNTIME_RESOLUTIONS)
        groups = dict(zip(INTENT_DIRECTORIES, (intents[0].removable(service), intents[1].removable(configuration))))
        for family in sorted(pressure, key=pressure.get, reverse=True):
            budget.checkpoint()
            try:
                if family == "resolutions":
                    resolutions = self.resolutions(entry, referenced, runtime=runtime)
                    # Inspect every target before taking the first launch out of inventory.
                    ids = self._eligible_batch(resolutions.removable, lambda i: self._resolution_targets(paths, resolutions, i))
                    pending = self._eligible_batch(detached, lambda p: [(p, "directory")])
                    remove = lambda i: self._remove_resolution(entry, resolutions, i)
                    budget.remove(family, (i for i in ids if i in runtime.launches), remove)
                    budget.remove(family, pending, self._remove_tree)
                    budget.remove(family, (i for i in ids if i not in runtime.launches), remove)
                else:
                    items = list(groups[family])
                    if family == "configuration-intents":
                        items.extend(sorted(item for item in orphans if paths.revision_id(item[1]) not in configuration))
                    ready = self._eligible_batch(items, self._intent_targets)
                    budget.remove(family, ready, self._remove_intent)
            except (OSError, DeployError, ValueError, KeyError, TypeError) as error:
                budget.failure(error)

    def compact_history(self, entry, pins, *, fold, clock=time.monotonic):
        """Under the host lock, retire local evidence before inspecting the shared namespace."""
        self._reasons().pop(self.instance_id, None)
        budget = self._pass = HistoryPass(clock)
        try:
            budget.checkpoint()
            records = self.history(entry, pins, reviews=False)
            if not records.complete:
                budget.failure(DeployError("admission_journal", "Incomplete local operation evidence."))
            if records.unreadable:
                budget.notes.add("unreadable or foreign operation records are kept")
            self._compact_local(entry, records, fold)
            budget.checkpoint()
            paths = HistoryPaths(self.host, entry["name"])
            detached = self._uuid_directories(paths.removing)
            # A shared scan cannot spend the last second if local, already-retired
            # runtime trees are waiting. Live launches still get first claim on a
            # resolution slot whenever the scan proves them eligible.
            records = self._review_history(entry, records, pins, checkpoint=lambda: budget.checkpoint(reserve=1 if detached else 0))
            if detached and not (records.complete and budget.references_complete):
                pending = self._eligible_batch(detached, lambda p: [(p, "directory")])
                budget.remove("resolutions", pending, self._remove_tree)
            self._compact_reviews(entry, records)
            if records.complete and budget.references_complete:
                budget.checkpoint()
                self._compact_private(entry, records, paths, detached)
        except HistoryDeadline:
            pass
        except (DeployError, OSError, KeyError, TypeError, ValueError) as error:
            budget.failure(error)
        finally:
            self._pass = None
        # HISTORY_REASONS is ordered from least to most serious.
        reason = next((key for key in reversed(HISTORY_REASONS) if key in budget.reasons), None)
        details = "; ".join(sorted(budget.notes))
        if reason and reason != "pass_limit":
            self.history_failed(reason, f"{budget.failed} failed; " + (details + "; " if details else ""))
        else:
            if reason:
                self.history_failed(reason)
            if details:
                _warn("admission_history_kept: " + details)

    def _remove_tree(self, path):
        mode = _mode(path)
        if mode is not None:
            require(stat.S_ISDIR(mode), "admission_obstructed", "A link or file where a record directory belongs was left alone.")
            remove_tree(protected_path(self.host, path, "directory"))

    def _deployment(self, resolution):
        from contracts import Deployment, canonical_digest
        entry = self.host.read_registry()["instances"][self.instance_id]
        path = self.host.paths.opt(entry["name"]) / "runtime" / resolution.id / "launch.json"
        launch = read_owned(self.host, path, lambda value: value)
        deployment = Deployment.parse(launch["deployment"])
        require(deployment.instance_id == self.instance_id
                and canonical_digest(record_document(deployment)) == resolution.deployment_sha256,
                "admission_selection", "Deployment differs from the selected runtime resolution.")
        return deployment

    def _units(self, resolution):
        return {spec.identity for spec in self._deployment(resolution).units}

    def _matching(self, selection, resolution):
        from contracts import unit_selection_identities
        a = selection.admission
        units = self._units(resolution)
        require(selection.instance_id == self.instance_id and a.resolution_id == resolution.id
                and a.deployment_sha256 == resolution.deployment_sha256
                and a.private_revision == resolution.private_revision
                and set(unit_selection_identities(self.instance_id, selection.enabled_roles)) <= units
                and set(unit_selection_identities(self.instance_id, selection.maintenance_holds)) <= units,
                "admission_selection", "Admission does not match the selected runtime resolution.")

    def begin(self, selection, resolution):
        """Call after recording intent, before any stop/migration/selection effect."""
        selection = DeploymentSelection.parse(record_document(selection))
        resolution = RuntimeResolution.parse(record_document(resolution))
        self._matching(selection, resolution)
        require(selection.admission.disposition is AdmissionDisposition.PENDING,
                "admission_pending_required", "Transitions must revoke committed admission first.")
        with self._lock():
            operations = self._operations()
            require(selection.admission.operation_id in operations and
                    operations[selection.admission.operation_id]["outcome"] == "running",
                    "admission_journal", "Pending admission requires durable running intent.")
            # Any crash between these writes fails closed through the journal or mismatch.
            self._write(self.durable / "selection.json", selection)
            self._write(self.durable / "resolution.json", resolution)

    def reopen(self, operation, resolution):
        """Give an ended operation its pending selection back when it crashed between two of the selection writes."""
        with self._lock():
            selection = read_owned(self.host, self.durable / "selection.json", DeploymentSelection.parse)
            require(selection.admission.operation_id == operation, "admission_selection",
                    "The selection belongs to another operation.")
            pending = replace(selection, admission=replace(selection.admission, disposition=AdmissionDisposition.PENDING))
            self._matching(pending, resolution)
            path = self.durable / "resolution.json"
            # The first release of an instance has no earlier one.
            if not path.exists() or read_owned(self.host, path, RuntimeResolution.parse) != resolution:
                self._write(path, resolution)
            if pending != selection:
                self._write(self.durable / "selection.json", pending)

    def record_boot_closure(self, evidence):
        with self._lock():
            self._record_boot_closure_locked(evidence)

    def invalidate_boot_closure_locked(self):
        path = protected_path(self.host, self.runtime / "boot.json", "file")
        path.unlink(missing_ok=True)
        _fsync_directory(path.parent)

    def _record_boot_closure_locked(self, evidence):
        evidence = ClosureEvidence.parse(record_document(evidence))
        require(evidence.boot_id == boot_id(self.host) and
                evidence.stage is ClosureStage.APPLICATION_CLOSED and
                all(u.instance_id == self.instance_id for u in evidence.units),
                "admission_closed_required", "Boot preparation requires complete current-boot closure.")
        self._write(self.runtime / "boot.json", evidence)

    @staticmethod
    def _failed_maintenance(attempt):
        return attempt.get("outcome") == "failed" and attempt.get("maintenance_action") in ("down", "up")

    def maintainable(self):
        """Maintenance needs a completed selection, or its own failed attempt to retry."""
        try:
            selected, _ = self._selection()
        except DeployError as error:
            if error.code != "admission_selection":
                raise
            return False  # A crash between the two selection writes, which ACTION=reconcile completes.
        return (selected.admission.disposition is AdmissionDisposition.COMMITTED
                or self._failed_maintenance(self._operations().get(selected.admission.operation_id, {})))

    def retain_units(self, old, candidate, names, operation_id):
        """Freeze unchanged per-role origins before selecting a partial transition."""
        from contracts import canonical_digest
        from contracts import unit_selection_names
        selected, resolution = self._selection()
        attempts = self._operations()
        previous = self._retained_records(resolution)
        attempt = attempts.get(selected.admission.operation_id, {})
        retry_maintenance = (selected.admission.disposition is AdmissionDisposition.PENDING
                             and self._failed_maintenance(attempt) and set(names) <= previous.keys())
        require(resolution == old.resolution and
                (selected.admission.disposition is AdmissionDisposition.COMMITTED or retry_maintenance),
                "admission_retained", "Only committed units or unchanged origins of cleaned maintenance can be retained.")
        self.require_cleanup_clear(operation_id)
        require((attempt.get("outcome") in ("succeeded", "reconciled") or retry_maintenance)
                and all(key == operation_id or value["outcome"] in TERMINAL_OUTCOMES
                        for key, value in attempts.items()), "admission_journal", "Retained selection has unresolved operations.")
        closure = read_owned(self.host, self.runtime / "boot.json", ClosureEvidence.parse)
        result = {}
        for name in sorted(names):
            require(old.specs[name] == candidate.specs[name]
                    and tuple(e for e in old.resolution.endpoints if e.role == name.role and e.ordinal == name.ordinal) ==
                        tuple(e for e in candidate.resolution.endpoints if e.role == name.role and e.ordinal == name.ordinal)
                    and tuple(e.sha256 for e in old.resolution.environments if e.role == name.role) ==
                        tuple(e.sha256 for e in candidate.resolution.environments if e.role == name.role),
                    "admission_retained", "Retained effective inputs changed.")
            prior = previous.get(name)
            require(old.specs[name].identity in closure.units or prior is not None,
                    "admission_retained", "Retained closure evidence is missing.")
            evidence = closure if old.specs[name].identity in closure.units else ClosureEvidence.parse(prior["closure"])
            require(evidence.boot_id == boot_id(self.host) and evidence.stage is ClosureStage.APPLICATION_CLOSED,
                    "admission_retained", "Retained units need current-boot closure.")
            from release import service
            observed = service(self.host, old.units[name])
            # The network owner compares retained process identities once the admission is pending.
            require(observed["ActiveState"] in ("active", "inactive", "failed"), "admission_retained",
                    "A unit outside this operation is starting or restarting; stop it or operate on every role.")
            invocation = None
            if observed["ActiveState"] == "active":
                invocation_id = observed.get("InvocationID", "")
                receipt = self.runtime / "admitted" / name.record_key / (invocation_id + ".json")
                current = read_owned(self.host, receipt, HelperInvocation.parse)
                require(current.unit == old.specs[name].identity
                        and current.unit_spec_sha256 == canonical_digest(record_document(old.specs[name]))
                        and str(current.process.pid) == observed["MainPID"] and executor_alive(self.host, current.process),
                        "admission_retained", "Retained workload has no matching live admitted invocation.")
                invocation = record_document(current)
            result[name] = {"resolution_id": prior["resolution_id"] if prior else resolution.id,
                            "invocation": invocation,
                            "unit_spec_sha256": canonical_digest(record_document(old.specs[name])),
                            "closure": record_document(evidence)}
        path = self.durable / "retained" / (candidate.resolution.id + ".json")
        protected_directory(self.host, path.parent, 0o700)
        require(not path.exists(), "admission_retained", "Retained origins are immutable.")
        atomic_json(path, {"deployment_sha256": candidate.resolution.deployment_sha256, "roles": dict(zip(unit_selection_names(result), result.values()))}, mode=0o600)

    def _retained_records(self, resolution):
        path = protected_path(self.host, self.durable / "retained" / (resolution.id + ".json"), "file")
        if _mode(path) is None:
            return {}
        record = read_owned(self.host, path, lambda value: value)
        from contracts import unit_selection_identities
        require(record.get("deployment_sha256") == resolution.deployment_sha256
                and isinstance(record.get("roles"), dict) and set(unit_selection_identities(self.instance_id, record["roles"])) <= self._units(resolution),
                "admission_retained", "Retained origins differ from the selected deployment.")
        return dict(zip(unit_selection_identities(self.instance_id, record["roles"]), record["roles"].values()))

    def origins(self, resolution):
        """The earlier record of each unit that has kept running since then."""
        return {name: record["resolution_id"] for name, record in self._retained_records(resolution).items()}

    def retained_origin(self, invocation, resolution):
        record = self._retained_records(resolution).get(invocation.unit)
        if record is None or record["resolution_id"] != invocation.resolution_id:
            return None
        return self.retained_closure(record, invocation.unit_spec_sha256)

    @staticmethod
    def retained_closure(record, spec_sha256):
        if record["unit_spec_sha256"] != spec_sha256:
            return None
        return ClosureEvidence.parse(record["closure"])

    def retained_invocation(self, invocation, resolution):
        """Pending continuity belongs to one existing workload, never to a role name."""
        record = self._retained_records(resolution).get(invocation.unit)
        if record is None or record.get("invocation") != record_document(invocation):
            return None
        receipt = self._receipt(invocation)
        if (not receipt.exists() or read_owned(self.host, receipt, HelperInvocation.parse) != invocation
                or not executor_alive(self.host, invocation.process)):
            return None
        return self.retained_origin(invocation, resolution)

    def issue_permit(self, permit, evidence):
        permit = ValidationPermit.parse(record_document(permit))
        evidence = ClosureEvidence.parse(record_document(evidence))
        with self._lock():
            selection, resolution = self._selection()
            permit.require_closure(evidence, resolution)
            self._validation(selection, permit)
            require(all(u.instance_id == self.instance_id for u in permit.units),
                    "admission_selection", "Permit belongs to another instance.")
            # Permit identity is create-only: reissuing it must never replenish claims.
            directory = protected_path(self.host, self.runtime / "permits" / permit.id, "directory")
            require(not directory.exists(), "admission_permit_exists", "Validation permit already exists.")
            self._reap_permits(self._operations())
            require(len(self._permit_directories()) < MAX_PERMITS, "admission_retained",
                    f"The instance holds {MAX_PERMITS} validation permits (bound {MAX_PERMITS}) of unfinished operations. "
                    "Run ACTION=reconcile for the unfinished operation, or reboot the host.")
            protected_directory(self.host, directory, 0o700)
            self._write(directory / "closure.json", evidence)
            self._write(directory / "permit.json", permit)

    def revoke_permit(self, permit_id):
        """Retain claims/identity so revocation can never replenish an allowance."""
        with self._lock():
            path = protected_path(self.host, self.runtime / "permits" / contract_uuid(permit_id) / "permit.json", "file")
            if path.exists():
                path.unlink()
                _fsync_directory(path.parent)

    def _selection(self):
        selection = read_owned(self.host, self.durable / "selection.json", DeploymentSelection.parse)
        resolution = read_owned(self.host, self.durable / "resolution.json", RuntimeResolution.parse)
        self._matching(selection, resolution)
        return selection, resolution

    def selection_interrupted(self):
        """The selected operation ended between the writes of its selection. Its cleanup or reconciliation completes them."""
        try:
            self._selection()
        except DeployError as error:
            selected, _ = self._selected_operation()
            if error.code != "admission_selection" or all(value["operation_id"] != selected for value in self.unresolved_cleanup()):
                raise
            return True
        return False

    def commit(self):
        """Publish only after the lifecycle owner durably records successful completion."""
        with self._lock():
            selection, _ = self._selection()
            self._completed(selection)
            self._write(self.durable / "selection.json", replace(selection, admission=replace(
                selection.admission, disposition=AdmissionDisposition.COMMITTED)))

    def _completed(self, selection):
        operations = self._operations()
        selected = operations.get(selection.admission.operation_id)
        require(selected and selected["outcome"] in ("succeeded", "reconciled") and
                all(a["outcome"] in TERMINAL_OUTCOMES for a in operations.values()),
                "admission_journal", "Completion is unproven or a transition remains unresolved.")

    def _validation(self, selection, permit):
        operations = self._operations()
        attempt = operations.get(permit.operation_id)
        require(selection.admission.disposition is AdmissionDisposition.PENDING and
                selection.admission.operation_id == permit.operation_id and
                selection.selected_resolution_id == permit.resolution_id and
                permit.boot_id == boot_id(self.host) and executor_alive(self.host, permit.executor) and
                attempt and attempt["outcome"] == "running" and attempt["phase"] in VALIDATION_PHASES and
                all(key == permit.operation_id or a["outcome"] in TERMINAL_OUTCOMES
                    for key, a in operations.items()),
                "admission_permit_invalid", "Validation requires a live owner in the permitted journal phase.")

    def boot_closure(self):
        return read_owned(self.host, self.runtime / "boot.json", ClosureEvidence.parse)

    def boot_closed(self):
        """Whether this boot has a closure record. Without one no unit can start, and none can be kept."""
        return _mode(protected_path(self.host, self.runtime / "boot.json", "file")) is not None

    @staticmethod
    def require_boot_scope(evidence, boot, resolution, unit, continuation):
        if unit not in evidence.units and continuation is not None:
            evidence = continuation
        require(evidence.boot_id == boot and evidence.stage is ClosureStage.APPLICATION_CLOSED and
                (evidence.candidate_resolution_id == resolution.id or evidence == continuation) and unit in evidence.units and
                {e for e in resolution.endpoints if e.role == unit.role and e.ordinal == unit.ordinal} <= set(evidence.endpoints),
                "admission_boot_required", "Scoped boot preparation is missing or stale.")

    def _authorize(self, invocation, permit_id):
        selection, resolution = self._selection()
        require(permit_id is not None or not (self.durable / "configuration-hold.json").exists(),
                "configuration_held", "Current private configuration is held pending a validated correction.")
        origin = self.retained_origin(invocation, resolution)
        retained = self.retained_invocation(invocation, resolution) if permit_id is None else None
        self.require_cleanup_clear(selection.admission.operation_id if permit_id is not None or retained is not None else None)
        unit = invocation.unit
        from contracts import unit_selection_identities
        from topology import instance_units
        from feature_maintenance import marker_path
        entry = self.host.read_registry()["instances"][self.instance_id]
        units = instance_units(entry)
        require(not self.host.paths.p(marker_path(unit)).exists(), "maintenance_held", "This copy is held for maintenance.")
        require(invocation.boot_id == boot_id(self.host) and unit.instance_id == self.instance_id and
                (invocation.resolution_id == resolution.id or origin is not None) and unit in units and unit.role in resolution.roles and
                unit not in unit_selection_identities(self.instance_id, selection.maintenance_holds),
                "admission_denied", "Start identity is stale, unselected or held.")
        continuation = origin if selection.admission.disposition is AdmissionDisposition.COMMITTED else retained
        self.require_boot_scope(self.boot_closure(), invocation.boot_id, resolution, unit, continuation)
        if selection.admission.disposition is AdmissionDisposition.COMMITTED or retained is not None:
            from services import enabled_units
            require(permit_id is None and unit in enabled_units(self.host, {unit: units[unit]}),
                    "admission_denied", "Committed starts must be enabled.")
            if selection.admission.disposition is AdmissionDisposition.COMMITTED:
                self._completed(selection)
        else:
            directory = self.runtime / "permits" / contract_uuid(permit_id)
            permit = read_owned(self.host, directory / "permit.json", ValidationPermit.parse)
            closure = read_owned(self.host, directory / "closure.json", ClosureEvidence.parse)
            require(permit.id == permit_id and unit in permit.units, "admission_denied", "Unit has no validation allowance.")
            permit.require_closure(closure, resolution)
            self._validation(selection, permit)
        return resolution

    def admit(self, invocation, *, permit_id=None):
        invocation = HelperInvocation.parse(record_document(invocation))
        with self._lock(shared=True), self._lock("unit-" + invocation.unit.record_key):
            # Before _authorize on purpose: a refused start still frees what earlier starts left.
            # Removing a large view runs under the shared instance lock; an exclusive writer may report admission_busy meanwhile.
            self.reap_exited(invocation)
            resolution = self._authorize(invocation, permit_id)
            self.reap_bases(invocation, resolution)
            if permit_id is not None:
                claim = protected_path(self.host, self.runtime / "permits" / permit_id /
                                       (invocation.unit.record_key + ".claim"), "file")
                if claim.exists():
                    require(claim.read_text() == invocation.process.invocation_id,
                            "admission_allowance_used", "Validation allowance belongs to an earlier invocation.")
                else:
                    atomic_write(claim, invocation.process.invocation_id, mode=0o600)
            receipt = self._receipt(invocation)
            if receipt.exists():
                require(read_owned(self.host, receipt, HelperInvocation.parse) == invocation,
                        "admission_invocation", "Invocation identity cannot change between helper phases.")
            else:
                held = len(self._receipt_entries(invocation.unit))
                require(held < MAX_ADMITTED_INVOCATIONS, "admission_retained",
                        f"Unit {invocation.unit.record_key} holds {held} admission receipts (bound {MAX_ADMITTED_INVOCATIONS}) "
                        "of executors that cannot be proven exited. Reboot the host to clear them.")
                self._write(receipt, invocation)
            return resolution

    def _receipt(self, invocation):
        return self.runtime / "admitted" / invocation.unit.record_key / (invocation.process.invocation_id + ".json")

    def bind_workload(self, invocation, process, *, permit_id=None):
        """Transfer the admitted helper receipt to its observed systemd MainPID."""
        require(process.invocation_id == invocation.process.invocation_id,
                "admission_invocation", "Workload belongs to another service invocation.")
        with self.preparation(invocation, permit_id=permit_id):
            self._write(self._receipt(invocation), replace(invocation, process=process))

    @contextmanager
    def preparation(self, invocation, *, permit_id=None):
        """Recheck a granted invocation without claiming another start allowance."""
        invocation = HelperInvocation.parse(record_document(invocation))
        with self._lock(shared=True), self._lock("unit-" + invocation.unit.record_key):
            resolution = self._authorize(invocation, permit_id)
            require(read_owned(self.host, self._receipt(invocation), HelperInvocation.parse) == invocation,
                    "admission_invocation", "Preparation requires the admitted invocation.")
            if permit_id is not None:
                claim = protected_path(self.host, self.runtime / "permits" / permit_id /
                                       (invocation.unit.record_key + ".claim"), "file")
                require(claim.exists() and claim.read_text() == invocation.process.invocation_id,
                        "admission_allowance_used", "Preparation must use its already-claimed allowance.")
            yield resolution

    def admitted_since_boot(self):
        """Whether a unit of this instance holds a start receipt. No receipt survives a boot."""
        root = protected_path(self.host, self.runtime / "admitted", "directory")
        return any(RECEIPT_ENTRY.fullmatch(path.name) for directory in _entries(root)
                   for path in _entries(protected_path(self.host, directory, "directory")))

    def _receipt_entries(self, unit):
        directory = protected_path(self.host, self.runtime / "admitted" / unit.record_key, "directory")
        return [path for path in _entries(directory) if RECEIPT_ENTRY.fullmatch(path.name)]

    def _refused(self, unit):
        raise DeployError("admission_journal", f"Admission evidence of unit {unit.record_key} is unreadable or foreign. "
                          "A host boot clears it.")

    def _record(self, path, parser, unit, identifier):
        """Parse one start record; None when it vanished, a refusal when it matches the grammar but is not ours."""
        try:
            if not stat.S_ISREG(os.lstat(path).st_mode):
                self._refused(unit)
        except FileNotFoundError:
            return None
        try:
            record = read_owned(self.host, path, parser)
        except FileNotFoundError:
            return None
        except (DeployError, KeyError, TypeError, ValueError) as error:
            if isinstance(error, DeployError) and error.code == "admission_missing" and _mode(path) is None:
                return None
            self._refused(unit)
        if record.unit != unit or record.process.invocation_id != identifier:
            self._refused(unit)
        return record

    def _view_bases(self, unit):
        """Resolution bases as remove_copy_runtime enumerates them; other names are not views."""
        from services import ServicePaths
        root = protected_path(self.host, self.host.paths.p("/run/foundry/services/" + unit.instance_id), "directory")
        names = _entries(root)
        bases = []
        for path in names:
            try:
                identifier = contract_uuid(path.name)
            except DeployError:
                continue
            base = self.host.paths.p(ServicePaths.for_unit(unit, identifier).base)
            if _mode(base) is not None:
                bases.append((identifier, protected_path(self.host, base, "directory")))
        return bases

    def _scan(self, unit, resolution_id, calling=None, *, tolerant=False, strict_liveness=False):
        """Classify every start record of one unit: reapable, retained, debris or refused.

        An invocation is reapable when it is not the caller and its receipt (or, with no receipt, its pin)
        names an executor that is gone. Systemd never starts a unit while an invocation of it is alive, so at an
        `admit` no other live invocation of this unit exists under any resolution. The liveness read is a second
        barrier; it does not cover the window between `admit` and `bind_workload`, when the receipt still names
        the exited admit helper: only that systemd ordering covers it, and the acceptance loop is its proof.
        A view stays only while it is `current` in the base of `resolution_id`: a retained unit starts under its
        origin resolution, which is then the resolution of the start in question.
        A record of another boot names an executor that no longer exists, whatever its pid reads now.
        """
        boot = boot_id(self.host)
        receipts, debris = {}, []
        for path in _entries(protected_path(self.host, self.runtime / "admitted" / unit.record_key, "directory")):
            if RECEIPT_ENTRY.fullmatch(path.name):
                receipts[path.stem] = path
            else:
                mode = _mode(path)
                if mode is not None and not stat.S_ISDIR(mode):
                    debris.append(path)
        pins = {path.stem: path for path in _entries(protected_path(
                    self.host, self.host.paths.p(RUNTIME_PINS) / self.instance_id / unit.record_key, "directory"))
                if RECEIPT_ENTRY.fullmatch(path.name)}
        views, currents = {}, {}
        bases = self._view_bases(unit)
        for resolution, base in bases:
            link = base / "current"
            if stat.S_ISLNK(_mode(link) or 0):
                target = CURRENT_VIEW.fullmatch(os.readlink(link))
                if target:
                    currents[resolution] = target.group(1)
            invocations = base / "invocations"
            for path in _entries(protected_path(self.host, invocations, "directory")):
                match = VIEW_ENTRY.fullmatch(path.name)
                mode = _mode(path) if match else None
                if mode is not None:
                    if not stat.S_ISDIR(mode):
                        if tolerant:
                            continue
                        self._refused(unit)
                    views.setdefault(match.group(2), []).append((resolution, path))
        removable = views_removable()
        reapable, blocked, named = set(), False, set()
        for identifier in sorted((set(receipts) | set(pins) | set(views)) - {calling}):
            try:
                record = None
                if identifier in receipts:
                    record = self._record(receipts[identifier], HelperInvocation.parse, unit, identifier)
                if record is None and identifier in pins:
                    record = self._record(pins[identifier], lambda value: HelperInvocation.parse(value["helper"]),
                                          unit, identifier)
            except DeployError as error:
                if not tolerant or error.code != "admission_journal":
                    raise
                continue
            mine = views.get(identifier, ())
            if record is None:
                # Without a receipt or pin only an unfinished removal of this reaper is provably ours.
                if mine and all(path.name.startswith(".reaping-") for _, path in mine):
                    reapable.add(identifier)
            elif (record.boot_id == boot and executor_alive(self.host, record.process, strict=strict_liveness)
                  or currents.get(resolution_id) == identifier):
                named.add(record.resolution_id)
                continue
            elif mine and not removable:
                blocked = True
                named.add(record.resolution_id)
            else:
                reapable.add(identifier)
        return UnitRecords(unit, receipts, pins, {k: tuple(v) for k, v in views.items()}, currents,
                           tuple(debris), frozenset(reapable), blocked, tuple(bases), frozenset(named))

    def reap_exited(self, invocation):
        """Remove the receipt, pin and view of every earlier invocation of this unit that has exited.

        Call under the unit lock. Order per invocation (every prefix is readable by every reader): rename
        the view to `.reaping-<id>`, remove it, unlink the receipt, unlink the pin.
        """
        calling = invocation.process.invocation_id
        try:
            records = self._scan(invocation.unit, invocation.resolution_id, calling)
            self._reap(records)
        except OSError:
            _warn("admission_reap_incomplete: earlier start records could not be removed; the start bound is checked against what remains")
            return ()
        if records.blocked:
            _warn("admission_views_kept: this Python cannot remove views safely; earlier invocation views are kept")
        return tuple(sorted(records.reapable))

    def _reap(self, records):
        for identifier in sorted(records.reapable):
            for _, view in sorted(records.view_paths(identifier), key=lambda item: not item[1].name.startswith(".reaping-")):
                pending = view if view.name.startswith(".reaping-") else view.with_name(".reaping-" + identifier)
                if pending is not view:
                    os.rename(view, pending)
                    _fsync_directory(view.parent)
                shutil.rmtree(pending)
                _fsync_directory(view.parent)
            for path in (records.receipts.get(identifier), records.pins.get(identifier)):
                if path is not None:
                    path.unlink(missing_ok=True)
                    _fsync_directory(path.parent)
        for path in records.debris:
            path.unlink(missing_ok=True)
        if records.debris:
            _fsync_directory(records.debris[0].parent)

    def _retained_origins(self, resolution_id, unit=None):
        """Original unit resolutions recorded for this selection."""
        from contracts import unit_selection_identities
        path = protected_path(self.host, self.durable / "retained" / (contract_uuid(resolution_id) + ".json"), "file")
        record, _ = self._history_file(path, lambda p: read_owned(self.host, p, lambda value: value))
        if record is None:
            return {}
        require(isinstance(record, dict), "admission_journal", "Invalid retained unit origins.")
        roles = record["roles"]
        return {identity: contract_uuid(value["resolution_id"])
                for identity, value in zip(unit_selection_identities(self.instance_id, roles), roles.values())
                if unit is None or identity == unit}

    def _origin_resolutions(self, unit, resolution_id):
        return set(self._retained_origins(resolution_id, unit).values())

    def reap_bases(self, invocation, resolution):
        """Remove the `/run` base of every older resolution of this unit that nothing alive can name.

        Call under the unit lock after `_authorize`. A base stays when its resolution is the caller's, the
        selected one, an origin of the unit in the retained record of the selected or the previous resolution,
        names a record `_scan` kept, or holds a view of an invocation `_scan` kept. An unreadable or tampered
        retained record keeps every base. A reboot drops every base; `boot` and `install_units` recreate only
        the caller's, selected and origin bases. A partly removed base is read by `_scan` as it is and finished
        by the next admit. One base that cannot be removed does not stop the next: each candidate fails alone,
        and at most `MAX_BASES_REAPED` removals and twice as many candidates are handled per admit. A failure
        never fails the admit.
        """
        if not views_removable():
            return 0
        unit = invocation.unit
        removed = examined = failed = 0
        try:
            selection, _ = self._selection()
            records = self._scan(unit, invocation.resolution_id, invocation.process.invocation_id)
            keep = {invocation.resolution_id, resolution.id} | records.named | self._origin_resolutions(unit, resolution.id)
            if selection.previous_resolution_id is not None:
                keep |= self._origin_resolutions(unit, selection.previous_resolution_id)
            keep |= {viewed for identifier, views in records.views.items() if identifier not in records.reapable
                     for viewed, _ in views}
        except (DeployError, OSError, KeyError, TypeError, ValueError):
            _warn("admission_bases_kept: older resolution bases could not be removed; the start continues")
            return 0
        for candidate, base in records.bases:
            if candidate in keep:
                continue
            if removed == MAX_BASES_REAPED or examined == 2 * MAX_BASES_REAPED:
                break
            examined += 1
            directory = base.parent
            try:
                if not all(stat.S_ISDIR(info.st_mode) for info in (os.lstat(directory), os.lstat(base))):
                    continue
                try:
                    shutil.rmtree(base)
                except FileNotFoundError:
                    pass
                try:
                    _fsync_directory(directory)
                except FileNotFoundError:
                    continue
                removed += 1
                try:
                    os.rmdir(directory)
                except OSError as error:
                    if error.errno not in (errno.ENOTEMPTY, errno.EEXIST, errno.ENOENT):
                        raise
                else:
                    _fsync_directory(directory.parent)
            except FileNotFoundError:
                continue
            except OSError:
                failed += 1
        if failed:
            _warn("admission_bases_kept: older resolution bases could not be removed; the start continues")
        return removed

    def _permit_directories(self):
        directory = protected_path(self.host, self.runtime / "permits", "directory")
        result = []
        for path in _entries(directory):
            try:
                contract_uuid(path.name)
            except DeployError:
                continue
            result.append(path)
        return result

    def _permit_scan(self, operations):
        """Permit directories whose operation is terminal or absent (or that hold no evidence) are reapable.

        An absent operation is a removed finished one: issue_permit validates against a running journal that
        record_operation wrote first, so a permit can never name an operation that never had a journal.
        A permit whose evidence cannot be read names no operation and is retained.
        """
        active = self.runtime / "active-permit"
        active = active.read_text() if active.exists() else None
        reapable, retained = [], []
        for path in self._permit_directories():
            mode = _mode(path)
            if mode is None:
                continue
            if path.name == active or not stat.S_ISDIR(mode):
                retained.append(path)
                continue
            operation = None
            for name, parser in (("permit.json", ValidationPermit.parse), ("closure.json", ClosureEvidence.parse)):
                if (path / name).exists():
                    try:
                        operation = read_owned(self.host, path / name, parser).operation_id
                    except (DeployError, KeyError, TypeError, ValueError):
                        pass
                    break
            else:
                reapable.append(path)
                continue
            if operation is not None and (operation not in operations or operations[operation]["outcome"] in TERMINAL_OUTCOMES):
                reapable.append(path)
            else:
                retained.append(path)
        return reapable, retained

    def _reap_permits(self, operations):
        """A terminal operation can never validate a permit again, so claims no longer matter."""
        try:
            for path in self._permit_scan(operations)[0]:
                (path / "permit.json").unlink(missing_ok=True)
                _fsync_directory(path)
                names = sorted(entry.name for entry in path.iterdir())
                for name in sorted(names, key=lambda item: item == "closure.json"):
                    (path / name).unlink()
                _fsync_directory(path)
                path.rmdir()
                _fsync_directory(path.parent)
        except OSError:
            _warn("admission_reap_incomplete: earlier permits could not be removed; the permit bound is checked against what remains")

    def require_start_capacity(self, inventory, starting, *, new_cleanup_owner=False):
        """Refuse before anything is stopped when a later start would meet a bound after reaping."""
        from runtime_config import MAX_SERVICE_VIEWS
        from topology import ExecutableRole
        if new_cleanup_owner:
            owners = self.cleanup_records()
            require(len(owners) < MAX_OPERATION_RECORDS, "operation_cleanup", self._bound_refusal("cleanup owners", len(owners)))
        for unit in sorted(starting, key=lambda item: item.record_key):
            records = self._scan(unit, inventory.resolution.id)
            held = [path for identifier, path in records.receipts.items() if identifier not in records.reapable]
            require(len(held) < MAX_ADMITTED_INVOCATIONS, "admission_retained",
                    f"Unit {unit.record_key} holds {len(held)} admission receipts (bound {MAX_ADMITTED_INVOCATIONS}) "
                    "of executors that cannot be proven exited. Reboot the host to clear them.")
            if isinstance(inventory.roles[unit.role], ExecutableRole):
                views = [1 for identifier, items in records.views.items() if identifier not in records.reapable
                         for resolution, _ in items if resolution == inventory.resolution.id]
                require(len(views) < MAX_SERVICE_VIEWS, "service_preparation_retained",
                        f"Unit {unit.record_key} holds {len(views)} prepared views (bound {MAX_SERVICE_VIEWS}) "
                        "of executors that cannot be proven exited. Reboot the host to clear them.")
        if starting:
            operations = self._operations() if (self.durable / "operations").exists() else {}
            retained = self._permit_scan(operations)[1]
            require(len(retained) < MAX_PERMITS, "admission_retained",
                    f"The instance holds {len(retained)} validation permits (bound {MAX_PERMITS}) of unfinished operations; "
                    "Run ACTION=reconcile for the unfinished operation, or reboot the host.")


def _block(used, reclaimable, bound):
    return {"used": used, "reclaimable": reclaimable, "bound": bound}


def use(host, instance_id, inventory):
    """What each start bound holds, by the classifier the reaper and the preflight use."""
    from runtime_config import MAX_SERVICE_VIEWS
    store = AdmissionStore(host, instance_id)
    entry = host.read_registry()["instances"][instance_id]
    try:
        pins, unreadable = history_pins(entry, host.load_state(entry), ()), False
    except (DeployError, OSError):
        pins, unreadable = frozenset(), True
    directory = host.paths.instance_config(entry["name"])
    intents = [store.intents(directory / name) for name in INTENT_DIRECTORIES]
    runtime = store.runtime_resolutions(entry)
    private_history = bool(runtime.launches or any(records.candidates for records in intents))
    history = store.history(entry, pins, unreadable=unreadable, reviews=private_history)
    units = {}
    for unit in sorted(inventory.units, key=lambda item: item.record_key):
        records = store._scan(unit, inventory.resolution.id, tolerant=True)
        used = [i for i in records.receipts if i not in records.reapable]
        retained, reclaimable = {}, 0
        for identifier, items in records.views.items():
            for resolution, _ in items:
                if identifier in records.reapable:
                    reclaimable += 1
                else:
                    retained[resolution] = retained.get(resolution, 0) + 1
        units[unit.record_key] = {
            "receipts": _block(len(used), len(records.receipts) - len(used), MAX_ADMITTED_INVOCATIONS),
            "views": _block(max(retained.values(), default=0), reclaimable, MAX_SERVICE_VIEWS)}
    reapable, retained = store._permit_scan(history.outcomes)
    if history.complete and private_history:
        service, configuration, referenced = store._trail_references(entry, history)
    else:
        service = configuration = referenced = None
    kept = runtime.launches.keys()
    runtime_usage = runtime.usage(kept)
    if runtime.launches and referenced is not None:
        try:
            _, _, kept, _ = store._resolution_keep(entry, runtime, referenced)
            runtime_usage = runtime.usage(kept)
        except (OSError, DeployError, ValueError, KeyError, TypeError):
            # All physical launches stay reserved until their references are readable.
            runtime_usage["inventory_incomplete"] = True
    private = {name.replace("-", "_"): records.usage(keep)
               for name, records, keep in zip(INTENT_DIRECTORIES, intents, (service, configuration))}
    return {**private, "runtime_resolutions": runtime_usage,
            "units": units, "permits": _block(len(retained), len(reapable), MAX_PERMITS),
            "operations": _block(*history.counts("journal"), MAX_OPERATION_RECORDS),
            "cleanup_owners": _block(*history.counts("owner"), MAX_OPERATION_RECORDS)}


def use_high(block):
    """Entries at three quarters of their bound; a healthy host holds one or two per unit."""
    named = [(f"{key} {name}", item) for key, unit in block["units"].items() for name, item in unit.items()]
    named += [(name.replace("_", " "), block[name]) for name in ("permits", "operations", "cleanup_owners",
                                                               "service_secret_intents", "configuration_intents", "runtime_resolutions")]
    return [f"{label}: {item['used']} of {item['bound']}" for label, item in named if item["used"] * 4 >= item["bound"] * 3]
