"""Real plan/apply/lifecycle/supply/network owners with only machine I/O simulated.

The fake never executes commands. apt authentication, database/certificate providers
and HTTP responses are fixtures; all public calls retain their signatures.
"""
from dataclasses import asdict, replace
import copy
import fnmatch
import hashlib
import ipaddress
import io
import json
import os
from pathlib import Path
import subprocess
import shutil
import shlex
import importlib.util
from types import SimpleNamespace
import sys
import tarfile
import tempfile
import threading
import time
from contextlib import ExitStack, contextmanager, nullcontext
import unittest
from unittest.mock import Mock, patch
import uuid
from timing_support import ManualClock, readiness_clock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
from contracts import unit_selection_names
import admission
from listeners import observe_dns as actual_observe_dns
import artifacts
import capacity
import certificates
import contracts as c
import edge
import feature_lifecycle as lifecycle
import feature_network
import feature_runtime
import firewall
from host import Host, Paths
import listeners
import operations
import packages
from packages import _activation_snapshot as actual_activation_snapshot
import provision
import release
import report
import role_accounts
import services
import shared_directories
from services import probe as actual_probe
import upgrades
import unix_sockets
from topology import parse_profile, parse_topology
from test_artifacts import elf
from test_contracts import fixture
from test_manage import manager
from test_packages import installed, simulation
from test_redis_acl import RedisServiceHost
from test_release import PRE_DIGEST_REGISTRY_OBSERVATION, configure_scheduled_backup, run_scheduled_backup
import redis_acl

TOOLS = Path(__file__).resolve().parents[1]
BOOT = "00000000-0000-4000-8000-000000000001"
DEFAULT_UNITS = {"nginx.service": ["nginx"], "redis-server.service": ["redis-server"],
                 "redis-server@.service": ["redis-server"], "postgresql.service": ["postgresql-common"],
                 "postgresql@.service": ["postgresql-common"], "certbot.service": ["certbot"], "certbot.timer": ["certbot"]}


class WiringHost(Host):
    def __init__(self, root):
        super().__init__(Paths(root))
        self.clock = services.time
        self.commands, self.started, self.dispatched = [], [], {}
        self.loaded_boot = None
        self.loaded_units = {}
        self.shared_prepared = set()
        self.accounts, self.nginx, self.postgres = {}, False, False
        self.worker = 90
        # A test sets open_connection: a client of any site then keeps every old nginx worker alive.
        self.open_connection, self.old_workers = False, []
        self.sequence = 100
        self.running = {}
        self.start_times = {}
        self.enabled = set()
        self.failed = set()
        self.restarts = {}
        self.public_profile = None
        self.firewall_live = {}
        self.starting = None
        self.package_inventory = {name: installed() for name in (*packages.REQUIREMENTS, "postgresql-16",
                                  "postgresql-client-16", "postgresql-common", "jq") if name not in {"nginx", "redis-server", "postgresql-common", "certbot"}}
        self.candidates = {name: "1" for name in ("nginx", "nginx-common", "libnginx-mod-stream", "redis-server", "postgresql-common", "certbot")}
        self.redis_host = RedisServiceHost(root)
        self.owned_write(self.paths.p("/etc/os-release"), 'ID=ubuntu\nVERSION_ID="24.04"\n')
        self.owned_write(self.paths.p("/proc/meminfo"), "MemTotal: 4194304 kB\n")
        self.owned_write(self.paths.p("/proc/sys/kernel/random/boot_id"), BOOT)
        self.owned_write(self.paths.p("/usr/bin/jq"), elf("linux-arm64"), 0o755)

    def proc(self, pid, invocation, executable=None, unit=None, alive=True):
        root = self.paths.p(f"/proc/{pid}")
        self.owned_write(root / "stat", f"{pid} (fixture) " + " ".join(["S" if alive else "Z"] + ["0"] * 18 + ["42"]))
        self.owned_write(root / "environ", b"INVOCATION_ID=" + invocation.encode() + b"\0")
        if executable:
            (root / "exe").unlink(missing_ok=True)
            (root / "exe").symlink_to(executable)
            self.owned_write(root / "cgroup", "0::/system.slice/" + unit + "\n")
            self.owned_write(self.paths.p("/sys/fs/cgroup/system.slice/" + unit + "/cgroup.procs"), str(pid))
        return c.ProcessIdentity(pid, 42, invocation)

    def start(self, unit):
        registry = self.read_registry()
        entry = next(iter(registry["instances"].values()))
        _, selection, selected, _ = lifecycle.load(self, entry)
        assert (selected.profile.instance_id, selected.topology.sha256) in self.shared_prepared, "Host caches were not prepared before unit start"
        role = next(role for role, name in selected.units.items() if name == unit)
        text = self.paths.p("/etc/systemd/system/" + unit).read_text()
        arguments = shlex.split(next(line.split("=", 1)[1].lstrip("+") for line in text.splitlines() if line.startswith("ExecCondition=")))
        phase, instance, declared_role, ordinal, resolution, bundle, spec = arguments[-7:]
        generation = c.read_json(admission.AdmissionStore(self, instance).durable / "generations" / (spec + "-" + bundle + ".json"))
        assert generation["resolution_id"] == resolution and generation["unit"] == {"instance_id": instance, "role": role.role, "ordinal": role.ordinal}
        inventory, _ = lifecycle.load_resolution(self, entry, resolution)
        launch = c.read_json(self.paths.p(generation["launch_file"]))
        self.sequence += 2
        invocation = format(self.sequence, "032x")
        process = self.proc(self.sequence, invocation)
        pin = c.HelperInvocation(admission.boot_id(self), inventory.specs[role].identity, process, bundle,
                                c.canonical_digest(c.record_document(inventory.specs[role])), inventory.resolution.id, 1, None)
        self.owned_write(self.paths.p("/proc/self/cgroup"), "0::/system.slice/" + unit)
        # systemd gives the environment of the unit to every command of the unit.
        environment = dict(pair.split("=", 1) for line in text.splitlines() if line.startswith("Environment=")
                           for pair in shlex.split(line.removeprefix("Environment=")))
        try:
            with patch.object(feature_runtime.os, "environ", {**environment, "INVOCATION_ID": invocation}), \
                    patch.object(shared_directories, "prepare", side_effect=AssertionError("Unit hooks must not prepare host caches")), \
                    patch.object(shared_directories, "verify", wraps=shared_directories.verify) as verified:
                for action in ("admit", "prepare"):
                    c.require(feature_runtime.run(action, c.record_document(pin), launch) == 0,
                              "service_start", "Runtime helper refused the start.")
                self.dispatched[unit] = self.dispatch(text, c.record_document(pin), launch, inventory.specs[role])
                verified.assert_called_once_with(self, inventory.topology, inventory.specs[role].identity.instance_id, role.role,
                                                 entry["allocations"]["uid"], entry["allocations"]["gid"])
        finally:
            self.proc(process.pid, invocation, alive=False)
        main = self.proc(process.pid + 1, invocation, self.paths.p(inventory.specs[role].executable), unit)
        self.running[unit] = (main, inventory, role)
        self.start_times[unit] = str(int(self.clock.monotonic() * 1_000_000))
        self.starting = unit
        try:
            c.require(feature_runtime.run("running", c.record_document(pin), launch) == 0,
                      "service_start", "Runtime helper refused the start.")
        finally:
            self.starting = None
        self.started.append(role.role)

    def dispatch(self, text, pin, launch, spec):
        """The program starts under the account of its unit file. That account opens neither the registry nor private records."""
        account = next(line.removeprefix("User=") for line in text.splitlines() if line.startswith("User="))
        with patch.object(feature_runtime.os, "geteuid", return_value=1000), \
                patch.object(feature_runtime.pwd, "getpwuid", return_value=SimpleNamespace(pw_name=account)), \
                patch.object(self, "read_registry", side_effect=PermissionError("registry")), \
                patch.object(admission, "AdmissionStore", side_effect=PermissionError("admission")), \
                patch.object(feature_runtime.os, "chdir") as directory, patch.object(feature_runtime.os, "execve") as execute:
            refused = feature_runtime.run("dispatch", pin, launch)
        c.require(not refused and execute.call_count == 1, "service_start", "Runtime helper refused the program.")
        executable, arguments, environment = execute.call_args.args
        assert [executable, *arguments] == [spec.executable, spec.executable, *spec.arguments]
        return SimpleNamespace(account=account, directory=directory.call_args.args[0], environment=environment)

    def nginx_config(self):
        paths = [self.paths.p("/etc/nginx/nginx.conf"), self.paths.p(edge.STREAM_INCLUDE)]
        paths += list(self.paths.p("/etc/nginx/sites-available").glob("[!.]*"))
        paths += list(self.paths.p(edge.RUNTIME).glob("*/*.conf"))
        result = []
        for path in paths:
            if not path.is_file():
                continue
            name = "/" + path.relative_to(self.paths.root).as_posix()
            if "/sites-available/" in name:
                name = str(path)
            content = path.read_text().replace("/etc/nginx/sites-enabled/*", str(self.paths.p("/etc/nginx/sites-available/*")))
            result.append("# configuration file " + name + ":\n" + content)
        return "\n".join(result)

    def unit_loaded(self, unit):
        return (unit in self.running or unit in ("nginx", "nginx.service") and self.nginx
                or unit == "postgresql@16-foundry.service" and self.postgres
                or self.paths.p("/etc/systemd/system/" + unit).is_file())

    def show_unit(self, unit):
        if unit == feature_network.BOOT_UNIT:
            command = next(line.split("=", 1)[1] for line in self.loaded_boot.splitlines() if line.startswith("ExecStart="))
            values = {"LoadState": "loaded", "FragmentPath": feature_network.BOOT_PATH, "DropInPaths": "",
                      "NeedDaemonReload": "no", "ExecStart": "{ argv[]=" + " ".join(shlex.split(command)) + " ; }"}
        elif unit.startswith("foundry-operation-"):
            pin = self.operation_pin
            values = {"Type": "exec", "KillMode": "control-group", "Restart": "no", "Transient": "yes", "DropInPaths": "",
                      "Id": unit, "LoadState": "not-found", "ActiveState": "inactive", "MainPID": "0",
                      "ControlPID": "0", "ControlGroup": "", "Job": "0"}
            for directive, phase in (("ExecStart", "operation"), ("ExecStopPost", "operation-cleanup")):
                values[directive] = "{ argv[]=" + " ".join(operations.command(phase, pin["operation_id"], pin["bundle_sha256"])) + " ; }"
        else:
            current = self.running.get(unit)
            failed = unit in self.failed
            values = {"Id": unit, "LoadState": "loaded" if self.unit_loaded(unit) else "not-found", "ActiveState": "active" if current else "failed" if failed else "inactive",
                      "SubState": "running" if current else "failed" if failed else "dead", "MainPID": str(current[0].pid) if current else "0",
                      "ControlPID": "0", "Job": "0", "ControlGroup": "/system.slice/" + unit if current else "",
                      "NRestarts": self.restarts.get(unit, "0"), "InvocationID": current[0].invocation_id if current else "",
                      "ExecMainStartTimestampMonotonic": self.start_times[unit] if current else "0"}
            if unit == "nginx.service" and self.nginx:
                values.update(ActiveState="active", SubState="running")
            if unit == "postgresql@16-foundry.service" and self.postgres:
                values.update(ActiveState="active", SubState="running")
            if unit == self.starting:
                values.update(ActiveState="activating", SubState="start-post")
        values["Result"] = "exit-code" if unit in self.failed else "success"
        return values

    def run(self, args, **kwargs):
        args = list(map(str, args))
        self.commands.append(args)
        output, code = "", 0
        if self.public_profile and args[0] in ("ufw", "iptables", "ip6tables", "iptables-save", "ip6tables-save", "iptables-restore", "ip6tables-restore", "nft", "ip"):
            from network_firewall_fixture import live_rules
            family = 6 if args[0].startswith("ip6") else 4
            if args == ["ufw", "status"]:
                output = "Status: active\n"
            elif args == ["ufw", "reload"]:
                self.firewall_live = {
                    f: live_rules(self.public_profile.instance_id, f, user_rules=self.paths.p(path).read_text())
                    for f, path in ((4, "/etc/ufw/user.rules"), (6, "/etc/ufw/user6.rules"))}
            elif args[-1] == "--version":
                output = "iptables v1.8.10 (legacy)\n"
            elif args[0].endswith("-save"):
                output = self.firewall_live[family]
            elif args[0].endswith("-restore"):
                rules = [tuple(line.split()[2:]) for line in kwargs["input"].splitlines() if line.startswith("-A ")]
                self.firewall_live[family] = live_rules(self.public_profile.instance_id, family, rules)
            elif args[0] == "nft":
                output = '{"nftables": []}'
            elif args[:4] == ["ip", "-j", "address", "show"]:
                output = json.dumps([{"addr_info": [{"local": a} for a in self.public_profile.listeners[0][1].public_addresses]}])
            else:
                output = "[]"
            return subprocess.CompletedProcess(args, 0, output, "")
        if (args[:3] == ["systemctl", "show", redis_acl.REDIS_UNIT]
                or args == ["systemctl", "enable", "--now", redis_acl.REDIS_UNIT]
                or args[0] in ("/usr/bin/redis-server", "redis-cli", "install")
                or args[0] in ("getent", "useradd") and args[-1] == "foundry-redis"
                or args[:4] == ["ss", "-H", "-ltn", "sport"]):
            return self.redis_host.run(args, **kwargs)
        if args == ["ufw", "status"]:
            return subprocess.CompletedProcess(args, 0, "Status: inactive\n", "")
        if args[0] == "dpkg-query":
            if args[1] == "-S":
                output = "jq: " + args[2]
            elif "-f=${Conffiles}" in args:
                output = " /etc/nginx/nginx.conf " + hashlib.md5(self.paths.p("/etc/nginx/nginx.conf").read_bytes()).hexdigest()
            elif "-f=${Status}" in args:
                code = 0 if args[-1] in self.package_inventory else 1
                output = "install ok installed" if code == 0 else ""
            else:
                output = "\n".join(f"{name}\t{value['status']}\t{value['version']}" for name, value in self.package_inventory.items())
        elif args == ["dpkg", "--print-architecture"]:
            output = "arm64"
        elif args[:2] == ["apt-get", "-s"]:
            output = simulation({n: v for n, v in self.candidates.items() if n not in self.package_inventory})
        elif args[0] == "apt-get":
            self.package_inventory.update({n: installed(v) for n, v in self.candidates.items()})
            self.owned_write(self.paths.p("/etc/nginx/nginx.conf"), "include /etc/nginx/modules-enabled/*.conf;\nhttp { include /etc/nginx/sites-enabled/*; }\n")
            self.owned_write(self.paths.p("/usr/sbin/nginx"), b"fixture", 0o755)
            self.owned_write(self.paths.p("/usr/lib/systemd/system/redis-server@.service"), "# distro template\n")
        elif args[0] == "getent":
            rows = {name: row if args[1] == "passwd" else [name, "x", row[3], ""] for name, row in self.accounts.items()}
            rows = [":".join(row) for name, row in rows.items() if args[2:] in ([], [name])]
            output, code = "\n".join(rows), 0 if rows or not args[2:] else 2
        elif args[:2] == ["id", "-G"]:
            output = self.accounts[args[2]][3]
        elif args[0] == "useradd":
            name, options = args[-1], dict(zip(args, args[1:]))
            assert name not in self.accounts and {"--system", "--user-group", "--no-create-home"} <= set(args)
            uid, gid = (str(max(1, own) + len(self.accounts)) for own in (os.getuid(), os.getgid()))
            self.accounts[name] = [name, "x", uid, gid, options["--comment"], options["--home-dir"], options["--shell"]]
        elif args[0] == "nginx":
            if "-T" in args:
                output = self.nginx_config()
        elif args[0] == "systemd-run":
            operation = args[-2]
            owner = c.read_json(operations.directory(self, operation) / "owner.json")
            pin = {**owner, "boot_id": admission.boot_id(self), "invocation_id": uuid.uuid4().hex}
            self.operation_pin = pin
            self.proc(os.getpid(), pin["invocation_id"])
            with patch.dict(os.environ, INVOCATION_ID=pin["invocation_id"]):
                code = operations.run("operation", pin)
                cleanup = operations.run("operation-cleanup", pin)
            code = code or cleanup
        elif args[0] == "systemctl":
            action = args[1]
            unit = next((arg for arg in args[2:] if not arg.startswith("-")), "")
            loaded = self.unit_loaded(unit)
            if action == "is-active":
                active = self.nginx if unit in ("nginx", "nginx.service") else unit in self.running
                output, code = ("active", 0) if active else ("failed" if unit in self.failed else "inactive", 3 if loaded else 4)
            elif action == "is-failed":
                output, code = ("failed", 0) if unit in self.failed else ("active" if unit in self.running else "inactive", 1 if loaded else 4)
            elif action == "enable" and "--now" in args and args[-1] == "nginx":
                assert not self.paths.p("/etc/systemd/system/nginx.service").is_symlink()
                self.nginx = True
            elif action == "enable":
                self.enabled.update(args[2:])
            elif action == "disable":
                self.enabled.difference_update(args[2:])
            elif action == "reset-failed":
                self.failed.difference_update(args[2:])
                for selected in args[2:]:
                    self.restarts.pop(selected, None)
            elif action == "is-enabled":
                output, code = ("enabled", 0) if unit in self.enabled else (("disabled", 1) if loaded else ("not-found", 4))
            elif action == "reload":
                if self.open_connection:
                    self.old_workers.append(self.worker)
                self.worker += 1
            elif action == "start" and unit.startswith("foundry-"):
                for selected in args[2:]:
                    if not selected.startswith("--"):
                        self.restarts.pop(selected, None)
                        self.start(selected)
            elif action == "stop":
                self.shared_prepared.clear()
                code = 0 if loaded else 5
                record = self.running.pop(unit, None)
                if record:
                    self.proc(record[0].pid, record[0].invocation_id, alive=False)
                    self.owned_write(self.paths.p("/sys/fs/cgroup/system.slice/" + unit + "/cgroup.procs"), "")
            elif action == "daemon-reload":
                boot = self.paths.p(feature_network.BOOT_PATH)
                self.loaded_boot = boot.read_text() if boot.exists() else None
                self.loaded_units = {path.name: path.read_text() for path in
                                     self.paths.p("/etc/systemd/system").glob("foundry-*.service") if path.is_file()}
            elif action == "show" and "--all" in args and any(arg.startswith("--property=") and "ExecCondition" in arg for arg in args):
                patterns = [arg for arg in args[2:] if not arg.startswith("-")]
                rows = ["Id=system.slice\nLoadState=loaded"]
                units = dict(self.loaded_units)
                for name in patterns:
                    if "*" not in name and "[" not in name and name.endswith(".service") and name not in units:
                        path = self.paths.p("/etc/systemd/system/" + name)
                        if path.exists():
                            units[name] = path.read_text()
                for name, text in units.items():
                    if any(fnmatch.fnmatchcase(name, pattern) for pattern in patterns):
                        fields = {"Id": name, "LoadState": "loaded", "ExecStartPost": ""}
                        for line in text.splitlines():
                            key, _, value = line.partition("=")
                            if key in ("ExecCondition", "ExecStartPre", "ExecStart", "ExecStartPost", "ExecStopPost",
                                       "ExecStop", "ExecReload"):
                                command = " ".join(shlex.split(value.removeprefix("+")))
                                fields[key] = "{ path=/usr/bin/python3 ; argv[]=" + command + " ; ignore_errors=no ; }"
                        rows.append("\n".join(key + "=" + val for key, val in fields.items()))
                output = "\n\n".join(rows)
            elif action == "show":
                # -p takes a property operand. All other positional operands here are unit names.
                operands = iter(args[2:])
                names = []
                for arg in operands:
                    if arg in ("-p", "--property"):
                        next(operands)
                    elif not arg.startswith("-"):
                        names.append(arg)
                rows = [self.show_unit(name) for name in names]
                if len(names) > 1:
                    properties = {key for arg in args if arg.startswith("--property=")
                                  for key in arg.split("=", 1)[1].split(",")}
                    if properties:
                        rows = [{k: v for k, v in row.items() if k in properties} for row in rows]
                if "--value" in args:
                    assert args[-2:] == ["--property=ControlGroup", "--value"]
                    output = "\n".join(row["ControlGroup"] for row in rows)
                else:
                    output = "\n\n".join("\n".join(k + "=" + v for k, v in row.items()) for row in rows)
            elif action not in ("disable", "daemon-reload", "enable", "reset-failed"):
                raise AssertionError(args)
        elif args[0] == "ss":
            rows = []
            if "-Hxlpn" in args:
                for process, inventory, role in self.running.values():
                    for endpoint in inventory.resolution.unix_endpoints:
                        if (endpoint.role, endpoint.ordinal) == (role.role, role.ordinal):
                            rows.append(f'u_str LISTEN 0 128 {endpoint.path} 123 * 0 users:(("app",pid={process.pid},fd=3))')
            elif "-u" not in args:
                family = 6 if "-6" in args else 4
                if self.public_profile:
                    for claim in listeners.public_claims(self.public_profile):
                        path = self.paths.p(edge.RUNTIME + "/" + claim.instance_id + "/stream-" + c.copy_key(claim.role + "." + claim.listener, claim.ordinal) + ".conf")
                        if path.exists() and claim.socket.family == family:
                            rows.append(f'LISTEN 0 128 {claim.socket.address}:{claim.socket.port} 0.0.0.0:* users:(("nginx",pid={self.worker},fd=3))')
                for process, inventory, role in self.running.values():
                    for endpoint in inventory.resolution.endpoints:
                        if (endpoint.role, endpoint.ordinal) == (role.role, role.ordinal) and ipaddress.ip_address(endpoint.address).version == family:
                            address = "0.0.0.0" if (role.role, endpoint.listener) in listeners.wildcard_listeners(inventory.topology) else endpoint.address
                            rows.append(f'LISTEN 0 128 {address}:{endpoint.port} 0.0.0.0:* users:(("app",pid={process.pid},fd=3))')
            output = "\n".join(rows)
        elif args[0] == "runuser":
            if Path(args[4]).name == "python3":
                if args[6] == release.service_script(self):
                    assert args[4:6] == ["/usr/bin/python3", "-I"] and args[7] in ("copy-runtime-maps", "prune-runtime-maps")
                else:
                    assert args[4:7] == ["/usr/bin/python3", "-I", "-c"], "Instance probes must not open files from the tool bundle"
                    assert args[7] == Path(unix_sockets.__file__).with_name("unix_socket_probe.py").read_text(encoding="utf-8")
                    uid, gid, directory, name, seconds, group, device, inode, mode = args[8:]
                    assert mode == "readiness" and (device, inode) == ("0", "0")
                    assert 0 < float(seconds) == kwargs["timeout"] <= 5
                    entry = next(entry for entry in self.read_registry()["instances"].values() if entry["name"] == args[2])
                    assert (int(uid), int(gid)) == (entry["allocations"]["uid"], entry["allocations"]["gid"])
                    code = unix_sockets.Result.READY if any(
                        group == "/system.slice/" + unit and (endpoint.role, endpoint.ordinal) == (role.role, role.ordinal) and endpoint.name == name
                        and str(self.paths.p(endpoint.directory)) == directory
                        for unit, (_, inventory, role) in self.running.items()
                        for endpoint in inventory.resolution.unix_endpoints) else unix_sockets.Result.UNSAFE
            elif "--check-start" in args:
                output = '{"can_start":true}\n'
            elif "redis:keys" in args:
                output = "[]"
            elif "config:inspect" in args:
                output = json.dumps([{"Name": "app.test.token", "Source": "environment", "Secret": True}])
            elif "maintenance:status" in args:
                output = json.dumps({"down": getattr(self, "maintenance_down", False)})
            elif "down" in args or "up" in args:
                self.maintenance_down = "down" in args
                output = json.dumps({"down": self.maintenance_down})
            elif "migrate:status" in args:
                output = '{"targets":[{"schema":"public","problems":[],"migrations":[],"disabled_pending":[{"key":{"origin":"feature","id":"001"},"state":"pending_feature_disabled"}]}]}'
        elif args[0] == "journalctl":
            output = "fixture service log"
        elif len(args) > 3 and args[3] == "prune":
            output = json.dumps(upgrades._prune_bundles(self))
        elif args[0] not in ("chown", "chmod"):
            raise AssertionError(args)
        result = subprocess.CompletedProcess(args, code, output, "")
        return self.check_result(result, check=kwargs.get("check", True))


