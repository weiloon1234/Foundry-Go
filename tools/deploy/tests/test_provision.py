"""Foundation bootstrap planning with read-only service adapters and no processes."""
import copy
from contextlib import ExitStack
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))

from contracts import (CLEANUP_GRACE_KEY, DEFAULT_CLEANUP_GRACE, DeployError, instance_paths, parse_env,
                       validate_registry, bind_storage, runtime_storage, storage_bindings)
from host import Host, Paths
from topology import selected_units, instance_units
import provision
from test_contracts import fixture, storage_fixture

TOOLS = Path(__file__).resolve().parents[1]
TOPOLOGY = {"schema": 1, "roles": [{"name": "http"}, {"name": "scheduler"}]}


class PlanningHost(Host):
    def __init__(self, root):
        super().__init__(Paths(root))
        self.registry_value = None
        self.commands = []
        self.ports = []
        self.writes = []
        os_release = self.paths.p("/etc/os-release")
        os_release.parent.mkdir(parents=True)
        os_release.write_text('ID=ubuntu\nVERSION_ID="24.04"\n')
        self.owned_write(self.paths.p("/proc/meminfo"), "MemTotal: 4194304 kB\n")

    def read_registry(self, missing=False):
        return copy.deepcopy(self.registry_value)

    def write_registry(self, value):
        self.writes.append(copy.deepcopy(value))
        self.registry_value = copy.deepcopy(value)

    def run(self, args, **kwargs):
        self.commands.append(list(args))
        if len(args) > 3 and args[3] == "prune":
            return subprocess.CompletedProcess(args, 0, '{"removed_bundles":[],"removed_upgrade_journals":[]}', "")
        if args == ["ufw", "status"]:
            return subprocess.CompletedProcess(args, 0, "Status: inactive\n", "")
        if args == ["dpkg", "--print-architecture"]:
            return subprocess.CompletedProcess(args, 0, "arm64\n", "")
        if args == ["ss", "-Hltn"]:
            rows = [f"LISTEN 0 128 127.0.0.1:{port} 0.0.0.0:*" for port in self.ports]
            return subprocess.CompletedProcess(args, 0, "\n".join(rows), "")
        if args[:2] == ["getent", "passwd"]:
            return subprocess.CompletedProcess(args, 2, "", "")
        if args[:2] == ["dpkg-query", "-W"]:
            return subprocess.CompletedProcess(args, 1, "", "")
        raise AssertionError(f"Unexpected host command: {args[0]}")


class FoundationProvisionTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = PlanningHost(Path(temporary.name))
        self.project, self.profile, _ = fixture()
        self.inspections = []
        for module, result in ((provision.packages, {"missing": []}),
                               (provision.postgres, {"state": "planned"}),
                               (provision.redis_acl, {"state": "planned"}),
                               (provision.certificates, {"state": "planned"})):
            patcher = patch.object(module, "inspect", return_value=result)
            self.inspections.append(patcher)
            patcher.start()
            self.addCleanup(patcher.stop)
        patcher = patch.object(provision.upgrades, "tools_upgrade", return_value=None)
        patcher.start()
        self.addCleanup(patcher.stop)

    def plan(self, **kwargs):
        return provision.bootstrap_plan(self.host, self.project, self.profile, TOOLS,
                                        topology=kwargs.pop("topology", TOPOLOGY), **kwargs)

    def register(self, plan):
        registry = provision.new_registry(plan["host_id"], TOOLS)
        registry["projects"][self.project["id"]] = {"slug": self.project["slug"], "created_at": registry["created_at"]}
        registry["instances"][self.profile["instance_id"]] = plan["entry"]
        self.host.registry_value = validate_registry(registry)

    def test_plan_allocates_v2_identity_and_declared_roles_without_mutations(self):
        self.host.ports = [8100, 8101, 6379, 5432]
        plan = self.plan()
        entry = plan["entry"]
        self.assertTrue(plan["ok"])
        self.assertEqual(8102, entry["allocations"]["http_port"])
        self.assertEqual("f_" + uuid.UUID(self.profile["instance_id"]).hex, entry["allocations"]["database"])
        self.assertEqual("foundry-" + self.profile["instance_id"], entry["allocations"]["redis_user"])
        self.assertEqual(instance_paths(entry["name"]), entry["allocations"]["paths"])
        self.assertEqual({"http", "scheduler"}, {identity.role for identity in instance_units(entry)})
        self.assertEqual([], self.host.writes)
        self.assertEqual([], entry["redis_grants"]["keys"])
        self.register(plan)
        self.assertEqual(2, self.host.registry_value["schema"])
        self.assertEqual(provision.upgrades.protocol()["generation"], self.host.registry_value["tools"]["generation"])

    def test_review_warns_when_the_roles_can_open_more_connections_than_postgresql_accepts(self):
        def warnings():
            return [item for item in self.plan()["findings"] if item["code"] == "database_connections"]

        self.assertEqual([], warnings())
        self.register(self.plan())
        self.profile["host"]["host_id"] = self.host.registry_value["host_id"]
        # The http and scheduler roles of this instance can open 34 connections.
        for accepted, expected in ((34, 0), (33, 1)):
            limits = {**provision.capacity.postgres(4096), "max_connections": accepted + 3}
            self.host.registry_value["shared"]["postgresql"] = {"capacity": limits}
            with self.subTest(accepted=accepted):
                found = warnings()
                self.assertEqual(expected, len(found))
        self.assertEqual("warning", found[0]["kind"])
        self.assertIn("can open 34 database connections", found[0]["detail"])
        self.assertIn("PostgreSQL accepts 33", found[0]["detail"])
        self.assertIn("ACTION=capacity", found[0]["detail"])

    def test_standard_review_warns_for_dual_family_closure_without_changing_token(self):
        original = self.host.run
        rules = "*filter\n:INPUT DROP [0:0]\nCOMMIT\n"
        outputs = {"ufw": "Status: active", "nft": '{"nftables":[]}',
                   "iptables": "iptables (legacy)", "ip6tables": "ip6tables (legacy)",
                   "iptables-save": rules, "ip6tables-save": rules}

        def command(args, **kwargs):
            output = outputs.get(args[0])
            if isinstance(output, Exception):
                raise output
            if output is not None:
                return subprocess.CompletedProcess(args, 0, output, "")
            return original(args, **kwargs)

        with patch.object(self.host, "run", side_effect=command), patch.object(self.host, "owned_write") as write:
            self.profile["host"]["host_id"] = str(uuid.uuid4())
            outputs["nft"] = DeployError("command_unavailable", "missing")
            reviewed = self.plan()
            self.assertTrue(reviewed["ok"])
            warning, = [item for item in reviewed["findings"] if item["code"] == "firewall_https_closed"]
            self.assertEqual(warning["kind"], "warning")
            self.assertIn("IPv4 TCP 443, IPv6 TCP 443", warning["detail"])
            self.assertIn("unless traffic arrives another way", warning["detail"])
            outputs["nft"] = '{"nftables":[]}'
            cdn = rules.replace("COMMIT", "-A INPUT -s 192.0.2.0/24 -p tcp --dport 443 -j ACCEPT\nCOMMIT")
            from host import OperationTimeout
            for v4, v6 in ((cdn, rules), (rules, "unparseable"), (rules, OperationTimeout())):
                outputs["iptables-save"], outputs["ip6tables-save"] = v4, v6
                plan = self.plan()
                self.assertNotIn("firewall_https_closed", [item["code"] for item in plan["findings"]])
                self.assertEqual(plan["plan_token"], reviewed["plan_token"])
            outputs["ufw"] = OperationTimeout()
            self.assertEqual(self.plan()["plan_token"], reviewed["plan_token"])
            write.assert_not_called()
            self.assertEqual(self.host.writes, [])

    def test_plan_digest_changes_when_observed_ports_change(self):
        before = self.plan()
        self.host.ports = [8100]
        after = self.plan()
        self.assertNotEqual(before["plan_token"], after["plan_token"])
        self.assertNotEqual(before["entry"]["allocations"]["http_port"], after["entry"]["allocations"]["http_port"])

    def reviewed_ready_host(self):
        initial = self.plan()
        self.profile["host"]["host_id"] = initial["host_id"]
        self.register(initial)
        entry = self.host.registry_value["instances"][self.profile["instance_id"]]
        entry["provisioning"] = {"state": "ready", "completed_steps": [
            "secrets", "bootstrap_secrets", "database", "redis", "configuration", "backup", "unit", "certificate"]}
        for module in (provision.postgres, provision.redis_acl, provision.certificates):
            module.inspect.return_value = {"state": "ready"}
        for name in ("validate_runtime_environment", "initialize_bootstrap_secrets"):
            self.enterContext(patch.object(provision, name))
        self.enterContext(patch.object(provision, "_ready_configuration", return_value=True))
        self.enterContext(patch.object(provision.upgrades, "prune_tools", return_value={}))
        return self.plan()

    def confirm(self, plan):
        return provision.bootstrap_apply(self.host, self.project, self.profile, TOOLS,
                                         plan["plan_token"], topology=TOPOLOGY)

    def test_bootstrap_confirmation_ignores_unrelated_listener_churn(self):
        plan = self.reviewed_ready_host()
        self.host.ports = [45678]
        self.assertTrue(self.confirm(plan)["ok"])

    def test_bootstrap_confirmation_refuses_new_edge_or_reserved_listener_before_mutation(self):
        import listeners
        with patch.object(listeners, "reserved_wildcard_ports", return_value={32000}):
            plan = self.reviewed_ready_host()
            for port in (80, 443, 32000):
                self.host.ports = [port]
                with self.subTest(port=port), patch.object(provision, "_ensure_roots") as mutate:
                    with self.assertRaises(DeployError) as error:
                        self.confirm(plan)
                    self.assertEqual(error.exception.code, "plan_changed")
                    mutate.assert_not_called()

    def test_bootstrap_confirmation_refuses_changed_allocation(self):
        plan = self.plan()
        self.profile["host"]["host_id"] = plan["host_id"]
        self.host.ports = [plan["entry"]["allocations"]["http_port"]]
        with self.assertRaises(DeployError) as error:
            self.confirm(plan)
        self.assertEqual(error.exception.code, "plan_changed")

    def test_bootstrap_confirmation_refuses_changed_occupancy_of_registered_port(self):
        plan = self.reviewed_ready_host()
        self.host.ports = [plan["entry"]["allocations"]["http_port"]]
        with self.assertRaises(DeployError) as error:
            self.confirm(plan)
        self.assertEqual(error.exception.code, "plan_changed")

    def test_bootstrap_confirmation_ignores_unrelated_packages_but_binds_requirements(self):
        provision.packages.inspect.return_value = {"missing": [], "installed": {
            "nginx": {"version": "1", "status": "install ok installed"},
            "unrelated": {"version": "1", "status": "install ok installed"}}}
        plan = self.reviewed_ready_host()
        installed = provision.packages.inspect.return_value["installed"]
        installed["unrelated"]["version"] = "2"
        self.assertTrue(self.confirm(plan)["ok"])
        installed["nginx"]["version"] = "2"
        with self.assertRaises(DeployError) as error:
            self.confirm(plan)
        self.assertEqual(error.exception.code, "plan_changed")

    def test_bootstrap_confirmation_ignores_foreign_and_scheduled_runs_but_refuses_foundry_restart(self):
        units = {name: {"LoadState": "loaded", "ActiveState": "active", "SubState": "running",
                        "MainPID": "10", "UnitFileState": "enabled", "FragmentPath": "/usr/lib/systemd/system/" + name}
                 for name in ("cron.service", "foundry-owned.service", "foundry-certbot-renew.service", "foundry-certbot-renew.timer")}
        units["foundry-certbot-renew.service"].update(ActiveState="inactive", SubState="dead", MainPID="0")
        units["foundry-certbot-renew.timer"].update(SubState="waiting", MainPID="0")
        provision.packages.inspect.return_value = {"missing": [], "activation": units}
        with patch.object(provision.packages, "_activation_classification", return_value={}):
            plan = self.reviewed_ready_host()
            units["cron.service"]["MainPID"] = "20"
            self.assertTrue(self.confirm(plan)["ok"])
            units["foundry-certbot-renew.service"].update(ActiveState="activating", SubState="start", MainPID="30")
            units["foundry-certbot-renew.timer"]["SubState"] = "running"
            self.assertTrue(self.confirm(plan)["ok"])
            units["foundry-owned.service"]["MainPID"] = "20"
            with self.assertRaises(DeployError) as error:
                self.confirm(plan)
        self.assertEqual(error.exception.code, "plan_changed")

    def test_bootstrap_confirmation_waits_for_background_apt(self):
        plan = self.reviewed_ready_host()
        busy = [True]
        inspected = provision.packages.inspect.return_value
        def finish_apt(seconds):
            busy[0] = False
        with patch.object(provision.packages, "_locks", side_effect=lambda host: ["dpkg"] if busy[0] else []), \
                patch.object(provision.packages.time, "sleep", side_effect=finish_apt), \
                patch.object(provision.packages, "inspect", side_effect=lambda host: {**inspected, "state": "busy"} if busy[0] else inspected):
            self.assertTrue(self.confirm(plan)["ok"])

    def test_bootstrap_confirmation_refuses_apt_lock_at_deadline(self):
        plan = self.reviewed_ready_host()
        with patch.object(provision.packages, "_locks", return_value=["dpkg"]), \
                patch.object(provision.packages, "LOCK_WAIT_SECONDS", 0), self.assertRaises(DeployError) as error:
            self.confirm(plan)
        self.assertEqual(error.exception.code, "package_locked")

    def test_bootstrap_planning_waits_for_apt_then_confirms(self):
        self.reviewed_ready_host()
        busy = [True]
        inspected = provision.packages.inspect.return_value
        def finish_apt(seconds):
            busy[0] = False
        with patch.object(provision.packages, "_locks", side_effect=lambda host: ["dpkg"] if busy[0] else []), \
                patch.object(provision.packages.time, "sleep", side_effect=finish_apt) as wait, \
                patch.object(provision.packages, "inspect", side_effect=lambda host: {**inspected, "state": "busy"} if busy[0] else inspected):
            plan = self.plan()
            wait.assert_called_once()
            self.assertNotEqual(plan["observations"]["packages"].get("state"), "busy")
            self.assertTrue(self.confirm(plan)["ok"])

    def test_bootstrap_planning_refuses_apt_lock_at_deadline(self):
        with patch.object(provision.packages, "_locks", return_value=["dpkg"]), \
                patch.object(provision.packages, "LOCK_WAIT_SECONDS", 0), self.assertRaises(DeployError) as error:
            self.plan()
        self.assertEqual(error.exception.code, "package_locked")
        self.assertEqual(self.host.writes, [])

    def test_invalid_rehearsal_maintenance_graph_refuses_before_host_inspection(self):
        declarations = TOOLS.parents[1] / "tests/fixtures/deploy-acceptance/deploy"
        project = json.loads((declarations / "project.json").read_text())
        profile = json.loads((declarations / "rehearsal/environments/acceptance-run.json").read_text())
        topology = json.loads((declarations / "rehearsal/topology.json").read_text())
        topology["roles"][1]["maintenance"] = "stop"
        with patch.object(provision, "inspect_host", side_effect=AssertionError("host inspection")), \
                self.assertRaises(DeployError) as error:
            provision.bootstrap_plan(self.host, project, profile, TOOLS, topology=topology)
        self.assertEqual(error.exception.code, "maintenance_graph")
        self.assertEqual(error.exception.detail,
                         'Role http continues but requires stopped role relay; declare relay maintenance: "continue", '
                         'or remove that requires prerequisite from http.')
        self.assertEqual(self.host.commands, [])
        self.assertEqual(self.host.writes, [])
        for module in (provision.packages, provision.postgres, provision.redis_acl, provision.certificates):
            module.inspect.assert_not_called()

    def test_existing_instance_keeps_allocation_and_refuses_topology_drift(self):
        first = self.plan()
        self.register(first)
        self.host.ports = [first["entry"]["allocations"]["http_port"]]
        again = self.plan()
        self.assertEqual(first["entry"]["allocations"], again["entry"]["allocations"])
        with self.assertRaises(DeployError) as error:
            self.plan(topology={"schema": 1, "roles": [{"name": "http"}]})
        self.assertEqual("topology_change_required", error.exception.code)

    def test_a_declared_external_port_is_reviewed_and_never_allocated(self):
        external = {"mqtt": {"service": "mosquitto.service", "transport": "tcp", "addresses": ["203.0.113.10"], "port": 8100},
                    "audio": {"service": "game.service", "transport": "udp", "addresses": ["0.0.0.0"], "port": 8101},
                    "data": {"service": "game.service", "transport": "tcp", "addresses": ["0.0.0.0"], "port_range": {"first": 8101, "last": 8999}}}
        self.profile["external_listeners"] = external
        first = self.plan()
        self.assertEqual(first["entry"]["allocations"]["http_port"], 8101)
        self.assertEqual([f for f in first["findings"] if f["code"] == "external_listeners"], [
            {"kind": "change", "code": "external_listeners", "detail":
             f"A report accepts {sockets} while only {service} holds it. Foundry does not start, stop, configure or firewall that service."}
            for sockets, service in (("udp [0.0.0.0]:8101 (audio)", "game.service"), ("tcp [0.0.0.0]:8101-8999 (data)", "game.service"),
                                     ("tcp [203.0.113.10]:8100 (mqtt)", "mosquitto.service"))])
        self.register(first)
        self.host.ports = [8101]
        self.assertNotIn("external_listeners", [f["code"] for f in self.plan()["findings"]])
        self.profile["external_listeners"] = {**external, "mqtt": {**external["mqtt"], "addresses": ["203.0.113.10", "2001:db8::10"]}}
        del self.profile["external_listeners"]["audio"]
        changed = self.plan()
        self.assertEqual([f["detail"] for f in changed["findings"] if f["code"] == "external_listeners"], [
            "A report no longer accepts udp [0.0.0.0]:8101 (audio) of game.service.",
            "A report accepts tcp [203.0.113.10]:8100, tcp [2001:db8::10]:8100 (mqtt) while only mosquitto.service holds it. "
            "Foundry does not start, stop, configure or firewall that service."])
        self.assertEqual(changed["entry"]["allocations"], first["entry"]["allocations"])
        self.assertEqual(changed["entry"]["profile"]["external_listeners"], self.profile["external_listeners"])
        self.assertNotEqual(changed["plan_token"], first["plan_token"])

    def test_a_new_instance_avoids_the_declared_ports_of_every_instance(self):
        self.profile["external_listeners"] = {"mqtt": {"service": "mosquitto.service", "transport": "tcp", "addresses": ["::"], "port": 8101}}
        first = self.plan()
        self.assertEqual(first["entry"]["allocations"]["http_port"], 8100)
        self.register(first)
        self.profile = copy.deepcopy(self.profile)
        del self.profile["external_listeners"]
        self.profile.update(instance_id=str(uuid.uuid4()), environment="staging", domain="staging.example.org")
        self.host.ports = [8100]
        self.assertEqual(self.plan()["entry"]["allocations"]["http_port"], 8102)

    def test_upload_mount_evidence_is_reviewed_and_configured_allocations_are_fixed(self):
        from test_uploads import profile as upload_profile
        self.profile["uploads"] = upload_profile()
        with patch.object(provision.uploads, "inspect", return_value={"request": {"device": "8:1"}}) as inspect:
            first = self.plan()
            self.assertEqual({"request": {"device": "8:1"}}, first["observations"]["uploads"])
            self.register(first)
            stable = self.plan()
            inspect.return_value = {"request": {"device": "8:2"}}
            changed = self.plan()
            self.assertNotEqual(stable["plan_token"], changed["plan_token"])
            entry = self.host.registry_value["instances"][self.profile["instance_id"]]
            entry["provisioning"]["completed_steps"].append("configuration")
            self.profile["uploads"]["request_slots"] = 3
            with self.assertRaises(DeployError) as error:
                self.plan()
            self.assertEqual("upload_profile_change", error.exception.code)

    def test_host_identity_mismatch_refuses_before_service_inspection(self):
        self.register(self.plan())
        self.profile["host"]["host_id"] = str(uuid.uuid4())
        provision.packages.inspect.reset_mock()
        with self.assertRaises(DeployError) as error:
            self.plan()
        self.assertEqual("host_mismatch", error.exception.code)
        provision.packages.inspect.assert_not_called()

    def test_tool_upgrade_blocks_bootstrap(self):
        with patch.object(provision.upgrades, "tools_upgrade", return_value={"generation": 2, "from_digest": "a" * 64}):
            plan = self.plan()
        self.assertFalse(plan["ok"])
        self.assertIn("host_upgrade_required", {finding["code"] for finding in plan["findings"]})

    def test_installs_only_declared_hardened_units_without_starting(self):
        entry = self.plan()["entry"]
        registry = {"shared": {"postgresql": {"unit": "postgresql@16-foundry.service"}}}
        written = {}
        def write(host, path, content, *args):
            written[path.name] = content
            return True
        with patch.object(provision, "_owned_write", side_effect=write), patch.object(self.host, "run") as run:
            provision._install_unit(self.host, registry, entry, TOOLS)
        self.assertEqual(set(instance_units(entry).values()), set(written))
        self.assertFalse(any("worker" in name for name in written))
        for content in written.values():
            self.assertIn("ProtectSystem=strict", content)
            self.assertIn("NoNewPrivileges=yes", content)
            self.assertIn("KillMode=control-group", content)
            self.assertIn("postgresql@16-foundry.service", content)
            self.assertNotIn("postgresql.service", content)
        http = written[next(iter(selected_units(entry, "http").values()))]
        self.assertIn("\nEnvironment=GOMEMLIMIT=512MiB\n", http)
        self.assertEqual(1, sum("GOMEMLIMIT" in content for content in written.values()))
        commands = [call.args[0] for call in run.call_args_list]
        self.assertEqual(["systemctl", "daemon-reload"], commands[0])
        self.assertEqual([["systemctl", "daemon-reload"]], commands)

    def test_declared_worker_has_no_product_specific_connection(self):
        topology = {"schema": 1, "roles": [{"name": "http"}, {"name": "worker"}]}
        entry = self.plan(topology=topology)["entry"]
        content = provision._template(TOOLS, "foundry-worker@.service", entry, postgres_unit="postgresql@16-foundry.service")
        self.assertIn("artisan queue:work --connection ${FOUNDRY_WORKER_CONNECTION} --config", content)
        self.assertIn("EnvironmentFile=" + entry["allocations"]["paths"]["configuration"] + "/worker.env", content)
        self.assertNotIn("@WORKER_CONNECTION@", content)

    def test_foreign_unit_template_and_dropin_refuse_before_install(self):
        entry = self.plan()["entry"]
        unit = next(iter(selected_units(entry, "http").values()))
        paths = [f"/etc/systemd/system/{unit}", "/etc/systemd/system/foundry-http@.service",
                 f"/run/systemd/system/{unit}", f"/etc/systemd/system/{unit}.d"]
        for relative in paths:
            with self.subTest(path=relative):
                path = self.host.paths.p(relative)
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("foreign unit")
                with patch.object(provision, "_owned_write") as write, self.assertRaises(DeployError):
                    provision._install_unit(self.host, {"shared": {"postgresql": {"unit": "postgresql@16-foundry.service"}}}, entry, TOOLS)
                write.assert_not_called()
                path.unlink()

    def test_nginx_exact_and_wildcard_domains_compare_case_insensitively(self):
        entry = self.plan()["entry"]
        domain = entry["profile"]["domain"]
        for declared in (domain.upper(), "*." + domain.split(".", 1)[1].upper(), "." + domain.upper()):
            with self.subTest(declared=declared):
                config = "# configuration file /etc/nginx/conf.d/foreign.conf:\nserver { server_name " + declared + "; }\n"
                with patch.object(provision, "_installed", return_value=True), \
                     patch.object(self.host, "run", return_value=subprocess.CompletedProcess([], 0, config, "")), \
                     self.assertRaises(DeployError):
                    provision._site_checks(self.host, entry)

    def test_d07_source_installed_nginx_is_inspected_and_conflicts_refused(self):
        entry = self.plan()["entry"]
        binary = self.host.paths.p("/usr/sbin/nginx")
        binary.parent.mkdir(parents=True)
        binary.touch()
        config = "# configuration file /etc/nginx/custom.conf:\nserver { server_name " + entry["profile"]["domain"] + "; }\n"
        with patch.object(provision, "_installed", return_value=False), \
                patch.object(self.host, "run", return_value=subprocess.CompletedProcess([], 0, config, "")) as run:
            with self.assertRaises(DeployError):
                provision._site_checks(self.host, entry)
        run.assert_called_once_with(["nginx", "-T"], check=False)

    def test_d07_uninspectable_binary_configuration_refuses(self):
        entry = self.plan()["entry"]
        binary = self.host.paths.p("/usr/sbin/nginx")
        binary.parent.mkdir(parents=True)
        binary.touch()
        for result in (subprocess.CompletedProcess([], 1, "", "invalid config"),
                       subprocess.CompletedProcess([], 0, "", ""),
                       subprocess.CompletedProcess([], 0, "# configuration file /etc/nginx/nginx.conf:\n", "")):
            with self.subTest(result=result), patch.object(self.host, "run", return_value=result):
                with self.assertRaises(DeployError):
                    provision._site_checks(self.host, entry)
        with patch.object(self.host, "run", side_effect=OSError("unavailable")), self.assertRaises(DeployError):
            provision._site_checks(self.host, entry)

    def test_only_fresh_foundry_nginx_is_started_after_validation(self):
        active = subprocess.CompletedProcess([], 0, "", "")
        inactive = subprocess.CompletedProcess([], 3, "", "")
        with patch.object(provision.packages, "authorize_default_activation") as authorize, \
                patch.object(self.host, "run", side_effect=[inactive, active, active, active]) as run:
            provision._ensure_nginx(self.host, {"shared": {"nginx": {"owner": "foundry", "installed_by_foundry": True}}})
        authorize.assert_called_once()
        self.assertEqual(authorize.call_args.args[1], "nginx.service")
        self.assertEqual([["systemctl", "is-active", "--quiet", "nginx"], ["nginx", "-t", "-q"],
                          ["systemctl", "enable", "--now", "nginx"], ["systemctl", "is-active", "--quiet", "nginx"]],
                         [call.args[0] for call in run.call_args_list])
        with patch.object(self.host, "run", return_value=inactive) as run, self.assertRaises(DeployError):
            provision._ensure_nginx(self.host, {"shared": {}})
        self.assertEqual(1, run.call_count)
        registry = {"shared": {}}
        with patch.object(self.host, "run", return_value=active) as run:
            provision._ensure_nginx(self.host, registry)
        self.assertEqual(1, run.call_count)
        self.assertEqual("nginx.service", registry["shared"]["nginx"]["unit"])
        self.assertFalse(registry["shared"]["nginx"]["installed_by_foundry"])
        with patch.object(self.host, "run", return_value=inactive) as run, self.assertRaises(DeployError):
            provision._ensure_nginx(self.host, registry)
        self.assertEqual(1, run.call_count)

    def test_ready_instance_repairs_site_without_reprovisioning_shared_services(self):
        plan = self.plan()
        plan["entry"]["provisioning"] = {"state": "preparing", "completed_steps": [
            "secrets", "bootstrap_secrets", "database", "redis", "configuration", "backup", "unit", "certificate"]}
        for key in ("postgresql", "redis", "certificate"):
            plan["observations"][key] = {"state": "ready"}
        self.register(plan)
        self.profile["host"]["host_id"] = plan["host_id"]
        with patch.object(provision, "bootstrap_plan", return_value=plan), \
             patch.object(provision, "validate_runtime_environment"), \
             patch.object(provision, "initialize_bootstrap_secrets"), \
             patch.object(provision, "_ready_configuration", return_value=False), \
             patch.object(provision, "_install_unit"), patch.object(provision, "_install_site") as site, \
             patch.object(provision.postgres, "prepare") as postgres, \
             patch.object(provision.backup, "configure") as backup:
            result = provision.bootstrap_apply(self.host, self.project, self.profile, TOOLS,
                                              plan["plan_token"], topology=TOPOLOGY)
        self.assertFalse(result["unchanged"])
        self.assertTrue(site.call_args.kwargs["certificate_ready"])
        postgres.assert_not_called()
        backup.assert_not_called()
        recorded = self.host.registry_value["instances"][self.profile["instance_id"]]
        self.assertEqual("ready", recorded["provisioning"]["state"])
        self.assertIn("site", recorded["provisioning"]["completed_steps"])

    def test_prepared_site_reload_failure_records_failed_for_recovery(self):
        plan = self.plan()
        plan["entry"]["provisioning"] = {"state": "preparing", "completed_steps": [
            "secrets", "bootstrap_secrets", "database", "redis", "configuration", "backup", "unit", "certificate"]}
        for key in ("postgresql", "redis", "certificate"):
            plan["observations"][key] = {"state": "ready"}
        self.register(plan)
        self.profile["host"]["host_id"] = plan["host_id"]
        with patch.object(provision, "bootstrap_plan", return_value=plan), \
             patch.object(provision, "validate_runtime_environment"), \
             patch.object(provision, "initialize_bootstrap_secrets"), \
             patch.object(provision, "_ready_configuration", return_value=False), \
             patch.object(provision, "_install_unit"), \
             patch.object(provision, "_install_site", side_effect=DeployError("nginx_reload", "Reload failed")), \
             self.assertRaises(DeployError):
            provision.bootstrap_apply(self.host, self.project, self.profile, TOOLS,
                                      plan["plan_token"], topology=TOPOLOGY)
        recorded = self.host.registry_value["instances"][self.profile["instance_id"]]
        self.assertEqual("failed", recorded["provisioning"]["state"])
        self.assertNotIn("site", recorded["provisioning"]["completed_steps"])

    def test_bootstrap_configures_backup_after_database_and_private_environment(self):
        plan = self.plan()
        self.profile["host"]["host_id"] = plan["host_id"]
        calls = []
        private = {"age_recipients": ["age1fixture"]}
        credentials = {"database_password": "fixture", "redis_password": "fixture"}
        with ExitStack() as stack:
            stack.enter_context(patch.object(provision, "bootstrap_plan", return_value=plan))
            notice = provision.upgrades.helper_bundle_retention_notice()
            stack.enter_context(patch.object(provision.upgrades, "install_tools", return_value={
                "removed_bundles": [], "removed_upgrade_journals": [], "retention": notice}))
            stack.enter_context(patch.object(provision, "_journal"))
            stack.enter_context(patch.object(provision, "_prepare_instance"))
            initialize = stack.enter_context(patch.object(provision, "initialize_bootstrap_secrets", return_value=credentials))
            for module, name, label in ((provision.packages, "install_missing", "packages"),
                    (provision.postgres, "prepare", "pg_prepare"), (provision.redis_acl, "prepare", "redis_prepare"),
                    (provision.reserved_ports, "install", "ports"),
                    (provision.postgres, "provision", "postgres"), (provision.redis_acl, "provision", "redis"),
                    (provision, "_provision_environment", "environment"), (provision.backup, "configure", "backup"),
                    (provision, "_install_unit", "units"), (provision, "_install_site", "site")):
                stack.enter_context(patch.object(module, name, side_effect=lambda *args, label=label: calls.append(label)))
            result = provision.bootstrap_apply(self.host, self.project, self.profile, TOOLS, plan["plan_token"],
                                               topology=TOPOLOGY, private_secrets=private)
        self.assertTrue(result["ok"])
        self.assertEqual(notice, result["retention"])
        initialize.assert_called_once_with(self.host, plan["entry"], private)
        self.assertEqual(["pg_prepare", "redis_prepare", "ports"], calls[calls.index("pg_prepare"):][:3])
        self.assertLess(calls.index("postgres"), calls.index("backup"))
        self.assertLess(calls.index("environment"), calls.index("backup"))
        self.assertLess(calls.index("backup"), calls.index("units"))
        self.assertIn("bootstrap_secrets", plan["entry"]["provisioning"]["completed_steps"])
        self.assertIn("backup", plan["entry"]["provisioning"]["completed_steps"])

    def bootstrap_storage(self):
        plan = self.plan()
        self.register(plan)
        registry = self.host.read_registry()
        registry["shared"]["postgresql"] = {"port": 55432}
        self.host.write_registry(registry)
        entry = registry["instances"][self.profile["instance_id"]]
        credentials = {"instance_id": self.profile["instance_id"], "database_password": "d" * 43,
                       "redis_password": "r" * 43, "app_storage": storage_fixture("initial/")}
        path = self.host.paths.instance_config(entry["name"]) / "app.env"
        self.host.owned_write(path.with_name("secrets.json"), json.dumps(credentials), 0o600)
        return registry, entry, credentials, path

    def test_bootstrap_reserves_before_first_configuration_and_registers_storage(self):
        registry, entry, credentials, path = self.bootstrap_storage()
        original = provision._owned_write
        observed = []
        def publish(host, destination, *args, **kwargs):
            if destination == path:
                selected = host.read_registry()["instances"][self.profile["instance_id"]]
                self.assertFalse(path.exists())
                self.assertNotIn("storage_bindings", selected)
                self.assertEqual("initial/", selected["pending_storage_bindings"]["uploads"]["namespace"])
                observed.append(True)
            return original(host, destination, *args, **kwargs)
        with patch.object(provision, "_owned_write", side_effect=publish):
            provision._provision_environment(self.host, registry, entry, credentials)
        self.assertEqual([True], observed)
        selected = self.host.read_registry()["instances"][self.profile["instance_id"]]
        self.assertNotIn("pending_storage_bindings", selected)
        self.assertIn("configuration", selected["provisioning"]["completed_steps"])
        storage = runtime_storage(provision.validate_runtime_environment(self.host, selected),
                                  lambda value: provision._read_value_file(self.host, selected, value))
        self.assertEqual(storage_fixture("initial/"), storage)
        self.assertEqual(storage_bindings(storage), selected["storage_bindings"])
        self.assertEqual(DEFAULT_CLEANUP_GRACE, parse_env(path.read_text())[CLEANUP_GRACE_KEY])
        self.assertNotIn("canary-secret", json.dumps(self.host.registry_value))

    def test_unfinished_configuration_retry_selects_corrected_intake(self):
        registry, entry, credentials, path = self.bootstrap_storage()
        original = provision._owned_write
        def interrupt(host, destination, *args, **kwargs):
            result = original(host, destination, *args, **kwargs)
            if destination == path:
                raise KeyboardInterrupt()
            return result
        with patch.object(provision, "_owned_write", side_effect=interrupt), self.assertRaises(KeyboardInterrupt):
            provision._provision_environment(self.host, registry, entry, credentials)
        self.assertTrue(path.exists())
        registry = self.host.read_registry()
        entry = registry["instances"][self.profile["instance_id"]]
        self.assertIn("pending_storage_bindings", entry)
        credentials["app_storage"] = storage_fixture("corrected/")
        provision._provision_environment(self.host, registry, entry, credentials)
        selected = self.host.read_registry()["instances"][self.profile["instance_id"]]
        self.assertNotIn("pending_storage_bindings", selected)
        storage = runtime_storage(provision.validate_runtime_environment(self.host, selected),
                                  lambda value: provision._read_value_file(self.host, selected, value))
        self.assertEqual(storage_fixture("corrected/"), storage)
        self.assertEqual(storage_bindings(storage), selected["storage_bindings"])

    def test_bootstrap_storage_collision_refuses_first_configuration(self):
        registry, entry, credentials, path = self.bootstrap_storage()
        _, _, other = fixture(project_slug="second", host_id=entry["host_id"], port=8101)
        registry["projects"][other["project_id"]] = {"slug": "second", "created_at": other["created_at"]}
        registry["instances"][other["profile"]["instance_id"]] = other
        bind_storage(registry, other, storage_fixture("initial/"))
        self.host.write_registry(registry)
        with self.assertRaises(DeployError) as caught:
            provision._provision_environment(self.host, registry, entry, credentials)
        self.assertEqual("storage_binding_conflict", caught.exception.code)
        self.assertFalse(path.exists())
        self.assertNotIn("pending_storage_bindings", self.host.read_registry()["instances"][self.profile["instance_id"]])


