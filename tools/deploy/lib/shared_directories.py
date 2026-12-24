"""Disposable instance tmpfs mounts and role-local filesystem views."""
import json
import os
from pathlib import Path
import stat

from contracts import (ResolvedSharedDirectory, check_path, require,
                       shared_directory_path, shared_directory_root)


def bindings(topology, instance, role):
    return tuple(ResolvedSharedDirectory(name, shared_directory_path(instance, name), directory.access(role), directory.max_bytes)
                 for name, directory in topology.shared_directories if directory.access(role))


def sandbox(topology, instance, role):
    from services import systemd_word
    # Hide the entire host tree, including retired declarations. Bind sources are
    # resolved in the host namespace, then exposed inside this private empty tree.
    lines = ["TemporaryFileSystem=" + systemd_word(shared_directory_root(instance) + ":ro")]
    granted = bindings(topology, instance, role)
    if granted:
        lines.append("PrivateUsers=yes")
    for binding in granted:
        writable = binding.access == "read-write"
        path = systemd_word(binding.path)
        lines += [("BindPaths=" if writable else "BindReadOnlyPaths=") + path,
                  ("ReadWritePaths=" if writable else "ReadOnlyPaths=") + path]
    return "\n".join(lines) + "\n"


def _source(instance, name):
    return "foundry-shared-" + instance + "-" + name


def _mount(host, path):
    result = host.run(["findmnt", "--json", "--mountpoint", str(path), "--output", "TARGET,SOURCE,FSTYPE,OPTIONS"],
                      check=False, timeout=5)
    require(result.returncode in (0, 1) and len(result.stdout) <= 16384,
            "shared_directory_mount", "Cannot inspect the shared directory mount.")
    if result.returncode == 1:
        require(not result.stdout.strip(), "shared_directory_mount", "Ambiguous shared directory mount.")
        return None
    try:
        records = json.loads(result.stdout)["filesystems"]
        require(len(records) == 1 and records[0]["target"] == str(path),
                "shared_directory_mount", "Shared directory must be an exact mountpoint.")
        return records[0]
    except (ValueError, KeyError, TypeError):
        require(False, "shared_directory_mount", "Invalid shared directory mount observation.")


def _verify_mount(record, instance, name, *, readonly=False):
    options = set(record.get("options", "").split(",")) if record else set()
    require(record is not None and record.get("source") == _source(instance, name) and record.get("fstype") == "tmpfs"
            and {"ro" if readonly else "rw", "nosuid", "nodev", "noexec"} <= options
            and ("rw" if readonly else "ro") not in options,
            "shared_directory_mount", "Shared directory must be its owned, restricted tmpfs mount.")


