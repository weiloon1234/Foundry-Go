"""A standard instance whose command ends before any one of its changes serves again after the steps of the guide."""
from pathlib import Path
import tempfile
import unittest
import uuid
from unittest.mock import patch

import test_release
from test_manage import manager
from interruption_support import Ended, Interruption, Snapshot, sweep
from test_release import instance_units, parse_env, release
import upgrades


class StandardInterruptionTests(unittest.TestCase):
    def setUp(self):
        self.fixture = test_release.ReleaseTests()
        self.addCleanup(self.fixture.doCleanups)
        self.fixture.setUp()
        self.host = self.fixture.host
        self.units = set(instance_units(self.fixture.entry).values())
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.folder = Path(temporary.name)
        first, self.one = self.fixture.bundle(1)
        second, self.two = self.fixture.bundle(2)
        self.third, self.three = self.fixture.bundle(3)
        self.fixture.deploy(first)
        self.fixture.deploy(second)
        self.serves(self.two["version"])

    def request(self, action, **arguments):
        return manager.execute(self.host, action, {**upgrades.protocol_metadata(), "project": self.fixture.project,
                                                   "profile": self.fixture.profile, **arguments})

    def live(self):
        return release.current_version(self.host, self.fixture.entry)

    def rollback(self):
        return self.request("rollback", target=self.one["version"], expected_current=self.two["version"], operation_id=str(uuid.uuid4()))

    def configure(self):
        return self.request("config-set", secrets={"configuration": {"PROJECT__NAME": "Changed"}}, confirm=True)

    def configured(self):
        return parse_env(self.fixture.env_file.read_text()).get("PROJECT__NAME") == "Changed"

    def running(self):
        return {unit for unit in self.units if self.host.role_states.get(unit) == "active"}

    def serves(self, *versions):
        """One release is live, the state names it, and every role runs."""
        self.assertIn(self.live(), versions)
        self.assertEqual(self.live(), self.fixture.state()["current"]["version"])
        self.assertEqual(self.units, self.running())
        self.assertFalse(list(self.fixture.env_file.parent.glob("app.env.next")))

    def ends(self, command, versions, reached, again=None):
        """After an interruption reconcile starts the instance again. The same command then does what is still missing."""
        def recover():
            before = len(self.host.commands)
            self.request("reconcile", confirm=True)
            self.serves(*versions)
            if not reached():
                (again or command)()
            self.assertTrue(reached())
            self.serves(versions[-1])
            self.assertIn(self.fixture.state()["status"], ("healthy", "rolled_back"))
            self.assertFalse([args for args, _ in self.host.commands[before:] if {"restore", "pg_restore"} & set(args)])
        sweep(self, self.host, self.folder / "host", command, recover)

    def test_rollback(self):
        self.ends(self.rollback, (self.two["version"], self.one["version"]), lambda: self.live() == self.one["version"])

    def test_restart(self):
        self.ends(lambda: self.request("restart"), (self.two["version"],), lambda: True)

    def test_config_set(self):
        self.ends(self.configure, (self.two["version"],), self.configured)

    def test_deploy_with_a_migration(self):
        run = self.host.run

        def migrate(args, **options):
            result = run(args, **options)
            if "migrate" in args:
                self.host.pending = False
            return result

        self.host.pending = True
        self.enterContext(patch.object(self.host, "run", migrate))
        self.ends(lambda: self.fixture.deploy(self.third), (self.two["version"], self.three["version"]),
                  lambda: self.live() == self.three["version"])

    def test_keys_rotate(self):
        self.fixture.encryption_configuration()
        operation, old = str(uuid.uuid4()), self.key()

        def rotate(operation=operation):
            self.request("keys-rotate", operation_id=operation, confirm=True)

        def again():
            """The same operation once more, or a new one if that is settled without the new keys."""
            try:
                rotate()
            except release.DeployError as error:
                self.assertEqual("rotation_not_applied", error.code)
                rotate(str(uuid.uuid4()))
        self.ends(rotate, (self.two["version"],), lambda: self.key() != old, again)

    def key(self):
        return parse_env(self.fixture.env_file.read_text())[release.ENCRYPTION_KEYS[0]]

    def test_stop(self):
        def recover():
            try:
                self.request("stop")
            except release.DeployError as error:
                self.assertEqual("reconciliation_required", error.code)
                self.request("reconcile", confirm=True)
            self.assertFalse(self.running())
            self.assertEqual("stopped", self.fixture.state()["status"])
            self.request("restart")
            self.serves(self.two["version"])
        sweep(self, self.host, self.folder / "host", lambda: self.request("stop"), recover)

    def test_reconcile_of_a_stopped_site(self):
        snapshot = Snapshot(self.host, self.folder / "before")
        for number in range(1, 200):
            snapshot.restore()
            with self.assertRaises(Ended), Interruption(self.host, number).watch():
                self.configure()
            if not self.running():
                break
        self.assertFalse(self.running())
        self.ends(lambda: self.request("reconcile", confirm=True), (self.two["version"],), lambda: True)


if __name__ == "__main__":
    unittest.main()
