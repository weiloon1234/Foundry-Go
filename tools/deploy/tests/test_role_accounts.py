"""A role with a system account of its own: declaration, name, creation, files, start, switch and rollback."""
from contextlib import nullcontext, redirect_stderr
from dataclasses import replace
import io
import json
import os
from pathlib import Path
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
import contracts as c
import feature_lifecycle as lifecycle
from host import Host, Paths
import role_accounts
import runtime_config
import services
import topology as t
from test_admission import helper
from test_feature_wiring import FeatureWiringFixture
from test_host_capabilities import CURRENT, INSTANCE, OTHER, declaration
from test_services import inventory_fixture

SECRET = "FOUNDRY_SERVICE_SECRET__RELAY_TOKEN"
LASTING = {"kind": "local-unprotected", "acknowledged": True}


def separate(raw, name="relay", **changes):
    role = next(role for role in raw["roles"] if role["name"] == name)
    role.update(account="separate", **changes)
    return raw


def separate_inventory():
    """The inventory of test_services, whose relay runs under an account of its own."""
    inventory, entry, members = inventory_fixture()
    topology = t.parse_topology(separate(inventory.topology.projection()))
    identity = inventory.identity("relay")
    role = dict((role.common.name, role) for role in topology.roles)["relay"]
    paths = services.ServicePaths.for_unit(identity, CURRENT, role)
    spec = replace(inventory.specs[identity], arguments=("--config", paths.config("settings", "recreate")),
                   declaration_sha256=c.canonical_digest(next(raw for raw in topology.projection()["roles"] if raw["name"] == "relay")))
    deployment = replace(inventory.deployment, topology_sha256=topology.sha256,
                         units=tuple(spec if unit.identity == identity else unit for unit in inventory.deployment.units))
    resolution = replace(inventory.resolution, deployment_sha256=c.canonical_digest(c.record_document(deployment)))
    return services.UnitInventory(entry["name"], topology, inventory.profile, deployment, resolution), entry, members


class AccountDeclarationTests(unittest.TestCase):
    def refused(self, raw, detail):
        with self.assertRaises(c.DeployError) as caught:
            t.parse_topology(raw)
        self.assertEqual("invalid_topology", caught.exception.code)
        self.assertIn(detail, caught.exception.detail)

    def test_only_an_explicit_separate_account_differs_from_the_instance(self):
        shared, own = (t.parse_topology(raw) for raw in (declaration(), separate(declaration())))
        self.assertEqual([], [role.common.name for role in shared.roles if t.has_own_account(role)])
        self.assertEqual(["relay"], [role.common.name for role in own.roles if t.has_own_account(role)])
        self.assertNotIn("account", json.dumps(shared.projection()))
        self.assertEqual(own, t.parse_topology(own.projection()))
        for value in ("instance", "root", "", None, True, ["separate"]):
            with self.subTest(value=value):
                raw = declaration()
                raw["roles"][1]["account"] = value
                self.refused(raw, '"account": "separate"')
        raw = declaration()
        raw["roles"][0]["account"] = "separate"
        self.refused(raw, "Built-in runtime commands cannot be overridden.")

    def test_what_only_the_instance_can_open_is_refused_before_a_release(self):
        raw = separate(declaration())
        raw["roles"][1]["listeners"] = {"control": {"transport": "unix", "socket": "relay"}}
        raw["roles"][1].update(readiness={"kind": "unix", "listener": "control"}, arguments=[])
        self.refused(raw, "Role relay has a separate account and cannot use a Unix socket")

        raw = separate(declaration())
        raw["roles"][1]["bindings"] = {"renderers": {"copies": {"role": "renderer", "listener": "control", "scheme": "http", "secret": "token"}}}
        self.refused(raw, "cannot use the secret file of another role")

        raw = separate(declaration())
        raw["shared_directories"] = {"cache": {"state": "disposable", "max_bytes": 1048576, "writers": ["http"], "readers": ["relay"]}}
        self.refused(raw, "Role relay has a separate account and cannot use a shared directory")


