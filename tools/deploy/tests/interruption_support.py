"""End the process of a deploy command before one of its changes, and put the simulated host back for the next try."""
from contextlib import ExitStack, contextmanager
import copy
import os
from pathlib import Path
import shutil
from unittest.mock import patch

LOOKS = {"show", "is-enabled", "is-active", "is-failed", "list-units", "list-unit-files"}
READERS = {"dpkg-query", "ip", "ip6tables", "ip6tables-save", "iptables", "iptables-save", "nft", "nginx", "ss"}
APPLICATION = {"migrate", "db:seed", "down", "up"}


class Ended(BaseException):
    """The process is gone, as after a reset of the server: nothing follows, also no cleanup of its own."""


def _changes_the_host(args, **options):
    if args[0] == "runuser":
        return bool(APPLICATION & set(args))
    if args[0] == "systemctl":
        return not LOOKS & set(args)
    # systemd-run starts the operation itself, whose changes count one by one.
    return args[0] not in READERS and args[0] != "systemd-run" and list(args) != ["ufw", "status"]


def _label(name, args):
    if name == "run":
        return " ".join(map(str, args[0]))
    return name + " " + os.path.basename(str(args[1] if name in ("replace", "rename", "symlink") else args[0]))


class Interruption:
    """Count the changes of one command: each published, moved or deleted file and each host command.

    With `before`, the process ends directly before the change with that number.
    """

    def __init__(self, host, before=None):
        self.host, self.before = host, before
        self.changes, self.gone, self.inside = [], False, False

    def _step(self, name, original, counts=lambda *args, **options: True):
        def call(*args, **options):
            counted = not self.inside and counts(*args, **options)
            if self.gone or counted and len(self.changes) + 1 == self.before:
                self.gone = True
                raise Ended()
            if not counted:
                return original(*args, **options)
            self.changes.append(_label(name, args))
            self.inside = True
            try:
                return original(*args, **options)
            finally:
                self.inside = False
        return call

    @contextmanager
    def watch(self):
        remove = self._step("rmtree", shutil.rmtree)
        remove.avoids_symlink_attacks = shutil.rmtree.avoids_symlink_attacks
        with ExitStack() as patches:
            for name in ("replace", "rename", "unlink", "remove", "symlink"):
                patches.enter_context(patch.object(os, name, self._step(name, getattr(os, name))))
            patches.enter_context(patch.object(shutil, "rmtree", remove))
            patches.enter_context(patch.object(self.host, "run", self._step("run", self.host.run, _changes_the_host)))
            yield self


def _own(values):
    return {name: copy.copy(value) if isinstance(value, (dict, list, set)) else value for name, value in values.items()}


class Snapshot:
    """The files and the memory of a simulated host at one moment."""

    def __init__(self, host, folder, *others):
        self.root, self.folder = Path(host.paths.root), Path(folder)
        shutil.copytree(self.root, self.folder, symlinks=True)
        self.memory = [(owner, _own(vars(owner))) for owner in (host, *others)]

    def restore(self):
        for directory, _, _ in os.walk(self.root):
            os.chmod(directory, 0o700)
        for path in self.root.iterdir():
            path.unlink() if path.is_symlink() or path.is_file() else shutil.rmtree(path)
        shutil.copytree(self.folder, self.root, symlinks=True, dirs_exist_ok=True)
        for owner, values in self.memory:
            vars(owner).clear()
            vars(owner).update(_own(values))


def sweep(test, host, folder, command, recover, *others, moments=None):
    """Run the command once to list its changes. Then end it before each of them, and let `recover` prove the way back.

    With `moments`, end it only before the first change whose label contains one of these texts.
    """
    snapshot = Snapshot(host, folder, *others)
    whole = Interruption(host)
    with whole.watch():
        command()
    numbers = set(range(1, len(whole.changes) + 1))
    if moments is not None:
        found = ([number for number in numbers if moment in whole.changes[number - 1]] for moment in moments)
        numbers = {min(values) for values in found if values}
    test.assertGreater(len(numbers), 1)
    for number in sorted(numbers):
        snapshot.restore()
        with test.subTest(change=number, before=whole.changes[number - 1]):
            with test.assertRaises(Ended), Interruption(host, number).watch():
                command()
            recover()
