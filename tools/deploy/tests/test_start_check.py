"""A role that cannot start is refused while the running release keeps serving."""
from dataclasses import replace
import json
from pathlib import Path
import shlex
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "lib"))
import contracts as c
from host import CommandTimeout, Host, Paths
import release
import start_check
from release_output import documents
from test_host_capabilities import INSTANCE
from test_shared_directories import shared_inventory
import test_feature_wiring as wiring

READY = (0, '{"can_start":true}\n', 0)
OLDER = (1, "", 1)  # The command line of a release that does not know the flag.
LINE = '{"can_start":false,"error":"queue:work requires an enabled worker selecting --connection"}\n'
REASON = "worker: queue:work requires an enabled worker selecting --connection"


class ProgramHost(Host):
    """Answer artisan --check-start COMMAND for each command: exit status, output and the exit status of its help."""

    def __init__(self, root):
        super().__init__(Paths(root))
        self.answers, self.questions, self.views = {}, [], []

    def run(self, args, **options):
        start = args.index("runuser")
        self.views.append(args[:start])
        args = args[start:]
        assert args[:2] == ["runuser", "-u"] and Path(args[4]).name == "artisan" and args[5] == start_check.FLAG
        self.questions.append((args[6:], options))
        status, output, helped = self.answers.get(args[6], READY)
        if "--help" in args:
            return subprocess.CompletedProcess(args, helped, "Usage of " + args[6], "")
        if status is None:
            raise CommandTimeout("command_timeout", "too slow")
        return subprocess.CompletedProcess(args, status, output, "stderr-canary")


class StartCheckTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.host = ProgramHost(Path(directory.name).resolve())
        self.entry = {"name": "abc-production", "profile": {"instance_id": INSTANCE}, "allocations": {"uid": 1234, "gid": 1235}}
        self.release = self.host.paths.opt("abc-production") / "releases/20261113T000000Z-abcdef12"
        self.settings = self.host.paths.instance_config("abc-production") / "app.env"
        self.host.owned_write(self.release / "config/deploy.toml", '[app.worker]\nconnection = "background"\n')
        self.host.owned_write(self.settings, "")
        self.host.paths.data("abc-production").mkdir(parents=True)

    def check(self, *roles, **options):
        return start_check.standard(self.host, self.entry, self.release,
                                    [c.UnitIdentity(INSTANCE, role, 1) for role in roles], **options)

    def refusal(self, *roles, **options):
        with self.assertRaises(c.DeployError) as refused:
            self.check(*roles, **options)
        self.assertEqual("role_start_refused", refused.exception.code)
        self.assertNotIn("canary", refused.exception.detail)
        return refused.exception.detail

    def reason(self, answer):
        self.host.answers = {"serve": (1, answer if isinstance(answer, str) else json.dumps(answer), 0)}
        return self.refusal("http").split("cannot start. http: ")[1].split(". Nothing was stopped or switched.")[0]

    def test_every_role_answers_with_the_arguments_of_its_unit(self):
        self.assertEqual(dict.fromkeys(("http", "worker", "scheduler"), "can_start"), self.check("http", "worker", "scheduler"))
        files = ["--config", str(self.release / "config/deploy.toml"), "--env-file", str(self.settings)]
        self.assertEqual([["serve", *files], ["queue:work", "--connection", "background", *files], ["schedule:work", *files]],
                         [arguments for arguments, _ in self.host.questions])
        for _, options in self.host.questions:
            self.assertEqual({"env": {"WEB__PUBLIC_DIR": str(self.release / "public")}, "timeout": 90, "check": False,
                              "errors": "replace", "cwd": self.host.paths.data("abc-production")}, options)

    def test_a_refusal_names_each_role_its_reason_and_the_command_that_repeats_it(self):
        self.host.answers = {"queue:work": (1, "log line\n" + LINE, 0), "schedule:work": (1, '{"can_start":false,"error":"no schedule"}', 0)}
        self.assertEqual(
            f"Release {self.release.name} cannot start. {REASON}; scheduler: no schedule. Nothing was stopped or switched. "
            f"To repeat the check on the server, run as root: cd {self.host.paths.data('abc-production')} && runuser -u abc-production -- "
            f"env WEB__PUBLIC_DIR={self.release}/public {self.release}/artisan --check-start queue:work --connection background "
            f"--config {self.release}/config/deploy.toml --env-file {self.settings}",
            self.refusal("http", "worker", "scheduler"))

    def test_a_candidate_configuration_selects_the_worker_and_is_not_offered_for_repetition(self):
        candidate = self.settings.with_name("app.env.next")
        self.host.owned_write(candidate, "APP__WORKER__CONNECTION=mail\n")
        self.host.answers = {"queue:work": (1, LINE, 0)}
        self.assertTrue(self.refusal("worker", env_file=candidate).endswith("Nothing was stopped or switched."))
        arguments, _ = self.host.questions[0]
        self.assertEqual(["queue:work", "--connection", "mail"], arguments[:3])
        self.assertEqual(str(candidate), arguments[-1])

    def test_the_answers_of_the_framework(self):
        answers = documents()
        self.host.answers = {"serve": (0, json.dumps(answers["can-start"]), 0)}
        self.assertEqual({"http": "can_start"}, self.check("http"))
        self.assertEqual("register provider vision failed (*errors.errorString)", self.reason(answers["cannot-start"]))
        self.assertRegex(self.reason(answers["panics"]), r"^panicked: register provider vision panicked \(panic in main\.main\.func\d+ \S+/main\.go:\d+\)$")

    def test_a_release_without_the_flag_only_gives_a_warning(self):
        self.host.answers = {"serve": OLDER, "queue:work": OLDER}
        self.assertEqual({"http": "unsupported", "worker": "unsupported", "scheduler": "can_start"}, self.check("http", "worker", "scheduler"))
        self.host.answers["schedule:work"] = (1, '{"can_start":false,"error":"no schedule"}', 0)
        self.assertIn("cannot start. scheduler: no schedule.", self.refusal("http", "worker", "scheduler"))

    def test_a_result_shows_every_answer_and_one_warning_for_each_kind_without_one(self):
        self.assertEqual({}, start_check.report({}))
        self.assertEqual({"warnings": ["backup_missing"]}, start_check.report({}, ["backup_missing"]))
        self.assertEqual({"start_check": {"http": "can_start"}}, start_check.report({"http": "can_start"}))
        answers = {"http": "skipped", "scheduler": "can_start", "worker": "unsupported", "worker@2": "unsupported"}
        self.assertEqual({"start_check": answers, "warnings": ["start_check_unsupported", "start_check_skipped", "backup_missing"]},
                         start_check.report(answers, ["backup_missing"]))

    def test_a_copy_has_its_own_answer(self):
        copies = [c.UnitIdentity(INSTANCE, "worker", ordinal) for ordinal in (1, 2)]
        self.assertEqual({"worker": "can_start", "worker@2": "can_start"}, start_check.standard(self.host, self.entry, self.release, copies))
        self.host.answers = {"queue:work": (1, LINE, 0)}
        with self.assertRaises(c.DeployError) as refused:
            start_check.standard(self.host, self.entry, self.release, copies[1:])
        self.assertIn(" cannot start. worker@2: queue:work requires", refused.exception.detail)

    def test_a_command_that_knows_the_flag_must_answer(self):
        for answer in ((1, "", 0), (0, "ready", 0), (0, '{"can_start":"yes"}', 0), (0, "[]", 0), (0, '{"can_start":true}\nlater line', 0)):
            with self.subTest(answer=answer):
                self.host.answers = {"serve": answer}
                self.assertIn("cannot start. http: the start check ended without an answer.", self.refusal("http"))
        self.host.answers = {"serve": (None, "", 0)}
        self.assertIn("cannot start. http: the start check did not end within 90 seconds.", self.refusal("http"))

    def test_an_answer_of_any_shape_gives_one_bounded_line(self):
        for expected, answer in (
                ("an error of the application", {}),
                ("an error of the application (*url.Error)", {"diagnostic": {"types": ["*safeerror.sealed", "*fault.Error", "*url.Error"]}}),
                ("missing key, port in use", {"diagnostic": {"faults": [{"message": "missing key"}, {"message": "port in use"}]}}),
                ("an error of the application", {"diagnostic": []}),
                ("an error of the application", {"diagnostic": {"faults": "x"}}),
                ("known", {"error": "known", "diagnostic": {"types": 5}}),
                ("invalid settings: unknown setting", {"error": "invalid settings", "diagnostic": {"faults": [{"message": "cannot load"}, {"message": "unknown setting"}]}}),
                ("missing: no key", {"error": "missing: no key", "diagnostic": {"faults": [{"message": "no key"}]}}),
                ("5", {"error": 5}),
                ("one two", {"error": "one\n\u001b two"})):
            with self.subTest(answer=answer):
                self.assertEqual(expected, self.reason({"can_start": False, **answer}))
        self.assertLessEqual(len(self.reason({"can_start": False, "error": "x" * 5000}).encode()), 512)

    def ask(self, *enabled, bundle=None, **grants):
        """Check these roles of a feature instance with a shared directory. Return the answers and the roles that were asked."""
        original, _ = shared_inventory(**grants)
        inventory = SimpleNamespace(roles=original.roles, topology=original.topology, specs=dict(original.specs))
        commands = {"http": ("serve",), "worker": ("queue:work", "--connection", "background")}
        for name, arguments in commands.items():
            spec = inventory.specs[original.identity(name)]
            bindings = replace(spec.bindings, bundles=(bundle,)) if bundle and name == "http" else spec.bindings
            inventory.specs[original.identity(name)] = replace(spec, arguments=arguments, bindings=bindings)
        launch = {"descriptors": {identity.record_key: f"/etc/foundry/{identity.role}.json" for identity in inventory.specs}}
        self.host.questions.clear()
        self.host.views.clear()
        answers = start_check.feature(self.host, self.entry, self.release, inventory, launch,
                                      {original.identity(name) for name in enabled})
        for arguments, options in self.host.questions:
            role = Path(options["env"]["FOUNDRY_DEPLOY_RUNTIME_FILE"]).stem
            self.assertEqual(list(commands[role]), arguments)
        return answers, [Path(options["env"]["FOUNDRY_DEPLOY_RUNTIME_FILE"]).stem for _, options in self.host.questions]

    def test_a_feature_instance_asks_its_enabled_builtin_roles_with_their_own_descriptor(self):
        self.assertEqual(({"http": "can_start", "worker": "can_start"}, ["http", "worker"]), self.ask("http", "relay", "worker"))
        self.assertEqual(({"worker": "can_start"}, ["worker"]), self.ask("relay", "worker"))
        self.assertEqual(({}, []), self.ask("relay"))

    def test_a_role_that_alone_writes_a_shared_directory_sees_an_empty_one(self):
        directory = str(self.host.paths.p(c.shared_directory_path(INSTANCE, "render-cache")))
        self.ask("http", "worker")
        view, without = self.host.views
        self.assertEqual([], without)
        self.assertEqual(["unshare", "--mount", "--propagation", "private", "sh", "-euc"], view[:6])
        self.assertEqual(["foundry-start-check", str(Path(directory).parent), directory,
                          "size=1048576,nr_inodes=256,uid=1234,gid=1235,mode=0700,nosuid,nodev,noexec", "--"], view[7:])
        self.assertFalse(Path(directory).exists())
        self.host.answers = {"serve": (1, '{"can_start":false,"error":"no cache"}', 0)}
        with self.assertRaises(c.DeployError) as refused:
            self.ask("http")
        repeat = shlex.split(refused.exception.detail.split("run as root: ")[1])
        self.assertEqual(["cd", str(self.host.paths.data("abc-production")), "&&", *view, "runuser", "-u", "abc-production"],
                         repeat[:3 + len(view) + 3])

    def test_a_role_that_needs_more_than_its_own_directories_is_not_asked(self):
        one = ({"http": "skipped", "worker": "can_start"}, ["worker"])
        self.assertEqual(one, self.ask("http", "worker", writers=("worker",), readers=("http", "relay")))
        self.assertEqual(({"http": "skipped", "worker": "skipped"}, []), self.ask("http", "worker", writers=("http", "worker")))
        bundle = c.ResolvedBundleBinding("media", "/run/foundry/media", "b" * 64)
        self.assertEqual(one, self.ask("http", "worker", bundle=bundle))


