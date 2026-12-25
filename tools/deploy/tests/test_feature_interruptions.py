"""A feature instance whose command ends before any one of its changes serves again after the steps of the guide."""
from contextlib import redirect_stderr
import io
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from interruption_support import sweep
from test_feature_reconcile import FAILED, LIVE, TOKEN, PowerLoss, ReconcileFixture, c, release

NEXT = FAILED
ROLES = {LIVE: {"http", "relay", "worker"}, NEXT: {"http", "relay", "scheduler"}}
# One try takes seconds here, so the process ends only where the state of the site differs: before the site closes, before
# its roles stop, before the database changes, before the release is public, and before the roles start.
MOMENTS = ("iptables-restore", "systemctl stop", "migrate", "db:seed", "replace current", "systemctl start")


class FeatureInterruptionTests(ReconcileFixture):
    def setUp(self):
        super().setUp()
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.folder = Path(temporary.name)
        self.live(public=True)

    def next_release(self):
        """The next release has a pending migration. A restored host has its old schema again."""
        self.build(NEXT, public=True)
        self.host.applied, run = False, self.host.run

        def migrate(args, **options):
            result = run(args, **options)
            if "migrate" in args:
                self.host.applied = True
            return result

        self.enterContext(patch.object(self.host, "run", migrate))
        self.enterContext(patch.object(release, "migration_status",
                                       side_effect=lambda host, entry, path, **options: path.name == NEXT and not host.applied))
        self.enterContext(patch.object(release.backup, "recovery_point", return_value="dump"))
        self.enterContext(patch.object(release.backup, "archive_migrated_release", return_value=[]))

    def ends(self, command, version, *, reached=lambda: True, roles=None):
        """Reconcile when the instance waits for it, and start what the interruption stopped. Then the same command, when it is still missing."""
        def recover():
            before, result = len(self.host.commands), None
            if any(record["status"] != "complete" for record in self.store().cleanup_records().values()):
                self.observable()
                result = self.request("reconcile", confirm=True)
            unfinished = (result or {}).get("release_unfinished")
            if not unfinished and (result or {}).get("status") in ("stopped", "degraded"):
                self.request("restart")
            live = self.request("status")["live_version"]
            # The repeated command would hide this: a release must not serve before its migrations are complete.
            self.assertFalse(self.running() and live == NEXT and not getattr(self.host, "applied", True), "serves without its migration")
            if unfinished or live != version or not reached():
                command()
            self.assertTrue(reached())
            self.published(version)
            self.assertEqual((self.state()["status"], self.running()), ("healthy", roles or ROLES[version]))
            self.assertFalse([args for args in self.host.commands[before:] if {"restore", "pg_restore"} & set(args)])
        with redirect_stderr(io.StringIO()):
            sweep(self, self.host, self.folder / "host", command, recover, self.host.redis_host, moments=MOMENTS)

    def test_deploy_with_a_migration(self):
        self.next_release()
        self.ends(self.deploy, NEXT, reached=lambda: self.host.applied)

    def test_rollback(self):
        self.build(NEXT, public=True)
        self.deploy()
        self.ends(lambda: self.rollback(LIVE), LIVE)

    def test_restart(self):
        self.ends(lambda: self.request("restart"), LIVE)

    def test_config_set(self):
        self.ends(lambda: self.configure(TOKEN, "changed-canary"), LIVE, reached=lambda: self.setting(TOKEN) == "changed-canary")

    def test_down(self):
        self.ends(lambda: self.request("down", confirm=True), LIVE, roles={"http"},
                  reached=lambda: getattr(self.host, "maintenance_down", False))

    def test_reconcile_of_a_stopped_site(self):
        with redirect_stderr(io.StringIO()), self.second_revision(PowerLoss()), self.assertRaises(PowerLoss):
            self.configure(TOKEN, "changed-canary")
        self.assertEqual(set(), self.running())
        self.ends(lambda: self.request("reconcile", confirm=True), LIVE)


if __name__ == "__main__":
    unittest.main()