class FeatureWiringFixture(unittest.TestCase):
    def setUp(self):
        self.clock = self.enterContext(readiness_clock(ManualClock()))
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.enterContext(patch.object(listeners, "observe_dns", side_effect=lambda binding: c.DNSObservation(binding.hostname, tuple(binding.public_addresses), c.now(), "recursive")))
        self.host = WiringHost(Path(temporary.name))
        prepare_shared = shared_directories.prepare
        def prepare(host, topology, instance, uid, gid):
            prepare_shared(host, topology, instance, uid, gid)
            host.shared_prepared.add((instance, topology.sha256))
        self.enterContext(patch.object(shared_directories, "prepare", side_effect=prepare))
        self.project, self.profile, _ = fixture()
        self.archive = self.host.paths.root / "feature.tar.gz"
        self.build_archive()
        self.envelope = upgrades.protocol_metadata(TOOLS)
        # External providers and kernel-only observations, not orchestration seams.
        for module, name, options in (
            (packages, "_locks", {"return_value": []}),
            (packages, "_candidate_evidence", {"side_effect": lambda h, txn: {n: {"version": v, "sha256": "a" * 64} for n, v in txn.items()}}),
            (packages, "_prepare_payloads", {"return_value": (DEFAULT_UNITS, {})}),
            (packages, "_activation_snapshot", {"return_value": {}}),
            (provision.postgres, "inspect", {"return_value": {"state": "ready"}}),
            (certificates, "inspect", {"return_value": {"state": "planned"}}),
            (provision.postgres, "prepare", {"side_effect": self.prepare_postgres}),
            (provision.postgres, "prepare_tls", {"return_value": {"ca": self.archive, "cert": self.host.paths.p("/etc/os-release"), "key": self.host.paths.p("/etc/os-release")}}),
            (provision.postgres, "record_trust_probe", {}),
            (redis_acl, "_verify_runtime", {}),
            (provision.postgres, "provision", {"side_effect": lambda h, r, e, credentials: provision._step(h, r, e, "database")}),
            (provision.redis_acl, "provision", {"side_effect": lambda h, r, e, credentials: provision._step(h, r, e, "redis")}),
            (provision.backup, "configure", {"side_effect": lambda h, r, e: provision._step(h, r, e, "backup")}),
            (certificates, "provision", {"side_effect": lambda h, r, e: provision._step(h, r, e, "certificate")}),
            (release, "reconcile_redis_grants", {}),
            (edge, "_worker_identities", {"side_effect": lambda h: tuple((pid, 42) for pid in (*h.old_workers, h.worker))}),
            (listeners, "process_members", {"side_effect": lambda h, u: frozenset({*h.old_workers, h.worker}) if u == "nginx.service" else frozenset({h.running[u][0].pid})}),
            (services, "probe", {"side_effect": self.probe}),
            (operations, "Host", {"return_value": self.host}),
            (feature_runtime, "Host", {"return_value": self.host}),
        ):
            self.enterContext(patch.object(module, name, autospec=True, **options))
        self.probe_context = threading.local()
        self.enterContext(patch.object(services, "_probe_socket", side_effect=lambda *args: nullcontext(Mock())))
        probe_http = SimpleNamespace(client=SimpleNamespace(**vars(services.http.client)))
        probe_http.client.HTTPConnection = lambda *args, **kwargs: self.probe_context.connection
        self.enterContext(patch.object(services, "http", probe_http))
        getpwuid = unix_sockets.pwd.getpwuid
        self.enterContext(patch.object(unix_sockets.pwd, "getpwuid", side_effect=lambda uid:
            self.probe_context.account if hasattr(self.probe_context, "account") else getpwuid(uid)))
        self.enterContext(patch.object(release, "STABILITY_SECONDS", 0))
        runtime_os = Mock(wraps=os)
        runtime_os.geteuid.return_value = 0
        self.enterContext(patch.object(feature_runtime, "os", runtime_os))
        account_ids = role_accounts.ids
        def own_ids(host, entry, unit, role):
            account_ids(host, entry, unit, role)  # An unprivileged test cannot give a file to another account.
            return entry["allocations"]["uid"], entry["allocations"]["gid"]
        self.enterContext(patch.object(role_accounts, "ids", side_effect=own_ids))

    def probe(self, host, inventory, name, deadline, *, paused=False):
        role = inventory.roles[name.role]
        if services.readiness_probe(role) and services.readiness_probe(role).kind == "unix":
            entry = host.read_registry()["instances"][inventory.profile.instance_id]
            self.probe_context.account = SimpleNamespace(pw_name=entry["name"], pw_gid=entry["allocations"]["gid"])
            return actual_probe(host, inventory, name, deadline, paused=paused)
        down = getattr(self.host, "maintenance_down", False)
        response = Mock()
        response.status = 503 if down and role.common.name == "http" else 200
        response.read.return_value = (b'{"outcome":"rejected"}' if response.status == 503 else
                                      b'{"status":"ok"}' if paused else b'{"ready":true}')
        connection = Mock()
        connection.getresponse.return_value = response
        self.probe_context.connection = connection
        try:
            return actual_probe(host, inventory, name, deadline, paused=paused)
        finally:
            del self.probe_context.connection

    def prepare_postgres(self, host, registry, **kwargs):
        host.postgres = True
        registry["shared"]["postgresql"] = {"unit": "postgresql@16-foundry.service", "port": 55432}

    def configure_firewall(self):
        from network_firewall_fixture import ROOT, rule_file, live_rules
        placed = parse_profile(self.profile, self.topology)
        self.host.public_profile = placed
        self.host.firewall_live = {family: live_rules(placed.instance_id, family) for family in (4, 6)}
        self.host.owned_write(self.host.paths.p("/etc/default/ufw"),
                              'IPV6=yes\nDEFAULT_INPUT_POLICY="DROP"\nDEFAULT_FORWARD_POLICY="DROP"\nDEFAULT_OUTPUT_POLICY="ACCEPT"\nMANAGE_BUILTINS=no\n')
        self.host.owned_write(self.host.paths.p("/etc/ufw/ufw.conf"), "ENABLED=yes\n")
        for family, suffix in ((4, ""), (6, "6")):
            for stem in ("before", "user", "after"):
                self.host.owned_write(self.host.paths.p(f"/etc/ufw/{stem}{suffix}.rules"), rule_file(stem, family=family))
        for name in ("ufw-init", "ufw-init-functions"):
            self.host.owned_write(self.host.paths.p("/usr/lib/ufw/" + name), (ROOT / name).read_text())

    def build_archive(self, *, artifact_kind="executable", artifact_version="1", confined=False, unix=False, public=False, proxy_protocol=False, public_binding=False, secrets=False, templates=False, independent=False, worker=False, scheduler=False, endpoint_binding=False, rehearsal_safe=False, maintenance=None, managed_dns=None, copies=1, copies_binding=False, application_content=None, arguments=(), environment=None, separate=False, state=None, version="20261114T000000Z-abcdef12"):
        binary = elf("linux-arm64")
        checksum = hashlib.sha256(binary).hexdigest()
        self.topology = parse_topology({"schema": 2, "roles": [
            {"name": "http", "kind": "builtin", "requires": [] if independent else ["relay"], "packages": ["jq"],
             "bindings": {**({} if independent and not endpoint_binding else {"relay": {"endpoint": {"role": "relay", "listener": "api", "scheme": "http"}}}),
                          "checksum": {"executable": {"package": "jq", "path": "/usr/bin/jq"}},
                          **({"relay_public": {"public_listener": {"role": "relay", "listener": "api"}}} if public_binding else {})}},
            {"name": "relay", "kind": "executable", "executable": {"artifact": "relay", "entry": "server"},
             "arguments": [{"listener_address": "api"}, {"listener_port": "api"}, *arguments],
             **({"secret_files": {"TOKEN_FILE": "relay-token"}} if secrets else {}),
             **({"environment": environment} if environment else {}),
             **({"configs": {"private": {"source": "deploy/files/private.yaml", "mode": "rendered-template",
                    "format": "yaml", "path": "relay.yaml", "directory_environment": "XDG_CONFIG_HOME"}}} if templates else {}),
             **({"recovery_rehearsal_safe": True} if rehearsal_safe else {}),
             "listeners": {"api": ({"transport": "tcp", "bind": "public", "tls": "none", "authentication": True}
                                    if public else {"transport": "tcp", "bind": "loopback"})},
             "readiness": {"kind": "http", "listener": "api", "path": "/ready", "status": 200},
             "restart": {"policy": "on-failure", "delay_seconds": 5, "burst": 5},
             "limits": {"memory_bytes": 268435456, "cpu_percent": 100, "tasks": 64},
             **({"account": "separate"} if separate else {}),
             "maintenance": maintenance or ("stop" if independent else "serve"), "state": state or {"kind": "disposable"}},
            *([{"name": "worker", "kind": "builtin"}] if worker else []),
            *([{"name": "scheduler", "kind": "builtin"}] if scheduler else [])],
            **({"secrets": {"relay-token": {"prompt": "Relay token"}}} if secrets else {}),
            "artifacts": {"relay": {"version": artifact_version, "format": "file", "executables": {"server": "relay"},
                "platforms": {"linux-arm64": {"url": "https://example.invalid/relay", "sha256": checksum}}}}})
        payload_bytes = binary
        if artifact_kind == "tar-executable":
            from test_artifacts import tar_bytes
            raw = self.topology.projection()
            payload_bytes = tar_bytes([("relay", binary, 0o755, tarfile.REGTYPE)])
            raw["artifacts"]["relay"]["format"] = "tar.gz"
            raw["artifacts"]["relay"]["platforms"]["linux-arm64"]["sha256"] = hashlib.sha256(payload_bytes).hexdigest()
            self.topology = parse_topology(raw)
        if artifact_kind in ("bundle", "none", "bound"):
            raw = self.topology.projection()
            relay = raw["roles"][1]
            relay["executable"] = {"package": "jq", "path": "/usr/bin/jq"}
            relay["packages"] = ["jq"]
            if artifact_kind == "bundle":
                from test_artifacts import bundle_fixture
                bundle, payload_bytes = bundle_fixture("linux-arm64")
                raw["artifacts"]["relay"] = {
                    "version": bundle.version, "format": bundle.format, "modules": list(bundle.modules),
                    "platforms": {"linux-arm64": {"source": {"release": {"path": "deploy/artifacts/plugin.tar.gz"}}}},
                    "bundles": dict(bundle.bundles), "provenance": {**asdict(bundle.provenance), "service_abi": "1"}}
                relay["artifact_mounts"] = {"extension": {"artifact": "relay", "bundle": "plugin",
                                                         "area": "config", "path": "plugins/extension"}}
            elif artifact_kind == "bound":
                raw["roles"][0]["bindings"]["relay-cli"] = {"executable": {"artifact": "relay", "entry": "server"}}
            else:
                raw["artifacts"] = {}
            self.topology = parse_topology(raw)
        if proxy_protocol:
            raw = self.topology.projection()
            relay = raw["roles"][1]
            relay["listeners"]["api"]["proxy_protocol"] = "v1"
            relay["listeners"]["health"] = {"transport": "tcp", "bind": "loopback"}
            relay["readiness"]["listener"] = "health"
            self.topology = parse_topology(raw)
        if copies_binding:
            raw = self.topology.projection()
            raw["secrets"] = {"copy-token": {"scope": "copy", "prompt": "Copy token"}}
            raw["roles"][1]["secret_files"] = {"TOKEN_FILE": {"secret": "copy-token", "scope": "copy"}}
            raw["roles"][0]["bindings"]["copies"] = {"copies": {"role": "relay", "listener": "api", "scheme": "http", "secret": "copy-token"}}
            self.topology = parse_topology(raw)
        if confined:
            raw = self.topology.projection()
            raw["roles"][1]["network"] = {"confinement": "loopback"}
            raw["roles"][1]["listeners"]["api"]["wildcard"] = True
            self.topology = parse_topology(raw)
        if unix:
            raw = self.topology.projection()
            raw['roles'][0]['requires'] = ['relay']
            raw['roles'][0]['bindings']['relay'] = {'endpoint': {'role': 'relay', 'listener': 'api', 'scheme': 'unix'}}
            raw['roles'][1].update(listeners={'api': {'transport': 'unix', 'socket': 'wl0'}},
                readiness={'kind': 'unix', 'listener': 'api'}, arguments=[{'listener_socket_path': 'api'}],
                environment={'XDG_RUNTIME_DIR': {'listener_socket_directory': 'api'}}, maintenance='continue')
            self.topology = parse_topology(raw)
        self.profile.update(schema=3, placement={"http": 1, "relay": copies, **({"worker": 1} if worker else {}),
                                              **({"scheduler": 1} if scheduler else {})}, listeners={})
        if public:
            from test_host_capabilities import profile
            self.profile["listeners"] = {"relay.api": profile()["listeners"]["relay.ingress"]}
            if managed_dns is not None:
                self.profile["listeners"]["relay.api"]["dns"].update(managed_dns)
            first = self.profile["listeners"]["relay.api"]["ports"][0]
            self.profile["listeners"]["relay.api"]["ports"] = list(range(first, first + copies))
        self.profile = parse_profile(self.profile, self.topology).projection()
        payload = self.host.paths.root / "relay.bin"
        payload.write_bytes(payload_bytes)
        path = "deploy/artifacts/relay.bin"
        self.version = version
        files = {"artisan": binary, "config/deploy.toml": b'[project]\n[app.worker]\nconnection = "target-queue"\n', "public/index.html": application_content if application_content is not None else b"fixture",
                 "private-source-maps/" + self.version + "/a.map": b"{}"}
        payloads = []
        if self.topology.artifacts:
            files[path] = payload_bytes
            members = artifacts.inspect_payload(dict(self.topology.artifacts)["relay"], "linux-arm64", payload, artifacts.ExpansionBudget(), sha256=c.digest(payload))
            payloads.append({"artifact": "relay", "platform": "linux-arm64", "path": path, "sha256": c.digest(payload),
                             "members": [asdict(m) for m in members]})
        if templates:
            files["deploy/files/private.yaml"] = b"token: {{secret.TOKEN_FILE}}\n"
        kinds = artifacts.declared_release_files(self.topology, (), (item["path"] for item in payloads))
        declaration = c.ReleaseDeclaration.parse({"schema": 2, "topology": self.topology.projection(), "profile": self.profile,
            "topology_sha256": self.topology.sha256, "application_executables": {},
            "inventory": [{"path": n, "sha256": hashlib.sha256(v).hexdigest(), "size": len(v),
                           "kind": artifacts.release_member_kind(n, kinds)} for n, v in sorted(files.items())],
            "artifacts": payloads})
        manifest = {"schema": 2, "layout_version": 2, "project_id": self.project["id"], "instance_id": self.profile["instance_id"],
            "instance": "abc-production", "environment": "production", "architecture": "arm64", "native_imaging": False,
            "version": self.version, "commit": "abcdef12", "tree_state": "clean", "built_at": c.now(),
            "source_kind": "git_archive", "source_sha256": "a" * 64, "deployment": declaration.projection(),
            "topology_sha256": self.topology.sha256, "files": {n: hashlib.sha256(v).hexdigest() for n, v in files.items()}}
        files["manifest.json"] = json.dumps(manifest).encode()
        with tarfile.open(self.archive, "w:gz") as stream:
            for name, data in files.items():
                item = tarfile.TarInfo(name)
                item.size = len(data)
                stream.addfile(item, io.BytesIO(data))

    def request(self, action, **kwargs):
        if action == "activate" and "plan_token" not in kwargs:
            kwargs.setdefault("operation_id", str(uuid.uuid4()))
            reviewed = self.request("release-plan", **kwargs)
            self.assertTrue(reviewed["ok"])
            kwargs["plan_token"] = reviewed["plan_token"]
        return manager.execute(self.host, action, {**self.envelope, "project": self.project, "profile": self.profile, **kwargs})

    @contextmanager
    def trampoline(self, unit):
        """runtime-v1's actual generation/pinning boundary, with only its machine paths and root ownership mapped."""
        module_spec = importlib.util.spec_from_file_location("test_runtime_coordinator", TOOLS / "server/runtime_v1.py")
        runtime = importlib.util.module_from_spec(module_spec)
        module_spec.loader.exec_module(runtime)
        self.host.owned_write(self.host.paths.p("/proc/self/cgroup"), "0::/system.slice/" + unit)
        self.host.owned_write(self.host.paths.p("/proc/self/stat"), "22 (coordinator) " + " ".join(["S"] + ["0"] * 18 + ["42"]))
        def mapped(value):
            path = Path(value)
            return self.host.paths.p(str(path)) if path.is_absolute() and not path.is_relative_to(self.host.paths.root) else path
        with patch.object(runtime, "ROOT", self.host.paths.p("/usr/local/lib/foundry")), \
                patch.object(runtime, "STATE", self.host.paths.state / "admission"), \
                patch.object(runtime, "PINS", self.host.paths.p("/run/foundry/runtime-pins")), \
                patch.object(runtime, "Path", side_effect=mapped), \
                patch.object(runtime, "owned", side_effect=lambda path: admission.protected_path(self.host, path, "file" if path.is_file() else "directory")), \
                patch.object(runtime, "pin_directory", side_effect=lambda path: admission.protected_directory(self.host, path)), \
                patch.object(runtime, "os", SimpleNamespace(**{**vars(os), "geteuid": lambda: 0})), \
                patch("host.Host", return_value=self.host):
            yield runtime

    def run_coordinator(self, unit, *, refusal=None):
        content = self.host.paths.p("/etc/systemd/system/" + unit).read_text()
        arguments = shlex.split(next(line.split("=", 1)[1] for line in content.splitlines() if line.startswith("ExecStart=")))[3:]
        with self.trampoline(unit) as runtime, patch.dict(os.environ, INVOCATION_ID=uuid.uuid4().hex):
            with patch("sys.stderr", new_callable=io.StringIO) as message:
                self.assertEqual(runtime.main(arguments), 1 if refusal else 0, message.getvalue())
                if refusal:
                    self.assertEqual(message.getvalue().strip(), f"feature_runtime_refused: {arguments[0]}: {refusal}")


