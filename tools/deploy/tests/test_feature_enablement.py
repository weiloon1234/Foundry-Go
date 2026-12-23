"""Systemd enablement authority and guarded service startup."""
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
import admission
import contracts as c
import feature_lifecycle as lifecycle
from host import Host, Paths
import release
import services
from timing_support import ManualClock, readiness_clock
from test_services import inventory_fixture


class FeatureEnablementTests(unittest.TestCase):
    def setUp(self):
        self.clock = self.enterContext(readiness_clock(ManualClock()))
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = Host(Paths(Path(temporary.name).resolve()))
        self.inventory, self.entry, _ = inventory_fixture()
        self.enabled, self.commands = set(), []
        self.host.run = self.command

    def command(self, args, **kwargs):
        self.commands.append(args)
        if args[:2] == ["systemctl", "is-enabled"]:
            enabled = args[2] in self.enabled
            return subprocess.CompletedProcess(args, 0 if enabled else 1, "enabled" if enabled else "disabled", "")
        if args[:2] == ["systemctl", "enable"]:
            self.enabled.update(args[2:])
            return subprocess.CompletedProcess(args, 0, "", "")
        raise AssertionError(args)


    def test_takeover_start_cannot_override_disabled_unit(self):
        self.enabled = {self.inventory.units[self.inventory.identity("http")]}
        with self.assertRaises(c.DeployError) as caught:
            lifecycle.start_units(self.host, self.entry, self.inventory, self.inventory.copies("relay"), self.clock.monotonic() + 1)
        self.assertEqual(caught.exception.code, "service_enablement")
        self.assertFalse(any(args[1] == "start" for args in self.commands))

    def test_start_prepares_under_shared_lock_before_systemctl(self):
        from contextlib import contextmanager
        from test_shared_directories import shared_inventory
        import shared_directories
        self.inventory, self.entry = shared_inventory()
        events = []
        @contextmanager
        def lock(store, name):
            self.assertEqual(name, "shared-directories")
            events.append("locked")
            yield
            events.append("unlocked")
        def prepare(*args):
            self.assertEqual(events, ["locked"])
            self.assertEqual(args, (self.host, self.inventory.topology, self.inventory.profile.instance_id,
                                   self.entry["allocations"]["uid"], self.entry["allocations"]["gid"]))
            events.append("prepared")
        def start(args, **kwargs):
            self.assertEqual(events, ["locked", "prepared", "unlocked"])
            self.assertEqual(args[:2], ["systemctl", "start"])
            return subprocess.CompletedProcess(args, 0, "", "")
        with patch.object(services, "enabled_units", return_value=self.inventory.copies("http")), \
                patch.object(services, "wait_ready_set", return_value=True), \
                patch.object(admission.AdmissionStore, "_lock", lock), \
                patch.object(shared_directories, "prepare", side_effect=prepare), patch.object(self.host, "run", side_effect=start):
            lifecycle.start_units(self.host, self.entry, self.inventory, self.inventory.copies("http"), self.clock.monotonic() + 1)

    def test_namespace_start_failure_explains_host_preparation_recovery(self):
        for status in ("ExecMainStatus=226\n", "ExecCondition={ status=226/NAMESPACE ; }\n",
                       "ExecStartPre={ status=226 ; }\n"):
            def run(args, **kwargs):
                if args[:2] == ["systemctl", "start"]:
                    raise c.DeployError("command_failed", "failed")
                return subprocess.CompletedProcess(args, 0, status, "")
            with self.subTest(status=status), patch.object(lifecycle, "prepare_shared_directories"), \
                    patch.object(services, "enabled_units", return_value=self.inventory.copies("http")), \
                    patch.object(self.host, "run", side_effect=run), self.assertRaises(c.DeployError) as caught:
                lifecycle.start_units(self.host, self.entry, self.inventory, self.inventory.copies("http"), self.clock.monotonic() + 1)
            self.assertEqual(caught.exception.code, "service_namespace")
            self.assertIn("again", caught.exception.detail)
            self.assertIn("reboot recovery", caught.exception.detail)

    def test_skipped_condition_namespace_failure_explains_recovery_after_readiness(self):
        def run(args, **kwargs):
            if args[:2] == ["systemctl", "start"]:
                return subprocess.CompletedProcess(args, 0, "", "")
            return subprocess.CompletedProcess(args, 0, "ExecCondition={ status=226/NAMESPACE ; }\n", "")
        with patch.object(lifecycle, "prepare_shared_directories"), \
                patch.object(services, "enabled_units", return_value=self.inventory.copies("http")), \
                patch.object(services, "wait_ready_set", return_value=False), \
                patch.object(self.host, "run", side_effect=run), self.assertRaises(c.DeployError) as caught:
            lifecycle.start_units(self.host, self.entry, self.inventory, self.inventory.copies("http"), self.clock.monotonic() + 1)
        self.assertEqual(caught.exception.code, "service_namespace")

    def test_readiness_failure_without_namespace_status_stays_readiness_failed(self):
        def run(args, **kwargs):
            return subprocess.CompletedProcess(args, 0, "ExecMainStatus=1\n" if args[:2] == ["systemctl", "show"] else "", "")
        with patch.object(lifecycle, "prepare_shared_directories"), \
                patch.object(services, "enabled_units", return_value=self.inventory.copies("http")), \
                patch.object(services, "wait_ready_set", return_value=False), \
                patch.object(self.host, "run", side_effect=run), self.assertRaises(c.DeployError) as caught:
            lifecycle.start_units(self.host, self.entry, self.inventory, self.inventory.copies("http"), self.clock.monotonic() + 1)
        self.assertEqual(caught.exception.code, "readiness_failed")

    def test_start_units_proves_retained_prerequisites_and_starts_selected_role(self):
        http, relay = self.inventory.identity("http"), self.inventory.identity("relay")
        self.enabled = {self.inventory.units[http], self.inventory.units[relay]}
        started, waits = [], []
        def run(args, **kwargs):
            if args[:2] == ["systemctl", "start"]:
                started.append(args)
                return subprocess.CompletedProcess(args, 0, "", "")
            return self.command(args, **kwargs)
        def wait(host, inventory, names, deadline, **kwargs):
            waits.append((set(names), kwargs))
            return True
        with patch.object(lifecycle, "prepare_shared_directories"), \
                patch.object(services, "wait_ready_set", side_effect=wait), \
                patch.object(self.host, "run", side_effect=run):
            lifecycle.start_units(self.host, self.entry, self.inventory, self.inventory.copies("relay"),
                                  self.clock.monotonic() + 5)
        self.assertEqual(started, [["systemctl", "start", "--no-block", self.inventory.units[relay]]])
        self.assertEqual(waits, [
            ({http}, {"retained": True}),
            ({relay}, {"starting": (relay,)}),
        ])

    def test_last_start_level_is_proved_together_with_the_running_set(self):
        inventory = self.inventory
        units = set(inventory.units)
        relay = inventory.identity("relay")
        levels = []
        inventory.start_in_order(units, self.clock.monotonic() + 5, lambda level, until: levels.append(set(level)),
                                 lambda level, until: True)
        self.assertGreater(len(levels), 1)
        def outcome(names, running, ready=True):
            waits = []
            def wait(host, inventory, names, deadline, **kwargs):
                waits.append((set(names), {key: value if value is True else set(value) for key, value in kwargs.items()}))
                return ready
            with patch.object(lifecycle, "prepare_shared_directories"), \
                    patch.object(services, "enabled_units", return_value=tuple(inventory.units)), \
                    patch.object(services, "wait_ready_set", side_effect=wait), \
                    patch.object(self.host, "run", return_value=subprocess.CompletedProcess([], 0, "", "")):
                lifecycle.start_units(self.host, self.entry, inventory, names, self.clock.monotonic() + 5, running=running)
            return waits
        self.assertEqual(outcome(units, units), [
            *((level, {"starting": level}) for level in levels[:-1]), (units, {"starting": levels[-1]})])
        named = outcome({relay}, units)
        self.assertEqual(named[-1], (units, {"starting": {relay}}))
        self.assertEqual([kwargs for _, kwargs in named[:-1]], [{"retained": True}] if inventory.prerequisites({relay}) else [])
        self.assertEqual(outcome((), units), [(units, {})])
        self.assertEqual(outcome((), ()), [])
        with self.assertRaises(c.DeployError) as caught:
            outcome((), units, ready=False)
        self.assertEqual(caught.exception.code, "readiness_failed")

    def test_reported_enablement_ignores_stored_audit_projection(self):
        from topology import validate_topology
        self.entry["topology"] = validate_topology(self.inventory.topology.projection())
        self.entry["profile"] = self.inventory.profile.projection()
        self.enabled = {self.inventory.units[self.inventory.identity("http")]}
        self.assertEqual(release.enabled_roles(self.host, self.entry), [self.inventory.identity("http")])


if __name__ == "__main__":
    unittest.main()