class MovedServiceBoundaryTests(unittest.TestCase):
    def test_postgres_refuses_foreign_or_unprepared_clusters_before_any_command(self):
        import postgres
        host = unittest.mock.Mock()
        for cluster in ({}, {"owner": "foreign", "cluster": "main", "port": 5432},
                        {"owner": "foundry", "cluster": "foundry", "port": 55432, "state": "installing"}):
            with self.subTest(cluster=cluster), self.assertRaises(DeployError):
                postgres._psql(host, {"shared": {"postgresql": cluster}}, "SELECT 1")
        host.run.assert_not_called()

    def test_postgres_role_ownership_refuses_foreign_marker(self):
        import postgres
        _, _, entry = fixture()
        role = {"marker": "foreign", "login": True, "memberships": 0, "members": 0}
        with self.assertRaises(DeployError):
            postgres._validate_pg_resources(entry, {"role": role, "database": None})

    def test_certificate_expiry_and_hostname_use_separate_checks(self):
        import certificates
        _, _, entry = fixture()
        with tempfile.TemporaryDirectory() as temporary:
            host = Host(Paths(Path(temporary)))
            certificate = host.paths.p(f"/etc/foundry/letsencrypt/live/{entry['profile']['domain']}/fullchain.pem")
            certificate.parent.mkdir(parents=True)
            certificate.write_text("certificate fixture")
            with patch.object(host, "run", return_value=subprocess.CompletedProcess([], 0, "", "")) as command:
                self.assertTrue(certificates.certificate_ready(host, entry))
            self.assertEqual(2, command.call_count)
            self.assertEqual(["-checkend", "0"], command.call_args_list[0].args[0][-2:])
            self.assertEqual(["-checkhost", entry["profile"]["domain"]], command.call_args_list[1].args[0][-2:])


if __name__ == "__main__":
    unittest.main()