class FeatureWiringTests(FeatureWiringFixture):
    def test_the_memory_limit_reaches_the_http_process(self):
        self.build_archive(worker=True, environment={"GOMEMLIMIT": {"literal": "100MiB"}})
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        limits = {}
        for process, inventory, name in self.host.running.values():
            base = services.runtime_base(inventory.specs[name].identity, inventory.resolution.id)
            dispatch = c.read_json(self.host.paths.p(base) / "invocations" / process.invocation_id / "dispatch.json")
            limits[name.role] = dispatch["environment"].get("GOMEMLIMIT")
        # A role with an executable of its own keeps the value that its declaration sets.
        self.assertEqual(limits, {"http": "512MiB", "relay": "100MiB", "worker": None})

    def test_a_release_that_was_only_reviewed_never_extends_the_certificate(self):
        bootstrap = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(),
                     plan_token=bootstrap["plan_token"], confirm=True)
        self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                     operation_id=str(uuid.uuid4()))
        self.build_archive(version="20261115T000000Z-abcdef12")
        with patch.object(certificates, "ensure_hostnames", wraps=certificates.ensure_hostnames) as names:
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        names.assert_called_once()
        self.assertEqual(len(names.call_args.args[3]), 1)

    def test_release_review_refuses_an_extracted_manifest_with_a_different_digest(self):
        bootstrap = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(),
                     plan_token=bootstrap["plan_token"], confirm=True)
        operation = str(uuid.uuid4())
        manifests = []
        validate_manifest = release.validate_manifest

        def validate_with_build_number(*args, **kwargs):
            manifest = validate_manifest(*args, **kwargs)
            manifest["build_number"] = 1 if not manifests else 1.0
            manifests.append(manifest)
            return manifest

        with patch.object(release, "validate_manifest", side_effect=validate_with_build_number), \
                self.assertRaises(c.DeployError) as failure:
            self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                         operation_id=operation)

        inspected, extracted = manifests
        self.assertEqual(inspected, extracted)
        self.assertNotEqual(c.canonical_digest(inspected), c.canonical_digest(extracted))
        self.assertEqual(failure.exception.code, "release_identity")
        self.assertEqual(failure.exception.detail, "Extracted release differs from the inspected archive.")
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertFalse(release.release_path(self.host, entry, self.version).exists())

    def review_candidate(self, version):
        self.build_archive(version=version)
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive),
                     "operation_id": str(uuid.uuid4())}
        review = self.request("release-plan", **arguments)
        return {**arguments, "plan_token": review["plan_token"]}

    def select_backup_enabled_release(self):
        first = self.request("activate", **self.review_release())
        self.profile = first["profile_update"]
        registry, entry = self.host.require_identity(self.project, self.profile)
        configure_scheduled_backup(self.host, registry, entry)

    def assert_registry_review_stale(self, arguments):
        _, entry = self.host.require_identity(self.project, self.profile)
        selection = entry["deployment_selection"]
        command_count = len(self.host.commands)
        with patch.object(feature_network, "withdraw", wraps=feature_network.withdraw) as withdraw, \
                self.assertRaises(c.DeployError) as error:
            self.request("activate", **arguments)
        withdraw.assert_not_called()
        self.assertEqual(error.exception.code, "stale_plan")
        self.assertTrue(error.exception.detail.endswith("Changed observation keys: host_configuration_sha256."))
        path = operations.directory(self.host, arguments["operation_id"]) / "stale-plan.json"
        self.assertEqual(c.read_json(path), {"observation_keys": ["host_configuration_sha256"]})
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(entry["deployment_selection"], selection)
        self.assertFalse(any(args[:2] == ["systemctl", "stop"] for args in self.host.commands[command_count:]))

    def test_reviewed_activation_accepts_scheduled_backup_and_rejects_shared_configuration_change(self):
        import feature_plan
        self.select_backup_enabled_release()
        arguments = self.review_candidate("20261116T000000Z-abcdef12")
        registry_before, entry_before = self.host.require_identity(self.project, self.profile)
        run_scheduled_backup(self.host)
        registry, entry = self.host.require_identity(self.project, self.profile)
        self.assertGreater(registry["revision"], registry_before["revision"])
        receipts = entry["backup"]
        self.assertEqual(receipts["attempt"]["outcome"], "complete")
        self.assertEqual(receipts["keys"]["status"], "complete")
        self.assertEqual(receipts["database"]["kind"], "scheduled")
        self.assertTrue(receipts["last_complete_id"])
        self.assertNotEqual(receipts["last_complete_id"], entry_before["backup"]["last_complete_id"])
        self.assertEqual(receipts["last_complete_id"], receipts["database"]["backup_id"])
        self.assertEqual(receipts, self.host.load_state(entry)["backup"])
        with patch.object(feature_plan, "reviewed", wraps=feature_plan.reviewed) as checks:
            result = self.request("activate", **arguments)
        self.assertTrue(result["ok"])
        self.assertEqual(checks.call_count, 2)
        self.assertIsNotNone(checks.call_args.kwargs["pin"])
        self.profile = result["profile_update"]
        _, entry = self.host.require_identity(self.project, self.profile)
        _, selection, inventory, _ = lifecycle.load(self.host, entry)
        self.assertEqual(selection.admission.disposition, c.AdmissionDisposition.COMMITTED)
        self.assertEqual(inventory.deployment.release, "20261116T000000Z-abcdef12")

        arguments = self.review_candidate("20261117T000000Z-abcdef12")
        registry = self.host.read_registry()
        registry["shared"]["postgresql"]["capacity"] = capacity.postgres(4096)
        self.host.journal(registry)
        self.assert_registry_review_stale(arguments)

    def test_executor_rechecks_release_registry_after_request_handoff(self):
        import feature_plan
        self.select_backup_enabled_release()
        machine_run = self.host.run
        for changed_configuration, version in ((True, "20261116T000000Z-abcdef12"), (False, "20261117T000000Z-abcdef12")):
            with self.subTest(changed_configuration=changed_configuration):
                arguments = self.review_candidate(version)
                def run(args, **kwargs):
                    if args[0] == "systemd-run":
                        if changed_configuration:
                            with self.host.lock("host"):
                                registry = self.host.read_registry()
                                registry["shared"]["postgresql"]["capacity"] = capacity.postgres(4096)
                                self.host.journal(registry)
                        else:
                            run_scheduled_backup(self.host)
                    return machine_run(args, **kwargs)
                with patch.object(self.host, "run", side_effect=run), \
                        patch.object(feature_plan, "reviewed", wraps=feature_plan.reviewed) as checks:
                    if changed_configuration:
                        self.assert_registry_review_stale(arguments)
                    else:
                        self.assertTrue(self.request("activate", **arguments)["ok"])
                self.assertEqual(checks.call_count, 2)
                self.assertNotIn("pin", checks.call_args_list[0].kwargs)
                self.assertEqual(checks.call_args_list[1].kwargs["pin"], self.host.operation_pin)

    def test_feature_activation_and_rollback_reject_pre_digest_reviews(self):
        first = self.request("activate", **self.review_release())
        self.profile = first["profile_update"]
        second = self.request("activate", **self.review_candidate("20261116T000000Z-abcdef12"))
        self.profile = second["profile_update"]
        self.build_archive(version="20261117T000000Z-abcdef12")
        for action, selection in (
            ("activate", {"archive": str(self.archive), "archive_sha256": c.digest(self.archive)}),
            ("rollback", {"target": first["version"], "expected_current": second["version"]}),
        ):
            with self.subTest(action=action):
                operation = str(uuid.uuid4())
                self.request("release-plan", operation_id=operation, **selection)
                path = operations.directory(self.host, operation) / "release-plan.json"
                saved = c.read_json(path)
                public = saved["public"]
                public["observations"].pop("host_configuration_sha256")
                public["observations"][PRE_DIGEST_REGISTRY_OBSERVATION] = self.host.read_registry()["revision"]
                public.pop("plan_token")
                public["plan_token"] = c.canonical_digest(public)
                c.atomic_json(path, saved, mode=0o600)
                with self.assertRaises(c.DeployError) as error:
                    self.request(action, operation_id=operation, plan_token=public["plan_token"], **selection)
                self.assertEqual(error.exception.code, "stale_plan")
                self.assertEqual(c.read_json(path.with_name("stale-plan.json")),
                                 {"observation_keys": ["host_configuration_sha256", PRE_DIGEST_REGISTRY_OBSERVATION]})

    def test_settings_before_the_first_release_name_the_way_forward(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        with self.assertRaises(c.DeployError) as refused:
            self.request("config-set", secrets={"configuration": {"MAIL__FROM": "ops@example.test"}}, confirm=True)
        self.assertEqual(refused.exception.code, "no_release")
        self.assertIn("bootstrap", refused.exception.detail)

    def configure_initial_backup(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        registry, entry = self.host.require_identity(self.project, self.profile)
        entry["backup"]["destination_ref"] = release.backup.CONFIG
        self.host.journal(registry, entry)
        return entry

    def test_first_feature_activation_takes_one_full_backup_after_selection_commits(self):
        entry = self.configure_initial_backup()
        label = "20261116-020000F"
        def archive(host, selected_entry):
            state = host.load_state(selected_entry)
            self.assertEqual(state["last_attempt"]["outcome"], "succeeded")
            self.assertEqual(state["status"], "healthy")
            # An operation without its receipt is cleaned up, which stops the new release.
            self.assertTrue((operations.directory(host, state["last_attempt"]["operation_id"]) / "complete.json").exists())
            self.assertTrue(state["backup"]["initial_operation_id"])
            _, selection, inventory, _ = lifecycle.load(host, selected_entry)
            self.assertEqual(selection.admission.disposition, c.AdmissionDisposition.COMMITTED)
            return {"status": "complete", "coverage": release.backup.service_coverage(inventory),
                    "deployment_sha256": c.canonical_digest(c.record_document(inventory.deployment))}
        with patch.object(release.backup, "_info", return_value=[
                {"label": label, "type": "full", "timestamp": {"stop": int(time.time())}}]), \
                patch.object(release.backup, "_database_backup", return_value=label) as database, \
                patch.object(release.backup, "_backrest"), \
                patch.object(release.backup, "archive_keys", side_effect=archive) as keys:
            first = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
            self.assertTrue(first["ok"])
            self.assertEqual(first["retention"], upgrades.helper_bundle_retention_notice())
            self.assertEqual(first["retention"]["code"], "helper_bundles_retained")
            self.assertNotIn("error", first["retention"])
            self.profile = first["profile_update"]
            state = self.host.load_state(entry)
            self.assertEqual(state["backup"]["last_complete_id"], state["backup"]["initial_operation_id"])
            self.build_archive(version="20261116T000000Z-abcdef12")
            second = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
            self.assertTrue(second["ok"])
            self.profile = second["profile_update"]
            self.rollback_target(first["version"])
        database.assert_called_once_with(self.host, "full")
        keys.assert_called_once()

    def test_feature_initial_backup_failure_keeps_activation_successful_and_uuid(self):
        entry = self.configure_initial_backup()
        with patch.object(release.backup, "_info", return_value=[]), \
                patch.object(release.backup, "_database_backup", side_effect=c.DeployError("command_failed", "private-canary")) as database, \
                patch.object(release.backup, "run_backup", wraps=release.backup.run_backup) as run:
            result = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
            self.profile = result["profile_update"]
            operation = self.host.load_state(entry)["backup"]["initial_operation_id"]
            self.build_archive(version="20261116T000000Z-abcdef12")
            second = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
            self.profile = second["profile_update"]
        self.assertTrue(result["ok"])
        self.assertTrue(second["ok"])
        self.assertIn("backup_missing", result["warnings"])
        self.assertIn("backup_missing", second["warnings"])
        state = self.host.load_state(entry)
        self.assertEqual(state["status"], "healthy")
        self.assertEqual(state["last_attempt"]["outcome"], "succeeded")
        self.assertEqual(state["backup"]["initial_operation_id"], operation)
        self.assertEqual(state["backup"]["attempt"]["operation_id"], operation)
        self.assertEqual([call.args[2:] for call in run.call_args_list], [(operation, "full"), (operation, "full")])
        database.assert_called_once_with(self.host, "full")
        self.assertNotIn("private-canary", json.dumps(state))
        result = report.collect_report(self.host)
        finding = next(item for item in result["problems"] if item["code"] == "backup_missing")
        self.assertIn("ACTION=backup-run BACKUP_KIND=full", finding["detail"])

    def test_bootstrap_resumes_unchanged_invalid_registered_graph_but_cannot_activate(self):
        self.build_archive(maintenance="stop")
        topology = self.topology.projection()
        # Simulate an older tool registering this graph before package installation fails.
        with patch("feature_maintenance.stopped_roles", return_value=set()):
            plan = self.request("bootstrap-plan", topology=topology)
            with patch.object(packages, "install_missing", side_effect=c.DeployError("package_failed", "Installation failed.")), \
                    self.assertRaises(c.DeployError) as error:
                self.request("bootstrap-apply", topology=topology, plan_token=plan["plan_token"], confirm=True)
            self.assertEqual(error.exception.code, "package_failed")
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(entry["provisioning"]["state"], "failed")
        self.assertEqual(entry["topology"], {**topology, "sha256": self.topology.sha256})

        plan = self.request("bootstrap-plan", topology=topology)
        self.assertTrue(plan["ok"])
        corrected = self.topology.projection()
        corrected["roles"][1]["maintenance"] = "continue"
        with self.assertRaises(c.DeployError) as error:
            self.request("bootstrap-plan", topology=corrected)
        self.assertEqual(error.exception.code, "topology_change_required")
        self.assertEqual(error.exception.detail, "Topology changes require a release plan.")

        resumed = self.request("bootstrap-apply", topology=topology, plan_token=plan["plan_token"], confirm=True)
        self.assertEqual(resumed["provisioning"], "ready")
        with self.assertRaises(c.DeployError) as error:
            self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                         operation_id=str(uuid.uuid4()))
        self.assertEqual(error.exception.code, "maintenance_graph")
        self.assertFalse(self.host.running)

    def test_bootstrap_accepts_continuing_provider_with_two_copy_secrets(self):
        self.build_archive(maintenance="continue", copies=2, copies_binding=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.assertTrue(plan["ok"])
        self.assertEqual(plan["entry"]["topology"], {**self.topology.projection(), "sha256": self.topology.sha256})
        self.assertEqual(len(plan["observations"]["required_service_secrets"]), 2)

    def test_confined_wildcard_lifecycle_and_failed_proof_close_all_work(self):
        import network_confinement
        self.build_archive(confined=True)
        plan = self.request('bootstrap-plan', topology=self.topology.projection())
        self.request('bootstrap-apply', topology=self.topology.projection(), plan_token=plan['plan_token'], confirm=True)
        with patch.object(network_confinement, 'isolation', return_value={'programs': [[17], [18]]}) as proof:
            self.request('activate', archive=str(self.archive), archive_sha256=c.digest(self.archive))
            _, entry = self.host.require_identity(self.project, self.profile)
            _, selection, inventory, _ = lifecycle.load(self.host, entry)
            self.assertEqual(selection.minimum_generation, upgrades.selection_minimum_generation())
            self.assertTrue(proof.called)
            text = self.host.paths.p('/etc/systemd/system/' + inventory.units[inventory.identity('relay')]).read_text()
            self.assertIn(network_confinement.FILTER, text)
            self.request('restart')
        with patch.object(network_confinement, 'isolation', side_effect=c.DeployError('network_confinement', 'No BPF')):
            with self.assertRaises(c.DeployError):
                self.request('restart')
        self.assertFalse(self.host.running)

    def test_unix_lifecycle_prepares_descriptors_and_builtin_write_access(self):
        self.build_archive(unix=True)
        plan = self.request('bootstrap-plan', topology=self.topology.projection())
        self.request('bootstrap-apply', topology=self.topology.projection(), plan_token=plan['plan_token'], confirm=True)
        self.request('activate', archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        _, selection, inventory, launch = lifecycle.load(self.host, entry)
        self.assertEqual(selection.minimum_generation, upgrades.selection_minimum_generation())
        endpoint, = inventory.resolution.unix_endpoints
        self.assertEqual([e.role for e in inventory.resolution.endpoints], ['http'])
        descriptor = c.read_json(self.host.paths.p(launch['descriptors']['http']))
        self.assertEqual(descriptor['bindings']['endpoints'][0]['endpoint'],
                         {key: value for key, value in asdict(endpoint).items() if key != 'ordinal'})
        self.assertEqual(descriptor['bindings']['endpoints'][0]['scheme'], 'unix')
        directory = self.host.paths.p(endpoint.directory)
        self.assertEqual(directory.stat().st_mode & 0o777, 0o700)
        self.assertEqual(directory.stat().st_uid, entry['allocations']['uid'])
        for name in inventory.units:
            text = self.host.paths.p('/etc/systemd/system/' + inventory.units[name]).read_text()
            self.assertIn(endpoint.directory, text)
        self.request('restart')
        self.assertEqual(self.host.started[-2:], ['relay', 'http'])
        self.request('stop')
        self.assertFalse(self.host.running)


    def test_systemctl_status_codes_and_check_semantics(self):
        self.host.owned_write(self.host.paths.p("/etc/systemd/system/foundry-absent.service"), "[Service]\nExecStart=/bin/true\n")
        for action, output, code in (("is-enabled", "disabled", 1), ("is-active", "inactive", 3),
                                     ("is-failed", "inactive", 1)):
            args = ["systemctl", action, "foundry-absent.service"]
            result = self.host.run(args, check=False)
            self.assertEqual((result.stdout, result.returncode), (output, code))
            with self.assertRaises(c.DeployError):
                self.host.run(args)
        self.host.failed.add("foundry-absent.service")
        self.assertEqual(self.host.run(["systemctl", "is-failed", "foundry-absent.service"]).stdout, "failed")
        for action in ("is-enabled", "is-active", "is-failed"):
            self.assertEqual(self.host.run(["systemctl", action, "missing.service"], check=False).returncode, 4)

    def test_initial_validation_failure_cleans_up_and_allows_fresh_review(self):
        self.build_archive(public=True)
        self.configure_firewall()
        bootstrap = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(),
                     plan_token=bootstrap["plan_token"], confirm=True)
        operation = str(uuid.uuid4())
        run = self.host.run
        failed = False
        def fail_observation(args, **kwargs):
            nonlocal failed
            if not failed and args[:2] == ["systemctl", "show"] and "--property=Id,LoadState,ActiveState,MainPID,ControlPID,ControlGroup,Job" in args:
                failed = True
                return self.host.check_result(subprocess.CompletedProcess(args, 1, "secret-output", "secret-error"),
                                              check=kwargs.get("check", True))
            return run(args, **kwargs)
        with patch.object(self.host, "run", side_effect=fail_observation), self.assertRaises(c.DeployError):
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=operation)
        self.assertTrue(failed)
        self.assertEqual(self.host.started, [])
        root = operations.directory(self.host, operation)
        commands = c.read_json(root / "operation-commands.json")
        self.assertEqual(len(commands), 1)
        self.assertEqual(commands[0]["command"], "systemctl")
        self.assertEqual(commands[0]["subcommand"], "show")
        self.assertEqual(commands[0]["exit_status"], 1)
        self.assertEqual(len(commands[0]["units"]), 1)
        self.assertNotIn("secret-", json.dumps(commands))
        self.assertEqual((root / "operation-commands.json").stat().st_mode & 0o777, 0o600)
        self.assertTrue((root / "cleanup-closure.json").exists())
        _, entry = self.host.require_identity(self.project, self.profile)
        store = admission.AdmissionStore(self.host, self.profile["instance_id"])
        store.require_cleanup_clear()
        self.assertEqual(self.host.load_state(entry)["last_attempt"]["outcome"], "failed")
        self.assertEqual(c.read_json(store.durable / "cleanup" / (operation + ".json"))["status"], "complete")
        self.assertTrue(self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))["ok"])

    def executor_review(self, concurrent=False, preexisting=False, session_churn=False, scheduled_outcome=None):
        self.build_archive(public=True)
        sessions, session = iter(range(44838, 99999)), ["44837"]
        self.configure_firewall()
        bootstrap = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(),
                     plan_token=bootstrap["plan_token"], confirm=True)
        operation = str(uuid.uuid4())
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive),
                     "operation_id": operation}
        # Exercise the real package snapshot adapter and both review calls. The
        # kernel fake exposes the transient service only once systemd-run owns it.
        machine_run = self.host.run
        scheduled_unit = "foundry-backup-diff-cluster.service"
        scheduled_timer = scheduled_unit.removesuffix(".service") + ".timer"
        scheduled = {"LoadState": "loaded", "ActiveState": "inactive", "SubState": "dead",
                     "MainPID": "0", "UnitFileState": "static", "FragmentPath": "/etc/systemd/system/" + scheduled_unit,
                     "Type": "oneshot", "Transient": "no", "TriggeredBy": scheduled_timer}
        timer = {"LoadState": "loaded", "ActiveState": "active", "SubState": "waiting", "UnitFileState": "enabled",
                 "FragmentPath": "/etc/systemd/system/" + scheduled_timer}
        def run(args, **kwargs):
            if scheduled_outcome and args[0] == "systemd-run":
                scheduled.update(ActiveState="activating", SubState="start", MainPID="234")
                timer["SubState"] = "running"
                self.assertEqual(actual_activation_snapshot(self.host)[scheduled_unit]["MainPID"], "234")
                if scheduled_outcome != "activating":
                    scheduled.update(ActiveState=scheduled_outcome, SubState="failed" if scheduled_outcome == "failed" else "dead",
                                     MainPID="0")
                    timer["SubState"] = "waiting"
            pin = getattr(self.host, "operation_pin", None)
            rows = {scheduled_unit: scheduled, scheduled_timer: timer} if scheduled_outcome else {}
            if pin is not None or preexisting:
                record = {"LoadState": "loaded", "ActiveState": "active" if pin else "inactive",
                          "SubState": "running" if pin else "dead", "MainPID": "321" if pin else "0",
                          "UnitFileState": "transient", "FragmentPath": "private-canary"}
                rows["foundry-operation-" + operation + ".service"] = record
                if concurrent and pin is not None:
                    rows["foundry-operation-" + str(uuid.UUID(int=123)) + ".service"] = record
            if session_churn and args[:2] == ["systemctl", "list-units"]:
                # The root user manager restarts with each SSH login (incident 2026-11-16).
                session[0] = str(next(sessions))
            if session_churn:
                rows["user@0.service"] = {"LoadState": "loaded", "ActiveState": "active", "SubState": "running",
                                          "MainPID": session[0], "UnitFileState": "static",
                                          "FragmentPath": "/usr/lib/systemd/system/user@.service"}
            output = None
            if args[:2] == ["systemctl", "list-unit-files"]:
                output = ""
            elif args[:2] == ["systemctl", "list-units"]:
                output = "\n".join(rows)
            elif args[:2] == ["systemctl", "show"] and "-p" in args:
                # Real systemd also answers the classification properties.
                kind = {"Type": "simple", "TriggeredBy": "", "Transient": "yes", "RemainAfterExit": "no"}
                output = "\n\n".join(
                    "Id=" + name + "\n" + "\n".join(
                        key + "=" + value for key, value in {**kind, **rows[name]}.items() if key in args)
                    for name in args[2:args.index("--no-pager")])
            if output is not None:
                return subprocess.CompletedProcess(args, 0, output, "")
            return machine_run(args, **kwargs)
        import feature_plan
        with patch.object(self.host, "run", side_effect=run), \
                patch.object(packages, "_activation_snapshot", wraps=actual_activation_snapshot), \
                patch.object(feature_plan, "reviewed", wraps=feature_plan.reviewed) as checks:
            plan = self.request("release-plan", **arguments)
            if concurrent or preexisting or scheduled_outcome == "failed":
                with self.assertRaises(c.DeployError) as error:
                    self.request("activate", **arguments, plan_token=plan["plan_token"])
                self.assertEqual(error.exception.code, "stale_plan")
                self.assertIn("packages", error.exception.detail)
                self.assertNotIn("private-canary", error.exception.detail)
                root = operations.directory(self.host, operation)
                diagnostic = c.read_json(root / "stale-plan.json")
                self.assertEqual(diagnostic, {"observation_keys": ["packages"]})
                self.assertEqual(c.read_json(root / "result.json")["error"]["detail"], error.exception.detail)
                self.assertEqual(self.host.started, [])
            else:
                self.assertTrue(self.request("activate", **arguments, plan_token=plan["plan_token"])["ok"])
            self.assertEqual(checks.call_count, 2)
            self.assertNotIn("pin", checks.call_args_list[0].kwargs)
            self.assertEqual(checks.call_args_list[1].kwargs["pin"], self.host.operation_pin)

    def test_executor_review_accepts_only_its_own_transient_unit(self):
        self.executor_review()

    def test_executor_review_rejects_concurrent_activation_with_names_only(self):
        self.executor_review(concurrent=True)

    def test_executor_review_does_not_hide_changes_to_a_preexisting_unit(self):
        self.executor_review(preexisting=True)

    def test_review_ignores_root_session_churn_between_review_and_confirm(self):
        self.executor_review(session_churn=True)

    def test_executor_review_accepts_completed_scheduled_unit(self):
        self.executor_review(scheduled_outcome="inactive")

    def test_executor_review_accepts_a_scheduled_unit_that_is_still_running(self):
        self.executor_review(scheduled_outcome="activating")

    def test_executor_review_rejects_failed_scheduled_unit(self):
        self.executor_review(scheduled_outcome="failed")

    def review_release(self):
        bootstrap = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=bootstrap["plan_token"], confirm=True)
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive),
                     "operation_id": str(uuid.uuid4())}
        plan = self.request("release-plan", **arguments)
        return {**arguments, "plan_token": plan["plan_token"]}

    def test_release_confirmation_ignores_unrelated_dpkg_changes(self):
        self.host.package_inventory["unrelated"] = installed()
        arguments = self.review_release()
        self.host.package_inventory["unrelated"] = installed("2")
        self.assertTrue(self.request("activate", **arguments)["ok"])

    def test_release_confirmation_ignores_foreign_daemon_restart(self):
        rows = {"cron.service": {"LoadState": "loaded", "ActiveState": "active", "SubState": "running",
                                 "MainPID": "10", "UnitFileState": "enabled", "FragmentPath": "/usr/lib/systemd/system/cron.service"}}
        with patch.object(packages, "_activation_snapshot", side_effect=lambda host: copy.deepcopy(rows)), \
                patch.object(packages, "_activation_classification", return_value={}):
            arguments = self.review_release()
            rows["cron.service"]["MainPID"] = "20"
            self.assertTrue(self.request("activate", **arguments)["ok"])

    def test_release_confirmation_refuses_required_package_changes(self):
        arguments = self.review_release()
        self.host.package_inventory["nginx"] = installed("2")
        with self.assertRaises(c.DeployError) as error:
            self.request("activate", **arguments)
        self.assertEqual(error.exception.code, "stale_plan")
        self.assertEqual(self.host.started, [])

    def test_release_confirmation_accepts_closed_sessions_without_querying_vanished_units(self):
        rows = {name: {"LoadState": "loaded", "ActiveState": "active", "SubState": "running", "MainPID": "500",
                       "UnitFileState": "static" if name.startswith("user@") else "transient", "FragmentPath": ""}
                for name in ("user@1000.service", "session-3.scope", "run-u12.service")}
        machine_run = self.host.run
        def run(args, **kwargs):
            if args[:2] == ["systemctl", "show"] and "TriggeredBy" in args:
                output = "\n\n".join("Id=" + name + "\nType=simple\nTriggeredBy=\nTransient=yes\nUnitFileState="
                    + rows[name]["UnitFileState"] for name in args[2:args.index("--no-pager")] if name in rows)
                return subprocess.CompletedProcess(args, 0, output, "")
            return machine_run(args, **kwargs)
        with patch.object(self.host, "run", side_effect=run), \
                patch.object(packages, "_activation_snapshot", side_effect=lambda host: copy.deepcopy(rows)):
            arguments = self.review_release()
            rows.clear()
            # No systemctl classification response exists for any vanished unit.
            self.assertTrue(self.request("activate", **arguments)["ok"])

    def test_release_confirmation_waits_for_background_apt(self):
        arguments = self.review_release()
        busy = [True]
        inspect = packages.inspect
        def observe(*args, **kwargs):
            result = inspect(*args, **kwargs)
            return {**result, "state": "busy"} if busy[0] else result
        def finish_apt(seconds):
            busy[0] = False
        with patch.object(packages, "_locks", side_effect=lambda host: ["dpkg"] if busy[0] else []), \
                patch.object(packages.time, "sleep", side_effect=finish_apt), \
                patch.object(packages, "inspect", side_effect=observe):
            self.assertTrue(self.request("activate", **arguments)["ok"])

    def test_release_confirmation_refuses_apt_lock_at_deadline(self):
        arguments = self.review_release()
        with patch.object(packages, "_locks", return_value=["dpkg"]), \
                patch.object(packages, "LOCK_WAIT_SECONDS", 0), self.assertRaises(c.DeployError) as error:
            self.request("activate", **arguments)
        self.assertEqual(error.exception.code, "package_locked")
        self.assertEqual(self.host.started, [])

    def test_public_bootstrap_applies_reviewed_https_warning_without_opening_base_ports(self):
        self.build_archive(public=True)
        self.configure_firewall()
        base_files = {}
        for family, suffix in ((4, ""), (6, "6")):
            self.host.firewall_live[family] = self.host.firewall_live[family].replace("--dport 443", "--dport 8443")
            path = self.host.paths.p(f"/etc/ufw/user{suffix}.rules")
            content = path.read_text().replace("--dport 443", "--dport 8443")
            path.write_text(content)
            base_files[path] = content
        topology = self.topology.projection()
        with patch.object(self.host, "owned_write", wraps=self.host.owned_write) as write:
            plan = self.request("bootstrap-plan", topology=topology)
            warning, = [item for item in plan["findings"] if item["code"] == "firewall_https_closed"]
            self.assertEqual(warning["kind"], "warning")
            write.assert_not_called()
            with self.assertRaises(c.DeployError) as error:
                self.request("bootstrap-apply", topology=topology, plan_token="0" * 64, confirm=True)
            self.assertEqual(error.exception.code, "plan_changed")
            write.assert_not_called()
            result = self.request("bootstrap-apply", topology=topology, plan_token=plan["plan_token"], confirm=True)
            self.assertTrue(result["ok"])
            self.assertEqual(result["provisioning"], "ready")
            for call in write.call_args_list:
                self.assertNotIn(call.args[0], base_files)
        self.assertEqual({path: path.read_text() for path in base_files}, base_files)
        for text in self.host.firewall_live.values():
            self.assertNotIn("--dport 443 ", text)
        self.assertFalse([cmd for cmd in self.host.commands if cmd[0] == "ufw" and cmd[1:] not in (["status"], ["reload"])])

    def test_bootstrap_confirmation_refuses_new_declared_public_listener(self):
        self.build_archive(public=True)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        port = self.host.public_profile.listeners[0][1].ports[0]
        machine_run = self.host.run
        def run(args, **kwargs):
            if args == ["ss", "-Hltn"]:
                return subprocess.CompletedProcess(args, 0, f"LISTEN 0 128 0.0.0.0:{port} 0.0.0.0:*", "")
            return machine_run(args, **kwargs)
        with patch.object(self.host, "run", side_effect=run), patch.object(provision, "_ensure_roots") as mutate, \
                self.assertRaises(c.DeployError) as error:
            self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.assertEqual(error.exception.code, "plan_changed")
        mutate.assert_not_called()

    def test_release_planning_waits_for_apt_then_confirms(self):
        bootstrap = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=bootstrap["plan_token"], confirm=True)
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        busy = [True]
        def finish_apt(seconds):
            busy[0] = False
        with patch.object(packages, "_locks", side_effect=lambda host: ["dpkg"] if busy[0] else []), \
                patch.object(packages.time, "sleep", side_effect=finish_apt) as wait:
            plan = self.request("release-plan", **arguments)
            wait.assert_called_once()
            self.assertEqual(plan["observations"]["packages"]["state"], "ready")
            self.assertTrue(self.request("activate", **arguments, plan_token=plan["plan_token"])["ok"])

    def test_release_planning_refuses_apt_lock_without_publishing_token(self):
        bootstrap = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=bootstrap["plan_token"], confirm=True)
        operation = str(uuid.uuid4())
        with patch.object(packages, "_locks", return_value=["dpkg"]), \
                patch.object(packages, "LOCK_WAIT_SECONDS", 0), self.assertRaises(c.DeployError) as error:
            self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=operation)
        self.assertEqual(error.exception.code, "package_locked")
        self.assertFalse((operations.directory(self.host, operation) / "release-plan.json").exists())

    def test_tools_plan_accepts_retained_releases_from_an_earlier_reviewed_topology(self):
        # Production 2026-11-16: releases built before a reviewed topology change stay
        # retained, and tools-plan refused them with release_identity.
        self.build_archive(public=True)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.assertTrue(self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))["ok"])
        _, entry = self.host.require_identity(self.project, self.profile)
        earlier = next((self.host.paths.opt(entry["name"]) / "releases").iterdir())
        manifest = c.read_json(earlier / "manifest.json")
        declaration = manifest["deployment"]
        relay = next(role for role in declaration["topology"]["roles"] if role["name"] == "relay")
        relay["restart"]["delay_seconds"] += 1
        declaration["topology_sha256"] = parse_topology(declaration["topology"]).sha256
        manifest.pop("topology_sha256", None)
        c.atomic_json(earlier / "manifest.json", manifest)
        self.assertNotEqual(declaration["topology_sha256"], entry["topology"]["sha256"])
        upgrades.tools_upgrade(self.host, self.host.read_registry(), TOOLS)

    def test_running_hook_waits_through_the_execve_environment_window(self):
        # Production 2026-11-16: /proc/<pid>/exe already named the workload while its
        # environment still read empty, so the first identity check failed the start.
        self.build_archive(public=True)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        real, missed = admission.executor_alive, set()

        def alive(host, expected):
            if self.host.starting and self.host.starting not in missed:
                missed.add(self.host.starting)
                return False
            return real(host, expected)

        with patch.object(admission, "executor_alive", side_effect=alive):
            self.assertTrue(self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))["ok"])
        self.assertTrue(missed)

    def test_first_public_release_plans_without_dns_and_dns_changes_do_not_gate_apply(self):
        import socket
        self.build_archive(public=True)
        self.configure_firewall()
        with patch.object(listeners, 'observe_dns', wraps=actual_observe_dns), \
                patch('host.resolve_addresses', side_effect=socket.gaierror(-2, 'missing')):
            bootstrap = self.request('bootstrap-plan', topology=self.topology.projection())
        self.assertEqual(bootstrap['observations']['dns'][0]['state'], 'unresolved')
        with patch.object(listeners, 'observe_dns', wraps=actual_observe_dns), \
                patch('host.resolve_addresses', side_effect=subprocess.TimeoutExpired('resolver', 2)):
            self.request('bootstrap-apply', topology=self.topology.projection(), plan_token=bootstrap['plan_token'], confirm=True)
        operation = str(uuid.uuid4())
        with patch.object(listeners, 'observe_dns', wraps=actual_observe_dns), \
                patch('host.resolve_addresses', side_effect=socket.gaierror(-2, 'missing')):
            plan = self.request('release-plan', archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=operation)
        self.assertTrue(plan['ok'])
        self.assertEqual(plan['migrations'], {'pending': False, 'targets': [{'schema': 'public', 'disabled_pending': [{'key': {'origin': 'feature', 'id': '001'}, 'state': 'pending_feature_disabled'}]}]})
        self.assertEqual(plan['observations']['dns'][0]['state'], 'unresolved')
        self.assertEqual(plan['observations']['dns'][0]['instructions'],
                         [{'name': self.profile['listeners']['relay.api']['dns']['hostname'],
                           'type': 'A', 'address': '203.0.113.10', 'proxied': False}])
        with patch.object(listeners, 'observe_dns', wraps=actual_observe_dns), \
                patch('host.resolve_addresses', return_value=['203.0.113.77']):
            result = self.request('activate', archive=str(self.archive), archive_sha256=c.digest(self.archive),
                                  operation_id=operation, plan_token=plan['plan_token'])
        self.assertTrue(result['ok'])

    def test_secret_template_rotation_restart_and_rollback_keep_private_output_and_floor(self):
        self.build_archive(secrets=True, independent=True)
        key = "FOUNDRY_SERVICE_SECRET__RELAY_TOKEN"
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"],
                     confirm=True, secrets={"configuration": {key: "initial-canary"}})
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        old_version = self.version
        self.build_archive(secrets=True, templates=True, independent=True, version="20261114T010000Z-abcdef13")
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        def selected_template(expected):
            _, entry = self.host.require_identity(self.project, self.profile)
            _, selected, inventory, launch = lifecycle.load(self.host, entry)
            self.assertEqual(selected.minimum_generation, upgrades.selection_minimum_generation())
            paths = services.ServicePaths.for_unit(inventory.specs[inventory.identity("relay")].identity, inventory.resolution.id, inventory.roles["relay"])
            path = self.host.paths.p(paths.config("private", "rendered-template", "relay.yaml"))
            self.assertEqual(json.loads(path.read_text().removeprefix("token: ")), expected)
            self.assertEqual(path.stat().st_mode & 0o777, 0o640)
            view = (self.host.paths.p(paths.base) / "current").resolve()
            dispatch = c.read_json(view / "dispatch.json")
            self.assertEqual(dispatch["environment"]["XDG_CONFIG_HOME"], paths.base + "/current/config/private")
            for public in (json.dumps(dispatch), json.dumps(launch), json.dumps(self.host.read_registry()),
                           json.dumps(self.request("status")), json.dumps(self.host.commands),
                           self.host.paths.p("/etc/systemd/system/" + inventory.units[inventory.identity("relay")]).read_text()):
                self.assertNotIn(expected, public)
            return path.resolve(), inventory
        first, before = selected_template("initial-canary")
        http = self.host.running[before.units[before.identity("http")]]
        self.host.started.clear()
        with patch.object(release.backup, "archive_keys"):
            self.request("config-set", secrets={"configuration": {key: 'replacement-canary"#;]雪'}}, confirm=True)
        second, _ = selected_template('replacement-canary"#;]雪')
        self.assertNotEqual(first, second)
        self.assertEqual(self.host.started, ["relay"])
        self.assertEqual(self.host.running[before.units[before.identity("http")]], http)
        self.request("restart", operation_id=str(uuid.uuid4()))
        third, _ = selected_template('replacement-canary"#;]雪')
        self.assertNotEqual(second, third)
        self.rollback_target(old_version)
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(entry["deployment_selection"]["minimum_generation"], upgrades.selection_minimum_generation())

    def test_service_secret_rotation_retains_http_and_private_values(self):
        import runtime_config
        self.build_archive(secrets=True, independent=True)
        key = "FOUNDRY_SERVICE_SECRET__RELAY_TOKEN"
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.assertFalse(plan["observations"]["required_service_secrets"][0]["present"])
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"],
                     confirm=True, secrets={"configuration": {key: "initial-canary"}})
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, before, before_launch = lifecycle.load(self.host, entry)
        http = self.host.running[before.units[before.identity("http")]]
        self.host.started.clear()
        with patch.object(release.backup, "archive_keys") as archive:
            self.request("config-set", secrets={"configuration": {key: "replacement-canary"}}, confirm=True)
        archive.assert_called_once()
        _, entry = self.host.require_identity(self.project, self.profile)
        _, selected, after, launch = lifecycle.load(self.host, entry)
        self.assertEqual(self.host.started, ["relay"])
        self.assertEqual(self.host.running[before.units[before.identity("http")]], http)
        self.assertEqual(before.specs[before.identity("http")], after.specs[after.identity("http")])
        self.assertEqual(selected.admission.disposition, c.AdmissionDisposition.COMMITTED)
        self.assertEqual(entry["configuration_revision"], 2)
        self.assertNotEqual(before_launch["secret_paths"]["relay"], launch["secret_paths"]["relay"])
        self.assertEqual(runtime_config._read_value_file(self.host, entry, launch["secret_paths"]["relay"]["TOKEN_FILE"]), "replacement-canary")
        public = json.dumps(self.request("status"))
        self.assertNotIn("replacement-canary", public)
        self.assertNotIn(hashlib.sha256(b"replacement-canary\n").hexdigest(), public)
        self.assertNotIn("replacement-canary", json.dumps(self.host.commands))

    def start_through_trampoline(self, unit):
        """One systemd start of an executable unit: admit, prepare and running all enter through runtime-v1."""
        registry = self.host.read_registry()
        entry = next(iter(registry["instances"].values()))
        _, _, selected, _ = lifecycle.load(self.host, entry)
        role = next(role for role, name in selected.units.items() if name == unit)
        text = self.host.paths.p("/etc/systemd/system/" + unit).read_text()
        phases = {name: shlex.split(next(line.split("=", 1)[1].lstrip("+") for line in text.splitlines() if line.startswith(name + "=")))[-6:]
                  for name in ("ExecCondition", "ExecStartPre", "ExecStartPost")}
        previous = self.host.running.get(unit)
        if previous:
            self.host.proc(previous[0].pid, previous[0].invocation_id, alive=False)
        self.host.sequence += 2
        invocation = format(self.host.sequence, "032x")
        self.host.proc(self.host.sequence, invocation)
        self.host.owned_write(self.host.paths.p("/proc/self/cgroup"), "0::/system.slice/" + unit)
        with self.trampoline(unit) as runtime, patch.dict(os.environ, INVOCATION_ID=invocation):
            for action, name in (("admit", "ExecCondition"), ("prepare", "ExecStartPre")):
                self.assertEqual(runtime.main([action, *phases[name]]), 0, action)
            main = self.host.proc(self.host.sequence + 1, invocation, self.host.paths.p(selected.specs[role].executable), unit)
            self.host.running[unit] = (main, selected, role)
            self.host.start_times[unit] = str(int(self.host.clock.monotonic() * 1_000_000))
            self.host.starting = unit
            try:
                self.assertEqual(runtime.main(["running", *phases["ExecStartPost"]]), 0)
            finally:
                self.host.starting = None
        return invocation

    def activate_with_independent_relay(self):
        self.build_archive(secrets=True, independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True,
                     secrets={"configuration": {"FOUNDRY_SERVICE_SECRET__RELAY_TOKEN": "initial-canary"}})
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))

    def test_loaded_relay_survives_failed_reloads_after_unit_replacement(self):
        self.activate_with_independent_relay()
        self.request("restart", role="relay", operation_id=str(uuid.uuid4()))
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        relay = inventory.units[inventory.identity("relay")]
        disk, loaded = services.unit_generations(self.host, entry)
        old = loaded[relay]
        self.assertEqual(disk[relay], old)
        self.assertNotEqual(old.resolution, loaded[inventory.units[inventory.identity("http")]].resolution)
        run = self.host.run
        def fail_reload(args, **kwargs):
            if args == ["systemctl", "daemon-reload"]:
                raise c.DeployError("reload_failed", "Injected daemon-reload failure.")
            return run(args, **kwargs)
        # Ordering at the one-operation window must be independent of UUID ties.
        stamps = iter(range(1, 100))
        def next_stamp():
            return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + next(stamps)))
        with patch.object(self.host, "run", side_effect=fail_reload), patch.object(release.backup, "archive_keys"), \
                patch.object(admission, "ATTEMPT_HISTORY", 1), patch.object(release, "now", next_stamp):
            for value in ("first", "second", "third", "fourth"):
                with self.assertRaises(c.DeployError) as failed:
                    self.request("config-set", secrets={"configuration": {"APP__TEST__TOKEN": value}}, confirm=True)
                self.assertEqual("reload_failed", failed.exception.code)
            _, entry = self.host.require_identity(self.project, self.profile)
            with self.host.lock("host"):
                lifecycle.compact_history(self.host, entry, ())
        disk, loaded = services.unit_generations(self.host, entry)
        self.assertNotEqual(disk[relay].resolution, old.resolution)
        self.assertEqual(old, loaded[relay])
        self.assertEqual(old.resolution, c.read_json(store.durable / "generations" / old.filename)["resolution_id"])
        launch = self.host.paths.opt(entry["name"]) / "runtime" / old.resolution / "launch.json"
        self.assertTrue(launch.is_file())
        self.assertTrue((self.host.paths.instance_config(entry["name"]) / "runtime" / old.resolution).is_dir())
        # Once systemd adopts the new files, the last loaded reference disappears.
        run(["systemctl", "daemon-reload"])
        with patch.object(admission, "ATTEMPT_HISTORY", 1), self.host.lock("host"):
            lifecycle.compact_history(self.host, entry, ())
        self.assertIsNone(store.history_reason())
        self.assertFalse(launch.exists())
        self.assertFalse((store.durable / "generations" / old.filename).exists())

    def test_four_hook_generations_and_loaded_only_copies(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        name = inventory.units[inventory.identity("relay")]
        path = self.host.paths.p("/etc/systemd/system/" + name)
        old = services.installed_generations(self.host, entry)[name]
        four_hooks = "\n".join(line for line in path.read_text().splitlines() if not line.startswith("ExecStartPost="))
        path.write_text(four_hooks + "\n")
        self.host.run(["systemctl", "daemon-reload"])
        disk, loaded = services.unit_generations(self.host, entry)
        self.assertEqual((old, old), (disk[name], loaded[name]))
        path.unlink()
        disk, loaded = services.unit_generations(self.host, entry)
        self.assertNotIn(name, disk)
        self.assertEqual(old, loaded[name])
        self.host.loaded_units[name] = four_hooks.replace(old.command("cleanup"), old.command("admit"))
        with self.assertRaises(c.DeployError):
            services.unit_generations(self.host, entry)

    def test_incomplete_loaded_inventory_preserves_launches_and_reports_intent_cleanup(self):
        from runtime_history_fixture import seed_launches
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        spare, = seed_launches(self.host, entry, 1)
        intents = [self.host.paths.instance_config(entry["name"]) / family / (str(uuid.uuid4()) + ".json")
                   for family in admission.INTENT_DIRECTORIES]
        run = self.host.run
        for fault in ("read_failed", "empty", "no_load_state", "no_post_start", "no_units"):
            def observe(args, **kwargs):
                result = run(args, **kwargs)
                if args[:3] != ["systemctl", "show", "--all"]:
                    return result
                if fault == "read_failed":
                    raise OSError("injected systemctl failure")
                if fault == "empty":
                    result.stdout = ""
                elif fault == "no_units":
                    result.stdout = "Id=system.slice\nLoadState=loaded"
                else:
                    key = "LoadState=" if fault == "no_load_state" else "ExecStartPost="
                    result.stdout = "\n".join(line for line in result.stdout.splitlines() if not line.startswith(key))
                return result
            with self.subTest(fault=fault), patch.object(self.host, "run", side_effect=observe), self.host.lock("host"):
                for intent in intents:
                    c.atomic_json(intent, {})
                usage = admission.use(self.host, store.instance_id, inventory)
                self.assertTrue(usage["runtime_resolutions"]["inventory_incomplete"])
                self.assertEqual(0, usage["runtime_resolutions"]["reclaimable"])
                for family in admission.INTENT_DIRECTORIES:
                    self.assertGreaterEqual(usage[family.replace("-", "_")]["reclaimable"], 1)
                lifecycle.compact_history(self.host, entry, ())
                self.assertIsNotNone(store.history_reason())
                self.assertIn(spare, store.runtime_resolutions(entry).launches)
                self.assertFalse(any(intent.exists() for intent in intents))
        with self.host.lock("host"):
            lifecycle.compact_history(self.host, entry, ())
        self.assertNotIn(spare, store.runtime_resolutions(entry).launches)

    def test_acceptance_checks_reloaded_units_and_exact_launch_spec(self):
        from acceptance_feature import assert_installed_resolutions
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        remaining = store.runtime_resolutions(entry).launches
        def check():
            assert_installed_resolutions(self.host, entry, inventory, remaining, just_restarted=True)
        check()
        relay = inventory.units[inventory.identity("relay")]
        text = self.host.loaded_units[relay]
        self.host.loaded_units[relay] = text.replace(inventory.resolution.id, str(uuid.uuid4()))
        with self.assertRaisesRegex(AssertionError, "Reloaded unit commands differ"):
            check()
        self.host.loaded_units[relay] = text
        path = self.host.paths.opt(entry["name"]) / "runtime" / inventory.resolution.id / "launch.json"
        saved = c.read_json(path)
        spec = next(spec for spec in saved["deployment"]["units"] if spec["identity"]["role"] == "relay")
        spec["configuration_sha256"] = "a" * 64
        saved["resolution"]["deployment_sha256"] = c.canonical_digest(saved["deployment"])
        c.atomic_json(path, saved)
        with self.assertRaises(AssertionError):
            check()

    def test_one_unit_started_past_its_receipt_bound_through_the_trampoline_keeps_a_bounded_record(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        identity = inventory.identity("relay")
        unit = inventory.units[identity]
        store = admission.AdmissionStore(self.host, self.profile["instance_id"])
        with patch.object(admission, "MAX_ADMITTED_INVOCATIONS", 4):
            for _ in range(admission.MAX_ADMITTED_INVOCATIONS + 6):
                last = self.start_through_trampoline(unit)
            self.assertEqual([last + ".json"], sorted(path.name for path in (store.runtime / "admitted/relay").iterdir())[-1:])
            self.assertLessEqual(len(list((store.runtime / "admitted/relay").iterdir())), 2)
            base = self.host.paths.p(services.runtime_base(identity, inventory.resolution.id))
            self.assertLessEqual(len(list((base / "invocations").iterdir())), 2)
            pins = self.host.paths.p("/run/foundry/runtime-pins") / self.profile["instance_id"] / "relay"
            self.assertLessEqual(len(list(pins.iterdir())), 2)
            use = admission.use(self.host, self.profile["instance_id"], inventory)["units"]["relay"]
            self.assertLessEqual(use["receipts"]["used"], 2)

    def test_status_of_a_feature_instance_reports_admission_use(self):
        self.activate_with_independent_relay()
        status = self.request("status")
        block = status["admission_use"]
        self.assertEqual(64, block["units"]["relay"]["receipts"]["bound"])
        self.assertEqual(1, block["units"]["relay"]["receipts"]["used"])
        self.assertEqual({"permits", "operations", "cleanup_owners", "units", "service_secret_intents", "configuration_intents", "runtime_resolutions"}, set(block))
        self.assertLessEqual(block["operations"]["used"], block["operations"]["bound"])

    def seed_finished_operations(self, store, count, *, started="2099-01-01T00:00:00Z", first=50_000):
        """Finished operations with owners, written as files; they rank newer than any real one."""
        from test_admission import attempt
        for number in range(first, first + count):
            operation = str(uuid.UUID(int=number, version=4))
            store.record_operation({**attempt("succeeded", operation=operation), "started_at": started})
            store.cleanup_status(operation, format(number, "032x"), "complete")

    def test_every_request_side_entry_compacts_before_its_first_cleanup_check_under_its_locks(self):
        self.activate_with_independent_relay()
        events, real_compact = [], lifecycle.compact_history
        real_clear = admission.AdmissionStore.require_cleanup_clear
        def compact(host, entry, keep, **kwargs):
            events.append(("compact", set(keep), host.host_lock_fd is not None, list(held)))
            return real_compact(host, entry, keep, **kwargs)
        def clear(store, *args, **kwargs):
            events.append(("clear",))
            return real_clear(store, *args, **kwargs)
        instance = self.profile["instance_id"]
        restart, review = str(uuid.uuid4()), str(uuid.uuid4())
        held, real_lock = [], self.host.lock
        @contextmanager
        def lock(name, *args, **kwargs):
            with real_lock(name, *args, **kwargs):
                held.append(name)
                try:
                    yield
                finally:
                    held.remove(name)
        with patch.object(self.host, "lock", lock), patch.object(lifecycle, "compact_history", compact), \
                patch.object(admission.AdmissionStore, "require_cleanup_clear", clear):
            for label, expected_keep, expected_locks, call in (
                    ("restart", {restart}, ["host"], lambda: self.request("restart", operation_id=restart)),
                    ("release-plan", {review}, ["host", instance], lambda: self.request(
                        "release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=review)),
                    ("config-set", set(), ["host", instance], lambda: self.request(
                        "config-set", secrets={"configuration": {"FOUNDRY_SERVICE_SECRET__RELAY_TOKEN": "wired-canary"}}, confirm=True))):
                with self.subTest(label):
                    events.clear()
                    with patch.object(release.backup, "archive_keys"):
                        call()
                    self.assertEqual("compact", events[0][0])
                    self.assertEqual((expected_keep, True, expected_locks), events[0][1:])
                    self.assertTrue(any(event[0] == "clear" for event in events))

    def test_an_instance_at_the_bound_recovers_with_the_next_request(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, _, _ = lifecycle.load(self.host, entry)
        with patch.object(admission, "MAX_OPERATION_RECORDS", 96):
            # Seed more operations than the bound allows, as a writer with a higher bound leaves them.
            with patch.object(admission, "MAX_OPERATION_RECORDS", 112):
                self.seed_finished_operations(store, 102)
            self.assertGreater(len(list((store.durable / "operations").iterdir())), admission.MAX_OPERATION_RECORDS)
            with self.assertRaises(c.DeployError) as raised:
                store._operations()
            self.assertEqual("admission_journal", raised.exception.code)
            self.assertTrue(self.request("restart", operation_id=str(uuid.uuid4()))["ok"])
            remaining = len(list((store.durable / "operations").iterdir()))
            self.assertLessEqual(remaining, admission.MAX_OPERATION_RECORDS)
            self.assertEqual(remaining, len(store._operations()))
            # The bound is the bound on what is retained: the pass takes one cap per request until history is at its window.
            for _ in range(3):
                self.request("restart", operation_id=str(uuid.uuid4()))
            self.assertLess(len(store._operations()), remaining)

    def test_a_resumed_operation_older_than_the_window_is_refused_by_identity_and_a_current_one_replays(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, _, _ = lifecycle.load(self.host, entry)
        old = str(uuid.uuid4())
        receipt = self.request("restart", operation_id=old)
        # A lost response is answered from the trail while the operation is still inside the window.
        self.assertEqual(receipt, self.request("restart", operation_id=old))
        self.request("restart", operation_id=str(uuid.uuid4()))
        self.seed_finished_operations(store, 50)
        self.request("restart", operation_id=str(uuid.uuid4()))
        self.assertFalse(operations.directory(self.host, old).exists())
        self.assertNotIn(old, {path.stem for path in (store.durable / "operations").iterdir()})
        for call in (lambda: self.request("restart", operation_id=old),
                     lambda: self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=old)):
            with self.assertRaises(c.DeployError) as raised:
                call()
            self.assertEqual("operation_identity", raised.exception.code)
            self.assertIn("use a new operation UUID", raised.exception.detail)
        self.assertFalse(operations.directory(self.host, old).exists())

    def seed_live_relay_receipt(self):
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        survivor = c.HelperInvocation(admission.boot_id(self.host), inventory.identity("relay"), self.host.proc(7001, "7" * 32),
                                      "a" * 64, "b" * 64, inventory.resolution.id, 1, None)
        store._write(store.runtime / "admitted/relay" / ("7" * 32 + ".json"), survivor)

    def test_a_named_restart_of_one_role_passes_at_a_bound_the_full_restart_refuses(self):
        self.activate_with_independent_relay()
        self.seed_live_relay_receipt()
        with patch.object(admission, "MAX_ADMITTED_INVOCATIONS", 2):
            with self.assertRaises(c.DeployError) as raised:
                self.request("restart", operation_id=str(uuid.uuid4()))
            self.assertEqual("admission_retained", raised.exception.code)
            self.assertTrue(self.request("restart", role="http", operation_id=str(uuid.uuid4()))["ok"])

    def test_a_stop_passes_at_a_bound_no_start_could_meet(self):
        self.activate_with_independent_relay()
        with patch.object(admission, "MAX_ADMITTED_INVOCATIONS", 0):
            with self.assertRaises(c.DeployError) as raised:
                self.request("restart", operation_id=str(uuid.uuid4()))
            self.assertEqual("admission_retained", raised.exception.code)
            self.assertEqual("stopped", self.request("stop", operation_id=str(uuid.uuid4()))["status"])

    def test_the_admission_use_block_never_breaks_status_or_the_report(self):
        self.activate_with_independent_relay()
        with patch.object(admission, "use", side_effect=TypeError("unexpected")):
            self.assertIsNone(self.request("status")["admission_use"])
            with patch.object(report.os, "geteuid", return_value=0):
                result = report.collect_report(self.host)
        item = result["projects"][0]["instances"][0]
        self.assertIsNone(item["admission_use"])
        self.assertFalse([p for p in result["problems"] if p["code"].startswith("admission_")])

    def test_root_report_shows_admission_use_and_flags_three_quarters_of_a_bound(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        identity = inventory.identity("relay")
        def add(first, last):
            for number in range(first, last):
                ident = format(number, "032x")
                receipt = c.HelperInvocation(admission.boot_id(self.host), identity, self.host.proc(7000 + number, ident),
                                             "a" * 64, "b" * 64, inventory.resolution.id, 1, None)
                store._write(store.runtime / "admitted/relay" / (ident + ".json"), receipt)
        def observed(euid):
            with patch.object(report.os, "geteuid", return_value=euid):
                result = report.collect_report(self.host)
            return result["projects"][0]["instances"][0], [p for p in result["problems"] if p["code"] == "admission_use_high"]
        add(1, 47)
        item, problems = observed(0)
        self.assertEqual({"used": 47, "reclaimable": 0, "bound": 64}, item["admission_use"]["units"]["relay"]["receipts"])
        self.assertEqual([], problems)
        add(47, 48)
        item, problems = observed(0)
        self.assertEqual([{"code": "admission_use_high", "instance_id": self.profile["instance_id"],
                           "detail": "relay receipts: 48 of 64"}], problems)
        item, problems = observed(1000)
        self.assertNotIn("admission_use", item)
        self.assertEqual([], problems)

    def test_transition_refuses_at_a_start_bound_before_anything_is_stopped(self):
        self.activate_with_independent_relay()
        registry, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        identity = inventory.identity("relay")
        survivor = c.HelperInvocation(admission.boot_id(self.host), identity, self.host.proc(7001, "7" * 32), "a" * 64, "b" * 64,
                                      inventory.resolution.id, 1, None)
        store._write(store.runtime / "admitted/relay" / ("7" * 32 + ".json"), survivor)
        running = dict(self.host.running)
        events = []
        pre = admission.AdmissionStore.require_start_capacity
        def preflight(this, *args, **kwargs):
            events.append("preflight")
            return pre(this, *args, **kwargs)
        finish = release.finish
        def finishing(*args, **kwargs):
            events.append("finish")
            return finish(*args, **kwargs)
        save = self.host.save_state
        def saving(*args, **kwargs):
            events.append("save")
            return save(*args, **kwargs)
        enter = lifecycle.transition
        def entering(*args, **kwargs):
            events.append("transition")
            return enter(*args, **kwargs)
        operation = str(uuid.uuid4())
        with patch.object(admission, "MAX_ADMITTED_INVOCATIONS", 2), \
                patch.object(admission.AdmissionStore, "require_start_capacity", preflight), \
                patch.object(release, "finish", finishing), patch.object(self.host, "save_state", saving), \
                patch.object(lifecycle, "transition", entering), \
                patch.object(lifecycle, "stop_units", side_effect=AssertionError("stopped")), \
                patch.object(operations, "bind_transition", side_effect=AssertionError("bound")):
            with self.assertRaises(c.DeployError) as raised:
                self.request("restart", operation_id=operation)
        self.assertEqual("admission_retained", raised.exception.code)
        self.assertIn("of executors", raised.exception.detail)
        self.assertEqual("finish", events[events.index("preflight") + 1])
        self.assertNotIn("save", events[events.index("transition"):events.index("preflight")])
        self.assertFalse((operations.directory(self.host, operation) / "transition.json").exists())
        self.assertEqual(running, self.host.running)
        state = self.host.load_state(entry)
        self.assertEqual("failed", state["last_attempt"]["outcome"])
        self.assertEqual("feature_validation_failed", state["last_attempt"]["error"])
        store.require_cleanup_clear()
        self.host.proc(7001, "7" * 32, alive=False)
        self.assertTrue(self.request("restart", operation_id=str(uuid.uuid4()))["ok"])

    def assert_boot_refusal(self, pin, code):
        with ExitStack() as stack:
            effects = [stack.enter_context(patch.object(owner, name)) for owner, name in (
                (feature_network, "close"), (listeners, "feature_withdraw"), (firewall, "withdraw"),
                (edge, "retain_global_references"), (edge, "retain_references"), (edge, "withdraw"),
                (self.host, "owned_write"), (Path, "unlink"), (edge, "_reload"), (lifecycle, "stop_units"),
                (lifecycle, "prepare_shared_directories"), (admission.AdmissionStore, "_record_boot_closure_locked"))]
            before = len(self.host.commands)
            with self.assertRaises(c.DeployError) as error:
                lifecycle.boot(self.host, pin)
            self.assertEqual(code, error.exception.code)
            for effect in effects:
                effect.assert_not_called()
            self.assertFalse(any(cmd[:2] in (["systemctl", "stop"], ["systemctl", "reload"])
                                 for cmd in self.host.commands[before:]))

    def coordinator_pin(self, inventory):
        boot, _ = services.admission_units(inventory.profile.instance_id)
        entry = self.host.read_registry()["instances"][inventory.profile.instance_id]
        ref = services.installed_generations(self.host, entry)[boot]
        return c.HelperInvocation(admission.boot_id(self.host), ref.unit, c.ProcessIdentity(7000, 42, uuid.uuid4().hex),
                                  ref.bundle, ref.spec, ref.resolution, 1, None)

    def test_boot_refuses_running_retained_held_and_disabled_copies(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        pin = self.coordinator_pin(inventory)
        self.assert_boot_refusal(pin, "network_backend_alive")
        self.request("restart", role="relay", operation_id=str(uuid.uuid4()))
        registry, entry = self.host.require_identity(self.project, self.profile)
        store, selected, inventory, _ = lifecycle.load(self.host, entry)
        self.assertNotEqual(pin.resolution_id, inventory.resolution.id)
        http = inventory.identity("http")
        lifecycle.stop_units(self.host, inventory, {inventory.identity("relay")})
        self.assertEqual(set(self.host.running), {inventory.units[http]})
        self.assert_boot_refusal(pin, "network_backend_alive")
        self.host.enabled.discard(inventory.units[http])
        self.assert_boot_refusal(pin, "network_backend_alive")
        self.host.enabled.add(inventory.units[http])
        held = replace(selected, maintenance_holds=("http",))
        store._write(store.durable / "selection.json", held)
        entry["deployment_selection"] = c.record_document(held)
        self.host.journal(registry, entry)
        self.assert_boot_refusal(pin, "network_backend_alive")

    def test_boot_refuses_before_any_effect_for_each_unproven_observation(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, selection, inventory, _ = lifecycle.load(self.host, entry)
        pin = self.coordinator_pin(inventory)
        lifecycle.stop_units(self.host, inventory)
        unit = inventory.units[inventory.identity("relay")]
        group = "/system.slice/" + unit
        self.host.owned_write(self.host.paths.p("/sys/fs/cgroup" + group + "/child/cgroup.procs"), "721")
        state = services.unit_state
        for override in ({"MainPID": "123"}, {"ControlPID": "124"}, {"ControlGroup": group}, {"Job": "72"}):
            def observe(host, name):
                values = state(host, name)
                return {**values, **override} if name == unit else values
            with self.subTest(observation=override), patch.object(services, "unit_state", side_effect=observe):
                self.assert_boot_refusal(pin, "network_backend_alive")
        endpoint = inventory.resolution.endpoints[0]
        occupied = listeners.ObservedSocket(listeners.SocketIdentity("tcp", 4, endpoint.address, endpoint.port), (321,))
        with patch.object(listeners, "observe_sockets", return_value=[occupied]):
            self.assert_boot_refusal(pin, "network_backend_alive")
        helper = replace(pin, process=self.host.proc(7001, uuid.uuid4().hex))
        store._write(store._receipt(helper), helper)
        self.assert_boot_refusal(pin, "network_backend_alive")
        self.host.owned_write(self.host.paths.p("/proc/7001/stat"), "unreadable")
        self.assert_boot_refusal(pin, "admission_journal")
        store._receipt(helper).unlink()
        pin_dir = self.host.paths.p(admission.RUNTIME_PINS) / store.instance_id / helper.unit.record_key
        self.host.proc(7001, helper.process.invocation_id)
        path = pin_dir / (helper.process.invocation_id + ".json")
        c.atomic_json(path, {"helper": c.record_document(helper)})
        self.assert_boot_refusal(pin, "network_backend_alive")
        path.unlink()
        with patch.object(listeners, "observe_sockets", side_effect=PermissionError()):
            self.assert_boot_refusal(pin, "boot_observation_unavailable")
        self.assert_boot_refusal(replace(pin, resolution_id=str(uuid.uuid4())), "feature_runtime_selection")

    def test_quiescent_boot_matches_base_for_five_durable_states(self):
        self.activate_with_independent_relay()
        registry, entry = self.host.require_identity(self.project, self.profile)
        store, selection, inventory, _ = lifecycle.load(self.host, entry)
        lifecycle.stop_units(self.host, inventory)
        pin = self.coordinator_pin(inventory)
        pending = replace(selection, admission=replace(selection.admission, disposition=c.AdmissionDisposition.PENDING))
        operation = str(uuid.uuid4())
        attempt = dict(store._operations()[selection.admission.operation_id], operation_id=operation,
                       outcome="running", finished_at=None)
        release_state = self.host.paths.instance_state(entry["name"]) / "state.json"
        for case in ("pending", "running release", "unresolved operation", "armed cleanup", "stale registry"):
            with self.subTest(state=case), ExitStack() as restore:
                if case == "pending":
                    store._write(store.durable / "selection.json", pending)
                    restore.callback(store._write, store.durable / "selection.json", selection)
                if case in ("pending", "stale registry"):
                    entry["deployment_selection"] = c.record_document(pending)
                    self.host.journal(registry, entry)
                    restore.callback(self.host.journal, registry, entry)
                    restore.callback(entry.update, deployment_selection=c.record_document(selection))
                elif case == "running release":
                    restore.callback(release_state.write_bytes, release_state.read_bytes())
                    c.atomic_json(release_state, {**c.read_json(release_state), "last_attempt": attempt})
                elif case == "unresolved operation":
                    store.record_operation(attempt)
                    restore.callback((store.durable / "operations" / (operation + ".json")).unlink)
                elif case == "armed cleanup":
                    store.cleanup_status(operation, uuid.uuid4().hex, "armed")
                    restore.callback((store.durable / "cleanup" / (operation + ".json")).unlink)
                before = admission.read_owned(self.host, store.runtime / "boot.json", c.ClosureEvidence.parse)
                lifecycle.boot(self.host, pin)
                after = admission.read_owned(self.host, store.runtime / "boot.json", c.ClosureEvidence.parse)
                self.assertNotEqual(before.id, after.id)
                self.assertEqual(after.stage, c.ClosureStage.APPLICATION_CLOSED)
                self.assertEqual(set(after.units), set(inventory.units))

    def test_pending_boot_checks_prior_only_copy_helpers_and_endpoints_before_withdrawal(self):
        import unix_sockets
        self.build_archive(worker=True, unix=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, prior, _ = lifecycle.load(self.host, entry)
        original_profile = dict(self.profile)
        self.build_archive(independent=True, version="20261115T000000Z-abcdef12")
        self.profile = original_profile
        self.profile = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))["profile_update"]
        _, entry = self.host.require_identity(self.project, self.profile)
        store, selected, inventory, _ = lifecycle.load(self.host, entry)
        self.assertEqual(selected.previous_resolution_id, prior.resolution.id)
        lifecycle.stop_units(self.host, inventory)
        pending = replace(selected, admission=replace(selected.admission, disposition=c.AdmissionDisposition.PENDING))
        store._write(store.durable / "selection.json", pending)
        pin = self.coordinator_pin(inventory)
        worker = prior.identity("worker")
        self.assertNotIn(worker, inventory.units)
        state = services.unit_state
        def observe(host, unit):
            values = state(host, unit)
            return {**values, "MainPID": "123"} if unit == prior.units[worker] else values
        with patch.object(services, "unit_state", side_effect=observe):
            self.assert_boot_refusal(pin, "network_backend_alive")
        executor = replace(pin, unit=worker, resolution_id=prior.resolution.id, process=self.host.proc(7001, uuid.uuid4().hex))
        store._write(store._receipt(executor), executor)
        self.assert_boot_refusal(pin, "network_backend_alive")
        store._receipt(executor).unlink()
        path = self.host.paths.p(admission.RUNTIME_PINS) / store.instance_id / worker.record_key / (executor.process.invocation_id + ".json")
        c.atomic_json(path, {"helper": c.record_document(executor)})
        self.assert_boot_refusal(pin, "network_backend_alive")
        path.unlink()
        old, = set(prior.resolution.endpoints) - set(inventory.resolution.endpoints)
        occupied = listeners.ObservedSocket(listeners.SocketIdentity("tcp", 4, old.address, old.port), (123,))
        with patch.object(listeners, "observe_sockets", return_value=[occupied]):
            self.assert_boot_refusal(pin, "network_backend_alive")
        self.assertFalse(inventory.resolution.unix_endpoints)
        with patch.object(unix_sockets, "require_quiescent", side_effect=PermissionError()) as unix:
            self.assert_boot_refusal(pin, "boot_observation_unavailable")
            self.assertEqual(unix.call_args.args[1], prior.resolution.unix_endpoints[0])
        lifecycle.boot(self.host, pin)

    def test_boot_refuses_selected_relative_unix_listener_before_withdrawal(self):
        import socket
        import unix_sockets
        from contextlib import chdir
        self.test_unix_lifecycle_prepares_descriptors_and_builtin_write_access()
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        endpoint, = inventory.resolution.unix_endpoints
        directory = self.host.paths.p(endpoint.directory)
        with socket.socket(socket.AF_UNIX) as server, chdir(directory):
            server.bind(endpoint.name)
            server.listen()
            identity = Path(endpoint.name).stat()
            with patch.object(unix_sockets, "_run_probe", return_value=unix_sockets.Result.LIVE) as probe:
                self.assert_boot_refusal(self.coordinator_pin(inventory), "service_socket_busy")
            self.assertEqual(probe.call_args.kwargs["expected"], (identity.st_dev, identity.st_ino))
            self.assertEqual(Path(endpoint.name).stat().st_ino, identity.st_ino)

    def test_live_refusal_preserves_usable_closure(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        path = store.runtime / "boot.json"
        before = path.read_bytes()
        self.run_coordinator(services.admission_units(store.instance_id)[0], refusal="network_backend_alive")
        self.assertEqual(path.read_bytes(), before)
        self.assertEqual(admission.read_owned(self.host, path, c.ClosureEvidence.parse).boot_id, admission.boot_id(self.host))

    def test_quiescent_retry_revokes_usable_closure_before_fallible_work(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        lifecycle.stop_units(self.host, inventory)
        self.assertTrue(store._retained_records(inventory.resolution))
        path = store.runtime / "boot.json"
        boot = services.admission_units(store.instance_id)[0]
        evidence = admission.read_owned(self.host, path, c.ClosureEvidence.parse)
        for boundary, (owner, name, count) in {
                "withdrawal": (listeners, "feature_withdraw", 1),
                "last copy preparation": (lifecycle.runtime_config, "prepare_unit_paths", len(inventory.units)),
                "final exit proof": (listeners, "require_boot_quiescent", 3)}.items():
            with self.subTest(boundary=boundary):
                store.record_boot_closure(evidence)
                original = getattr(owner, name)
                calls = []
                def fail(*args, **kwargs):
                    calls.append(1)
                    if len(calls) == count:
                        self.assertFalse(path.exists())
                        raise c.DeployError("fixture_interrupted", "Injected interruption")
                    return original(*args, **kwargs)
                with patch.object(owner, name, side_effect=fail):
                    self.run_coordinator(boot, refusal="fixture_interrupted")
                self.assertFalse(path.exists())

    def test_boot_ignores_old_configuration_receipts_and_accepts_missing_state(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        _, entry = self.host.require_identity(self.project, self.profile)
        old = self.host.load_state(entry)["last_attempt"]["id"]
        self.request("restart", operation_id=str(uuid.uuid4()))
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        lifecycle.stop_units(self.host, inventory)
        release.configuration_intent_path(self.host, entry, old).unlink()
        boot = services.admission_units(store.instance_id)[0]
        with patch.object(release, "load_configuration_intents", side_effect=AssertionError("boot hydrated history")):
            self.run_coordinator(boot)
            (self.host.paths.instance_state(entry["name"]) / "state.json").unlink()
            self.run_coordinator(boot)

    def test_ordered_start_of_enabled_held_copy_preserves_marker_and_denial(self):
        import feature_maintenance
        self.activate_with_independent_relay()
        self.request("down", confirm=True)
        _, entry = self.host.require_identity(self.project, self.profile)
        store, selected, inventory, _ = lifecycle.load(self.host, entry)
        relay = inventory.identity("relay")
        unit = inventory.units[relay]
        self.assertEqual(selected.maintenance_holds, (relay.record_key,))
        self.assertIn(relay, services.enabled_units(self.host, inventory.units))
        marker = self.host.paths.p(feature_maintenance.marker_path(relay))
        before = marker.read_bytes()
        lifecycle.stop_units(self.host, inventory)
        state = services.unit_state
        def observe(host, name):
            values = state(host, name)
            return {**values, "Job": "34"} if name == unit else values
        def ordered(host, pin, waiting, eligible):
            self.assertEqual(waiting, {unit: "34"})
            self.assertIn(unit, eligible)
            return "12", tuple(waiting.items())
        with patch.object(services, "unit_state", side_effect=observe), patch.object(
                services, "boot_job_witness", side_effect=ordered) as witness:
            self.run_coordinator(services.admission_units(store.instance_id)[0])
        self.assertEqual(witness.call_count, 3)
        self.assertEqual(marker.read_bytes(), before)
        incoming = replace(self.coordinator_pin(inventory), unit=relay, resolution_id=inventory.resolution.id,
                           unit_spec_sha256=c.canonical_digest(c.record_document(inventory.specs[relay])))
        with self.assertRaises(c.DeployError) as denied:
            store.admit(incoming)
        self.assertEqual(denied.exception.code, "maintenance_held")

    def test_boot_wait_rechecks_identity_before_publication(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        lifecycle.stop_units(self.host, inventory)
        unit = inventory.units[inventory.identity("relay")]
        state = services.unit_state
        boot = services.admission_units(store.instance_id)[0]
        calls = []
        for proof_index in (1, 2):
            for start, changed in (("40", "41"), ("40", ""), ("", "41")):
                with self.subTest(proof=proof_index, start=start, changed=changed):
                    calls.clear()
                    def observe(host, name):
                        values = state(host, name)
                        if name == unit:
                            calls.append(1)
                            values["Job"] = start if len(calls) <= 2 * proof_index else changed
                        return values
                    with patch.object(services, "unit_state", side_effect=observe), patch.object(
                            services, "boot_job_witness", side_effect=lambda h, pin, jobs, eligible: tuple(jobs.items())):
                        self.run_coordinator(boot, refusal="network_backend_alive")
                    self.assertFalse((store.runtime / "boot.json").exists())

    def test_boot_publishes_only_after_last_origin_is_prepared(self):
        from concurrent.futures import ThreadPoolExecutor
        import fcntl
        self.activate_with_independent_relay()
        self.request("restart", role="relay", operation_id=str(uuid.uuid4()))
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        lifecycle.stop_units(self.host, inventory)
        pin = self.coordinator_pin(inventory)
        incoming = replace(pin, process=self.host.proc(7001, uuid.uuid4().hex))
        self.assertTrue(store.runtime.joinpath("boot.json").exists())
        origins = store._retained_records(inventory.resolution)
        self.assertNotEqual(origins[inventory.identity("http")]["resolution_id"], inventory.resolution.id)
        preparations = {}
        prepare = lifecycle.runtime_config.prepare_unit_paths
        def prepare_copy(host, role, spec, resolution, **kwargs):
            self.assertFalse(store.runtime.joinpath("boot.json").exists())
            value = prepare(host, role, spec, resolution, **kwargs)
            preparations[spec.identity] = resolution.id
            return value
        blocked = threading.Event()
        lock = fcntl.flock
        def observe_lock(fd, flags):
            try:
                return lock(fd, flags)
            except BlockingIOError:
                if flags & fcntl.LOCK_SH:
                    blocked.set()
                raise
        quiescent = listeners.require_boot_quiescent
        with ThreadPoolExecutor(max_workers=1) as worker:
            def decide(host, selected, proof):
                nonlocal admitted
                if admitted is None:
                    executor = proof.invocation.process
                    self.assertEqual(self.host.proc(executor.pid, executor.invocation_id), executor)
                    self.assertTrue(admission.executor_alive(host, executor, strict=True))
                    admitted = worker.submit(store.admit, incoming)
                self.assertTrue(blocked.wait(5), "Concurrent admit did not encounter the exclusive selection lock")
                return quiescent(host, selected, proof)
            admitted = None
            with patch.object(fcntl, "flock", side_effect=observe_lock), \
                    patch.object(listeners, "require_boot_quiescent", side_effect=decide):
                with patch.object(lifecycle.runtime_config, "prepare_unit_paths", side_effect=prepare_copy):
                    self.run_coordinator(services.admission_units(store.instance_id)[0])
            self.assertEqual(preparations, {u: origins.get(u, {}).get("resolution_id", inventory.resolution.id)
                                            for u in inventory.units})
            self.assertEqual(admitted.result(timeout=5), inventory.resolution)
        evidence = admission.read_owned(self.host, store.runtime / "boot.json", c.ClosureEvidence.parse)
        self.assertEqual((evidence.stage, set(evidence.units)), (c.ClosureStage.APPLICATION_CLOSED, set(inventory.units)))
        self.assertTrue(store._receipt(incoming).is_file())

    def test_both_boot_phases_require_loaded_active_exact_nginx_before_mutation(self):
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        pin = self.coordinator_pin(inventory)
        for changed in ("LoadState=not-found", "ActiveState=inactive", "Id=alias.service"):
            output = {"Id": "nginx.service", "LoadState": "loaded", "ActiveState": "active"}
            key, value = changed.split("=")
            output[key] = value
            with self.subTest(changed=changed), patch.object(self.host, "run", return_value=subprocess.CompletedProcess(
                    (), 0, "\n".join(k + "=" + v for k, v in output.items()), "")), \
                    patch.object(feature_network, "open_public") as opening:
                self.assert_boot_refusal(pin, "boot_nginx_unavailable")
                with self.assertRaises(c.DeployError) as error:
                    lifecycle.open_boot(self.host, entry, inventory)
                self.assertEqual("boot_nginx_unavailable", error.exception.code)
                opening.assert_not_called()

    def test_runtime_records_current_boot_refusals(self):
        from boot_admission import failure_path
        self.activate_with_independent_relay()
        _, entry = self.host.require_identity(self.project, self.profile)
        boot, _ = services.admission_units(self.profile["instance_id"])
        for code, condition in (
                ("boot_nginx_unavailable", patch.object(self.host, "nginx", False)),
                ("boot_observation_unavailable", patch.object(feature_runtime, "selected", side_effect=OSError())),
                ("network_backend_alive", nullcontext())):
            with self.subTest(code=code), condition:
                self.run_coordinator(boot, refusal=code)
                record = c.read_json(failure_path(self.host, entry["name"], self.profile["instance_id"], "boot"))
                self.assertEqual(record["error_code"], code)
                self.assertEqual(record["boot_id"], BOOT)

    def test_boot_pin_from_the_trampoline_parses_and_never_blocks_an_http_start(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        lifecycle.stop_units(self.host, inventory)
        # A new kernel boot has a fresh /run, including the instance route directory.
        shutil.rmtree(self.host.paths.p(edge.RUNTIME) / self.profile["instance_id"])
        self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), str(uuid.uuid4()))
        feature_network.prepare_boot(self.host)
        self.run_coordinator("foundry-admission-" + self.profile["instance_id"] + ".service")
        pins = self.host.paths.p("/run/foundry/runtime-pins") / self.profile["instance_id"] / "http"
        [pin] = [path for path in pins.iterdir() if path.name != "registration.lock"]
        helper = c.HelperInvocation.parse(c.read_json(pin)["helper"])
        self.assertEqual((pin.stem, helper.unit), (helper.process.invocation_id, inventory.identity("http")))
        self.host.proc(helper.process.pid, pin.stem)
        http = inventory.units[inventory.identity("http")]
        for name in inventory.start_order(services.enabled_units(self.host, inventory.units)):
            self.host.start(inventory.units[name])
        self.assertTrue(pin.exists(), "a running boot helper's pin was reaped")
        self.host.proc(helper.process.pid, pin.stem, alive=False)
        self.host.proc(self.host.running[http][0].pid, self.host.running[http][0].invocation_id, alive=False)
        self.host.start(http)
        self.assertFalse(pin.exists())

    def test_reboot_after_selective_rotation_uses_per_role_generations(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        lifecycle.stop_units(self.host, inventory)
        # A new kernel boot has a fresh /run, including the instance route directory.
        shutil.rmtree(self.host.paths.p(edge.RUNTIME) / self.profile["instance_id"])
        self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), str(uuid.uuid4()))
        feature_network.prepare_boot(self.host)
        self.run_coordinator("foundry-admission-" + self.profile["instance_id"] + ".service")
        for name in inventory.start_order(services.enabled_units(self.host, inventory.units)):
            self.host.start(inventory.units[name])
        self.run_coordinator("foundry-admission-open-" + self.profile["instance_id"] + ".service")
        self.assertEqual(set(self.host.running), set(inventory.units.values()))
        self.assertTrue(services.wait_ready_set(self.host, inventory, inventory.units, self.clock.monotonic() + 1))

    def test_retained_automatic_restart_is_refused_during_pending_rotation(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        withdraw = feature_network.withdraw
        attempted = []
        def observe_pending(*args, **kwargs):
            result = withdraw(*args, **kwargs)
            before = self.host.running[inventory.units[inventory.identity("http")]]
            with self.assertRaises(c.DeployError):
                self.host.start(inventory.units[inventory.identity("http")])
            self.assertEqual(self.host.running[inventory.units[inventory.identity("http")]], before)
            attempted.append(True)
            return result
        with patch.object(feature_network, "withdraw", side_effect=observe_pending), patch.object(release.backup, "archive_keys"):
            self.request("config-set", secrets={"configuration": {"FOUNDRY_SERVICE_SECRET__RELAY_TOKEN": "pending-canary"}}, confirm=True)
        self.assertTrue(attempted)

    def test_whole_restart_after_selective_rotation_uses_normal_validation_permits(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        before = len(self.host.started)
        result = self.request("restart", operation_id=str(uuid.uuid4()))
        self.assertTrue(result["ok"])
        self.assertEqual(set(self.host.started[before:]), {"http", "relay"})
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(lifecycle.load(self.host, entry)[1].admission.disposition, c.AdmissionDisposition.COMMITTED)

    def test_release_review_collects_new_secret_before_selection(self):
        import runtime_config
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.build_archive(secrets=True)
        operation = str(uuid.uuid4())
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": operation}
        draft = self.request("release-plan", **arguments)
        self.assertFalse(draft["ok"])
        self.assertEqual(self.host.started, [])
        key = "FOUNDRY_SERVICE_SECRET__RELAY_TOKEN"
        reviewed = self.request("release-plan", **arguments, secrets={"configuration": {key: "review-canary"}})
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(runtime_config.service_secret_snapshot(self.host, entry), {})
        self.assertNotIn("review-canary", json.dumps(reviewed))
        with patch.object(release.backup, "archive_keys"):
            result = self.request("activate", **arguments, plan_token=reviewed["plan_token"])
        self.assertTrue(result["ok"])
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(entry["configuration_revision"], 2)
        self.assertEqual(set(runtime_config.service_secret_snapshot(self.host, entry)), {"relay-token"})

    def test_review_rejects_changed_enablement_before_stopping(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        reviewed = self.request("release-plan", **arguments)
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        self.host.enabled.remove(inventory.units[inventory.identity("http")])
        before = dict(self.host.running)
        with self.assertRaises(c.DeployError) as error:
            self.request("activate", **arguments, plan_token=reviewed["plan_token"])
        self.assertEqual(error.exception.code, "stale_plan")
        self.assertEqual(self.host.running, before)

    def rollback_target(self, target):
        arguments = {"target": target, "expected_current": self.request("status")["live_version"], "operation_id": str(uuid.uuid4())}
        reviewed = self.request("release-plan", **arguments)
        result = self.request("rollback", **arguments, plan_token=reviewed["plan_token"])
        self.profile = result["profile_update"]
        before = list(self.host.started)
        self.assertEqual(self.request("release-plan", **arguments), reviewed)
        self.assertEqual(self.request("rollback", **arguments, plan_token=reviewed["plan_token"]), result)
        self.assertEqual(self.host.started, before)
        return result

    def test_feature_rollback_preserves_rotated_credentials_and_allocates_fresh_ports(self):
        import runtime_config
        self.test_service_secret_rotation_retains_http_and_private_values()
        target = self.version
        self.build_archive(secrets=True, independent=True, version="20261115T000000Z-abcdef12")
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, previous, _ = lifecycle.load(self.host, entry)
        snapshots = runtime_config.service_secret_snapshot(self.host, entry)
        commands = len(self.host.commands)
        self.rollback_target(target)
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, current, launch = lifecycle.load(self.host, entry)
        self.assertEqual(current.deployment.release, target)
        self.assertEqual(entry["configuration_revision"], 2)
        self.assertEqual(runtime_config.service_secret_snapshot(self.host, entry), snapshots)
        self.assertFalse(set(previous.resolution.endpoints) & set(current.resolution.endpoints))
        self.assertFalse(any("migrate" in command or "db:seed" in command for command in self.host.commands[commands:]))

    def test_rollback_requires_persisted_declaration_and_preserves_current_secrets(self):
        import runtime_config
        self.test_service_secret_rotation_retains_http_and_private_values()
        _, entry = self.host.require_identity(self.project, self.profile)
        feature = self.host.load_state(entry)["current"]
        # A feature review takes its target profile from the record, so the record is immutable.
        recorded = release.target_declaration(self.host, entry, feature)
        edited = copy.deepcopy(recorded["profile"])
        edited["retention"]["server_releases"] += 1
        with self.assertRaises(c.DeployError) as refused:
            release.persist_declaration(self.host, entry, feature, recorded["topology"], edited,
                                        recorded["archive_sha256"])
        self.assertEqual(refused.exception.code, "release_conflict")
        target = "20261112T000000Z-abcdef12"
        topology = parse_topology({"schema": 1, "roles": [{"name": "http"}]})
        manifest = {**feature, "schema": 1, "version": target, "topology_sha256": topology.sha256}
        manifest.pop("deployment")
        manifest["files"] = {key.replace(feature["version"], target): value for key, value in feature["files"].items() if not key.startswith("deploy/")}
        path = release.release_path(self.host, entry, target)
        source = release.release_path(self.host, entry, feature["version"])
        for name in manifest["files"]:
            self.host.owned_write(path / name, (source / name.replace(target, feature["version"])).read_bytes(), mode=0o755 if name == "artisan" else 0o644)
        self.host.owned_write(path / "manifest.json", json.dumps(manifest))
        commands = len(self.host.commands)
        before = self.host.load_state(entry)
        with self.assertRaises(c.DeployError) as error:
            self.rollback_target(target)
        self.assertEqual(self.host.load_state(entry), before)
        self.assertFalse(release.declaration_index(self.host, entry, manifest).exists())
        self.assertFalse(any(args[:2] == ["systemctl", "stop"] for args in self.host.commands[commands:]))
        self.assertEqual(error.exception.code, "rollback_declaration_missing")
        self.assertIn("Deploy a current release instead", error.exception.detail)
        # A declaration originally persisted by publication remains a valid
        # schema-1 rollback target; review cannot synthesize it from caller input.
        release.persist_declaration(self.host, entry, manifest, topology.projection(), release.legacy_profile(entry["profile"]))
        secret = runtime_config.service_secret_snapshot(self.host, entry)
        self.rollback_target(target)
        _, entry = self.host.require_identity(self.project, self.profile)
        store, selection, inventory, launch = lifecycle.load(self.host, entry)
        self.assertEqual(inventory.deployment.archive_schema, 1)
        self.assertEqual(set(inventory.roles), {"http"})
        self.assertEqual(runtime_config.service_secret_snapshot(self.host, entry), secret)
        self.assertEqual(selection.admission.disposition, c.AdmissionDisposition.COMMITTED)
        descriptor = c.read_json(self.host.paths.p(launch["descriptors"]["http"]))
        self.assertEqual(descriptor["schema"], 1)
        self.assertNotIn("bindings", descriptor)
        self.assertFalse(any("relay" in unit for unit in self.host.running))
        self.assertTrue((store.durable / "removed-enablement.json").exists())
        self.rollback_target(feature["version"])
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, restored, _ = lifecycle.load(self.host, entry)
        self.assertEqual(set(restored.roles), {"http", "relay"})
        self.assertEqual(runtime_config.service_secret_snapshot(self.host, entry), secret)
        self.assertIn(restored.units[restored.identity("relay")], self.host.enabled)


    def test_reactivating_previous_archive_uses_current_configuration(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        retained = self.archive.with_name("retained.tar.gz")
        shutil.copyfile(self.archive, retained)
        target = self.version
        self.build_archive(secrets=True, independent=True, version="20261115T000000Z-abcdef12")
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        commands = len(self.host.commands)
        self.request("activate", archive=str(retained), archive_sha256=c.digest(retained))
        self.assertEqual(self.request("status")["live_version"], target)
        self.assertFalse(any("migrate" in cmd or "db:seed" in cmd for cmd in self.host.commands[commands:]))

    def test_application_configuration_and_failed_applied_correction(self):
        import runtime_config
        self.test_service_secret_rotation_retains_http_and_private_values()
        with patch.object(release.backup, "archive_keys"), patch.object(services, "wait_ready_set", return_value=False):
            with self.assertRaises(c.DeployError):
                self.request("config-set", secrets={"configuration": {"APP__TEST__TOKEN": "new-app-canary"}}, confirm=True)
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(self.host.load_state(entry)["last_attempt"]["outcome"], "failed_applied")
        self.assertEqual(runtime_config.validate_runtime_environment(self.host, entry)["APP__TEST__TOKEN"], "new-app-canary")
        store, selection, _, _ = lifecycle.load(self.host, entry)
        self.assertEqual(selection.admission.disposition, c.AdmissionDisposition.PENDING)
        store.require_cleanup_clear()
        self.assertTrue((store.durable / "configuration-hold.json").exists())
        with patch.object(release.backup, "archive_keys"):
            self.request("config-set", secrets={"configuration": {"APP__TEST__TOKEN": "corrected-app-canary"}}, confirm=True)
        self.assertFalse((store.durable / "configuration-hold.json").exists())
        self.assertEqual(lifecycle.load(self.host, entry)[1].admission.disposition, c.AdmissionDisposition.COMMITTED)

    def test_a_setting_that_only_a_newer_upload_declares_can_be_stored_before_its_deploy(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        running = self.version
        self.build_archive(secrets=True, independent=True, version="20261115T000000Z-abcdef12")
        run = self.host.run
        def application(args, **kwargs):
            if args[0] == "runuser" and self.version in str(args[4]):
                if "config:check" in args:
                    values = c.parse_env(Path(args[args.index("--env-file") + 1]).read_text())
                    if "DEVICES__RECEIPT_KEY" not in values:
                        raise c.DeployError("command_failed", "The new release requires a setting")
                if "config:inspect" in args:
                    return subprocess.CompletedProcess(args, 0, json.dumps([{"Name": "devices.receipt_key", "Source": "environment", "Secret": True}]), "")
            return run(args, **kwargs)
        self.enterContext(patch.object(self.host, "run", application))
        with self.assertRaises(c.DeployError):
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertEqual(self.request("status")["live_version"], running)
        with patch.object(release.backup, "archive_keys"):
            with self.assertRaises(c.DeployError) as unknown:
                self.request("config-set", secrets={"configuration": {"DEVICES__RECIEPT_KEY": "typo"}}, confirm=True)
            self.assertEqual("unknown_configuration", unknown.exception.code)
            self.request("config-set", secrets={"configuration": {"DEVICES__RECEIPT_KEY": "receipt-canary"}}, confirm=True)
        self.assertEqual(self.request("status")["live_version"], running)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertEqual(self.request("status")["live_version"], self.version)

    def failed_configuration_for_rollback(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        target = self.version
        self.build_archive(secrets=True, independent=True, version="20261115T000000Z-abcdef12")
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        with patch.object(release.backup, "archive_keys"), patch.object(services, "wait_ready_set", return_value=False):
            with self.assertRaises(c.DeployError):
                self.request("config-set", secrets={"configuration": {"APP__TEST__TOKEN": "held-canary"}}, confirm=True)
        self.assertFalse(self.host.running)
        arguments = {"target": target, "expected_current": self.version, "operation_id": str(uuid.uuid4())}
        reviewed = self.request("release-plan", **arguments)
        self.assertEqual(set(reviewed["running_roles"]), {"http", "relay"})
        return {**arguments, "plan_token": reviewed["plan_token"]}

    def test_reviewed_rollback_starts_held_configuration_before_clearing_hold(self):
        arguments = self.failed_configuration_for_rollback()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, _, _ = lifecycle.load(self.host, entry)
        hold = store.durable / "configuration-hold.json"
        observed = []
        ready = services.wait_ready_set
        def check(*args, **kwargs):
            self.assertTrue(hold.exists())
            observed.append(set(unit_selection_names(args[2])))
            return ready(*args, **kwargs)
        with patch.object(services, "wait_ready_set", side_effect=check):
            self.request("rollback", **arguments)
        self.assertIn({"http", "relay"}, observed)
        self.assertFalse(hold.exists())
        self.assertEqual(set(role.role for _, _, role in self.host.running.values()), {"http", "relay"})
        self.assertEqual(lifecycle.load(self.host, entry)[1].admission.disposition, c.AdmissionDisposition.COMMITTED)

    def test_reviewed_rollback_readiness_failure_keeps_configuration_hold(self):
        arguments = self.failed_configuration_for_rollback()
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, _, _ = lifecycle.load(self.host, entry)
        before = c.read_json(store.durable / "configuration-hold.json")
        with patch.object(services, "wait_ready_set", return_value=False), self.assertRaises(c.DeployError):
            self.request("rollback", **arguments)
        self.assertEqual(c.read_json(store.durable / "configuration-hold.json"), before)
        self.assertEqual(lifecycle.load(self.host, entry)[1].admission.disposition, c.AdmissionDisposition.PENDING)
        self.assertFalse(self.host.running)

    def test_reviewed_rollback_follows_a_failed_configuration_with_public_listeners(self):
        self.build_archive(independent=True, public=True)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        target = self.version
        self.build_archive(independent=True, public=True, version="20261115T000000Z-abcdef12")
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        with patch.object(release.backup, "archive_keys"), patch.object(services, "wait_ready_set", return_value=False):
            with self.assertRaises(c.DeployError):
                self.request("config-set", secrets={"configuration": {"APP__TEST__TOKEN": "held-canary"}}, confirm=True)
        _, entry = self.host.require_identity(self.project, self.profile)
        self.assertEqual(self.host.load_state(entry)["last_attempt"]["outcome"], "failed_applied")
        arguments = {"target": target, "expected_current": self.version, "operation_id": str(uuid.uuid4())}
        reviewed = self.request("release-plan", **arguments)
        self.request("rollback", **arguments, plan_token=reviewed["plan_token"])
        _, entry = self.host.require_identity(self.project, self.profile)
        _, selected, inventory, _ = lifecycle.load(self.host, entry)
        self.assertEqual(selected.admission.disposition, c.AdmissionDisposition.COMMITTED)
        self.assertIn(inventory.units[inventory.identity("relay")], self.host.running)

    def test_rollback_restores_removed_worker_using_target_configuration(self):
        self.build_archive(worker=True, independent=True)
        target = self.version
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        current_profile = dict(self.profile)
        self.build_archive(independent=True, version="20261115T000000Z-abcdef12")
        self.profile = current_profile
        result = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.profile = result["profile_update"]
        self.assertNotIn("worker", {r["name"] for r in self.request("status")["instance"]["topology"]["roles"]})
        self.rollback_target(target)
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        self.assertIn(inventory.units[inventory.identity("worker")], self.host.enabled)
        self.assertIn(inventory.units[inventory.identity("worker")], self.host.running)
        args = inventory.specs[inventory.identity("worker")].arguments
        self.assertEqual(args[args.index("--connection") + 1], "target-queue")

    def test_rotation_preserves_enabled_but_stopped_service(self):
        self.test_service_secret_rotation_retains_http_and_private_values()
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        self.host.run(["systemctl", "stop", inventory.units[inventory.identity("relay")]])
        self.host.started.clear()
        with patch.object(release.backup, "archive_keys"):
            result = self.request("config-set", secrets={"configuration": {"FOUNDRY_SERVICE_SECRET__RELAY_TOKEN": "next-canary"}}, confirm=True)
        self.assertEqual(self.host.started, [])
        self.assertEqual(result["status"], "degraded")
        self.assertIn(inventory.units[inventory.identity("relay")], self.host.enabled)

    def test_maintenance_holds_retain_http_and_honor_disable_on_up(self):
        import feature_maintenance
        self.build_archive(independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        before = self.host.running[inventory.units[inventory.identity("http")]]
        self.request("down", confirm=True)
        _, entry = self.host.require_identity(self.project, self.profile)
        store, selection, inventory, _ = lifecycle.load(self.host, entry)
        marker = self.host.paths.p(feature_maintenance.marker_path(inventory.specs[inventory.identity("relay")].identity))
        self.assertTrue(marker.is_file())
        self.assertEqual(selection.maintenance_holds, ("relay",))
        self.assertIn(inventory.units[inventory.identity("relay")], self.host.enabled)
        self.assertNotIn(inventory.units[inventory.identity("relay")], self.host.running)
        self.assertEqual(self.host.running[inventory.units[inventory.identity("http")]], before)
        content = self.host.paths.p("/etc/systemd/system/" + inventory.units[inventory.identity("relay")]).read_text()
        self.assertIn("ConditionPathExists=!" + feature_maintenance.marker_path(inventory.specs[inventory.identity("relay")].identity), content)
        self.host.run(["systemctl", "disable", inventory.units[inventory.identity("relay")]])
        self.request("up", confirm=True)
        self.assertFalse(marker.exists())
        self.assertNotIn(inventory.units[inventory.identity("relay")], self.host.running)
        self.assertNotIn(inventory.units[inventory.identity("relay")], self.host.enabled)
        self.assertEqual(self.host.running[inventory.units[inventory.identity("http")]], before)
        store.require_cleanup_clear()

    def test_direct_artisan_pause_reconciles_on_status_and_unavailable_store_retains_holds(self):
        import feature_maintenance
        self.build_archive(independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.host.maintenance_down = True
        result = self.request("status")
        self.assertTrue(result["services"]["relay"]["maintenance_held"])
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        with patch("maintenance.status", return_value=None):
            self.request("status")
        self.assertNotIn(inventory.units[inventory.identity("relay")], self.host.running)
        self.host.maintenance_down = False
        self.request("status")
        self.assertIn(inventory.units[inventory.identity("relay")], self.host.running)
        self.assertEqual(feature_maintenance.record(self.host, entry)["holds"], [])

    def test_failed_up_keeps_shared_pause_off_and_allows_explicit_retry_after_cleanup(self):
        self.build_archive(independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.request("down", confirm=True)
        with patch.object(services, "wait_ready_set", return_value=False), self.assertRaises(c.DeployError):
            self.request("up", confirm=True)
        self.assertFalse(self.host.maintenance_down)
        _, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        store.require_cleanup_clear()
        self.assertNotIn(inventory.units[inventory.identity("relay")], self.host.running)
        self.assertEqual(self.host.load_state(entry)["last_attempt"]["outcome"], "failed")
        self.request("up", confirm=True)
        self.assertIn(inventory.units[inventory.identity("relay")], self.host.running)

    def test_deploy_during_maintenance_keeps_hold_and_up_restores_new_release(self):
        self.build_archive(independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.request("down", confirm=True)
        self.build_archive(independent=True, version="20261115T000000Z-abcdef12")
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        _, selection, inventory, _ = lifecycle.load(self.host, entry)
        self.assertEqual(selection.maintenance_holds, ("relay",))
        self.assertNotIn(inventory.units[inventory.identity("relay")], self.host.running)
        self.request("up", confirm=True)
        self.assertEqual(self.host.running[inventory.units[inventory.identity("relay")]][1].deployment.release, self.version)

    def test_maintenance_without_stopped_roles_retains_entire_graph(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        running = dict(self.host.running)
        _, entry = self.host.require_identity(self.project, self.profile)
        self.request("down", confirm=True)
        self.assertTrue(self.host.maintenance_down)
        self.assertEqual(self.host.load_state(entry)["status"], "healthy")
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        self.host.restarts[inventory.units[inventory.identity("http")]] = "1"
        self.request("up", confirm=True)
        self.assertFalse(self.host.maintenance_down)
        self.assertEqual(self.host.load_state(entry)["status"], "healthy")
        self.assertEqual(self.host.running, running)

    def activate_then_stop_relay(self):
        self.build_archive(independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        relay = inventory.units[inventory.identity("relay")]
        self.host.run(["systemctl", "stop", relay])
        self.build_archive(independent=True, version="20261115T000000Z-abcdef12")
        return relay

    def test_deploy_starts_an_enabled_service_that_failed(self):
        relay = self.activate_then_stop_relay()
        self.host.failed.add(relay)
        result = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertIn(relay, self.host.running)
        self.assertNotIn(relay, self.host.failed)
        self.assertEqual(result["status"], "healthy")

    def test_deploy_leaves_a_deliberately_stopped_service_stopped(self):
        relay = self.activate_then_stop_relay()
        result = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertNotIn(relay, self.host.running)
        self.assertEqual(result["status"], "degraded")

    def test_release_confirmation_accepts_a_service_that_keeps_crashing_after_review(self):
        relay = self.activate_then_stop_relay()
        def snapshot(host):
            observed = self.host.show_unit(relay)
            return {relay: {**{key: observed[key] for key in ("LoadState", "ActiveState", "SubState", "MainPID")},
                            "UnitFileState": "enabled"}}
        arguments = {"archive": str(self.archive), "archive_sha256": c.digest(self.archive), "operation_id": str(uuid.uuid4())}
        with patch.object(packages, "_activation_snapshot", side_effect=snapshot):
            self.host.starting = relay  # Systemd reports a unit between automatic restarts as activating.
            reviewed = self.request("release-plan", **arguments)
            self.assertIn("relay", reviewed["running_roles"])
            self.host.starting = None
            self.host.failed.add(relay)
            self.request("activate", **arguments, plan_token=reviewed["plan_token"])
        self.assertIn(relay, self.host.running)

    def test_release_review_accepts_a_public_listener_that_up_left_stopped(self):
        self.build_archive(independent=True, public=True)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        self.host.run(["systemctl", "stop", inventory.units[inventory.identity("relay")]])
        self.request("down", confirm=True)
        self.request("up", confirm=True)
        self.build_archive(independent=True, public=True, version="20261115T000000Z-abcdef12")
        reviewed = self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive),
                                operation_id=str(uuid.uuid4()))
        self.assertTrue(reviewed["ok"])

    def test_reactivating_the_current_release_keeps_the_previous_release(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        first = self.version
        self.build_archive(version="20261115T000000Z-abcdef12")
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        state = self.host.load_state(entry)
        self.assertEqual(state["current"]["version"], self.version)
        self.assertEqual(state["previous"]["version"], first)

    def test_release_review_after_a_failed_up_keeps_continuing_public_listeners_open(self):
        options = {"independent": True, "public": True, "worker": True, "maintenance": "continue"}
        self.build_archive(**options)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        target = self.version
        self.build_archive(**options, version="20261115T000000Z-abcdef12")
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.request("down", confirm=True)
        with patch.object(services, "wait_ready_set", return_value=False), self.assertRaises(c.DeployError):
            self.request("up", confirm=True)
        reviewed = self.request("release-plan", target=target, expected_current=self.version,
                                operation_id=str(uuid.uuid4()))
        self.assertTrue(reviewed["ok"])

    def test_maintenance_endpoint_binding_names_consumer_provider_and_binding_before_deployment(self):
        self.build_archive(independent=True)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        running = dict(self.host.running)
        self.build_archive(independent=True, endpoint_binding=True, version="20261115T000000Z-abcdef12")
        with self.assertRaises(c.DeployError) as error:
            self.request("release-plan", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=str(uuid.uuid4()))
        self.assertEqual(error.exception.code, "maintenance_graph")
        self.assertIn("Role http", error.exception.detail)
        self.assertIn("endpoint binding relay", error.exception.detail)
        self.assertIn("stopped role relay", error.exception.detail)
        self.assertIn('maintenance: "continue"', error.exception.detail)
        self.assertIn("remove binding relay", error.exception.detail)
        self.assertEqual(self.host.running, running)

    def test_executable_binding_to_same_file_as_stopped_role_is_not_a_maintenance_dependency(self):
        import feature_maintenance
        self.build_archive(independent=True)
        value = self.topology.projection()
        value["roles"][0]["bindings"]["relay-cli"] = {"executable": {"artifact": "relay", "entry": "server"}}
        self.assertEqual(feature_maintenance.stopped_roles(parse_topology(value)), {"relay"})
        value["roles"][0]["bindings"]["relay"] = {"endpoint": {"role": "relay", "listener": "api", "scheme": "http"}}
        value["roles"][1]["maintenance"] = "continue"
        parsed = parse_topology(value)
        self.assertEqual(feature_maintenance.stopped_roles(parsed), set())
        self.assertEqual(parsed.projection(), value)

    def test_maintenance_rejects_continuing_consumer_of_stopped_provider(self):
        import feature_maintenance
        value = self.topology.projection()
        next(role for role in value["roles"] if role["name"] == "relay")["maintenance"] = "stop"
        with self.assertRaises(c.DeployError) as error:
            feature_maintenance.stopped_roles(parse_topology(value))
        self.assertEqual(error.exception.code, "maintenance_graph")

    def test_plan_apply_activate_report_logs_restart_and_boot_use_current_owners(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.assertIn("libnginx-mod-stream", plan["observations"]["packages"]["missing"])
        self.assertNotIn("libnginx-mod-stream", self.topology.roles[0].common.packages)
        self.assertTrue(self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)["ok"])
        registry, entry = self.host.require_identity(self.project, self.profile)
        site = self.host.paths.p("/etc/nginx/sites-available/foundry-" + entry["name"] + ".conf")
        self.assertIn("# Foundry runtime admission", site.read_text())
        self.assertNotIn("proxy_pass", site.read_text())
        provision._site_checks(self.host, entry)
        self.assertEqual(packages._load(self.host)["default_activation"]["nginx.service"]["state"], "released")
        self.assertTrue(self.host.redis_host.active)
        masks = packages._load(self.host)["default_activation"]
        self.assertEqual(masks["redis-server@.service"]["state"], "released")
        for unit in set(DEFAULT_UNITS) - {"nginx.service", "redis-server@.service"}:
            self.assertEqual(masks[unit]["state"], "masked")
            self.assertEqual(os.readlink(self.host.paths.p("/etc/systemd/system/" + unit)), "/dev/null")
        with patch.object(certificates, "ensure_hostnames", wraps=certificates.ensure_hostnames) as names:
            self.assertTrue(self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=str(uuid.uuid4()))["ok"])
        names.assert_called_once()
        profiles, topologies = names.call_args.args[3], names.call_args.kwargs["topologies"]
        self.assertEqual(len(profiles), len(topologies))
        self.assertEqual(profiles[0].projection(), self.profile)
        self.assertEqual(topologies[0], self.topology)
        registry, entry = self.host.require_identity(self.project, self.profile)
        store, selected, inventory, _ = lifecycle.load(self.host, entry)
        self.assertEqual(selected.admission.disposition, c.AdmissionDisposition.COMMITTED)
        self.assertEqual(self.host.started, ["relay", "http"])
        self.assertTrue(provision._ready_configuration(self.host, registry, entry, TOOLS))
        self.assertTrue(services.wait_ready_set(self.host, inventory, inventory.units, self.clock.monotonic() + 1))
        network = lifecycle.network_report(self.host, entry, report.claim_inventory(registry))
        self.assertNotIn("nginx_projection_unverified", [f["code"] for f in network["findings"]])
        with patch.object(report, "os", SimpleNamespace(**{**vars(os), "geteuid": lambda: 0})), \
                patch.object(report, "readiness", autospec=True, return_value={"ready": True, "http_status": 200}), \
                patch.object(report, "certificate", autospec=True, return_value={"status": "valid", "expires_at": None}):
            result = self.request("report")
        reported = result["projects"][0]["instances"][0]
        self.assertEqual(reported["network"], network)
        self.assertFalse(reported["migrations"]["pending"])
        self.assertEqual(reported["migrations"]["targets"][0]["disabled_pending"][0]["key"], {"origin": "feature", "id": "001"})
        self.assertTrue(reported["metadata_consistent"])
        self.assertNotIn("running_release_mismatch", [p["code"] for p in result["problems"]])
        self.assertEqual(self.request("logs", role="relay")["logs"], "fixture service log")
        self.assertIn(inventory.units[inventory.identity("relay")], self.host.commands[-1])
        descriptor = c.read_json(self.host.paths.opt(entry["name"]) / "runtime" / inventory.resolution.id / "http.json")
        self.assertEqual(descriptor["bindings"]["endpoints"][0]["name"], "relay")
        self.assertTrue(self.request("restart", operation_id=str(uuid.uuid4()))["ok"])
        self.assertEqual(self.host.started, ["relay", "http", "relay", "http"])
        registry, entry = self.host.require_identity(self.project, self.profile)
        inventory = lifecycle.load(self.host, entry)[2]
        lifecycle.stop_units(self.host, inventory)
        # A new kernel boot has a fresh /run, including the instance route directory.
        shutil.rmtree(self.host.paths.p(edge.RUNTIME) / self.profile["instance_id"])
        self.host.owned_write(self.host.paths.p("/proc/sys/kernel/random/boot_id"), str(uuid.uuid4()))
        feature_network.prepare_boot(self.host)
        self.run_coordinator(services.admission_units(self.profile["instance_id"])[0])
        # systemd schedules enabled workloads after the boot closure unit.
        for name in inventory.start_order(services.enabled_units(self.host, inventory.units)):
            self.host.start(inventory.units[name])
        lifecycle.open_boot(self.host, entry, inventory)
        self.assertEqual(self.host.started[-2:], ["relay", "http"])
        boot_unit = self.host.paths.p("/etc/systemd/system/foundry-admission-" + self.profile["instance_id"] + ".service")
        self.assertIn("After=network-online.target ufw.service nginx.service", boot_unit.read_text())
        opener = boot_unit.with_name("foundry-admission-open-" + self.profile["instance_id"] + ".service")
        self.assertIn("Requires=" + boot_unit.name, opener.read_text().splitlines())
        dropin = self.host.paths.p("/etc/systemd/system/nginx.service.d/foundry-edge-boot.conf")
        self.assertIn("Requires=" + feature_network.BOOT_UNIT, dropin.read_text())
        dropin.write_text(dropin.read_text() + "# drift\n")
        self.assertFalse(provision._ready_configuration(self.host, registry, entry, TOOLS))
        with self.assertRaises(c.DeployError) as drift:
            self.request("bootstrap-plan", topology=self.topology.projection())
        self.assertEqual(drift.exception.code, "capability_unavailable")
        directory = self.host.paths.p(edge.RUNTIME) / store.instance_id
        routes = {path: path.read_bytes() for path in directory.iterdir()}
        self.assertIn(directory / "http-open.conf", routes)
        # The shared prerequisite preserves initialized routes without private admission.
        (store.durable / "selection.json").unlink()
        feature_network.prepare_boot(self.host)
        self.assertEqual({path: path.read_bytes() for path in directory.iterdir()}, routes)

    def test_running_public_instance_rebootstrap_is_unchanged(self):
        self.build_archive(public=True)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive), operation_id=str(uuid.uuid4()))
        before = dict(self.host.firewall_live)
        self.host.commands.clear()
        with patch.object(certificates, "inspect", return_value={"state": "ready"}):
            plan = self.request("bootstrap-plan", topology=self.topology.projection())
            result = self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.assertTrue(result["unchanged"])
        self.assertEqual(self.host.firewall_live, before)
        self.assertNotIn(["ufw", "reload"], self.host.commands)
        self.assertFalse(any(command[0].endswith("-restore") for command in self.host.commands))
        self.assertEqual(plan["observations"]["network"]["persistent_projection"], {})
        for changed, expected in ((before[4].replace("203.0.113.0/24", "0.0.0.0/0"), "firewall_drift"),
                                  (before[4].replace("COMMIT", "-A INPUT -p tcp --dport 9443 -j ACCEPT\nCOMMIT"), "firewall_foreign_allow")):
            self.host.firewall_live[4] = changed
            with self.assertRaises(c.DeployError) as error:
                self.request("bootstrap-plan", topology=self.topology.projection())
            self.assertEqual(error.exception.code, expected)
        self.assertNotIn(["ufw", "reload"], self.host.commands)


    def test_later_activation_reinstalls_boot_and_opener_on_a_selected_instance(self):
        self.activate_with_independent_relay()
        boot, opener = services.admission_units(self.profile["instance_id"])
        directory = self.host.paths.p("/etc/systemd/system")
        for unit in (boot, opener):
            path = directory / unit
            path.write_text(path.read_text().replace("[Unit]\n", "[Unit]\nRequires=nginx.service\n"))
        self.host.run(["systemctl", "daemon-reload"])
        self.build_archive(secrets=True, independent=True, version="20261115T000000Z-abcdef12")
        result = self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertTrue(result["ok"])
        for unit in (boot, opener):
            lines = self.host.loaded_units[unit].splitlines()
            self.assertNotIn("Requires=nginx.service", lines)
            self.assertIn("Wants=nginx.service" if unit == boot else "Requires=" + boot, lines)

    def test_tools_apply_rewrites_loaded_selected_generation_20_graph_and_resumes_after_publication(self):
        self.build_archive(public=True, independent=True)
        self.configure_firewall()
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.request("restart", role="relay", operation_id=str(uuid.uuid4()))
        registry, entry = self.host.require_identity(self.project, self.profile)
        store, _, inventory, _ = lifecycle.load(self.host, entry)
        self.assertEqual("ready", entry["provisioning"]["state"])
        self.assertEqual(20, registry["tools"]["generation"])
        boot, opener = services.admission_units(store.instance_id)
        directory = self.host.paths.p("/etc/systemd/system")
        # Restore the installed dependency lines of the previous generation-20 host.
        for unit, old, new in ((boot, "Wants=nginx.service", "Requires=nginx.service"),
                               (opener, "Requires=" + boot, "Requires=nginx.service " + boot)):
            path = directory / unit
            path.write_text(path.read_text().replace(old, new))
        self.host.run(["systemctl", "daemon-reload"])
        before = {name: self.host.loaded_units[name] for name in (boot, opener)}
        candidate = self.host.paths.root / "coordinator-candidate"
        for path in upgrades.tool_bundle(TOOLS)[1]:
            target = candidate / path.relative_to(TOOLS)
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(path, target)
        template = candidate / "server/templates/admission.service"
        template.write_text(template.read_text() + "\n# reviewed fixture bundle\n")
        self.envelope = upgrades.protocol_metadata(candidate)
        checksum = self.envelope["client"]["bundle_sha256"]
        run = self.host.run
        def interrupt(args, **kwargs):
            if args == ["systemctl", "daemon-reload"] and checksum in (directory / opener).read_text():
                raise RuntimeError("before per-instance reload")
            return run(args, **kwargs)
        routes = self.host.paths.p(edge.RUNTIME) / store.instance_id
        (routes / ".http-open.conf.interrupted").write_bytes(b"partial")
        refs = edge._reference_path(self.host, store.instance_id)
        prior_routes = {p: p.read_bytes() for p in (*routes.iterdir(), refs)}
        self.assertIn(routes / "http-open.conf", prior_routes)
        self.assertIn(routes / "stream-relay.api.conf", prior_routes)
        with patch.object(manager, "__file__", str(candidate / "server/manage.py")):
            plan = self.request("tools-plan")
            arguments = {"plan_token": plan["plan_token"], "operation_id": str(uuid.uuid4())}
            with patch.object(self.host, "run", side_effect=interrupt), self.assertRaisesRegex(RuntimeError, "per-instance reload"):
                self.request("tools-apply", **arguments)
            self.assertEqual(self.host.read_registry()["tools"]["bundle_sha256"], checksum)
            self.assertIn(checksum, self.host.loaded_boot)
            for name in (boot, opener):
                self.assertIn(checksum, (directory / name).read_text())
                self.assertEqual(before[name], self.host.loaded_units[name])
            self.assertEqual("succeeded", self.request("tools-apply", **arguments)["outcome"])
        feature_network.prepare_boot(self.host)
        self.assertEqual(prior_routes, {p: p.read_bytes() for p in (*routes.iterdir(), refs)})
        http = inventory.identity("http")
        origin = store._retained_records(inventory.resolution)[http]["resolution_id"]
        generation = services.UnitGeneration(http, origin, checksum, c.canonical_digest(c.record_document(inventory.specs[http])))
        for name, phase, deps, remain in (
                (boot, "boot", {"After=network-online.target ufw.service nginx.service", "Wants=nginx.service"}, "yes"),
                (opener, "open", {"After=" + " ".join((boot, *inventory.units.values())), "Requires=" + boot}, "no")):
            text = self.host.loaded_units[name]
            self.assertEqual(text, (directory / name).read_text())
            lines = text.splitlines()
            self.assertEqual(deps, {line for line in lines if line.startswith(("Wants=", "Requires=", "PartOf=", "After="))})
            self.assertEqual(["ExecStart=" + generation.command(phase)], [line for line in lines if line.startswith("ExecStart=")])
            self.assertIn("RemainAfterExit=" + remain, lines)
            self.assertIn("WantedBy=multi-user.target", lines)
            self.assertIn(name, self.host.enabled)
        self.assertIn(["systemctl", "enable", boot, opener], self.host.commands)

    def test_second_bootstrap_after_tool_upgrade_uses_advanced_verified_boot_pin(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        pin = self.host.read_registry()["tools"]["bundle_sha256"]
        boot = self.host.paths.p("/etc/systemd/system/" + feature_network.BOOT_UNIT)
        before = boot.read_bytes()
        source = self.host.paths.root / "upgraded-tools"
        shutil.copytree(TOOLS, source, ignore=shutil.ignore_patterns("__pycache__"))
        changed = source / "lib/services.py"
        changed.write_text(changed.read_text() + "\n# reviewed upgrade fixture\n")
        upgrade = upgrades.plan_upgrade(self.host, source)
        self.assertEqual(upgrades.apply_upgrade(self.host, source, upgrade["plan_token"], str(uuid.uuid4()))["outcome"], "succeeded")
        self.assertNotEqual(self.host.read_registry()["tools"]["bundle_sha256"], pin)
        first = self.host.read_registry()["instances"][self.profile["instance_id"]]
        self.assertTrue(feature_network.bootstrap_ready(self.host, first, source, upgrades.tool_bundle(source)[2]))
        self.project, self.profile, _ = fixture(project_slug="second", host_id=self.profile["host"]["host_id"])
        self.build_archive(public=True)
        self.configure_firewall()
        plan = provision.bootstrap_plan(self.host, self.project, self.profile, source, topology=self.topology.projection())
        self.assertTrue(provision.bootstrap_apply(self.host, self.project, self.profile, source,
                         plan_token=plan["plan_token"], topology=self.topology.projection())["ok"])
        self.assertNotEqual(boot.read_bytes(), before)
        self.assertIn(self.host.read_registry()["tools"]["bundle_sha256"], boot.read_text())
        self.assertTrue((self.host.paths.tools / "tools" / pin / "manifest.json").exists())

    def test_network_preparation_checks_owners_before_any_network_mutation(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        bundle = self.host.read_registry()["tools"]["bundle_sha256"]
        self.project, self.profile, _ = fixture(project_slug="second", host_id=self.profile["host"]["host_id"])
        self.build_archive(public=True)
        self.configure_firewall()
        placed = parse_profile(self.profile, self.topology)
        review = feature_network.plan(self.host, self.topology, placed, {})
        entry = provision.new_entry(self.project, self.profile, {**self.topology.projection(), "sha256": self.topology.sha256},
                                    8101, upgrades.protocol(TOOLS))
        before = dict(self.host.firewall_live)
        paths = ["/etc/systemd/system/" + feature_network.BOOT_UNIT,
                 "/etc/systemd/system/nginx.service.d/foundry-edge-boot.conf", services.RUNTIME_ENTRY,
                 edge.STREAM_INCLUDE, "/etc/nginx/nginx.conf",
                 c.HOST_PATHS["tools"] + "/tools/" + bundle + "/lib/services.py"]
        for name in paths:
            with self.subTest(path=name):
                path = self.host.paths.p(name)
                original = path.read_bytes()
                path.write_bytes(original + b"\n# unreviewed change\n")
                try:
                    with patch.object(firewall, "install_closed", wraps=firewall.install_closed) as install, \
                            patch.object(edge, "prepare_boot", wraps=edge.prepare_boot) as boot, self.assertRaises(c.DeployError):
                        feature_network.prepare(self.host, entry, review, TOOLS, bundle)
                    install.assert_not_called()
                    boot.assert_not_called()
                    self.assertEqual(self.host.firewall_live, before)
                finally:
                    path.write_bytes(original)
        directory = self.host.paths.p(edge.RUNTIME + "/" + placed.instance_id)
        directory.mkdir(parents=True)
        route = directory / "a.conf"
        route.write_text("# existing route\n")
        (directory / "z.conf").symlink_to(route)
        with patch.object(firewall, "install_closed", wraps=firewall.install_closed) as install, self.assertRaises(c.DeployError):
            feature_network.prepare(self.host, entry, review, TOOLS, bundle)
        install.assert_not_called()
        self.assertEqual(route.read_text(), "# existing route\n")

    def test_bootstrap_resumes_reserved_redis_template_handoff(self):
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        authorize = packages.authorize_default_activation
        token = None

        def interrupt(host, unit, claim):
            nonlocal token
            if unit == redis_acl.REDIS_TEMPLATE:
                self.assertIsNotNone(host.host_lock_fd)
                registry = host.read_registry()
                shared, private = redis_acl._service_claim(host, registry)
                redis_acl._owned_service(shared, private)
                token = shared["ownership_token"]
                self.assertEqual(claim, {**shared, "unit": unit, "installed_by_foundry": True})
                raise c.DeployError("interrupted", "Before Redis template handoff")
            return authorize(host, unit, claim)

        with patch.object(packages, "authorize_default_activation", side_effect=interrupt), self.assertRaisesRegex(c.DeployError, "Before Redis"):
            self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        self.assertTrue(packages.default_activation_pending(self.host, redis_acl.REDIS_TEMPLATE))
        self.assertFalse(self.host.redis_host.active)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.assertTrue(self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)["ok"])
        self.assertEqual(self.host.read_registry()["shared"]["redis"]["ownership_token"], token)
        self.assertTrue(self.host.redis_host.active)
        self.assertFalse(packages.default_activation_pending(self.host, redis_acl.REDIS_TEMPLATE))

    def test_public_listener_plan_reviews_literal_firewall_projection_and_binds_apply(self):
        from test_host_capabilities import declaration, profile
        from network_firewall_fixture import rule_file
        import firewall
        declared = declaration()
        declared["roles"][1]["listeners"]["ingress"]["tls"] = "none"
        topology = parse_topology(declared)
        placed = profile()
        placed["instance_id"] = self.profile["instance_id"]
        placed = parse_profile(placed, topology)
        for family, suffix in ((4, ""), (6, "6")):
            self.host.owned_write(self.host.paths.p("/etc/ufw/before" + suffix + ".rules"), rule_file("before", family=family))
        self.host.owned_write(self.host.paths.p("/etc/nginx/nginx.conf"), "include /etc/nginx/modules-enabled/*.conf;\nhttp {}\n")
        evidence = firewall.FirewallObservation(placed.instance_id, BOOT, True, "a" * 64, (9443,),
                                               tuple(claim.socket for claim in listeners.public_claims(placed)))
        with patch.object(firewall, "observe", autospec=True, return_value=evidence) as observe:
            review = feature_network.plan(self.host, topology, placed, {})
        observe.assert_called_once_with(self.host, placed.instance_id, listeners.public_claims(placed), integrated=False)
        self.assertEqual(review["firewall"], evidence.sha256)
        for family, suffix in ((4, ""), (6, "6")):
            self.assertEqual(review["persistent_projection"]["/etc/ufw/before" + suffix + ".rules"],
                             firewall.persistent_projection(rule_file("before", family=family), placed.instance_id, family=family))
        findings = edge.edge_findings(placed.projection(), TOOLS / "lib", topology=topology)
        self.assertIn("listener_unencrypted", [f["code"] for f in findings])
        entry = provision.new_entry(self.project, placed.projection(), {**topology.projection(), "sha256": topology.sha256},
                                    8100, upgrades.protocol(TOOLS))
        with patch.object(firewall, "install_closed", autospec=True, return_value=evidence) as install:
            feature_network.prepare(self.host, entry, review, TOOLS, upgrades.tool_bundle(TOOLS)[2])
        install.assert_called_once_with(self.host, placed.instance_id, listeners.public_claims(placed), reviewed_sha256=evidence.sha256)
