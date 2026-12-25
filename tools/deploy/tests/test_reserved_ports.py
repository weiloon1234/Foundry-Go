"""The kernel reservation of the database ports, without a systemd or a kernel."""
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from contracts import DeployError
from host import Host, Paths
import reserved_ports

SHARED = {"postgresql": {"state": "ready", "unit": "postgresql@18-foundry.service", "port": 55440},
          "redis": {"state": "ready", "unit": "redis-server@foundry.service", "port": 56379}}


class ReservationHost(Host):
    def __init__(self, root):
        super().__init__(Paths(root))
        self.commands = []

    def run(self, args, **kwargs):
        self.commands.append(args)
        return subprocess.CompletedProcess(args, 0, "", "")


class ReservedPortTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = ReservationHost(Path(temporary.name).resolve())
        self.registry = {"shared": SHARED}
        self.path = self.host.paths.p(reserved_ports.PATH)

    def test_the_unit_adds_the_allocated_ports_and_keeps_every_other_entry(self):
        reserved_ports.install(self.host, self.registry)
        command = re.search(r"^ExecStart=(.*)$", self.path.read_text(), re.M)[1]
        # systemd turns the doubled sign into one, and splits the line like a shell without expanding it.
        shell, option, script, kernel = shlex.split(command.replace("$$", "$"))
        self.assertEqual("/proc/sys/net/ipv4/ip_local_reserved_ports", kernel)
        entries = Path(self.host.paths.root) / "reserved"
        for before, after in (("\n", "55440,56379"), ("8080,9148-9150\n", "8080,9148-9150,55440,56379")):
            with self.subTest(before=before):
                entries.write_text(before)
                subprocess.run([shell, option, script, str(entries)], check=True, capture_output=True)
                self.assertEqual(after + "\n", entries.read_text())

    def test_the_unit_runs_before_each_start_of_both_services(self):
        reserved_ports.install(self.host, self.registry)
        content = self.path.read_text()
        units = "postgresql@18-foundry.service redis-server@foundry.service"
        for line in ("Before=" + units, "WantedBy=" + units, "Type=oneshot"):
            self.assertIn("\n" + line + "\n", content)
        # An active unit would not run again when a service starts again.
        self.assertNotIn("RemainAfterExit", content)
        self.assertNotIn("@PORTS@", content)
        self.assertEqual([["systemctl", "daemon-reload"], ["systemctl", "enable", "--now", reserved_ports.UNIT]], self.host.commands)

    def test_nothing_is_reserved_before_both_services_are_ready(self):
        for shared in ({}, {"postgresql": SHARED["postgresql"]}, {**SHARED, "redis": {**SHARED["redis"], "state": "installing"}}):
            with self.subTest(shared=sorted(shared)):
                self.assertIsNone(reserved_ports.migration(self.host, {"shared": shared}))
                reserved_ports.install(self.host, {"shared": shared})
        self.assertFalse(self.path.exists())
        self.assertEqual([], self.host.commands)

    def test_a_change_after_the_review_and_a_foreign_file_are_refused(self):
        reviewed = reserved_ports.migration(self.host, self.registry)
        self.assertEqual({"kind": "port_reservation", "unit": reserved_ports.UNIT,
                          "changes": [{"path": reserved_ports.PATH, "action": "install"}]}, reviewed)
        self.path.parent.mkdir(parents=True)
        self.path.write_text(reserved_ports.MARKER + "# an earlier text\n")
        with self.assertRaises(DeployError) as changed:
            reserved_ports.install(self.host, self.registry, reviewed=reviewed, require_reviewed=True)
        self.assertEqual("plan_changed", changed.exception.code)
        reviewed = reserved_ports.migration(self.host, self.registry)
        self.assertEqual("replace", reviewed["changes"][0]["action"])
        reserved_ports.install(self.host, self.registry, reviewed=reviewed, require_reviewed=True)
        self.assertIsNone(reserved_ports.migration(self.host, self.registry))
        self.path.write_text("[Unit]\n")
        with self.assertRaises(DeployError) as foreign:
            reserved_ports.install(self.host, self.registry)
        self.assertEqual("port_reservation_ownership", foreign.exception.code)
        self.assertEqual("[Unit]\n", self.path.read_text())


if __name__ == "__main__":
    unittest.main()
