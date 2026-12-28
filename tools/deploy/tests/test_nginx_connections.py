"""The reviewed change of the number of connections in the main nginx configuration."""
import copy
import io
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import MagicMock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
import acceptance_support
import nginx_connections
import upgrades
from contracts import DeployError
from host import Host, Paths
from test_contracts import fixture, registry

# The file of Ubuntu 24.04 up to its http block, and lines that a careless edit would change too.
UBUNTU = """user www-data;
worker_processes auto;
pid /run/nginx.pid;
error_log /var/log/nginx/error.log;
include /etc/nginx/modules-enabled/*.conf;

events {
\tworker_connections 768;
\t# multi_accept on;
}

http {
\t# worker_connections 768;
\tlog_format main '$remote_addr { worker_connections 768; } "$request"';
\tmap $http_upgrade $connection_upgrade { default upgrade; '' close; }
\tset_real_ip_from ${proxy};
\tinclude /etc/nginx/conf.d/*.conf;
}
"""


class NginxHost(Host):
    """nginx as systemd and the kernel show it: a reload starts workers with the limits of the file and retires the old."""

    def __init__(self, root, text=UBUNTU, limit=1024):
        super().__init__(Paths(root))
        self.commands, self.pid, self.limit = [], 100, limit
        self.refuses = self.fails_reload = self.interrupt = self.keeps_limit = self.lingers = self.stopped = False
        self.edited = None
        self.owned_write(self.paths.p(nginx_connections.MAIN), text)
        self.group = self.paths.p("/sys/fs/cgroup/system.slice/nginx.service")
        self.start(limit)

    def worker(self, pid, title, limit):
        self.owned_write(self.paths.p(f"/proc/{pid}/cmdline"), title + "\0")
        self.owned_write(self.paths.p(f"/proc/{pid}/stat"), f"{pid} (nginx) S " + " ".join(["0"] * 18) + f" {pid} 0")
        self.owned_write(self.paths.p(f"/proc/{pid}/limits"), "Limit                     Soft Limit           Hard Limit           Units\n"
                         f"Max open files            {limit}                 524288               files\n")

    def start(self, limit):
        self.limit = limit
        self.pid += 2
        self.workers = [self.pid, self.pid + 1]
        for pid in self.workers:
            self.worker(pid, "nginx: worker process", limit)
        self.owned_write(self.group / "cgroup.procs", "\n".join(map(str, [1, *self.retired, *self.workers])))
        self.owned_write(self.paths.p("/proc/1/cmdline"), "nginx: master process\0")

    retired = ()

    def run(self, args, **kwargs):
        self.commands.append(args)
        output = ""
        if args[:2] == ["systemctl", "show"]:
            output = "\n" if self.stopped else "/system.slice/nginx.service\n"
        elif args[:2] == ["nginx", "-t"]:
            if self.refuses:
                raise DeployError("command_failed", "nginx")
            if self.edited:
                self.owned_write(self.paths.p(nginx_connections.MAIN), self.edited)
        elif args == ["systemctl", "reload", "nginx"]:
            if self.interrupt:
                self.interrupt = False
                raise KeyboardInterrupt
            if self.fails_reload:
                raise DeployError("command_failed", "systemctl")
            text = self.paths.p(nginx_connections.MAIN).read_text()
            limit = re.search(r"^worker_rlimit_nofile (\d+);", text, re.M)
            # An old worker with an open connection stays, with the limit that it started with.
            self.retired = (self.workers[0],)
            self.worker(self.workers[0], "nginx: worker process" + ("" if self.lingers else " is shutting down"), self.limit)
            self.start(self.limit if self.keeps_limit or not limit else int(limit[1]))
        else:
            raise AssertionError(args)
        return subprocess.CompletedProcess(args, 0, output, "")


class NginxConnectionsTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.project, self.profile, self.entry = fixture()
        self.state = {"current": {"version": "running"}, "status": "healthy", "last_attempt": None}

    def host(self, text=UBUNTU, limit=1024):
        host = NginxHost(self.root, text, limit)
        host.write_registry(registry(self.entry))
        patcher = patch.object(host, "load_state", side_effect=lambda entry: copy.deepcopy(self.state))
        patcher.start()
        self.addCleanup(patcher.stop)
        return host

    def text(self, host):
        return host.paths.p(nginx_connections.MAIN).read_text()

    def files(self, host):
        return {str(path): path.read_bytes() for path in host.paths.root.rglob("*") if path.is_file()}

    def change(self, host, connections=4096):
        return nginx_connections.apply(host, connections, nginx_connections.plan(host, connections)["plan_token"])

    def refused(self, code, call, *arguments):
        with self.assertRaises(DeployError) as caught:
            call(*arguments)
        self.assertEqual(code, caught.exception.code)
        return caught.exception.detail

    def test_the_plan_shows_the_change_and_writes_nothing(self):
        host = self.host()
        before = self.files(host)
        plan = nginx_connections.plan(host, 4096)
        self.assertEqual(before, self.files(host))
        self.assertEqual((2, {"worker_connections": 768, "open_files": 1024}, {"worker_connections": 4096, "open_files": 8192}, True, False),
                         tuple(plan[key] for key in ("workers", "current", "proposed", "reload", "noop")))
        self.assertEqual(["+worker_rlimit_nofile 8192;", "-\tworker_connections 768;", "+\tworker_connections 4096;"],
                         [line for line in plan["change"][2:] if line[0] in "+-"])

    def test_apply_changes_two_numbers_and_proves_that_nginx_loaded_them(self):
        host = self.host()
        path = host.paths.p(nginx_connections.MAIN)
        path.chmod(0o640)
        self.assertEqual({"ok": True, "noop": False, "workers": 2, "worker_connections": 4096, "open_files": 8192}, self.change(host))
        self.assertEqual(UBUNTU.replace("events {\n\tworker_connections 768;", "worker_rlimit_nofile 8192;\nevents {\n\tworker_connections 4096;"),
                         self.text(host))
        self.assertEqual(0o640, path.stat().st_mode & 0o777)
        self.assertFalse(host.paths.p(nginx_connections.CANDIDATE).exists())
        # nginx judged the new text before it replaced the old one.
        self.assertLess(host.commands.index(["nginx", "-t", "-q", "-c", nginx_connections.CANDIDATE]),
                        host.commands.index(["systemctl", "reload", "nginx"]))
        host.commands.clear()
        again = nginx_connections.plan(host, 4096)
        self.assertTrue(again["noop"])
        self.assertEqual({"ok": True, "noop": True, "worker_connections": 4096, "open_files": 8192},
                         nginx_connections.apply(host, 4096, again["plan_token"]))
        self.assertNotIn(["systemctl", "reload", "nginx"], host.commands)

    def test_no_number_is_lowered(self):
        larger = UBUNTU.replace("worker_connections 768;", "worker_connections 20000;", 1).replace("pid ", "worker_rlimit_nofile 65535;\npid ", 1)
        for text, limit, wanted in ((larger, 65535, None), (UBUNTU, 65535, UBUNTU.replace("\tworker_connections 768;", "\tworker_connections 4096;", 1)),
                                    (UBUNTU.replace("pid ", "worker_rlimit_nofile 2048;\npid ", 1), 2048,
                                     UBUNTU.replace("pid ", "worker_rlimit_nofile 8192;\npid ", 1).replace("\tworker_connections 768;", "\tworker_connections 4096;", 1))):
            with self.subTest(limit=limit):
                host = self.host(text, limit)
                plan = nginx_connections.plan(host, 4096)
                self.assertEqual(wanted is None, plan["noop"])
                self.change(host)
                self.assertEqual(wanted or text, self.text(host))

    def test_a_file_that_nginx_refuses_never_replaces_the_old_one(self):
        host = self.host()
        host.refuses = True
        plan = nginx_connections.plan(host, 4096)
        detail = self.refused("nginx_connections_refused", nginx_connections.apply, host, 4096, plan["plan_token"])
        self.assertIn("is unchanged", detail)
        self.assertEqual(UBUNTU, self.text(host))
        self.assertFalse(host.paths.p(nginx_connections.CANDIDATE).exists())
        self.assertNotIn(["systemctl", "reload", "nginx"], host.commands)

    def test_an_unproven_reload_is_never_a_success_and_the_next_run_finishes_it(self):
        for name in ("interrupt", "fails_reload"):
            # The limit of the workers says nothing when it was high enough before. The record beside the file does.
            for limit in (1024, 65535):
                with self.subTest(name=name, limit=limit):
                    host = self.host(limit=limit)
                    setattr(host, name, True)
                    plan = nginx_connections.plan(host, 4096)
                    with self.assertRaises((DeployError, KeyboardInterrupt)) as caught:
                        nginx_connections.apply(host, 4096, plan["plan_token"])
                    if name == "fails_reload":
                        self.assertEqual("nginx_reload_unverified", caught.exception.code)
                        self.assertIn("Run ACTION=nginx-connections again", caught.exception.detail)
                    setattr(host, name, False)
                    again = nginx_connections.plan(host, 4096)
                    self.assertEqual(([], True, False), (again["change"], again["reload"], again["noop"]))
                    self.assertFalse(nginx_connections.apply(host, 4096, again["plan_token"])["noop"])
                    self.assertTrue(nginx_connections.plan(host, 4096)["noop"])

    def test_a_refused_change_keeps_the_record_of_an_earlier_unproven_reload(self):
        # The limit of the workers was high enough before, so only the record says that nginx has not loaded 4096.
        host = self.host(limit=65535)
        host.fails_reload = True
        self.refused("nginx_reload_unverified", self.change, host)
        host.fails_reload, host.refuses = False, True
        self.refused("nginx_connections_refused", self.change, host, 8192)
        self.assertFalse(nginx_connections.plan(host, 4096)["noop"])
        detail = self.refused("nginx_reload_unverified", self.change, host)
        self.assertIn("nginx refuses its configuration", detail)
        host.refuses = False
        self.assertFalse(self.change(host)["noop"])
        self.assertTrue(nginx_connections.plan(host, 4096)["noop"])

    def test_an_edit_during_the_check_is_never_overwritten(self):
        host = self.host()
        host.edited = UBUNTU + "# another administrator\n"
        self.refused("plan_stale", self.change, host)
        self.assertEqual(host.edited, self.text(host))
        self.assertFalse(host.paths.p(nginx_connections.CANDIDATE).exists())
        self.assertNotIn(["systemctl", "reload", "nginx"], host.commands)

    def test_an_earlier_worker_that_still_takes_connections_is_no_success(self):
        host = self.host()
        host.lingers = True
        # Only this wait has a clock of its own here. The search for new workers in edge ends by itself.
        clock = SimpleNamespace(monotonic=MagicMock(side_effect=range(0, 100, 5)), sleep=lambda seconds: None)
        with patch.object(nginx_connections, "time", clock):
            self.refused("nginx_reload_unverified", self.change, host)
        self.assertTrue(host.paths.p(nginx_connections.CANDIDATE).exists())

    def test_workers_that_keep_a_low_limit_are_no_success(self):
        host = self.host()
        host.keeps_limit = True
        self.assertIn("only 1024 files", self.refused("nginx_open_files", self.change, host))
        self.assertFalse(nginx_connections.plan(host, 4096)["noop"])

    def test_a_stopped_nginx_is_named(self):
        host = self.host()
        host.stopped = True
        self.assertIn("Start nginx", self.refused("nginx_observation", nginx_connections.plan, host, 4096))

    def test_a_file_that_this_tool_cannot_judge_is_left_alone(self):
        for name, text in {
            "no events": UBUNTU.replace("events {\n\tworker_connections 768;\n\t# multi_accept on;\n}\n", ""),
            "no number": UBUNTU.replace("\tworker_connections 768;\n", "", 1),
            "two numbers": UBUNTU.replace("\tworker_connections 768;\n", "\tworker_connections 768;\n\tworker_connections 512;\n", 1),
            "two blocks": UBUNTU + "events { worker_connections 512; }\n",
            "no plain number": UBUNTU.replace("worker_connections 768;", "worker_connections 1k;", 1),
            "open block": UBUNTU + "http {\n",
            "extra end": UBUNTU + "}\n",
            "unfinished statement": UBUNTU + "worker_priority 5\n",
            "limit without a number": UBUNTU + "worker_rlimit_nofile auto;\n",
        }.items():
            with self.subTest(name=name):
                host = self.host(text)
                before = self.files(host)
                self.assertIn("by hand", self.refused("nginx_connections_unverified", nginx_connections.plan, host, 4096))
                self.assertEqual(before, self.files(host))

    def test_the_approved_plan_is_the_applied_one(self):
        host = self.host()
        token = nginx_connections.plan(host, 4096)["plan_token"]
        self.refused("plan_stale", nginx_connections.apply, host, 8192, token)
        self.refused("plan_stale", nginx_connections.apply, host, 4096, "x")
        host.owned_write(host.paths.p(nginx_connections.MAIN), UBUNTU + "# another administrator\n")
        self.refused("plan_stale", nginx_connections.apply, host, 4096, token)
        self.assertEqual(UBUNTU + "# another administrator\n", self.text(host))

    def test_an_unfinished_operation_and_a_wrong_number_are_refused(self):
        host = self.host()
        for value in (None, True, "4096", 1023, 65537):
            self.refused("invalid_connections", nginx_connections.plan, host, value)
        self.state["last_attempt"] = {"outcome": "needs_reconciliation"}
        self.refused("reconciliation_required", nginx_connections.plan, host, 4096)
        self.state.update(last_attempt=None, status="deploying")
        self.assertIn("the connections of nginx", self.refused("reconciliation_required", nginx_connections.plan, host, 4096))

    def test_the_server_action_needs_a_confirmation(self):
        from test_manage import manager
        host = self.host()
        metadata = upgrades.protocol()
        request = {"project": self.project, "profile": self.profile, "protocol": metadata["protocol"],
                   "client": {"generation": metadata["generation"]}, "connections": 4096}
        plan = manager.execute(host, "nginx-connections-plan", request)
        self.refused("confirmation_required", manager.execute, host, "nginx-connections-apply", {**request, "plan_token": plan["plan_token"]})
        self.assertTrue(manager.execute(host, "nginx-connections-apply", {**request, "plan_token": plan["plan_token"], "confirm": True})["ok"])
        # The acceptance test on a real server sends its requests in this form.
        request = acceptance_support.request(self.project, self.profile, connections=8192)
        plan = manager.execute(host, "nginx-connections-plan", request)
        self.assertTrue(manager.execute(host, "nginx-connections-apply", {**request, "plan_token": plan["plan_token"]})["ok"])
        self.assertIn("nginx-connections-plan", upgrades.READ_ACTIONS)
        self.assertNotIn("nginx-connections-apply", upgrades.READ_ACTIONS)

    def test_the_command_and_the_server_agree(self):
        from test_local import cli
        from test_manage import manager
        host = self.host()
        connection = MagicMock()
        connection.request.side_effect = lambda action, request: manager.execute(host, action, {**request, **cli.protocol_metadata(cli.TOOLS_ROOT)})
        with patch.dict(os.environ, {"ACTION": "nginx-connections", "CONFIRM": "yes"}), patch.object(cli, "SSH", return_value=connection), \
                patch("sys.stdout", io.StringIO()) as output:
            cli.deploy(self.project, self.profile, {})
            cli.deploy(self.project, self.profile, {})
        self.assertIn("\tworker_connections 4096;", self.text(host))
        self.assertEqual(["nginx-connections-plan", "nginx-connections-apply", "nginx-connections-plan"],
                         [call.args[0] for call in connection.request.call_args_list])
        self.assertIn("nginx already accepts as many connections.", output.getvalue())

    def test_the_command_shows_the_plan_and_changes_nothing_without_a_yes(self):
        from test_local import cli
        plan = {"noop": False, "plan_token": "a" * 64}
        for environment, answer, sent in (({}, "yes", 4096), ({"CONNECTIONS": "8192"}, "yes", 8192), ({}, "no", 4096)):
            with self.subTest(environment=environment, answer=answer):
                connection = MagicMock()
                connection.__enter__.return_value = connection
                connection.request.side_effect = [plan, {"ok": True}]
                with patch.dict(os.environ, {"ACTION": "nginx-connections", **environment}), patch.object(cli, "SSH", return_value=connection), \
                        patch.object(cli, "ask", return_value=answer), patch("sys.stdout", io.StringIO()) as output:
                    os.environ.pop("CONFIRM", None)
                    if answer == "yes":
                        cli.deploy(self.project, self.profile, {})
                    else:
                        with self.assertRaises(cli.LocalError):
                            cli.deploy(self.project, self.profile, {})
                actions = [call.args[0] for call in connection.request.call_args_list]
                self.assertEqual(["nginx-connections-plan", "nginx-connections-apply"][:1 + (answer == "yes")], actions)
                self.assertEqual(sent, connection.request.call_args_list[-1].args[1]["connections"])
                self.assertIn("plan_token", output.getvalue())
        for action, value in (("nginx-connections", "12"), ("nginx-connections", "many"), ("status", "4096")):
            with patch.dict(os.environ, {"ACTION": action, "CONNECTIONS": value}), patch.object(cli, "SSH") as ssh, self.assertRaises(cli.LocalError):
                cli.deploy(self.project, self.profile, {})
            ssh.assert_not_called()


if __name__ == "__main__":
    unittest.main()