def _inode_limit(directory):
    return min(65536, directory.max_bytes // 4096)


def _host_parent(host, instance, *, create=False, tighten=False):
    """Return the verified mode, or None when the parent is absent."""
    from admission import protected_directory, protected_path
    path = host.paths.p(shared_directory_root(instance))
    if create:
        protected_directory(host, path, 0o700)
    else:
        protected_path(host, path, "directory")
        if not path.exists():
            return None  # Cleanup also permits caches absent since reboot.
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        uid, gid = (0, 0) if host.paths.root == Path("/") else (os.geteuid(), os.getegid())
        info = os.fstat(fd)
        require(stat.S_ISDIR(info.st_mode) and (info.st_uid, info.st_gid) == (uid, gid),
                "shared_directory_parent", "Shared directory host parent must belong to root.")
        mode = stat.S_IMODE(info.st_mode)
        require(mode in (0o700, 0o755),
                "shared_directory_parent", "Shared directory host parent must have mode 0700 or 0755.")
        if mode == 0o755:
            if create or tighten:
                # systemd creates a missing TemporaryFileSystem mount point as
                # 0755 at unit start, before our privileged preparation hooks.
                os.fchmod(fd, 0o700)
                info = os.fstat(fd)
                mode = stat.S_IMODE(info.st_mode)
                require(stat.S_ISDIR(info.st_mode) and (info.st_uid, info.st_gid) == (uid, gid) and mode == 0o700,
                        "shared_directory_parent", "Shared directory host parent tightening could not be verified.")
            else:
                require(not os.listdir(fd) and _mount(host, path) is None,
                        "shared_directory_parent", "An unprepared shared directory host parent must be empty and unmounted.")
        return mode
    finally:
        os.close(fd)


def _verify_directory(path, directory, uid, gid):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        info, capacity = os.fstat(fd), os.fstatvfs(fd)
        require(info.st_uid == uid and info.st_gid == gid and stat.S_IMODE(info.st_mode) == 0o700,
                "shared_directory_owner", "Shared directory must belong to the instance account with mode 0700.")
        require(capacity.f_blocks * capacity.f_frsize == directory.max_bytes
                and capacity.f_files == _inode_limit(directory),
                "shared_directory_limit", "Shared directory filesystem limits differ from the declaration.")
        return capacity
    finally:
        os.close(fd)


def _options(directory, uid, gid):
    return (f"size={directory.max_bytes},nr_inodes={_inode_limit(directory)},"
            f"uid={uid},gid={gid},mode=0700,nosuid,nodev,noexec")


def prepare(host, topology, instance, uid, gid):
    """Called under the instance's shared-directory preparation lock, as host root.

    Run before systemd constructs workload namespaces, never from a unit hook.
    Never overlay an occupied directory or adopt an unrelated mount.
    """
    from admission import protected_directory
    if host.paths.root == Path("/"):
        require(os.geteuid() == 0 and os.path.samefile("/proc/self/ns/mnt", "/proc/1/ns/mnt"),
                "shared_directory_namespace", "Shared directory preparation requires root in the host mount namespace.")
    require(type(uid) is int and type(gid) is int and uid >= 0 and gid >= 0
            and (host.paths.root != Path("/") or uid > 0 and gid > 0),
            "service_account", "Shared directories require the instance account.")
    _host_parent(host, instance, create=True)
    for name, directory in topology.shared_directories:
        path = check_path(host.paths.p(shared_directory_path(instance, name)), "directory")
        record = _mount(host, path)
        options = _options(directory, uid, gid)
        if record is None:
            protected_directory(host, path, 0o700)
            require(not any(path.iterdir()), "shared_directory_occupied", "Refusing to mount over existing files.")
            host.run(["mount", "-t", "tmpfs", "-o", options, _source(instance, name), str(path)], timeout=10)
        else:
            _verify_mount(record, instance, name)
            # Validate ownership before allowing an explicit declaration resize.
            info = path.lstat()
            require(info.st_uid == uid and info.st_gid == gid and stat.S_IMODE(info.st_mode) == 0o700,
                    "shared_directory_owner", f"{shared_directory_path(instance, name)} no longer belongs to the instance "
                    "account with mode 0700. Restore its owner and mode.")
            capacity = os.statvfs(path)
            if capacity.f_blocks * capacity.f_frsize != directory.max_bytes or capacity.f_files != _inode_limit(directory):
                host.run(["mount", "-t", "tmpfs", "-o", "remount," + options, _source(instance, name), str(path)], timeout=10)
        _verify_mount(_mount(host, path), instance, name)
        _verify_directory(path, directory, uid, gid)


def verify(host, topology, instance, role, uid, gid):
    """Read-only verification of granted mounts in the calling unit's namespace."""
    for name, directory in topology.shared_directories:
        access = directory.access(role)
        if access is None:
            continue
        path = check_path(host.paths.p(shared_directory_path(instance, name)), "directory")
        _verify_mount(_mount(host, path), instance, name, readonly=access == "read-only")
        _verify_directory(path, directory, uid, gid)


# Cover the host tree with an empty one, mount each directory in it, then become the command that follows.
_EMPTY = ('mount -t tmpfs -o mode=0755,nosuid,nodev,noexec "$0" "$1"; shift; while [ "$1" != -- ]; do '
          'mkdir "$1"; mount -t tmpfs -o "$2" "$0" "$1"; shift 2; done; shift; exec "$@"')


def empty(host, topology, instance, role, uid, gid):
    """Return the start of a command that sees the directories of a role as its service does after every role stopped.

    Only that command sees them, so the directories of the running release stay as they are. Return None for a role
    that reads files of another one: it can need these to start.
    """
    directories, granted = dict(topology.shared_directories), bindings(topology, instance, role)
    if not granted:
        return ()
    if any(directories[binding.name].writers != (role,) for binding in granted):
        return None
    _host_parent(host, instance, create=True)
    mounts = [value for binding in granted
              for value in (str(host.paths.p(binding.path)), _options(directories[binding.name], uid, gid))]
    return ("unshare", "--mount", "--propagation", "private", "sh", "-euc", _EMPTY, "foundry-start-check",
            str(host.paths.p(shared_directory_root(instance))), *mounts, "--")


def coverage(topology, instance):
    return [{"name": name, "path": shared_directory_path(instance, name), "state": "disposable",
             "backed_up": False, "restored": False, "max_bytes": directory.max_bytes, "bound": "tmpfs",
             "writers": list(directory.writers), "readers": list(directory.readers)}
            for name, directory in topology.shared_directories]


def _own_mount(host, instance, name, uid, gid):
    """Return the path of a directory and whether it is mounted. Refuse a mount that is not one of this instance."""
    path = check_path(host.paths.p(shared_directory_path(instance, name)), "directory")
    record = _mount(host, path) if path.exists() else None
    if record is not None:
        _verify_mount(record, instance, name)
        info = path.lstat()
        # A role can change the mode of its own directory. That must not end a deploy after its stop.
        require(info.st_uid == uid and info.st_gid == gid, "shared_directory_owner",
                f"{shared_directory_path(instance, name)} no longer belongs to the instance account. Restore its owner.")
    return path, record is not None


def check_discard(host, topology, instance, uid, gid):
    """Refuse before a stop what discard refuses after it."""
    _host_parent(host, instance, tighten=True)
    for name, _ in topology.shared_directories:
        _own_mount(host, instance, name, uid, gid)


def discard(host, topology, instance, uid, gid):
    """Discard only declared caches after the lifecycle owner proves every role stopped.

    No lazy/forced unmount and no recursive deletion: a busy or foreign mount fails
    closed. Interrupted cleanup is replayable against the empty underlying root.
    """
    from admission import protected_path
    _host_parent(host, instance, tighten=True)
    for name, _ in topology.shared_directories:
        path, mounted = _own_mount(host, instance, name, uid, gid)
        if not path.exists():
            continue
        if mounted:
            host.run(["umount", str(path)], timeout=10)
        require(_mount(host, path) is None, "shared_directory_mount", "Shared directory is still mounted.")
        protected_path(host, path, "directory").rmdir()


def report(host, topology, instance, uid, gid):
    result = coverage(topology, instance)
    for item, (name, directory) in zip(result, topology.shared_directories):
        from contracts import DeployError
        try:
            if _host_parent(host, instance) == 0o755:
                item.update(status="not_prepared")
                continue
            path = check_path(host.paths.p(item["path"]), "directory")
            _verify_mount(_mount(host, path), instance, name)
            capacity = _verify_directory(path, directory, uid, gid)
            item.update(status="verified", used_bytes=(capacity.f_blocks - capacity.f_bfree) * capacity.f_frsize)
        except (DeployError, OSError):
            item.update(status="unverified", finding="shared_directory_unverified")
    return result
