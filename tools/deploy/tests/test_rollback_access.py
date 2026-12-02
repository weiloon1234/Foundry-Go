"""Rollback access uses the kernel's view of the service identity."""
import errno
import fcntl
import os
from pathlib import Path
import pwd
import signal
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

from contracts import DeployError
import release


class RollbackAccessTests(unittest.TestCase):
    def test_file_execute_access_uses_the_actual_mode(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            binary = root / "artisan"
            binary.touch(0o700)
            access = [(".", os.R_OK | os.X_OK), ("artisan", os.R_OK | os.X_OK)]
            self.assertEqual(release._rollback_access(root, access, None), release._RollbackAccess.ALLOWED)
            binary.chmod(0o600)
            self.assertEqual(release._rollback_access(root, access, None), release._RollbackAccess.EXECUTABLE)

    def test_unavailable_identity_refuses_without_exposing_lookup_detail(self):
        with patch.object(pwd, "getpwnam", side_effect=OSError("private detail")), self.assertRaises(DeployError) as failure:
            release.check_rollback_access(None, {"name": "fixture"}, Path("/"), [(".", os.X_OK)])
        self.assertEqual(failure.exception.code, "rollback_access_unavailable")
        self.assertNotIn("private detail", failure.exception.detail)

    def test_observer_closes_inherited_fds_and_arms_its_own_deadline(self):
        with tempfile.TemporaryFile() as host_lock, tempfile.TemporaryFile() as instance_lock:
            for lock in (host_lock, instance_lock):
                fcntl.flock(lock, fcntl.LOCK_EX)
            def observe():
                for fd in (0, 1, 2, host_lock.fileno(), instance_lock.fileno()):
                    try:
                        os.fstat(fd)
                    except OSError as error:
                        if error.errno == errno.EBADF:
                            continue
                    raise AssertionError("observer retained a manager fd")
                if signal.getitimer(signal.ITIMER_REAL)[0] <= 0 or signal.getsignal(signal.SIGALRM) != signal.SIG_DFL:
                    raise AssertionError("orphaned observer has no independent deadline")
                return release._RollbackAccess.ALLOWED
            self.assertEqual(release._fork_rollback_observer(observe), release._RollbackAccess.ALLOWED)
            for lock in (host_lock, instance_lock):
                os.fstat(lock.fileno())

    def test_raising_parent_deadline_and_stopped_child_are_reaped(self):
        fork = os.fork
        def record_fork():
            pid = fork()
            if pid:
                children.append(pid)
            return pid
        def exhausted(*_):
            raise release.OperationTimeout("parent deadline")
        def interrupt_wait():
            os.kill(os.getppid(), signal.SIGALRM)
            signal.pause()
        previous = signal.signal(signal.SIGALRM, exhausted)
        self.addCleanup(signal.signal, signal.SIGALRM, previous)
        children = []
        with patch.object(os, "fork", side_effect=record_fork):
            with self.assertRaises(release.OperationTimeout):
                release._fork_rollback_observer(interrupt_wait)
            with patch.object(release, "ROLLBACK_ACCESS_SECONDS", 0.1):
                result = release._fork_rollback_observer(lambda: os.kill(os.getpid(), signal.SIGSTOP))
            self.assertEqual(result, release._RollbackAccess.UNAVAILABLE)
        self.assertEqual(len(children), 2)
        for pid in children:
            with self.assertRaises(ChildProcessError):
                os.waitpid(pid, os.WNOHANG)

    def test_parent_deadline_after_reap_preserves_observed_denial(self):
        waitpid = os.waitpid
        def deadline_after_result(pid, options):
            result = waitpid(pid, options)
            if result[0]:
                signal.pthread_kill(threading.get_ident(), signal.SIGALRM)
            return result
        def exhausted(*_):
            raise release.OperationTimeout("parent deadline")
        previous = signal.signal(signal.SIGALRM, exhausted)
        self.addCleanup(signal.signal, signal.SIGALRM, previous)
        with patch.object(os, "waitpid", side_effect=deadline_after_result), \
                patch.object(release, "_observe_instance_access", return_value=release._RollbackAccess.EXECUTABLE), \
                self.assertRaises(DeployError) as refusal:
            release.check_rollback_access(None, {}, Path("/"), [], warn_unavailable=self.fail)
        self.assertEqual(refusal.exception.code, "release_conflict")

    @unittest.skipUnless(os.geteuid() == 0, "requires root to check permissions as a real second Unix identity")
    def test_instance_identity_staging_and_destination_access(self):
        try:
            account = pwd.getpwnam("nobody")
        except KeyError:
            self.skipTest("requires a second system account named nobody")
        entry = {"name": account.pw_name, "allocations": {"uid": account.pw_uid, "gid": account.pw_gid}}
        manager = os.geteuid(), os.getegid(), os.getgroups()
        with tempfile.TemporaryDirectory(dir="/tmp") as temporary:
            base = Path(temporary)
            base.chmod(0o755)
            stage = base / "private" / "tree"
            stage.mkdir(parents=True)
            stage.parent.chmod(0o700)
            stage.chmod(0o755)
            binary = stage / "artisan"
            binary.touch()
            os.chown(binary, 0, account.pw_gid)
            binary.chmod(0o750)
            parent = base / "destination"
            parent.mkdir(mode=0o755)
            access = [(".", os.R_OK | os.X_OK), ("artisan", os.R_OK | os.X_OK)]
            def observe(destination):
                release.check_rollback_access(None, entry, stage, access, destination_parent=destination)
            observe(parent)
            with self.assertRaises(DeployError) as denied:
                observe(None)
            self.assertEqual(denied.exception.code, "release_conflict")
            parent.chmod(0o700)
            with self.assertRaises(DeployError) as denied:
                observe(parent)
            self.assertEqual(denied.exception.code, "release_conflict")
            parent.chmod(0o755)
            binary.chmod(0o740)
            with self.assertRaises(DeployError) as denied:
                observe(parent)
            self.assertEqual(denied.exception.code, "release_conflict")
            if 0 not in os.getgrouplist(account.pw_name, account.pw_gid):
                os.chown(binary, 0, 0)
                binary.chmod(0o750)
                with self.assertRaises(DeployError) as denied:
                    observe(parent)
                self.assertEqual(denied.exception.code, "release_conflict")
            with patch.object(os, "setuid", side_effect=PermissionError), self.assertRaises(DeployError) as failed:
                observe(parent)
            self.assertEqual(failed.exception.code, "rollback_access_unavailable")
        self.assertEqual(manager, (os.geteuid(), os.getegid(), os.getgroups()))