class AccountNameTests(unittest.TestCase):
    def setUp(self):
        self.role = next(role for role in t.parse_topology(separate(declaration())).roles if role.common.name == "relay")

    def name(self, role_name, instance=INSTANCE, ordinal=1):
        role = replace(self.role, common=replace(self.role.common, name=role_name))
        return role_accounts.account_name("abc-production", c.UnitIdentity(instance, role_name, ordinal), role)

    def test_the_name_is_valid_stable_and_shared_only_by_the_copies_of_the_role(self):
        # systemd refuses a unit whose User= is longer than 31 characters.
        for role in ("relay", "media-server", "a-very-long-role-name-of-the-application", "abcdefghijk-lmn", "abcdefghijk__lmn", "r"):
            with self.subTest(role=role):
                self.assertRegex(self.name(role), r"\Afoundry-[a-z0-9]([a-z0-9_-]*[a-z0-9])?-[a-f0-9]{10}\Z")
                self.assertLessEqual(len(self.name(role)), 31)
        # The name finds the account again on a server, so it may never change.
        self.assertEqual("foundry-relay-bbb5be30ce", self.name("relay"))
        self.assertEqual(self.name("relay"), self.name("relay", ordinal=2))
        names = {self.name("relay"), self.name("relays"), self.name("media-server-a"), self.name("media-server-b"),
                 self.name("relay", instance="00000000-0000-4000-8000-0000000000ff")}
        self.assertEqual(5, len(names))

    def test_other_roles_keep_the_account_of_the_instance(self):
        role = replace(self.role, separate_account=False)
        self.assertEqual("abc-production", role_accounts.account_name("abc-production", c.UnitIdentity(INSTANCE, "relay", 1), role))


class AccountServer(Host):
    """The account database of a server. Every other command is an error."""
    def __init__(self, root):
        super().__init__(Paths(root))
        self.passwd = {"root": ["root", "x", "0", "0", "root", "/root", "/bin/bash"]}
        self.group = {"root": ["root", "x", "0", ""]}
        self.supplementary, self.created = {}, []

    def run(self, args, **kwargs):
        output, code = "", 0
        if args[0] == "getent":
            rows = {"passwd": self.passwd, "group": self.group}[args[1]]
            found = [row for name, row in rows.items() if args[2:] in ([], [name])]
            output, code = "\n".join(map(":".join, found)), 0 if found else 2
        elif args[:2] == ["id", "-G"]:
            output = " ".join([self.passwd[args[2]][3], *self.supplementary.get(args[2], [])])
        elif args[0] == "useradd":
            name, options = args[-1], dict(zip(args, args[1:]))
            assert name not in self.passwd and name not in self.group
            number = str(900 + len(self.passwd))
            self.passwd[name] = [name, "x", number, number, options["--comment"], options["--home-dir"], options["--shell"]]
            self.group[name] = [name, "x", number, ""]
            self.created.append(args)
        else:
            raise AssertionError(args)
        return self.check_result(SimpleNamespace(args=args, returncode=code, stdout=output, stderr=""), check=kwargs.get("check", True))


class AccountCreationTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(dir=Path(tempfile.gettempdir()).resolve())
        self.addCleanup(temporary.cleanup)
        self.host = AccountServer(temporary.name)
        self.inventory, self.entry, self.members = separate_inventory()
        self.unit = self.inventory.identity("relay")
        self.role = self.inventory.roles["relay"]
        self.account = role_accounts.account_name(self.entry["name"], self.unit, self.role)

    def refused(self, code, detail):
        for action in (lambda: role_accounts.prepare(self.host, self.entry, self.inventory),
                       lambda: role_accounts.ids(self.host, self.entry, self.unit, self.role)):
            with self.assertRaises(c.DeployError) as caught:
                action()
            self.assertEqual(code, caught.exception.code)
            self.assertIn(detail, caught.exception.detail)

    def test_the_account_is_created_once_without_a_home_a_shell_or_other_groups(self):
        with self.assertRaises(c.DeployError) as caught:
            role_accounts.ids(self.host, self.entry, self.unit, self.role)
        self.assertIn("ACTION=restart creates it", caught.exception.detail)
        role_accounts.prepare(self.host, self.entry, self.inventory)
        role_accounts.prepare(self.host, self.entry, self.inventory)
        marker = c.marker(self.entry).replace(":", "=") + "=role=relay"
        self.assertEqual([["useradd", "--system", "--user-group", "--home-dir", "/nonexistent", "--no-create-home",
                           "--shell", "/usr/sbin/nologin", "--comment", marker, self.account]], self.host.created)
        self.assertEqual((901, 901), role_accounts.ids(self.host, self.entry, self.unit, self.role))
        http = self.inventory.identity("http")
        self.assertEqual((self.entry["allocations"]["uid"], self.entry["allocations"]["gid"]),
                         role_accounts.ids(self.host, self.entry, http, self.inventory.roles["http"]))

    def test_an_account_or_group_of_somebody_else_is_never_used_or_changed(self):
        mine = "foundry=somebody-else"
        for label, passwd, group in (
                ("another owner", [self.account, "x", "950", "950", mine, "/nonexistent", "/usr/sbin/nologin"], "950"),
                ("a login shell", [self.account, "x", "950", "950", role_accounts._comment(self.entry, self.unit), "/nonexistent", "/bin/bash"], "950"),
                ("a home directory", [self.account, "x", "950", "950", role_accounts._comment(self.entry, self.unit), "/home/x", "/usr/sbin/nologin"], "950"),
                ("only the group", None, "950")):
            with self.subTest(label):
                self.host.passwd.pop(self.account, None)
                if passwd:
                    self.host.passwd[self.account] = passwd
                self.host.group[self.account] = [self.account, "x", group, ""]
                self.refused("service_account", f"{self.account} exists on this server, but it is not the account of role relay")
        self.assertEqual([], self.host.created)

    def test_an_account_that_shares_its_numbers_or_group_is_refused(self):
        role_accounts.prepare(self.host, self.entry, self.inventory)
        own = self.host.passwd[self.account]
        for label, change, undo in (
                ("same user number", lambda: self.host.passwd.update(other=["other", "x", own[2], "990", "", "/", "/bin/sh"]),
                 lambda: self.host.passwd.pop("other")),
                ("same primary group", lambda: self.host.passwd.update(other=["other", "x", "990", own[3], "", "/", "/bin/sh"]),
                 lambda: self.host.passwd.pop("other")),
                ("another member", lambda: self.host.group[self.account].__setitem__(3, "other"),
                 lambda: self.host.group[self.account].__setitem__(3, "")),
                ("a further group", lambda: self.host.supplementary.update({self.account: ["27"]}),
                 lambda: self.host.supplementary.clear())):
            with self.subTest(label):
                change()
                self.refused("configuration_ownership", "Service account")
                undo()
        self.assertEqual((901, 901), role_accounts.ids(self.host, self.entry, self.unit, self.role))

    def test_only_disposable_files_may_disappear_behind_a_new_account(self):
        own = self.inventory.topology
        shared = inventory_fixture()[0].topology
        external = {"kind": "external", "recovery_owner": "media team"}
        def with_state(topology, state):
            raw = topology.projection()
            raw["roles"][1]["state"] = state
            return t.parse_topology(raw)
        for before, after in ((own, shared), (shared, own)):
            role_accounts.require_kept_files(before, after)
            for state in (LASTING, external):
                role_accounts.require_kept_files(with_state(before, state), with_state(before, state))
                for target in (after, with_state(after, state)):
                    with self.assertRaises(c.DeployError) as caught:
                        role_accounts.require_kept_files(with_state(before, state), target)
                    self.assertEqual("service_account", caught.exception.code)
                    self.assertIn("Role relay runs with state that is not disposable", caught.exception.detail)
        # A new role and a removed one have no files that another account would hide.
        raw = shared.projection()
        raw["roles"] = [role for role in raw["roles"] if role["name"] != "relay"]
        for role in raw["roles"]:
            role["requires"] = [name for name in role.get("requires", []) if name != "relay"]
            role["bindings"] = {}
        without = t.parse_topology({key: value for key, value in raw.items() if key != "artifacts"})
        role_accounts.require_kept_files(without, with_state(own, LASTING))
        role_accounts.require_kept_files(with_state(own, LASTING), without)


class AccountPreparationTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(dir=Path(tempfile.gettempdir()).resolve())
        self.addCleanup(temporary.cleanup)
        self.host = Host(Paths(temporary.name))
        self.inventory, self.entry, self.members = separate_inventory()
        self.unit, self.role = self.inventory.identity("relay"), self.inventory.roles["relay"]
        self.spec = self.inventory.specs[self.unit]
        self.paths = services.ServicePaths.for_unit(self.unit, CURRENT, self.role)

    def test_the_unit_names_the_account_and_only_files_that_it_can_open(self):
        shared, entry, _ = inventory_fixture()
        source = "/etc/foundry/instances/abc-production/private/token"
        role = replace(self.role, secret_files=(("TOKEN_FILE", t.secret_reference("relay-token")),))
        for own, inventory in ((False, shared), (True, self.inventory)):
            with self.subTest(own=own):
                topology = replace(inventory.topology, roles=tuple(replace(role, separate_account=own) if item.common.name == "relay" else item
                                                                   for item in inventory.topology.roles))
                inventory = SimpleNamespace(**{name: getattr(inventory, name) for name in
                    ("profile", "name", "specs", "resolution", "units", "dependencies", "copies")},
                    topology=topology, roles={item.common.name: item for item in topology.roles})
                text = services.render_unit(inventory, self.unit, entry, OTHER, secret_paths={"TOKEN_FILE": source})
                lines = text.splitlines()
                paths = services.ServicePaths.for_unit(self.unit, CURRENT, inventory.roles["relay"])
                account = role_accounts.account_name("abc-production", self.unit, inventory.roles["relay"])
                self.assertIn("User=" + account, lines)
                self.assertIn("Group=" + account, lines)
                self.assertIn("Description=Foundry-Go abc-production relay", lines)
                self.assertIn(f'ReadWritePaths="{paths.state}" "{paths.base}/invocations"', lines)
                self.assertIn('Environment=TOKEN_FILE=' + (paths.base + "/current/secrets/TOKEN_FILE" if own else source), text.replace('"', ""))
                self.assertEqual(own, account != "abc-production")
                self.assertEqual(own, paths.state.endswith("/service-state/" + INSTANCE + "/relay/separate"))

    def test_the_start_record_of_the_role_is_the_only_one_that_its_account_can_open(self):
        application = self.entry["allocations"]["paths"]["application"]
        self.assertEqual(f"{application}/runtime/{CURRENT}/relay.json",
                         services.start_record(self.entry, self.unit, self.role, CURRENT))
        self.assertEqual(f"{application}/runtime/{CURRENT}/relay@2.json",
                         services.start_record(self.entry, replace(self.unit, ordinal=2), self.role, CURRENT))
        self.assertEqual(f"{application}/runtime/{CURRENT}/launch.json",
                         services.start_record(self.entry, self.inventory.identity("http"), self.inventory.roles["http"], CURRENT))

    def test_a_start_gives_the_account_its_own_files_and_a_copy_of_each_declared_secret(self):
        configuration = self.host.paths.instance_config(self.entry["name"])
        source = configuration / "private" / "token"
        self.host.owned_write(source, "line one\nline two\n", mode=0o640)
        secret_paths = {"TOKEN_FILE": str(source)}
        role = replace(self.role, secret_files=(("TOKEN_FILE", t.secret_reference("relay-token")),), configs=(),
                       arguments=(t.Argument.parse({"secret_file": "TOKEN_FILE"}),))
        spec = replace(self.spec, arguments=(self.paths.secret("TOKEN_FILE"),),
                       configuration_sha256=services.configuration_digest(role, self.members, (), secret_paths))
        invocation = helper("relay", spec=c.canonical_digest(c.record_document(spec)))
        store = SimpleNamespace(preparation=lambda *args, **kwargs: nullcontext(self.inventory.resolution))
        owners = {}
        def owned(path, uid, gid):
            owners[Path(path).name] = (uid, gid)
        def written(path, data, mode=0o600, owner=None, group=None):
            owned(path, owner, group)
            write(path, data, mode)
        write = c.atomic_write
        with patch.object(runtime_config.os, "chown", side_effect=owned), patch.object(c, "atomic_write", side_effect=written):
            view = runtime_config.prepare_service(self.host, store, invocation, role, spec, self.host.paths.p("/release"), self.members,
                                                  secret_paths=secret_paths, uid=901, gid=902, entry=self.entry)
        copy = view / "secrets/TOKEN_FILE"
        self.assertEqual("line one\nline two\n", copy.read_text())
        self.assertEqual(0o640, copy.stat().st_mode & 0o777)
        self.assertEqual({"TOKEN_FILE": (None, 902), "data": (901, 902), "runtime": (901, 902)},
                         {name: owners[name] for name in ("TOKEN_FILE", "data", "runtime")})
        self.assertTrue((self.host.paths.p(self.paths.state) / "data").is_dir())
        self.assertEqual("separate", Path(self.paths.state).name)

    def test_data_of_another_account_is_refused_before_anything_stops(self):
        data = self.host.paths.p(self.paths.state) / "data"
        runtime_config.check_data_owner(self.host, self.paths, 901)
        data.mkdir(parents=True)
        runtime_config.check_data_owner(self.host, self.paths, os.getuid())
        with self.assertRaises(c.DeployError) as caught:
            runtime_config.check_data_owner(self.host, self.paths, os.getuid() + 1)
        self.assertEqual("service_account", caught.exception.code)
        self.assertTrue(caught.exception.detail.startswith(self.paths.state + "/data does not belong to the account"))


