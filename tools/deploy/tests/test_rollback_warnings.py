"""Unobservable account access preserves retained rollback and refuses restore."""
from contextlib import ExitStack, redirect_stderr
import io
import os
import pwd
import signal
from types import SimpleNamespace
from unittest.mock import patch
import warnings

import test_rollback_import as imported
import contracts as c
import operations
import release

# The wiring fixture runs its filesystem checks inline. Exercise the real fork
# and wait here, injecting each failure only within the account observation.
fork_observer = release._fork_rollback_observer
lookup_identity = release._rollback_identity


class RollbackWarningTests(imported.RestoreFixture):
    bootstrap = imported.RollbackImportTests.bootstrap
    activate = imported.RollbackImportTests.activate
    pair = imported.RollbackImportTests.pair
    plan = imported.RollbackImportTests.plan
    confirm_plan = imported.RollbackImportTests.confirm_plan
    restore = imported.RollbackImportTests.restore
    hide = imported.RollbackImportTests.hide

    def check_cause(self, cause):
        self.pair(two=True)
        def inject(observe):
            with ExitStack() as stack:
                # macOS starts native threads in the fixture harness. Keep the
                # interpreter's fork deprecation separate from the host warning.
                stack.enter_context(warnings.catch_warnings())
                warnings.filterwarnings("ignore", "This process .* is multi-threaded, use of fork", DeprecationWarning)
                if cause == "fork":
                    stack.enter_context(patch.object(os, "fork", side_effect=OSError("private fork detail")))
                elif cause in ("identity", "groups"):
                    stack.enter_context(patch.object(release, "_rollback_identity", lookup_identity))
                    if cause == "identity":
                        stack.enter_context(patch.object(pwd, "getpwnam", side_effect=KeyError("private account")))
                    else:
                        ids = self.entry["allocations"]
                        account = SimpleNamespace(pw_name=self.entry["name"], pw_uid=ids["uid"], pw_gid=ids["gid"])
                        stack.enter_context(patch.object(pwd, "getpwnam", return_value=account))
                        stack.enter_context(patch.object(os, "getgrouplist", side_effect=OSError("private group")))
                elif cause == "killed":
                    stack.enter_context(patch.object(release, "_rollback_access", side_effect=lambda *_: os.kill(os.getpid(), signal.SIGKILL)))
                elif cause == "timeout":
                    stack.enter_context(patch.object(release, "ROLLBACK_ACCESS_SECONDS", 0.1))
                    stack.enter_context(patch.object(release, "_rollback_access", side_effect=lambda *_: signal.pause()))
                else:
                    self.assertEqual(cause, "exception")
                    stack.enter_context(patch.object(release, "_rollback_access", side_effect=RuntimeError("private exception")))
                return fork_observer(observe)

        warning = [c.ROLLBACK_ACCESS_WARNING]
        with patch.object(release, "_fork_rollback_observer", side_effect=inject):
            with redirect_stderr(io.StringIO()) as output:
                with self.assertRaises(c.DeployError) as refused:
                    self.restore()
                self.assertEqual(refused.exception.code, "rollback_access_unavailable")
                self.assertEqual(output.getvalue(), "")
                plan = self.plan(upload=False)
                self.assertEqual((plan["action"], plan["release"], plan["expected_current"]), ("rollback", self.target, self.current))
                self.assertTrue(plan["plan_token"])
                self.assertEqual(output.getvalue().splitlines(), warning)
            run = self.host.run
            executor = []
            def capture(args, **kwargs):
                if args[0] == "systemd-run":
                    self.assertEqual(output.getvalue().splitlines(), warning)  # confirmation
                result = run(args, **kwargs)
                if args[0] == "systemd-run":
                    executor.append(result.stderr.splitlines())
                return result
            with redirect_stderr(io.StringIO()) as output, patch.object(self.host, "run", side_effect=capture):
                receipt = self.confirm_plan(plan)
                self.assertEqual(executor, [warning])
                self.assertEqual(output.getvalue().splitlines(), warning)
            self.assertTrue(receipt["ok"])
            self.assertEqual(receipt["version"], self.target)
            self.assertNotIn("warnings", receipt)
            with redirect_stderr(io.StringIO()) as output:
                self.assertEqual(self.confirm_plan(plan), receipt)
                self.assertEqual(output.getvalue(), "")

    def test_fork_failure(self):
        self.check_cause("fork")

    def test_identity_lookup_failure(self):
        self.check_cause("identity")

    def test_group_lookup_failure(self):
        self.check_cause("groups")

    def test_child_killed(self):
        self.check_cause("killed")

    def test_child_timeout(self):
        self.check_cause("timeout")

    def test_unexpected_child_exception(self):
        self.check_cause("exception")

    def test_executor_only_warning_reaches_waiter(self):
        self.pair()
        plan = self.plan(upload=False)
        execute = operations.run
        def fail_in_executor(action, pin):
            with patch.object(release, "_fork_rollback_observer", side_effect=OSError("private executor diagnostic")):
                return execute(action, pin)
        with patch.object(operations, "run", side_effect=fail_in_executor), redirect_stderr(io.StringIO()) as output:
            self.assertTrue(self.confirm_plan(plan)["ok"])
        self.assertEqual(output.getvalue().splitlines(), [c.ROLLBACK_ACCESS_WARNING])

    def test_unobservable_release_does_not_mask_denied_surviving_peer(self):
        self.pair(two=True)
        self.hide(self.peers[1])
        before = dict(self.host.running)
        observe = release._rollback_access
        def check(root, access, directory_fd):
            if root == self.tree:
                raise OSError("private filesystem detail")
            if root == self.peers[0]:
                return release._RollbackAccess.EXECUTABLE
            return observe(root, access, directory_fd)
        with patch.object(release, "_rollback_access", side_effect=check), redirect_stderr(io.StringIO()) as output, \
                self.assertRaises(c.DeployError) as refused:
            self.plan(upload=False)
        self.assertEqual(refused.exception.code, "rollback_artifacts_required")
        self.assertEqual(output.getvalue().splitlines(), [c.ROLLBACK_ACCESS_WARNING])
        self.assertFalse(self.peers[1].exists())
        self.assertEqual(self.host.running, before)

    def test_restore_unobservable_leaves_every_missing_peer_unpublished(self):
        self.pair(two=True)
        for path in (self.tree, *self.peers):
            self.hide(path)
        before = dict(self.host.running)
        with patch.object(release, "_fork_rollback_observer", side_effect=OSError("private diagnostic")), \
                redirect_stderr(io.StringIO()) as output, self.assertRaises(c.DeployError) as refused:
            self.restore()
        self.assertEqual(refused.exception.code, "rollback_access_unavailable")
        self.assertEqual(output.getvalue(), "")
        self.assertFalse(any(p.exists() for p in (self.tree, *self.peers)))
        self.assertEqual(self.host.running, before)