class FeatureStartCheckTests(wiring.FeatureWiringFixture):
    def setUp(self):
        super().setUp()
        self.answers, run = {}, self.host.run

        def command(args, **options):
            if start_check.FLAG not in args or args[6] not in self.answers:
                return run(args, **options)
            status, output, helped = self.answers[args[6]]
            return subprocess.CompletedProcess(args, helped if "--help" in args else status, output, "stderr-canary")
        self.enterContext(patch.object(self.host, "run", side_effect=command))

    def live(self, version="20261114T000000Z-abcdef12"):
        self.build(version)
        plan = self.request("bootstrap-plan", topology=self.topology.projection())
        self.request("bootstrap-apply", topology=self.topology.projection(), plan_token=plan["plan_token"], confirm=True)
        return self.request("activate", **self.archived())

    def build(self, version):
        self.build_archive(independent=True, worker=True, version=version)

    def state(self):
        _, entry = self.host.require_identity(self.project, self.profile)
        return self.host.load_state(entry)

    def archived(self):
        return {"archive": str(self.archive), "archive_sha256": c.digest(self.archive)}

    def refused(self, action, **arguments):
        running, commands = dict(self.host.running), len(self.host.commands)
        with self.assertRaises(c.DeployError) as refusal:
            self.request(action, **arguments)
        self.assertEqual("role_start_refused", refusal.exception.code)
        self.assertIn(REASON + ". Nothing was stopped or switched.", refusal.exception.detail)
        self.assertNotIn("canary", refusal.exception.detail)
        self.assertEqual(running, self.host.running)
        mutations = {"start", "stop", "restart", "enable", "disable", "daemon-reload"}
        self.assertFalse([args for args in self.host.commands[commands:] if args[0] == "systemctl" and args[1] in mutations])
        return refusal.exception.detail

    def test_the_review_refuses_a_release_whose_worker_cannot_start(self):
        self.assertNotIn("start_check_unsupported", self.live()["warnings"])
        before = self.state()
        self.build("20261115T000000Z-abcdef12")
        self.answers["queue:work"] = (1, LINE, 0)
        detail = self.refused("release-plan", operation_id=str(uuid.uuid4()), **self.archived())
        repeat = detail.split("run as root: ")[1]
        self.assertIn("--check-start queue:work --connection target-queue", repeat)
        descriptor = repeat.split("FOUNDRY_DEPLOY_RUNTIME_FILE=")[1].split()[0]
        self.assertTrue(self.host.paths.p(descriptor).is_file(), "the operator cannot repeat the check: " + descriptor)
        self.assertEqual(before, self.state())
        del self.answers["queue:work"]
        self.build("20261116T000000Z-abcdef12")
        self.assertEqual("healthy", self.request("activate", **self.archived())["status"])

    def test_a_setting_that_a_role_cannot_start_with_is_not_stored(self):
        self.live()
        self.enterContext(patch.object(release.backup, "archive_keys"))
        before, change = self.state(), {"secrets": {"configuration": {"APP__TEST__TOKEN": "next"}}, "confirm": True}
        self.answers["queue:work"] = (1, LINE, 0)
        self.refused("config-set", **change)
        self.assertEqual(before, self.state())
        self.answers["queue:work"] = OLDER
        result = self.request("config-set", **change)
        self.assertEqual({"http": "can_start", "worker": "unsupported"}, result["start_check"])
        self.assertEqual(["start_check_unsupported"], result["warnings"])
        self.assertEqual(before["configuration_revision"] + 1, self.state()["configuration_revision"])

    def test_a_disabled_role_is_not_asked(self):
        self.live()
        self.host.enabled = {unit for unit in self.host.enabled if "worker" not in unit}
        self.answers["queue:work"] = (1, LINE, 0)
        self.build("20261115T000000Z-abcdef12")
        review = self.request("release-plan", operation_id=str(uuid.uuid4()), **self.archived())
        self.assertNotIn("worker", " ".join(review["enabled_roles"]))
        self.assertEqual({"http": "can_start"}, review["start_check"])
        self.assertNotIn("warnings", review)

    def test_the_review_of_a_rollback_asks_the_target(self):
        first = self.live()["version"]
        self.build("20261115T000000Z-abcdef12")
        second = self.request("activate", **self.archived())["version"]
        arguments = {"target": first, "expected_current": second, "operation_id": str(uuid.uuid4())}
        self.answers["queue:work"] = (1, LINE, 0)
        self.assertIn(f"Release {first} cannot start.", self.refused("release-plan", **arguments))
        self.answers["queue:work"] = OLDER
        review = self.request("release-plan", **arguments)
        self.assertEqual({"http": "can_start", "worker": "unsupported"}, review["start_check"])
        self.assertEqual(["start_check_unsupported"], review["warnings"])
        self.assertEqual(first, self.request("rollback", **arguments, plan_token=review["plan_token"])["version"])


if __name__ == "__main__":
    unittest.main()