class SeparateAccountFlowTests(FeatureWiringFixture):
    def activate(self, **options):
        self.build_archive(secrets=True, templates=True, independent=True, **options)
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        return self.selection()

    def bootstrap(self, **options):
        self.build_archive(secrets=True, templates=True, independent=True, **options)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True,
                     secrets={"configuration": {SECRET: "initial-canary"}})
        self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        return self.selection()

    def selection(self):
        _, self.entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, self.entry)
        self.unit = inventory.units[inventory.identity("relay")]
        role = inventory.roles["relay"]
        return SimpleNamespace(
            inventory=inventory, role=role, started=self.host.dispatched[self.unit],
            paths=services.ServicePaths.for_unit(inventory.identity("relay"), inventory.resolution.id, role),
            account=role_accounts.account_name(self.entry["name"], inventory.identity("relay"), role),
            text=self.host.paths.p("/etc/systemd/system/" + self.unit).read_text())

    def commands(self, *prefix):
        return [number for number, command in enumerate(self.host.commands) if command[:len(prefix)] == list(prefix)]

    def rollback(self, version):
        operation = {"operation_id": "00000000-0000-4000-8000-00000000abcd", "target": version, "expected_current": self.version}
        plan = self.request("release-plan", **operation)
        self.request("rollback", **operation, plan_token=plan["plan_token"])
        return self.selection()

    def test_a_program_moves_to_its_own_account_and_back_without_losing_a_file(self):
        first = self.bootstrap()
        version = self.version
        self.assertEqual("abc-production", first.started.account)
        self.assertEqual(self.entry["allocations"]["paths"]["data"], first.started.directory)
        kept = self.host.paths.p(first.paths.state) / "data/kept"
        kept.write_text("written under the account of the instance")
        self.host.commands.clear()

        own = self.activate(separate=True, version="20261114T010000Z-abcdef13")
        self.assertEqual(own.account, own.started.account)
        self.assertNotEqual("abc-production", own.account)
        self.assertEqual(own.paths.state + "/data", own.started.directory)
        self.assertEqual(first.paths.state + "/separate", own.paths.state)
        self.assertIn(f"User={own.account}\nGroup={own.account}\n", own.text)
        # Whatever refuses the account does so while the previous release still runs.
        created, stopped = self.commands("useradd"), self.commands("systemctl", "stop")
        self.assertEqual((1, True), (len(created), created[0] < stopped[0]))
        # The program reads its secret from a copy, and nothing public contains the value.
        secret = self.host.paths.p(own.started.environment["TOKEN_FILE"])
        self.assertEqual(own.paths.base + "/current/secrets/TOKEN_FILE", own.started.environment["TOKEN_FILE"])
        self.assertEqual("initial-canary\n", secret.read_text())
        self.assertEqual("token: \"initial-canary\"\n", self.host.paths.p(own.paths.config("private", "rendered-template", "relay.yaml")).read_text())
        self.assertNotIn("initial-canary", json.dumps([own.text, own.started.environment, self.host.commands, self.request("status")]))
        self.assertFalse((self.host.paths.p(own.paths.state) / "data/kept").exists())

        back = self.rollback(version)
        self.assertEqual(("abc-production", first.paths.state), (back.started.account, back.paths.state))
        self.assertEqual("written under the account of the instance", kept.read_text())
        self.assertFalse(back.started.environment["TOKEN_FILE"].startswith("/run/"))
        self.assertEqual(1, len(self.commands("useradd")))

    def test_a_rollback_is_possible_whatever_state_the_release_after_it_declares(self):
        first, before = self.bootstrap(), self.version
        kept = self.host.paths.p(first.paths.state) / "data/kept"
        kept.write_text("written under the account of the instance")
        own = self.activate(separate=True, state=LASTING, version="20261114T010000Z-abcdef13")
        moved = self.version
        written = self.host.paths.p(own.paths.state) / "data/kept"
        written.write_text("written under its own account")
        self.build_archive(secrets=True, templates=True, independent=True, version="20261114T020000Z-abcdef14")
        with self.assertRaises(c.DeployError) as caught:
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertEqual("service_account", caught.exception.code)

        self.version = moved
        self.assertEqual("abc-production", self.rollback(before).started.account)
        self.assertEqual(("written under the account of the instance", "written under its own account"), (kept.read_text(), written.read_text()))

    def test_every_later_start_of_the_unit_uses_the_record_that_its_account_can_open(self):
        own = self.bootstrap(separate=True)
        generation = json.loads(next(path for path in self.host.paths.p("/var/lib/foundry/admission").glob("*/generations/*.json")
                                     if json.loads(path.read_text())["unit"]["role"] == "relay").read_text())
        self.assertEqual(services.start_record(self.entry, own.inventory.identity("relay"), own.role, own.inventory.resolution.id), generation["launch_file"])
        self.assertEqual(0o644, self.host.paths.p(generation["launch_file"]).stat().st_mode & 0o777)
        launch = self.host.paths.opt(self.entry["name"]) / "runtime" / own.inventory.resolution.id / "launch.json"
        self.assertEqual(0o640, launch.stat().st_mode & 0o777)
        self.host.dispatched.clear()
        self.request("restart", operation_id="00000000-0000-4000-8000-00000000abce", role="relay")
        self.assertEqual(own.account, self.host.dispatched[self.unit].account)

    def test_a_program_never_starts_under_another_account_or_a_changed_record(self):
        own = self.bootstrap(separate=True)
        unit = own.inventory.identity("relay")
        spec = own.inventory.specs[unit]
        launch = c.read_json(self.host.paths.p(services.start_record(self.entry, unit, own.role, own.inventory.resolution.id)))
        path = self.host.paths.p(own.paths.base) / "current/dispatch.json"
        prepared = json.loads(path.read_text())
        self.host.owned_write(self.host.paths.p("/proc/self/cgroup"), "0::/system.slice/" + self.unit)
        self.host.dispatch(own.text, prepared["invocation"], launch, spec)
        for code, text, changes in (
                ("feature_runtime_account", own.text.replace("User=" + own.account, "User=abc-production"), {}),
                ("feature_runtime_preparation", own.text, {"invocation": {**prepared["invocation"], "bundle_sha256": "b" * 64}}),
                ("service_executable", own.text, {"executable_sha256": "b" * 64}),
                ("feature_runtime_identity", own.text, {"unit": "foundry-other.service"})):
            with self.subTest(code), redirect_stderr(io.StringIO()) as message:
                path.write_text(json.dumps({**prepared, **changes}))
                with self.assertRaises(c.DeployError):
                    self.host.dispatch(text, prepared["invocation"], launch, spec)
                self.assertEqual(f"feature_runtime_refused: dispatch: {code}\n", message.getvalue())

    def test_a_foreign_account_and_files_that_must_not_be_lost_refuse_while_everything_runs(self):
        first = self.bootstrap(state=LASTING)
        self.build_archive(secrets=True, templates=True, independent=True, separate=True, state=LASTING, version="20261114T010000Z-abcdef13")
        with self.assertRaises(c.DeployError) as caught:
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertEqual("service_account", caught.exception.code)
        self.activate(version="20261114T020000Z-abcdef14")

        account = role_accounts.account_name(self.entry["name"], first.inventory.identity("relay"), replace(first.role, separate_account=True))
        self.host.accounts[account] = [account, "x", "4242", "4242", "somebody else", "/nonexistent", "/usr/sbin/nologin"]
        running = dict(self.host.running)
        self.build_archive(secrets=True, templates=True, independent=True, separate=True, version="20261114T030000Z-abcdef15")
        with self.assertRaises(c.DeployError) as caught:
            self.request("activate", archive=str(self.archive), archive_sha256=c.digest(self.archive))
        self.assertEqual("service_account", caught.exception.code)
        self.assertIn("it is not the account of role relay", caught.exception.detail)
        self.assertEqual(running, self.host.running)
        self.assertEqual([], self.commands("useradd", "--system", "--user-group", "--home-dir", "/nonexistent"))


if __name__ == "__main__":
    unittest.main()
