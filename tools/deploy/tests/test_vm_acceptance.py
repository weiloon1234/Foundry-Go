"""Local VM harness contracts; these tests never boot or provision a guest."""
import contextlib
import copy
import io
import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tempfile
import tarfile
import unittest
from unittest.mock import Mock, patch

import vm_acceptance as vm
from contracts import validate_profile
from topology import instance_units


class InteractiveTests(unittest.TestCase):
    def test_review_and_prompt_are_both_required(self):
        feature = json.dumps({"ok": True, "plan_token": "reviewed"})
        standard = json.dumps({key: "fixture" for key in ("version", "commit", "tree_state", "architecture", "instance")})
        for review, mode in ((feature, True), (standard, False)):
            with self.subTest(feature=mode):
                self.assertFalse(vm.reviewed_prompt(review, mode))
                self.assertFalse(vm.reviewed_prompt("Activate (type yes): ", mode))
                self.assertFalse(vm.reviewed_prompt(review + "\nActivate (type ye", mode))
                self.assertTrue(vm.reviewed_prompt("diagnostic\r\n" + review + "\r\nActivate (type yes): ", mode))
        self.assertFalse(vm.reviewed_prompt('{"ok": false, "plan_token": "no"}\nActivate (type yes): ', True))
        self.assertFalse(vm.reviewed_prompt(standard + "\nActivate (type yes): ", True))

    def test_fake_child_receives_yes_only_after_reviewed_prompt(self):
        child = '''import json, os, sys, time
assert sys.stdin.isatty() and sys.stdout.isatty() and sys.stderr.isatty()
assert "CONFIRM" not in os.environ
print(json.dumps({"ok": True, "plan_token": "reviewed"}), flush=True)
sys.stderr.write("Activate (type ye")
sys.stderr.flush()
time.sleep(0.03)
sys.stderr.write("s): ")
sys.stderr.flush()
assert input() == "yes"
print("activated", flush=True)
'''
        output, calls = io.StringIO(), []
        def confirm(alive):
            self.assertTrue(alive())
            self.assertTrue(vm.reviewed_prompt(output.getvalue(), True))
            calls.append(True)
        result = vm.interactive_command([sys.executable, "-c", child],
            env={k: v for k, v in os.environ.items() if k != "CONFIRM"}, stream=output,
            feature=True, before_confirm=confirm, timeout=5)
        self.assertEqual(result, 0)
        self.assertEqual(calls, [True])
        self.assertIn("activated", output.getvalue())

    def test_pty_failure_and_deadline_publish_only_redacted_output(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root)
            run.values.append("secret-canary")
            for name, child, message in (
                ("missing-review", 'print("secret-canary"); print("Activate (type yes): ")', "without a complete review"),
                ("deadline", 'import time; print("secret-canary", flush=True); time.sleep(30)', "deadline"),
            ):
                with self.subTest(name=name), self.assertRaisesRegex(vm.Failure, message):
                    run.command(name, [sys.executable, "-c", child], timeout=0.5,
                                delayed=lambda _: self.fail("Unreviewed prompt was accepted"), publish=True)
                published = (root / ("setup-" + name + ".log")).read_text()
                self.assertNotIn("secret-canary", published)
                self.assertIn("[private value withheld]", published)

    def test_socket_wait_requires_natural_exit_and_margin_without_ssh(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "control"
            # The waiter observes only the socket pathname; no listener is needed.
            path.touch()
            now = [0.0]
            def advance(seconds):
                now[0] += seconds
                if now[0] >= 120 and path.exists():
                    path.unlink()
            with patch.object(vm.time, "monotonic", side_effect=lambda: now[0]), \
                    patch.object(vm.time, "sleep", side_effect=advance), \
                    patch.object(vm.subprocess, "Popen") as child:
                vm.wait_control_socket(path, alive=lambda: True)
            self.assertGreaterEqual(now[0], 150)
            self.assertLess(now[0], 151)
            child.assert_not_called()

    def test_shorter_idle_session_reaches_only_commands_that_ask_for_it(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            client = root / "ssh"
            client.write_text('#!/bin/sh\nprintf "%s\\n" "$@"\n')
            client.chmod(0o700)
            with patch.dict(os.environ, {"PATH": str(root) + os.pathsep + os.environ["PATH"]}):
                wrapper = root / "wrapper"
                wrapper.write_text(vm.ssh_wrapper(root / "config file"))
                wrapper.chmod(0o700)
            environment = {key: value for key, value in os.environ.items() if key != vm.CONTROL_PERSIST_VARIABLE}
            shipped = ["-o", "ControlPersist=120", "host", "two words"]
            configured = ["-F", str(root / "config file")]
            # OpenSSH keeps the first value that it reads for an option.
            for value, expected in ((None, []), ("15", ["-o", "ControlPersist=15"])):
                with self.subTest(value=value):
                    extra = {} if value is None else {vm.CONTROL_PERSIST_VARIABLE: value}
                    output = subprocess.run([wrapper, *shipped], env={**environment, **extra}, check=True,
                                            text=True, capture_output=True).stdout
                    self.assertEqual(output.splitlines(), [*configured, *expected, *shipped])

    def test_socket_reappearance_restarts_margin_and_persistent_socket_times_out(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "control"
            for persistent in (False, True):
                now = [0.0]
                path.touch()
                def advance(seconds):
                    now[0] += seconds
                    exists = persistent or now[0] < 1 or 2 <= now[0] < 4
                    if exists:
                        path.touch()
                    else:
                        path.unlink(missing_ok=True)
                with self.subTest(persistent=persistent), \
                        patch.object(vm.time, "monotonic", side_effect=lambda: now[0]), \
                        patch.object(vm.time, "sleep", side_effect=advance):
                    if persistent:
                        with self.assertRaisesRegex(vm.Failure, "did not disappear"):
                            vm.wait_control_socket(path, alive=lambda: True, timeout=8, minimum=0, margin=3)
                    else:
                        vm.wait_control_socket(path, alive=lambda: True, timeout=8, minimum=0, margin=3)
                        self.assertGreaterEqual(now[0], 7)
            with self.assertRaisesRegex(vm.Failure, "exited during"):
                vm.wait_control_socket(path, alive=lambda: False)


class FailureStateTests(unittest.TestCase):
    def test_designed_refusal_requires_exit_one_one_matching_line_and_no_traceback(self):
        local = "Feature release declarations differ from the registered profile/topology."
        for expected, exact, line in ((local, True, "Deployment stopped: " + local),
                ("rehearsal_read_only", False, "Deployment stopped: rehearsal_read_only: Recreate the server.")):
            output = "Build and activate fixture on B\n" + line + "\n"
            vm.check_cli_refusal(1, output, expected, exact=exact)
            for code, invalid in ((0, output), (2, output), (1, ""), (1, output + line),
                                  (1, "Traceback (most recent call last)\n" + output),
                                  (1, output.replace("Deployment stopped:", "Other error:"))):
                with self.subTest(expected=expected, code=code), self.assertRaises(vm.Failure):
                    vm.check_cli_refusal(code, invalid, expected, exact=exact)
        with self.assertRaises(vm.Failure):
            vm.check_cli_refusal(1, "Deployment stopped: " + local + " extra", local, exact=True)

    def status(self, mode):
        feature = mode == "feature"
        return {"state": {"status": "unknown" if feature else "rolled_back",
            "current": {"version": "bad" if feature else "good"},
            "last_attempt": {"action": "deploy", "phase": "health", "release": "bad",
                **({"operation_id": "operation"} if feature else {}),
                "outcome": "needs_reconciliation" if feature else "failed",
                "error": "operation_cleanup_pending" if feature else "readiness_failed"}}}

    def test_closed_feature_failure_and_standard_auto_restoration(self):
        for mode, expected in (("feature", "bad"), ("standard", "good")):
            self.assertEqual(vm.failed_deploy_state(json.dumps(self.status(mode)), mode,
                                                   "bad", "good", "operation"), expected)

    def test_migration_failure(self):
        for mode, expected in (("feature", "bad"), ("standard", "good")):
            data = self.status(mode)
            arguments = (mode, "bad", "good", "operation", "migration")
            if mode == "standard":
                data["state"]["status"] = "failed"
                data["state"]["last_attempt"].update(outcome="needs_reconciliation", error="migration_failed")
            with self.subTest(mode=mode):
                with self.assertRaisesRegex(vm.Failure, "migration failure"):
                    vm.failed_deploy_state(json.dumps(data), *arguments)
                data["state"]["last_attempt"]["phase"] = "migration"
                self.assertEqual(vm.failed_deploy_state(json.dumps(data), *arguments), expected)

    def test_a_fault_changes_one_setting_of_the_fixture(self):
        original = (vm.FIXTURE / "config/deploy.toml").read_text()
        changed = vm.with_readiness(original, "refuse")
        self.assertEqual([line for line in changed.splitlines() if line not in original.splitlines()], ['readiness = "refuse"'])
        with self.assertRaisesRegex(vm.Failure, "no longer matches"):
            vm.with_readiness(changed, "fail")

    def test_added_migrations_follow_the_one_of_the_fixture(self):
        original = (vm.FIXTURE / "internal/app/builder.go").read_text()
        source = vm.with_migrations(original, "SELECT 1", "SELECT 2")
        self.assertEqual(subprocess.run(["gofmt"], input=source, text=True, capture_output=True, check=True, timeout=60).stdout, source)
        added = [line.strip() for line in source.splitlines() if line not in original.splitlines()]
        self.assertEqual([line for line in added if line.startswith(("Key:", "SQL:"))], [
            'Key: migrate.Key{Origin: "deploy-acceptance", ID: "000002_added"}, Version: "v1",', "SQL: []string{`SELECT 1`},",
            'Key: migrate.Key{Origin: "deploy-acceptance", ID: "000003_added"}, Version: "v1",', "SQL: []string{`SELECT 2`},"])
        with self.assertRaisesRegex(vm.Failure, "no longer matches"):
            vm.with_migrations(original.replace("value text", "other text"), "SELECT 1")

    def test_rejects_wrong_release_phase_outcome_error_and_operation(self):
        for mode in ("feature", "standard"):
            for owner, key, value in (("state", "status", "healthy"), ("current", "version", "other"),
                    ("last_attempt", "phase", "seed"), ("last_attempt", "action", "restart"),
                    ("last_attempt", "release", "other"), ("last_attempt", "outcome", "succeeded"),
                    ("last_attempt", "error", "code_recovery_failed")):
                data = self.status(mode)
                state = data["state"]
                (state if owner == "state" else state[owner])[key] = value
                with self.subTest(mode=mode, key=key), self.assertRaises(vm.Failure):
                    vm.failed_deploy_state(json.dumps(data), mode, "bad", "good", "operation")
        with self.assertRaises(vm.Failure):
            vm.failed_deploy_state(json.dumps(self.status("feature")), "feature", "bad", "good", "other")
        for output in ("not JSON", "{}", '{"state": null}', '{"state": {"current": null}}'):
            with self.subTest(output=output), self.assertRaises(vm.Failure):
                vm.failed_deploy_state(output, "feature", "bad", "good", "operation")


class VMAcceptanceTests(unittest.TestCase):
    def test_pin_is_serial_specific_and_unsupported_release_refuses(self):
        for release in ("24.04", "26.04"):
            pin = vm.image_pin(release)
            self.assertIn("/release-" + pin["serial"] + "/", pin["url"])
            self.assertIn("ubuntu-" + release + "-server-cloudimg-amd64.img", pin["url"])
            self.assertEqual(len(pin["sha256"]), 64)
        with self.assertRaises(vm.Failure):
            vm.image_pin("25.10")

    def test_seed_has_sudo_admin_marker_and_no_disabled_services(self):
        seed = vm.cloud_config("ssh-ed25519 public-fixture-key")
        self.assertFalse(seed["ssh_pwauth"])
        self.assertTrue(seed["disable_root"])
        self.assertEqual(seed["users"][0]["sudo"], "ALL=(ALL) NOPASSWD:ALL")
        self.assertEqual(seed["users"][0]["name"], "acceptance-operator")
        files = {row["path"]: row for row in seed["write_files"]}
        sudoers = files["/etc/sudoers.d/acceptance-operator-env"]
        self.assertIn("Defaults:acceptance-operator env_keep", sudoers["content"])
        self.assertFalse(any(path.startswith("/etc/sudoers.d/foundry") for path in files))
        marker = files[vm.VM_MARKER]
        self.assertEqual((marker["owner"], marker["permissions"]), ("root:root", "0600"))
        self.assertEqual(vm.containers.HELD_TIMERS, {path: files[path]["content"] for path in vm.containers.HELD_TIMERS})
        self.assertNotIn("packages", seed)
        commands = json.dumps(seed["runcmd"])
        for forbidden in ("disable", "mask", "remove", "purge", "policy-rc.d"):
            self.assertNotIn(forbidden, commands)
        self.assertIn("fwupd packagekit", commands)
        self.assertIn("dpkg-query", commands)
        self.assertIn(vm.apt_update_retry_script("apt-get update -qq"), seed["runcmd"][0][2])
        self.assertIn("apt-get install", commands)

    def test_both_fixture_profiles_expand_all_placed_units(self):
        for mode, count in (("feature", 3), ("standard", 3)):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as directory:
                snapshot = Path(directory).resolve()
                shutil.copytree(vm.FIXTURE / "deploy", snapshot / "deploy")
                project, profile, topology = vm.fixture_declarations(snapshot, mode, 23456)
                validate_profile(profile, project)
                self.assertIsNone(profile["host"]["host_id"])
                self.assertEqual(profile["host"]["port"], 23456)
                self.assertEqual(profile["architecture"], "amd64")
                units = instance_units({"name": "deployacceptance-acceptance", "profile": profile, "topology": topology})
                self.assertEqual(len(units), count)
                if mode == "feature":
                    self.assertEqual(topology["schema"], 2)
                    self.assertTrue(any("relay@2.service" in unit for unit in units.values()))
                    self.assertNotIn("uploads", profile)
                else:
                    self.assertEqual(topology["schema"], 1)
                    self.assertTrue(any("worker" in unit for unit in units.values()))

    def test_trust_uses_shared_ca_path_and_non_foundry_trust_filename(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name in ("ca.crt", "ca.key"):
                (root / name).write_text("private-fixture")
            run = vm.Run(root, root)
            with patch.object(run, "remote") as remote:
                run.trust(root)
            commands = {call.args[0]: call.args[1] for call in remote.call_args_list}
            self.assertEqual(commands["ca-directory"], "sudo -n install -d -m 0700 " + vm.ACCEPTANCE_CA)
            self.assertIn(vm.ACCEPTANCE_CA + "/ca.crt", commands["trust-ca"])
            self.assertIn("/usr/local/share/ca-certificates/acceptance-ca.crt", commands["trust-ca"])
            self.assertNotIn("/usr/local/share/ca-certificates/foundry", commands["trust-ca"])

    def test_private_material_is_removed_from_public_diagnostics(self):
        original = ("boot ready\nssh-ed25519 public-key\n"
                    "-----BEGIN OPENSSH PRIVATE KEY-----\nprivate\n-----END OPENSSH PRIVATE KEY-----\n"
                    "token=secret-canary\nAGE-SECRET-KEY-ABC\nfailed service\n")
        result = vm.redact(original, ["secret-canary"])
        for private in ("public-key", "\nprivate\n", "secret-canary", "AGE-SECRET-KEY-ABC"):
            self.assertNotIn(private, result)
        self.assertIn("boot ready", result)
        self.assertIn("failed service", result)

    def test_command_separates_json_and_diagnostics_and_keeps_failure_code(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            logs = root / "logs"
            logs.mkdir()
            run = vm.Run(root, logs)
            run.values.append("secret-canary")
            code, output = run.command("json", [sys.executable, "-c",
                'import sys; print(\'{"ok": true}\'); print("warning", file=sys.stderr)'], publish=True)
            self.assertEqual(code, 0)
            self.assertEqual(json.loads(output), {"ok": True})
            with self.assertRaisesRegex(vm.Failure, "exit=7"):
                run.command("failure", [sys.executable, "-c", 'print("secret-canary"); raise SystemExit(7)'], publish=True)
            self.assertNotIn("secret-canary", (logs / "setup-failure.log").read_text())
            with self.assertRaises(vm.Failure):
                run.command("private", [sys.executable, "-c", 'print("private-key"); raise SystemExit(1)'])
            self.assertFalse((logs / "setup-private.log").exists())

    def test_build_publishes_only_cli_owned_redacted_refusal(self):
        child = '''import sys
import vm_acceptance as vm
cli = vm.load_cli()
mode = sys.argv[1]
def main():
    print("raw-go-output", flush=True)
    print("raw-npm-output", file=sys.stderr, flush=True)
    print("Deployment stopped: forged-docker-output", file=sys.stderr, flush=True)
    if mode == "local":
        raise cli.LocalError("build refused secret-canary multiline\\nsecret\\nraw-error-tail")
    if mode == "deploy":
        raise cli.DeployError("build_source", "build refused secret-canary")
    if mode == "unexpected":
        raise ValueError("raw-unexpected-error")
    return 0
cli.main = main
vm.load_cli = lambda: cli
raise SystemExit(vm.cli_entry(["unused-snapshot", "unused-proxy", "release"]))
'''
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory).resolve()
            logs = root / "logs"
            logs.mkdir()
            run = vm.Run(root, logs)
            run.values.extend(["secret-canary", "multiline\nsecret"])
            for mode in ("local", "deploy", "unexpected", "success"):
                with self.subTest(mode=mode):
                    code, _ = run.command("build-" + mode, [sys.executable, "-c", child, mode],
                                          cli_refusal=True, check=False)
                    self.assertEqual(code, 0 if mode == "success" else 1)
                    published = logs / ("setup-build-" + mode + "-refusal.log")
                    if mode in ("local", "deploy"):
                        self.assertTrue(published.read_text().startswith("Deployment stopped: "))
                        self.assertEqual(len(published.read_text().splitlines()), 1)
                        self.assertIn("[private value withheld]", published.read_text())
                        self.assertEqual((root / "cli-refusal.json").stat().st_mode & 0o777, 0o600)
                    else:
                        self.assertFalse(published.exists())
                        self.assertFalse((root / "cli-refusal.json").exists(), "A stale refusal must not survive another command")
            public = "\n".join(path.read_text() for path in logs.iterdir())
            for withheld in ("raw-go-output", "raw-npm-output", "forged-docker-output", "raw-error-tail",
                             "raw-unexpected-error", "secret-canary", "multiline"):
                self.assertNotIn(withheld, public)
            with self.assertRaises(vm.Failure):
                run.command("build-invalid", [], cli_refusal=True, publish=True)

    @contextlib.contextmanager
    def first_build(self, script):
        """A started first build whose CLI is the given Python program."""
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory).resolve()
            logs, snapshot = root / "logs", root / "candidate/fixture"
            logs.mkdir()
            shutil.copytree(vm.FIXTURE / "deploy", snapshot / "deploy")
            run = vm.Run(root, logs)
            run.values.append("secret-canary")
            started = []
            launch = subprocess.Popen

            def start(argv, **options):
                started.append((argv, options["env"]))
                return launch([sys.executable, "-c", script], **options)

            with patch.object(vm.subprocess, "Popen", start):
                run.start_first_build(snapshot, root / "proxy", "standard")
            try:
                yield run, snapshot, started
            finally:
                run.stop_first_build()

    def test_first_build_uses_a_copy_with_the_same_project_and_ends_before_the_next_build(self):
        with self.first_build("import time; time.sleep(.3)") as (run, snapshot, started):
            candidate, process = run.first_build
            (argv, environment), = started
            self.assertEqual(argv[2:], [vm.__file__, "--cli", str(candidate / "fixture"), str(run.private / "proxy"), "release"])
            self.assertEqual((environment["ACTION"], environment["ENVIRONMENT"]), ("build", "acceptance"))
            self.assertNotEqual(candidate, snapshot.parent)
            self.assertEqual(json.loads((candidate / "fixture/deploy/project.json").read_text())["id"], run.project_id)
            # The same project selects the builder and its caches, and lets cleanup find them.
            self.assertEqual((candidate / "vm-project-id").read_text(), run.project_id)
            self.assertEqual(run.candidates, [candidate])
            self.assertEqual((snapshot / "deploy/project.json").read_text(), (vm.FIXTURE / "deploy/project.json").read_text())
            run.finish_first_build()
            self.assertEqual(process.returncode, 0)
            run.finish_first_build()
            self.assertIsNone(run.first_build)

    def test_failed_first_build_stops_the_run_with_only_its_redacted_refusal(self):
        script = ("import json, os, sys; print('raw-output'); "
                  "json.dump({'refusal': 'Deployment stopped: refused secret-canary\\nraw-tail'}, "
                  "open(os.environ['FOUNDRY_VM_CLI_REFUSAL_FILE'], 'w')); sys.exit(1)")
        with self.first_build(script) as (run, _, _):
            with self.assertRaisesRegex(vm.Failure, "first-build: exit=1"):
                run.finish_first_build()
            self.assertEqual((run.logs / "setup-first-build-refusal.log").read_text(),
                             "Deployment stopped: refused [private value withheld]\n")
            self.assertNotIn("raw-", "".join(path.read_text() for path in run.logs.iterdir()))

    def test_cleanup_ends_a_running_first_build_before_removing_its_builder(self):
        with self.first_build("import time; time.sleep(60)") as (run, _, _):
            _, process = run.first_build

            def builders():
                self.assertIsNotNone(process.returncode)
                return []

            with patch.object(run, "cleanup_builders", side_effect=builders) as removed, \
                    patch.object(run.resources, "cleanup", return_value=[]):
                self.assertEqual(run.cleanup(), [])
            removed.assert_called_once()

    def test_teardown_continues_after_serial_export_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            run = vm.Run(Path(directory), Path(directory))
            with patch.object(run, "diagnostics"), \
                    patch.object(run, "stop_vms", side_effect=OSError("log disk full")), \
                    patch.object(run, "cleanup_builders", return_value=[]) as builders, \
                    patch.object(run.resources, "cleanup", return_value=[]) as storage:
                self.assertEqual(run.cleanup(), ["QEMU/serial"])
                builders.assert_called_once()
                storage.assert_called_once()

    def test_no_kvm_fails_before_downloading_or_booting(self):
        with patch.object(sys, "argv", ["vm_acceptance.py", "--ubuntu", "24.04"]), \
                patch.object(vm.os, "access", return_value=False), \
                patch.object(vm.subprocess, "Popen") as start:
            with self.assertRaisesRegex(vm.Failure, "/dev/kvm"):
                vm.main()
            start.assert_not_called()

    def test_ca_adds_valid_ip_names_without_changing_container_default(self):
        for addresses, expected in (((), "subjectAltName=DNS:s3\n"),
                                    (("127.0.0.1", "10.0.2.2"), "subjectAltName=DNS:s3,IP:127.0.0.1,IP:10.0.2.2\n")):
            with tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                def openssl(args):
                    for option in ("-keyout", "-out"):
                        if option in args:
                            Path(args[args.index(option) + 1]).touch()
                with patch.object(vm.containers, "run", side_effect=openssl):
                    vm.containers.create_ca(root, addresses=addresses)
                self.assertIn(expected, (root / "s3.ext").read_text())


class ArtifactRecoveryTests(unittest.TestCase):
    def source(self, mode):
        path = Path(__file__).parent / "vm_fixtures/43957665491" / (mode + "-source.json")
        return json.loads(path.read_text())

    def full_receipt(self, source):
        # backup.run_backup(..., 'full') uses the same _complete receipt shape.
        # These later receipts are modeled; CI stopped before explicit backup-run.
        receipt = copy.deepcopy(source["status"]["state"]["backup"]["database"])
        receipt.update(kind="full", backup_id="11111111-1111-4111-8111-111111111111")
        receipt.pop("restore_point", None)
        return receipt

    def test_rehearsal_uses_local_deploy_refusal_and_real_server_backup_guard(self):
        import upgrades
        from host import Host, Paths
        envelope = upgrades.protocol_metadata()
        tools = upgrades._active_record(Path(__file__).resolve().parents[1], envelope["client"]["bundle_sha256"], None)
        for mode in ("standard", "feature"):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as directory:
                root = Path(directory).resolve()
                source = self.source(mode)
                entry = copy.deepcopy(source["status"]["instance"])
                profile = entry["profile"]
                project = json.loads((vm.FIXTURE / "deploy/project.json").read_text())
                project["id"] = entry["project_id"]
                manifest = source["status"]["state"]["current"]
                archive = root / "dist/releases" / project["id"] / profile["instance_id"] / manifest["version"] / "app.tar.gz"
                archive.parent.mkdir(parents=True)
                archive.write_bytes(b"selection only")
                archive.with_name("manifest.json").write_text(json.dumps(manifest))
                profile_path = root / "deploy/environments/acceptance.json"
                profile_path.parent.mkdir(parents=True)
                profile_path.write_text(json.dumps(profile))
                host = Host(Paths(root / "host"))
                target_id = "11111111-1111-4111-8111-111111111111"
                entry.update(recovered_from={"mode": "rehearsal"}, provisioning={"state": "rehearsal"})
                registry = {"host_id": target_id, "instances": {profile["instance_id"]: entry},
                            "tools": tools}
                cli = vm.load_cli()
                cli.ROOT = root
                remote = Mock()
                requested = []

                def request(action, payload):
                    requested.append(action)
                    self.assertNotIn("archive", payload)
                    self.assertNotIn("manifest", payload)
                    self.assertEqual(payload["profile"]["host"]["host_id"], target_id)
                    try:
                        upgrades.check_client(host, {**envelope, **payload}, action)
                    except cli.DeployError as error:
                        # SSH.request's designed error translation.
                        raise cli.LocalError(f"{error.code}: {error.detail}") from None
                    self.fail("Rehearsal server admitted a mutation")
                remote.request.side_effect = request

                def invoke(command, action, **kwargs):
                    bound = json.loads(profile_path.read_text())
                    self.assertEqual(bound["host"]["address"], "127.0.0.2")
                    with self.assertRaises((cli.LocalError, cli.DeployError)) as error:
                        if action == "deploy":
                            if mode == "feature":
                                cli.select_archive(project, bound)
                            else:
                                request("activate", {"project": project, "profile": bound})
                        else:
                            self.assertEqual(action, "backup-run")
                            with patch.dict(os.environ, {"ACTION": action, "BACKUP_KIND": "full", "CONFIRM": "yes"}, clear=True), \
                                    patch.object(cli, "SSH", return_value=remote), patch.object(cli, "say"), \
                                    patch.object(cli, "select_archive", side_effect=AssertionError("Backup must not select a release")):
                                cli.deploy(project, bound, {})
                    vm.check_cli_refusal(1, "Deployment stopped: " + str(error.exception),
                                         kwargs.get("refusal_line") or kwargs["refusal"], exact="refusal_line" in kwargs)

                run = vm.Run(root, root, "recovery")
                run.mode = mode
                guest = vm.Guest(root, profile["host"]["port"], root / "ssh_config", "127.0.0.2", [])
                with patch.object(host, "read_registry", return_value=registry), patch.object(run, "note"), \
                        patch.dict(os.environ, {"RELEASE": manifest["version"]}):
                    run.rehearsal_refusals(invoke, profile_path, profile, guest, {"host_id": target_id}, manifest["version"])
                    self.assertEqual(requested, ["backup-run"] if mode == "feature" else ["activate", "backup-run"])
                    self.assertEqual(json.loads(profile_path.read_text()), profile)
                    self.assertEqual(cli.select_archive(project, json.loads(profile_path.read_text())), archive)
                    with self.assertRaisesRegex(RuntimeError, "probe failed"):
                        run.rehearsal_refusals(Mock(side_effect=RuntimeError("probe failed")), profile_path,
                                               profile, guest, {"host_id": target_id}, manifest["version"])
                    self.assertEqual(json.loads(profile_path.read_text()), profile)

    def test_replacement_guests_preserve_declarations_and_retained_release_selection(self):
        for mode in ("standard", "feature"):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as directory:
                source = self.source(mode)
                entry = source["status"]["instance"]
                profile, manifest = entry["profile"], source["status"]["state"]["current"]
                root = Path(directory).resolve()
                snapshot = root / "fixture"
                (snapshot / "deploy/environments").mkdir(parents=True)
                project = json.loads((vm.FIXTURE / "deploy/project.json").read_text())
                project["id"] = entry["project_id"]
                profile_path = snapshot / "deploy/environments/acceptance.json"
                declarations = {snapshot / "deploy/project.json": project,
                                profile_path: profile,
                                snapshot / "deploy/topology.json": entry["topology"]}
                for path, value in declarations.items():
                    path.write_text(json.dumps(value))
                original = {path: path.read_bytes() for path in declarations}
                archive = snapshot / "dist/releases" / project["id"] / profile["instance_id"] / manifest["version"] / "app.tar.gz"
                archive.parent.mkdir(parents=True)
                archive.write_bytes(b"selection only; no unpack or build")
                archive.with_name("manifest.json").write_text(json.dumps(manifest))
                key = root / "key"
                key.with_suffix(".pub").write_text("ssh-ed25519 fixture")
                run = vm.Run(root, root, "recovery")
                run.mode = mode
                settings, env = {"schema": 1, "hosts": {}}, {}
                cli = vm.load_cli()
                cli.ROOT = snapshot
                with patch.dict(os.environ, {"RELEASE": manifest["version"]}), \
                        patch.object(run, "launch"), patch.object(run, "trust"), patch.object(run, "note"), \
                        patch.object(run, "command", return_value=(0, "")), \
                        patch.object(run, "remote", return_value=(0, "no")), \
                        patch.object(vm, "free_port", side_effect=AssertionError("Replacement must reuse the profile port")), \
                        patch.object(vm, "fixture_declarations", side_effect=AssertionError("Replacement must retain A's declarations")):
                    for name, address in (("b", "127.0.0.2"), ("c", "127.0.0.3")):
                        guest = run.recovery_target(snapshot, key, env, settings, profile, root, name=name, address=address)
                        self.assertEqual(guest.port, profile["host"]["port"])
                        self.assertEqual(guest.address, address)
                        self.assertEqual(guest.ssh[guest.ssh.index("-p") + 1], str(profile["host"]["port"]))
                        self.assertIn(f"{address}:{guest.port}", settings["hosts"])
                        self.assertEqual({path: path.read_bytes() for path in declarations}, original)
                        self.assertEqual(cli.select_archive(project, json.loads(profile_path.read_text())), archive)
                    if mode == "feature":
                        changed = copy.deepcopy(profile)
                        changed["host"]["port"] += 1
                        with self.assertRaises(cli.DeployError) as refusal:
                            cli.select_archive(project, changed)
                        self.assertEqual(refusal.exception.code, "release_identity")
                        self.assertIn("Feature release declarations differ", str(refusal.exception))

    def test_actual_source_artifacts_pass_every_assertion_through_backup_run(self):
        class ReachedExport(Exception):
            pass
        for mode in ("standard", "feature"):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as directory:
                source = self.source(mode)
                status, entry = source["status"], source["status"]["instance"]
                profile = entry["profile"]
                version = status["state"]["current"]["version"]
                full = self.full_receipt(source)
                root = Path(directory).resolve()
                snapshot, guest = root / "fixture", root / "vm"
                (snapshot / "config").mkdir(parents=True)
                (snapshot / "deploy/environments").mkdir(parents=True)
                shutil.copyfile(vm.FIXTURE / "config/deploy.toml", snapshot / "config/deploy.toml")
                guest.mkdir()
                profile_path = snapshot / "deploy/environments/acceptance.json"
                profile_path.write_text(json.dumps(profile))
                run = vm.Run(root, root, "recovery")
                run.mode, run.project_id = mode, entry["project_id"]
                run.active = vm.Guest(guest, profile["host"]["port"], guest / "ssh_config", "127.0.0.1", [])
                project = json.loads((vm.FIXTURE / "deploy/project.json").read_text())
                project["id"] = entry["project_id"]
                visited, marker = [], None

                def command(name, argv, **kwargs):
                    visited.append(name)
                    if name == "build-recovery":
                        path = snapshot / "dist/releases" / run.project_id / profile["instance_id"] / version / "manifest.json"
                        path.parent.mkdir(parents=True)
                        path.write_text(json.dumps(status["state"]["current"]))
                    if name == "deploy-source":
                        return 0, "\n".join(json.dumps(doc, indent=2) for doc in source["deploy"])
                    if name == "status-source":
                        return 0, json.dumps(status)
                    if name == "report-source":
                        return 0, json.dumps(source["reports"][name])
                    if name == "backup-run":
                        self.assertEqual(kwargs["env"]["BACKUP_KIND"], "full")
                        return 0, json.dumps(full)
                    self.assertIn(name, ("inspect", "prepare", "build-recovery", "logs-source"))
                    return 0, ""

                def remote(name, command, **kwargs):
                    nonlocal marker
                    visited.append(name)
                    if name.startswith("role-source-"):
                        return 0, source["units"][name.removeprefix("role-source-")]
                    if name == "report-root-source":
                        return 0, json.dumps(source["reports"][name])
                    if name == "registry":
                        return 0, json.dumps({"http_port": entry["allocations"]["http_port"]})
                    if name == "marker-write":
                        marker = json.loads(kwargs["input"])["status"]
                        self.assertIn(marker, run.values)
                        return 0, ""
                    if name == "marker-read":
                        self.assertIsNotNone(marker)
                        return 0, json.dumps({"status": marker})
                    self.fail("Unexpected source command: " + name)

                def export(settings, action, object_path, *args):
                    self.assertEqual(action, "copyto")
                    self.assertTrue(object_path.endswith(full["key_archive"]["object_key"]))
                    raise ReachedExport

                with patch.object(vm, "fixture_declarations", return_value=(project, profile, entry["topology"])), \
                        patch.object(run, "command", side_effect=command), patch.object(run, "remote", side_effect=remote), \
                        patch.object(run, "note"), patch("acceptance_host.storage_secrets", return_value={}), \
                        patch("acceptance_backup.rclone", side_effect=export):
                    with self.assertRaises(ReachedExport):
                        run.operator(snapshot, root / "proxy", root / "key", {"recipient": "recipient"},
                                     repository={"backup_bucket": "backup"}, certs=root)
                for name in ("status-source", "report-source", "report-root-source", "marker-write", "marker-read", "backup-run"):
                    self.assertIn(name, visited)
                self.assertEqual(set(name.removeprefix("role-source-") for name in visited if name.startswith("role-source-")),
                                 set(source["units"]))

    def test_initial_linkage_and_feature_bundle_coverage_are_required(self):
        for mode in ("standard", "feature"):
            state = self.source(mode)["status"]["state"]
            self.assertIs(vm.initial_full_backup(state, mode), state["backup"]["database"])
            broken = copy.deepcopy(state)
            broken["backup"]["last_complete_id"] = "other"
            with self.assertRaises(vm.Failure):
                vm.initial_full_backup(broken, mode)
            broken = copy.deepcopy(state)
            if mode == "feature":
                broken["backup"].pop("initial_operation_id")
            else:
                broken["last_attempt"].pop("recovery_operation_id")
            with self.assertRaises(vm.Failure):
                vm.initial_full_backup(broken, mode)
        receipt = self.full_receipt(self.source("feature"))
        for path, value in ((["coverage", "complete_instance_coverage"], False),
                            (["key_archive", "coverage", "complete_instance_coverage"], True),
                            (["coverage", "findings"], [{"code": "service_state_unprotected"}]),
                            (["coverage", "supported_components"], ["encrypted_configuration", "selected_deployment"]),
                            (["key_archive", "deployment_sha256"], "0" * 64),
                            (["key_archive", "coverage", "service_state"], []),
                            (["key_archive", "object_key"], "")):
            broken = copy.deepcopy(receipt)
            owner = broken
            for key in path[:-1]:
                owner = owner[key]
            owner[path[-1]] = value
            with self.subTest(path=path), self.assertRaises(vm.Failure):
                vm.completed_full_backup(broken, "full", mode="feature")

    def test_later_full_backup_and_recovery_results_follow_product_shapes(self):
        for topology_mode in ("standard", "feature"):
            source = self.source(topology_mode)
            profile = source["status"]["instance"]["profile"]
            receipt = self.full_receipt(source)
            vm.completed_full_backup(receipt, "full", mode=topology_mode)
            for mode in ("rehearsal", "takeover"):
                plan = {"ok": True, "plan_token": "reviewed", "mode": mode, "host_id": "replacement"}
                result = {"ok": True, "mode": mode, "host_id": "replacement", "operation_id": "operation",
                          "backup": receipt if mode == "takeover" else None,
                          "profile_update": "Local profile unchanged; recreate this server to take over."}
                if mode == "takeover":
                    result["profile_update"] = "Commit the updated local host.address and host.host_id."
                    if topology_mode == "feature":
                        result["profile_update"] = copy.deepcopy(profile)
                        result["profile_update"]["host"].update(address="127.0.0.3", host_id="replacement")
                output = "Recovery operation: operation\n" + json.dumps(plan, indent=2) + "\n" + json.dumps(result, indent=2)
                self.assertEqual(vm.recovery_result(output, mode, topology_mode=topology_mode), result)
                observed = {"host_id": "replacement", "state": "rehearsal" if mode == "rehearsal" else "ready",
                            "recovered_from": {"host_id": profile["host"]["host_id"], "instance_id": profile["instance_id"],
                                               "operation_id": "operation", "mode": mode}}
                vm.Run.check_recovered(observed, result, profile, mode)


class RecoveryTests(unittest.TestCase):
    def test_both_scenarios_refuse_an_unclean_privileged_source_report(self):
        for scenario in ("operator", "recovery"):
            with self.subTest(scenario=scenario), tempfile.TemporaryDirectory() as directory:
                root = Path(directory).resolve()
                snapshot, guest = root / "fixture", root / "vm"
                shutil.copytree(vm.FIXTURE / "deploy", snapshot / "deploy")
                (snapshot / "config").mkdir()
                shutil.copyfile(vm.FIXTURE / "config/deploy.toml", snapshot / "config/deploy.toml")
                guest.mkdir()
                run = vm.Run(root, root, scenario)
                run.mode = "standard"
                run.project_id = "20000000-0000-4000-8000-000000000002"
                run.active = vm.Guest(guest, 2222, guest / "ssh_config", "127.0.0.1", [])
                profile_path = snapshot / "deploy/environments/acceptance.json"
                clean = {"complete": True, "problems": [], "host": {"host_id": "host"}}

                def command(name, argv, **kwargs):
                    if name == "prepare":
                        profile = json.loads(profile_path.read_text())
                        profile["host"]["host_id"] = "host"
                        profile_path.write_text(json.dumps(profile))
                    if name.startswith("build-"):
                        profile = json.loads(profile_path.read_text())
                        path = snapshot / "dist/releases" / run.project_id / profile["instance_id"] / "version/manifest.json"
                        path.parent.mkdir(parents=True, exist_ok=True)
                        path.write_text('{"version": "version"}')
                    if name.startswith("status-"):
                        return 0, '{"state": {"status": "healthy", "current": {"version": "version"}}}'
                    if name.startswith("report-"):
                        return 0, json.dumps(clean)
                    return 0, ""

                def remote(name, command, **kwargs):
                    if name.startswith("report-root-"):
                        self.assertEqual(command, "sudo -n /usr/local/bin/foundry-host-report --pretty")
                        return 0, json.dumps({**clean, "complete": False,
                                             "problems": [{"code": "copy_readiness_unverified"}]})
                    return 0, "ActiveState=active\nSubState=running\nMainPID=42\n"

                with patch.object(run, "command", side_effect=command), \
                        patch.object(run, "remote", side_effect=remote), patch.object(run, "note"), \
                        patch("acceptance_host.storage_secrets", return_value={}):
                    with self.assertRaisesRegex(vm.Failure, "Privileged report is incomplete"):
                        run.operator(snapshot, root / "proxy", root / "key", {"recipient": "recipient"})

    def test_reports_accept_only_exact_unprivileged_findings_and_clean_root_report(self):
        clean = {"complete": True, "problems": [], "host": {"host_id": "host"}}
        for mode, codes in (("standard", {"running_release_unverified", "instance_state_inconsistent"}),
                ("feature", {"runtime_selection_unavailable", "running_release_mismatch", "instance_state_inconsistent",
                             "declared_network_unavailable", "instance_degraded"})):
            operator = {**clean, "complete": False,
                        "problems": [{"code": code, "instance_id": "instance"} for code in sorted(codes)]}
            vm.check_reports(operator, clean, mode, "instance", "host")
            for unexpected in ("backup_missing", "backup_stale", "backup_failed", "readiness_check_unavailable"):
                with self.subTest(mode=mode, code=unexpected), self.assertRaises(vm.Failure):
                    vm.check_reports({**operator, "problems": operator["problems"] + [
                        {"code": unexpected, "instance_id": "instance"}]}, clean, mode, "instance", "host")
            for broken in ({**operator, "problems": operator["problems"][:-1]},
                           {**operator, "complete": True}, {**operator, "host": {"host_id": "other"}},
                           {**operator, "problems": [{"code": c, "instance_id": "other"} for c in codes]}):
                with self.assertRaises(vm.Failure):
                    vm.check_reports(broken, clean, mode, "instance", "host")
            for root in ({**clean, "complete": False}, operator, {**clean, "host": {"host_id": "other"}}, {**clean, "problems": None}):
                with self.assertRaises(vm.Failure):
                    vm.check_reports(operator, root, mode, "instance", "host")
            behind = {**clean, "complete": False, "problems": [{"code": "migration_status_unavailable", "instance_id": "instance"}]}
            vm.check_reports(operator, behind, mode, "instance", "host", known=("migration_status_unavailable",))
            for root, known in ((behind, ()), (clean, ("migration_status_unavailable",)),
                                ({**behind, "problems": behind["problems"] + [{"code": "disk_low"}]}, ("migration_status_unavailable",))):
                with self.assertRaises(vm.Failure):
                    vm.check_reports(operator, root, mode, "instance", "host", known=known)
        vm.check_reports(clean, clean, "standard", "instance", "host")
        with self.assertRaises(vm.Failure):
            vm.check_reports(clean, clean, "feature", "instance", "host")

    def test_reports_accept_a_failed_unit_only_for_the_download_of_stock_ubuntu(self):
        clean = {"complete": True, "problems": [], "host": {"host_id": "host", "failed_units": []}}

        def failed(*units, **values):
            return {"complete": False, "problems": [{"code": "units_failed"}],
                    "host": {"host_id": "host", "failed_units": list(units)}, **values}

        stock = failed("fwupd-refresh.service")
        for operator, privileged in ((stock, stock), (clean, stock), (stock, clean)):
            vm.check_reports(operator, privileged, "standard", "instance", "host")
        for other in (failed("nginx.service"), failed("fwupd-refresh.service", "foundry-http@app-acceptance.service"), failed(),
                      failed("fwupd-refresh.service", complete=True),
                      failed("fwupd-refresh.service", problems=[{"code": "units_failed"}, {"code": "disk_low"}])):
            for operator, privileged in ((other, clean), (clean, other)):
                with self.subTest(other=other), self.assertRaises(vm.Failure):
                    vm.check_reports(operator, privileged, "standard", "instance", "host")

    def test_repository_isolation_rejects_changes_deletions_and_non_source_additions(self):
        row = {"Path": "keys/source.age", "Size": 42, "ModTime": "2026-11-17T00:00:00Z", "Hashes": {"md5": "abc"}}
        before = vm.repository_snapshot([row])
        wal = "foundry/archive/foundry/16-1/0000000100000000/000000010000000000000001-" + "a" * 40 + ".gz"
        self.assertEqual(vm.repository_unchanged(before, before, "16-1", 1), 0)
        after = vm.repository_snapshot([row, {**row, "Path": wal}])
        self.assertEqual(vm.repository_unchanged(before, after, "16-1", 1), 1)
        for key, value in (("Size", 43), ("ModTime", "changed"), ("Hashes", {"md5": "changed"})):
            with self.subTest(key=key), self.assertRaises(vm.Failure):
                vm.repository_unchanged(before, vm.repository_snapshot([{**row, key: value}]), "16-1", 1)
        with self.assertRaises(vm.Failure):
            vm.repository_unchanged(before, {}, "16-1", 1)
        for path in ("keys/rehearsal.age", wal.replace("16-1", "16-2"), wal.replace("00000001", "00000002"),
                     wal.replace("/0000000100000000/", "/0000000100000001/"), wal.replace("/foundry/16", "/other/16")):
            with self.subTest(path=path), self.assertRaises(vm.Failure):
                vm.repository_unchanged(before, vm.repository_snapshot([row, {**row, "Path": path}]), "16-1", 1)
        for rows in ([], [row, row], [{**row, "Hashes": {}}], [{**row, "Hashes": {"md5": ""}}]):
            with self.assertRaises(vm.Failure):
                vm.repository_snapshot(rows)

    def test_marker_is_registered_for_redaction_before_http_write(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory).resolve()
            profile_path = root / "deploy/environments/acceptance.json"
            profile_path.parent.mkdir(parents=True)
            profile = {"instance_id": "instance"}
            profile_path.write_text(json.dumps(profile))
            run = vm.Run(root, root, "recovery")
            run.mode = "feature"
            def remote(name, command, **kwargs):
                if name == "registry":
                    return 0, '{"http_port": 8080}'
                self.assertEqual(name, "marker-write")
                marker = json.loads(kwargs["input"])["status"]
                self.assertIn(marker, run.values)
                self.assertNotIn(marker, vm.redact("SQL marker=" + marker, run.values))
                raise RuntimeError("stop after marker write")
            with patch.object(run, "remote", side_effect=remote), self.assertRaisesRegex(RuntimeError, "stop after marker"):
                run.recovery(root, None, {}, {}, None, None, profile, "release", {}, {}, None)

    def test_phase_timings_record_completion_and_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root, "recovery")
            run.mode = "standard"
            with patch.object(vm.time, "monotonic", side_effect=[10, 12.5, 20, 23]):
                with run.phase("backup"):
                    pass
                with self.assertRaisesRegex(RuntimeError, "failed"), run.phase("takeover"):
                    raise RuntimeError("failed")
            log = (root / "steps.log").read_text()
            self.assertIn("TIMING recovery/standard: standard/backup: completed elapsed_seconds=2.5", log)
            self.assertIn("TIMING recovery/standard: standard/takeover: failed elapsed_seconds=3.0", log)

    def receipt(self, kind="full"):
        # Public standard-a-status-source.log from CI run 43950141441,
        # state.backup.database (lines 175-195): initial deployment receipt.
        receipt = {
            "backup_id": "1ace44d8-2ccf-4c6d-bf0e-624f9da55d93",
            "completed_at": "2026-11-16T20:34:55Z",
            "configuration_revision": 1,
            "database_point": {"completed_at": "2026-11-16T20:34:54Z",
                               "pgbackrest_label": "20261116-203446F", "status": "complete"},
            "fresh_at": "2026-11-16T20:34:54Z",
            "instance_id": "be0ba49a-a52f-4fcd-96c1-d5e83a0d111c",
            "key_archive": {"completed_at": "2026-11-16T20:34:55Z",
                            "object_key": "keys/be0ba49a-a52f-4fcd-96c1-d5e83a0d111c/b52c16400e094f3d8c0f6de08355ec84.tar.age",
                            "status": "complete"},
            "kind": "recovery", "pgbackrest_label": "20261116-203446F",
            "restore_point": "foundry_1ace44d82ccf4c6dbf0e624f9da55d93", "status": "complete",
        }
        if kind == "full":
            receipt["kind"] = kind
            del receipt["restore_point"]
        return receipt

    def test_full_backup_checks_expected_kind_and_restore_point(self):
        for kind in ("recovery", "full"):
            receipt = self.receipt(kind)
            with self.subTest(kind=kind):
                self.assertIs(vm.completed_full_backup(receipt, kind, mode="standard"), receipt)
            for unexpected in ({"recovery", "full", "diff", "scheduled"} - {kind}):
                with self.subTest(kind=kind, unexpected=unexpected), self.assertRaises(vm.Failure):
                    vm.completed_full_backup(receipt, unexpected, mode="standard")
            for point in (None, "", "foundry_1ace44d82ccf4c6dbf0e624f9da55d93"):
                if kind == "recovery" and point:
                    continue
                invalid = {**receipt, "restore_point": point}
                with self.subTest(kind=kind, point=point), self.assertRaises(vm.Failure):
                    vm.completed_full_backup(invalid, kind, mode="standard")
        receipt = self.receipt("recovery")
        del receipt["restore_point"]
        with self.assertRaises(vm.Failure):
            vm.completed_full_backup(receipt, "recovery", mode="standard")

    def test_full_backup_requires_both_components_and_matching_label(self):
        receipt = self.receipt()
        self.assertIs(vm.completed_full_backup(receipt, "full", mode="standard"), receipt)
        for owner, key, value in ((None, "backup_id", ""), (None, "status", "running"),
                (None, "kind", "diff"), ("database_point", "status", "unknown"),
                ("database_point", "pgbackrest_label", "other"),
                ("key_archive", "status", "running"), ("key_archive", "object_key", "")):
            receipt = self.receipt()
            (receipt[owner] if owner else receipt)[key] = value
            with self.subTest(owner=owner, key=key), self.assertRaises(vm.Failure):
                vm.completed_full_backup(receipt, "full", mode="standard")
        for receipt in (None, {}, {"database_point": None, "key_archive": None}):
            with self.assertRaises(vm.Failure):
                vm.completed_full_backup(receipt, "full", mode="standard")
        for label in ("invalidF", "20261117-010203F_20261117-020304D"):
            receipt = self.receipt()
            receipt["pgbackrest_label"] = receipt["database_point"]["pgbackrest_label"] = label
            with self.assertRaises(vm.Failure):
                vm.completed_full_backup(receipt, "full", mode="standard")

    def output(self, mode):
        return [{"ok": True, "plan_token": "reviewed", "host_id": "replacement", "mode": mode},
                {"ok": True, "mode": mode, "host_id": "replacement", "operation_id": "operation",
                 "backup": self.receipt() if mode == "takeover" else None}]

    def render(self, documents):
        return "Recovery operation: operation\n" + "\nprogress\n".join(json.dumps(d, indent=2) for d in documents)

    def test_recovery_requires_review_and_complete_result(self):
        for mode in ("rehearsal", "takeover"):
            documents = self.output(mode)
            self.assertEqual(vm.json_documents(self.render(documents)), documents)
            self.assertEqual(vm.recovery_result(self.render(documents), mode, topology_mode="standard"), documents[-1])
            for index, key, value in ((0, "plan_token", ""), (0, "ok", False), (0, "host_id", "other"),
                    (0, "mode", "wrong"), (1, "mode", "wrong"), (1, "operation_id", ""), (1, "ok", False)):
                documents = self.output(mode)
                documents[index][key] = value
                with self.subTest(mode=mode, index=index, key=key), self.assertRaises(vm.Failure):
                    vm.recovery_result(self.render(documents), mode, topology_mode="standard")
        for documents in ([], self.output("takeover")[:1], self.output("takeover") * 2):
            with self.assertRaises(vm.Failure):
                vm.recovery_result(self.render(documents), "takeover", topology_mode="standard")
        with self.assertRaises(vm.Failure):
            vm.json_documents('progress\n{"ok":')
        documents = self.output("rehearsal")
        documents[1]["backup"] = self.receipt()
        with self.assertRaises(vm.Failure):
            vm.recovery_result(self.render(documents), "rehearsal", topology_mode="standard")

    def test_recovered_registry_binds_source_and_new_host(self):
        profile = {"host": {"host_id": "source"}, "instance_id": "instance"}
        result = {"host_id": "replacement", "operation_id": "operation"}
        for mode in ("rehearsal", "takeover"):
            observed = {"state": "rehearsal" if mode == "rehearsal" else "ready", "host_id": "replacement",
                        "recovered_from": {"host_id": "source", "instance_id": "instance",
                                           "operation_id": "operation", "mode": mode}}
            vm.Run.check_recovered(observed, result, profile, mode)
            for owner, key in ((None, "state"), (None, "host_id"), ("recovered_from", "host_id"),
                               ("recovered_from", "instance_id"), ("recovered_from", "operation_id"),
                               ("recovered_from", "mode")):
                broken = json.loads(json.dumps(observed))
                (broken[owner] if owner else broken)[key] = "wrong"
                with self.subTest(mode=mode, owner=owner, key=key), self.assertRaises(vm.Failure):
                    vm.Run.check_recovered(broken, result, profile, mode)

    def test_extract_is_private_and_redacts_individual_secret_values(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory).resolve()
            archive = root / "recovery.tar"
            contents = {"instances/example/secrets.json": b'{"nested": {"password": "json-secret-canary"}}',
                        "instances/example/app.env": b'TOKEN="env-secret-canary"\n',
                        "files/etc/key.pem": b"-----BEGIN PRIVATE KEY-----\nprivate-canary\n-----END PRIVATE KEY-----"}
            with tarfile.open(archive, "w") as output:
                for name, data in contents.items():
                    item = tarfile.TarInfo(name)
                    item.size, item.mode = len(data), 0o777
                    output.addfile(item, io.BytesIO(data))
            values = []
            destination = root / "decrypted"
            self.assertEqual(vm.unpack_recovery(archive, destination, values), contents)
            for path in [destination, *destination.rglob("*")]:
                self.assertEqual(path.stat().st_mode & 0o777, 0o700 if path.is_dir() else 0o600)
            for name, data in contents.items():
                self.assertEqual((destination / name).read_bytes(), data)
            self.assertEqual(vm.redact("json-secret-canary env-secret-canary", values),
                             "[private value withheld] [private value withheld]")

    def test_extract_refuses_traversal_and_links_before_writing(self):
        from contracts import DeployError
        for name, link in (("../outside", False), ("safe", True)):
            with self.subTest(name=name), tempfile.TemporaryDirectory() as directory:
                root = Path(directory).resolve()
                archive = root / "recovery.tar"
                with tarfile.open(archive, "w") as output:
                    item = tarfile.TarInfo(name)
                    if link:
                        item.type, item.linkname = tarfile.SYMTYPE, "../outside"
                    output.addfile(item)
                with self.assertRaises(DeployError):
                    vm.unpack_recovery(archive, root / "decrypted", [])
                self.assertFalse((root / "decrypted").exists())
                self.assertFalse((root / "outside").exists())

    def test_fixture_changes_only_private_copy_and_recovery_topology(self):
        with tempfile.TemporaryDirectory() as directory:
            snapshot = Path(directory).resolve()
            shutil.copytree(vm.FIXTURE / "internal/app", snapshot / "internal/app")
            shutil.copytree(vm.FIXTURE / "deploy", snapshot / "deploy")
            original = (vm.FIXTURE / "internal/app/builder.go").read_bytes()
            builder, marker = vm.recovery_fixture(snapshot)
            self.assertIn("HTTP(healthRoutes, recoveryMarkerRoutes)", builder.read_text())
            self.assertIn("database.ScanOne", marker.read_text())
            self.assertIn("http.BodyLimit(256)", marker.read_text())
            self.assertEqual((vm.FIXTURE / "internal/app/builder.go").read_bytes(), original)
            for enabled in (False, True):
                _, _, topology = vm.fixture_declarations(snapshot, "feature", 23456, recovery=enabled)
                relay = next(role for role in topology["roles"] if role["name"] == "relay")
                self.assertEqual(relay.get("recovery_rehearsal_safe", False), enabled)

    def test_recovery_routes_survive_real_cli_source_snapshot_in_both_modes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory).resolve()
            snapshot = root / "fixture"
            cli = vm.load_cli()
            cli.ROOT = vm.FIXTURE
            original = cli.source_inventory()
            for name, details in original.items():
                target = snapshot / name
                target.parent.mkdir(parents=True, exist_ok=True)
                if "symlink" in details:
                    target.symlink_to(details["symlink"])
                else:
                    shutil.copyfile(vm.FIXTURE / name, target)
                    target.chmod(details["mode"])
            # Match prepare_candidate's removal of the local replacement. Snapshot
            # capture needs no module resolution, Go build, Git writes or Docker.
            module = snapshot / "go.mod"
            replacement = "replace github.com/weiloon1234/Foundry-Go => ../../..\n"
            self.assertIn(replacement, module.read_text())
            module.write_text(module.read_text().replace(replacement, ""))
            builder, marker = vm.recovery_fixture(snapshot)
            cli.ROOT = snapshot
            cli.execute = vm.acceptance_execute(cli.execute, snapshot, root / "unused-proxy")
            for mode in ("feature", "standard"):
                with self.subTest(mode=mode):
                    project, profile, _ = vm.fixture_declarations(snapshot, mode, 23456, recovery=True)
                    request = cli.build_request(project, profile)
                    workspace = root / mode
                    workspace.mkdir()
                    frozen = cli.source_snapshot(project, profile, request, workspace)
                    self.assertIn("HTTP(healthRoutes, recoveryMarkerRoutes)",
                                  (frozen / builder.relative_to(snapshot)).read_text())
                    definition = frozen / marker.relative_to(snapshot)
                    self.assertTrue(definition.is_file(), "CLI snapshot dropped the private recovery route definition")
                    self.assertIn("func recoveryMarkerRoutes(", definition.read_text())
                    self.assertEqual(definition.read_bytes(), marker.read_bytes())
                    self.assertEqual(request["manifest"]["source_kind"], "working_tree")
            cli.ROOT = vm.FIXTURE
            self.assertEqual(cli.source_inventory(), original, "Tracked fixture changed")

    def test_guest_limit_and_cleanup_keep_both_processes_owned(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root, "recovery")
            processes = []
            for name in ("feature-a", "feature-b"):
                guest_dir = root / name
                guest_dir.mkdir()
                process = Mock()
                processes.append(process)
                run.guests.append(vm.Guest(guest_dir, 22, guest_dir / "ssh_config", "127.0.0.1", [], process))
            run.active = run.guests[-1]
            with self.assertRaisesRegex(vm.Failure, "more than two"), patch.object(vm.subprocess, "Popen") as start:
                run.boot(root / "base.img", root / "key", "feature", name="c")
            start.assert_not_called()
            with patch.object(run, "diagnostics"), patch.object(run, "cleanup_builders", return_value=[]), \
                    patch.object(run.resources, "cleanup", return_value=[]):
                self.assertEqual(run.cleanup(), [])
            for process in processes:
                process.terminate.assert_called_once()
                process.wait.assert_called_once()
            self.assertEqual(run.guests, [])
            self.assertIsNone(run.active)

    def test_ssh_readiness_retries_a_probe_that_stalls_in_the_handshake(self):
        import subprocess
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root, "operator")
            run.active = vm.Guest(root, 2222, root / "ssh_config", "127.0.0.1", ["ssh"])
            qemu = Mock()
            qemu.poll.return_value = None
            probes = [subprocess.TimeoutExpired(["ssh"], 10), subprocess.CompletedProcess(["ssh"], 255),
                      subprocess.CompletedProcess(["ssh"], 0)]
            def probe(*_args, **_kwargs):
                outcome = probes.pop(0)
                if isinstance(outcome, BaseException):
                    raise outcome
                return outcome
            with patch.object(vm.subprocess, "Popen", return_value=qemu), \
                    patch.object(vm.subprocess, "run", side_effect=probe), \
                    patch.object(vm.time, "sleep"), patch.object(run, "note"):
                run.launch()
            self.assertEqual(probes, [])

    def boot_harness(self, root, probe):
        """A Run whose boot() uses scripted ssh probes; returns (run, commands, qemus, notes)."""
        (root / "key.pub").write_text("ssh-ed25519 AAAA test\n")
        run = vm.Run(root, root, "operator")
        run.values = ["super-secret"]
        commands, qemus, notes = [], [], []
        def started(*_args, **_kwargs):
            qemu = Mock()
            qemu.poll.return_value = None
            qemus.append(qemu)
            with (root / "feature" / "serial.log").open("a") as stream:
                stream.write(f"serial of attempt {len(qemus)}\n")
            return qemu
        run.command = lambda name, argv, **_kwargs: commands.append(name) or (0, "")
        run.note = notes.append
        patches = [patch.object(vm.subprocess, "Popen", side_effect=started),
                   patch.object(vm.subprocess, "run", side_effect=probe),
                   patch.object(vm.time, "sleep")]
        return run, commands, qemus, notes, patches

    @staticmethod
    def failing_probe(attempts):
        import subprocess
        def probe(*_args, **_kwargs):
            attempts.append(1)
            if len(attempts) % 2:
                return subprocess.CompletedProcess(["ssh"], 255, stderr="debug\nConnection refused super-secret\n")
            raise subprocess.TimeoutExpired(["ssh"], 10, stderr=b"")
        return probe

    def run_clock(self):
        """Fake clock: the patched sleep between probes advances it by 50 s (three probes per 120 s deadline)."""
        now = [0]
        def sleep(seconds):
            now[0] += 50
        stack = contextlib.ExitStack()
        stack.enter_context(patch.object(vm.time, "monotonic", side_effect=lambda: now[0]))
        stack.enter_context(patch.object(vm.time, "sleep", side_effect=sleep))
        return stack

    def test_first_boot_past_the_deadline_is_recreated_once_and_continues(self):
        import subprocess
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            answers, seen = [], []
            (root / "other").mkdir()
            (root / "other" / "known_hosts").write_text("other guest key\n")
            def probe(*_args, **_kwargs):
                answers.append(1)
                known = root / "feature" / "known_hosts"
                if len(answers) == 1:
                    known.write_text("first guest key\n")  # ssh pins the host key on the first probe
                if len(answers) == 4:
                    seen.append(known.exists())  # the second attempt starts with no pinned key
                    known.write_text("second guest key\n")
                if len(answers) <= 3:
                    return subprocess.CompletedProcess(["ssh"], 255, stderr="")
                return subprocess.CompletedProcess(["ssh"], 0, stderr="")
            run, commands, qemus, notes, patches = self.boot_harness(root, probe)
            with patches[0], patches[1], self.run_clock():
                run.boot(root / "base.img", root / "key", "feature", port=2222)
            self.assertEqual(seen, [False])
            self.assertEqual((root / "feature" / "known_hosts").read_text(), "second guest key\n")
            self.assertEqual((root / "other" / "known_hosts").read_text(), "other guest key\n")
            self.assertNotIn("StrictHostKeyChecking=no", " ".join(map(str, run.ssh)))
            self.assertEqual(commands[:4], ["seed", "overlay", "seed", "overlay"])
            self.assertIn("cloud-init", commands)  # the scenario continued after the second attempt answered
            self.assertEqual(len(qemus), 2)
            qemus[0].terminate.assert_called_once()
            retries = [line for line in notes if line.startswith("RETRY")]
            self.assertEqual(len(retries), 1)
            self.assertIn("operator/feature", retries[0])
            self.assertIn("feature", retries[0])
            self.assertIn("probes=", retries[0])
            self.assertEqual((root / "feature-attempt1-serial.log").read_text(), "serial of attempt 1\n")
            self.assertEqual((root / "feature" / "serial.log").read_text(), "serial of attempt 2\n")

    def test_second_readiness_failure_raises_with_the_evidence_of_both_attempts(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            attempts = []
            run, commands, qemus, notes, patches = self.boot_harness(root, self.failing_probe(attempts))
            with patches[0], patches[1], self.run_clock(), \
                    self.assertRaisesRegex(vm.Failure, r"^Guest SSH readiness deadline exceeded: probes=") as caught:
                run.boot(root / "base.img", root / "key", "feature", port=2222)
            message = str(caught.exception)
            self.assertEqual(len(qemus), 2)
            self.assertIn("first attempt: probes=", message)
            self.assertIn("last stderr: Connection refused [private value withheld]", message)
            self.assertNotIn("super-secret", message)
            self.assertEqual(len([line for line in notes if line.startswith("RETRY")]), 1)

    def test_deadline_message_names_probe_count_last_outcome_and_redacted_stderr(self):
        import subprocess
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root, "operator")
            run.values = ["super-secret"]
            run.active = vm.Guest(root, 2222, root / "ssh_config", "127.0.0.1", ["ssh"])
            qemu = Mock()
            qemu.poll.return_value = None
            outcomes = [subprocess.CompletedProcess(["ssh"], 255, stderr="Connection reset super-secret\n"),
                        subprocess.TimeoutExpired(["ssh"], 10, stderr=b"")]
            def probe(*_args, **_kwargs):
                outcome = outcomes.pop(0)
                if isinstance(outcome, BaseException):
                    raise outcome
                return outcome
            with patch.object(vm.subprocess, "Popen", return_value=qemu), \
                    patch.object(vm.subprocess, "run", side_effect=probe), \
                    patch.object(vm.time, "sleep"), patch.object(run, "note") as note, \
                    patch.object(vm.time, "monotonic", side_effect=[0, 1, 2, vm.SSH_READINESS_SECONDS]), \
                    self.assertRaises(vm.ReadinessTimeout) as caught:
                run.launch()
            self.assertEqual(str(caught.exception), "Guest SSH readiness deadline exceeded: probes=2, "
                             "last probe: stalled, last stderr: Connection reset [private value withheld]")
            note.assert_any_call(str(caught.exception))

    def test_wait_message_prints_the_deadline_constant(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root, "operator")
            run.active = vm.Guest(root, 2222, root / "ssh_config", "127.0.0.1", ["ssh"])
            qemu = Mock()
            qemu.poll.return_value = None
            with patch.object(vm.subprocess, "Popen", return_value=qemu), \
                    patch.object(vm.subprocess, "run", return_value=Mock(returncode=0, stderr="")), \
                    patch.object(run, "note") as note:
                run.launch()
            note.assert_called_once_with(f"Waiting up to {vm.SSH_READINESS_SECONDS}s for guest SSH (readiness only)")
            self.assertEqual(vm.SSH_READINESS_SECONDS, 120)

    def test_qemu_exit_before_ssh_is_not_retried(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run, commands, qemus, notes, patches = self.boot_harness(root, Mock())
            def exited(*args, **kwargs):
                qemu = Mock()
                qemu.poll.return_value = 1
                qemu.returncode = 1
                qemus.append(qemu)
                return qemu
            with patch.object(vm.subprocess, "Popen", side_effect=exited), patches[1], patches[2], \
                    self.assertRaisesRegex(vm.Failure, "QEMU exited before SSH"):
                run.boot(root / "base.img", root / "key", "feature", port=2222)
            self.assertEqual(len(qemus), 1)
            self.assertEqual(commands, ["seed", "overlay"])
            self.assertEqual([line for line in notes if line.startswith("RETRY")], [])

    def test_relaunch_after_reboot_required_is_not_retried(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            attempts = []
            run, commands, qemus, notes, patches = self.boot_harness(root, self.failing_probe(attempts))
            first = [True]
            def probe(*args, **kwargs):
                import subprocess
                if first[0]:
                    first[0] = False
                    return subprocess.CompletedProcess(["ssh"], 0, stderr="")
                return self.failing_probe(attempts)(*args, **kwargs)
            patches[1] = patch.object(vm.subprocess, "run", side_effect=probe)
            def remote(name, command, **_kwargs):
                commands.append(name)
                return (0, "yes" if name == "reboot-required" else "")
            run.remote = remote
            with patches[0], patches[1], self.run_clock(), \
                    self.assertRaisesRegex(vm.ReadinessTimeout, "readiness deadline exceeded"):
                run.boot(root / "base.img", root / "key", "feature", port=2222)
            self.assertEqual(len(qemus), 2)
            self.assertEqual(commands.count("seed"), 1)
            self.assertEqual(commands.count("overlay"), 1)
            self.assertEqual([line for line in notes if line.startswith("RETRY")], [])

    def test_seed_installs_the_read_only_boot_diagnostic_from_bootcmd(self):
        import base64
        import shlex
        seed = vm.cloud_config("ssh-ed25519 public-fixture-key")
        self.assertEqual(len(seed["bootcmd"]), 2)
        command = seed["bootcmd"][1][2]
        self.assertIn("systemd-run --no-block --unit=acceptance-boot-diag", command)
        # why: recovery refuses a target whose systemd directories hold any *foundry* unit, transient ones included.
        self.assertNotIn("foundry", command.split("--unit=", 1)[1].split()[0])
        encoded = shlex.split(command.split("printf %s ", 1)[1])[0]
        script = base64.b64decode(encoded).decode()
        self.assertEqual(script, vm.boot_diagnostic_script())
        self.assertIn(f"MARK={vm.BOOT_DIAGNOSTIC_MARK}", script)
        self.assertIn("for target in 20 60 100; do", script)
        for needed in ("manager-reexec", "Reexecut", "list-jobs", "list-sessions", "list-users", "user@1000.service",
                       "user-runtime-dir@1000.service", "ActiveEnterTimestampMonotonic", "InactiveExitTimestampMonotonic",
                       "systemctl --version", "/proc/$pid/stack", "head -n 6", "user-journal", "logind-sessions",
                       "ssh.socket", "journal-ssh-units", "journal-sshd", "journal-logind-dbus", "persourcepenalties",
                       "persourcemaxstartups", "maxstartups", "usedns", "usepam", "gssapiauthentication",
                       "logingracetime", "cloud-init status", "is-system-running", "--failed", "loadavg",
                       "MemAvailable", "pgrep -c", "acceptance-operator", "entropy_avail"):
            self.assertIn(needed, script)
        # Read-only: it never restarts or edits anything, and never prints keys or the environment.
        for forbidden in ("restart", "reload", "systemctl start", "systemctl stop", "kill ", "sed -i", ">> /etc",
                          "sshd_config", "printenv", "env |", "cat /home", "ssh-keygen", "-----BEGIN"):
            self.assertNotIn(forbidden, script)
        self.assertIn("wc -l < /home/acceptance-operator/.ssh/authorized_keys", script)
        self.assertNotIn("head -c", script)
        # Every section has its own line cap; short sections come first and the journals last.
        sections = [line.rsplit(" blk ", 1)[1] for line in script.splitlines() if line.rstrip().endswith(
            tuple(" blk " + name for name in ("system", "jobs", "logind-sessions", "user-manager", "manager-reexec",
                  "sshd-socket", "sshd-settings", "sshd-session", "user-journal", "journal-logind-dbus",
                  "journal-sshd", "journal-ssh-units")))]
        self.assertEqual(sections, ["system", "jobs", "logind-sessions", "user-manager", "manager-reexec", "sshd-socket",
                                    "sshd-settings", "sshd-session", "user-journal", "journal-logind-dbus",
                                    "journal-sshd", "journal-ssh-units"])
        for line in script.splitlines():
            if "journalctl" in line and "_PID=1" not in line:
                self.assertRegex(line, r"\| head -n \d+ \| blk ")
        self.assertIn('if [ -n "$first" ]', script)  # the sshd settings go out once

    def test_seed_re_executes_the_manager_from_the_first_bootcmd_entry_only(self):
        seed = vm.cloud_config("ssh-ed25519 public-fixture-key")
        self.assertEqual(len(seed["bootcmd"]), 2)
        reexec = seed["bootcmd"][0][2]
        self.assertIn("printf %b '[Manager]\\nDefaultEnvironment=FOUNDRY_DISPOSABLE_HOST=1\\n' > " + vm.MANAGER_DROP_IN, reexec)
        self.assertTrue(reexec.endswith("&& chmod 0644 " + vm.MANAGER_DROP_IN + " && systemctl daemon-reexec"))
        self.assertIn("acceptance-boot-diag", seed["bootcmd"][1][2])
        self.assertNotIn("daemon-reexec", json.dumps(seed["runcmd"]))
        self.assertEqual(len(seed["runcmd"]), 1)
        self.assertNotIn(vm.MANAGER_DROP_IN, [row["path"] for row in seed["write_files"]])
        self.assertNotIn("daemon-reexec", json.dumps(seed["write_files"]))

    def test_first_ready_guest_must_have_the_disposable_variable_in_the_manager_environment(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root, "operator")
            calls = []
            run.remote = lambda name, command, **kwargs: calls.append((name, command, kwargs)) or (0, "")
            run.check_manager_environment()
            self.assertEqual(calls[0][0], "manager-environment")
            self.assertIn("systemctl show-environment | grep -qx FOUNDRY_DISPOSABLE_HOST=1", calls[0][1])
            run.remote = lambda *_args, **_kwargs: (1, "")
            with self.assertRaisesRegex(vm.Failure, "seed's bootcmd"):
                run.check_manager_environment()

    def test_boot_checks_the_manager_environment_before_cloud_init(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run, commands, qemus, notes, patches = self.boot_harness(root, lambda *_a, **_k: Mock(returncode=0, stderr=""))
            run.remote = lambda name, command, **_kwargs: commands.append(name) or (0, "no")
            with patches[0], patches[1], patches[2]:
                run.boot(root / "base.img", root / "key", "feature", port=2222)
            self.assertLess(commands.index("manager-environment"), commands.index("cloud-init"))

    def test_boot_waits_for_the_diagnostic_unit_to_end_after_any_reboot(self):
        for reboot in ("no", "yes"):
            with self.subTest(reboot=reboot), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                run, commands, qemus, notes, patches = self.boot_harness(root, lambda *_a, **_k: Mock(returncode=0, stderr=""))
                scripts = {}
                def remote(name, command, **_kwargs):
                    commands.append(name)
                    scripts[name] = command
                    return (0, reboot if name == "reboot-required" else "")
                run.remote = remote
                with patches[0], patches[1], patches[2]:
                    run.boot(root / "base.img", root / "key", "feature", port=2222)
                self.assertIn("is-active --quiet acceptance-boot-diag.service", scripts["boot-diagnostic-ended"])
                self.assertLess(commands.index("boot-diagnostic-ended"), commands.index("stock-packages"))
                if reboot == "yes":
                    self.assertLess(commands.index("settle"), commands.index("boot-diagnostic-ended"))

    def test_boot_host_upgrade_retries_package_index_refresh(self):
        import shlex
        import subprocess
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run, commands, qemus, notes, patches = self.boot_harness(root, lambda *_a, **_k: Mock(returncode=0, stderr=""))
            scripts, timeouts = {}, {}
            def remote(name, command, **kwargs):
                commands.append(name)
                scripts[name] = command
                timeouts[name] = kwargs.get("timeout")
                return (0, "no")
            run.remote = remote
            with patches[0], patches[1], patches[2]:
                run.boot(root / "base.img", root / "key", "feature", port=2222)
            self.assertEqual(timeouts["host-upgrade"], 1500)
            tokens = shlex.split(scripts["host-upgrade"])
            self.assertEqual(tokens[:-1], ["sudo", "-n", "env", "DEBIAN_FRONTEND=noninteractive", "sh", "-eu", "-c"])
            inner = tokens[-1]
            self.assertEqual(
                inner,
                vm.apt_update_retry_script("apt-get -o DPkg::Lock::Timeout=600 update")
                + "; apt-get -o DPkg::Lock::Timeout=600 -y upgrade",
            )
            stub_dir = root / "stubs"
            stub_dir.mkdir()
            sleep_log = root / "sleeps"
            apt_log = root / "apt-calls"
            (stub_dir / "sleep").write_text(f'#!/bin/sh\necho "$1" >> {shlex.quote(str(sleep_log))}\n')
            (stub_dir / "sleep").chmod(0o755)
            (stub_dir / "apt-get").write_text(
                "#!/bin/sh\n"
                f'printf "%s\\n" "$*" >> {shlex.quote(str(apt_log))}\n'
                'case " $* " in\n'
                '  *" update "*)\n'
                '    n=$(cat "$COUNT_FILE" 2>/dev/null || echo 0)\n'
                '    n=$((n + 1))\n'
                '    echo "$n" > "$COUNT_FILE"\n'
                '    if [ "$n" -le "$FAIL_TIMES" ]; then exit "$FAIL_CODE"; fi\n'
                '    ;;\n'
                'esac\n'
            )
            (stub_dir / "apt-get").chmod(0o755)
            env_base = {**os.environ, "PATH": f"{stub_dir}:{os.environ['PATH']}"}
            for fail_times, want_code, want_retrying, want_sleeps, want_apt_calls in (
                (2, 0, 2, ["10", "20"], 4),
                (99, 100, 4, ["10", "20", "40", "60"], 5),
            ):
                with self.subTest(fail_times=fail_times):
                    for path in (sleep_log, apt_log, root / "count"):
                        path.unlink(missing_ok=True)
                    result = subprocess.run(
                        ["sh", "-eu", "-c", inner],
                        env={**env_base, "COUNT_FILE": str(root / "count"),
                             "FAIL_TIMES": str(fail_times), "FAIL_CODE": "100"},
                        capture_output=True, text=True, timeout=10,
                    )
                    self.assertEqual(result.returncode, want_code)
                    lines = result.stdout.splitlines()
                    self.assertEqual(sum("retrying" in line for line in lines), want_retrying)
                    self.assertEqual(sleep_log.read_text().splitlines(), want_sleeps)
                    apt_calls = apt_log.read_text().splitlines()
                    self.assertEqual(len(apt_calls), want_apt_calls)
                    if want_code == 0:
                        self.assertEqual(apt_calls[-1], "-o DPkg::Lock::Timeout=600 -y upgrade")
                    else:
                        self.assertTrue(all("upgrade" not in call for call in apt_calls))
                        self.assertIn("attempt 5/5 (exit 100)", lines[-1])

    def test_boot_diagnostic_lines_are_extracted_redacted_and_bounded(self):
        mark = vm.BOOT_DIAGNOSTIC_MARK
        serial = "\r\n".join([
            "[    1.0] kernel noise",
            f"{mark} t=20.50 sshd-socket: ssh.socket/ssh.service active: active active",
            f"junk{mark} t=20.50 journal-sshd: drop super-secret from 10.0.2.2",
            f"{mark} t=20.50 system: ssh-ed25519 AAAAC3Nza fake-key-line",
            "[   21.0] more kernel noise",
        ])
        lines = vm.boot_diagnostic_lines(serial, ["super-secret"])
        self.assertEqual(lines, [
            f"{mark} t=20.50 sshd-socket: ssh.socket/ssh.service active: active active",
            f"{mark} t=20.50 journal-sshd: drop [private value withheld] from 10.0.2.2",
            "[key material withheld]"])
        many = "\n".join(f"{mark} t=1 system: line {number}" for number in range(vm.BOOT_DIAGNOSTIC_MAX_LINES + 50))
        kept = vm.boot_diagnostic_lines(many, [])
        self.assertEqual(len(kept), vm.BOOT_DIAGNOSTIC_MAX_LINES)
        self.assertTrue(kept[-1].endswith(f"line {vm.BOOT_DIAGNOSTIC_MAX_LINES + 49}"))
        self.assertEqual(vm.boot_diagnostic_lines("no blocks here\n", []), [])

    def test_readiness_failure_copies_redacted_guest_diagnostics_to_the_log(self):
        import subprocess
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root, "operator")
            run.values = ["super-secret"]
            run.active = vm.Guest(root, 2222, root / "ssh_config", "127.0.0.1", ["ssh"])
            (root / "serial.log").write_text(
                f"{vm.BOOT_DIAGNOSTIC_MARK} t=60.10 sshd-settings: persourcepenalties yes super-secret\n")
            qemu = Mock()
            qemu.poll.return_value = None
            notes = []
            run.note = notes.append
            with patch.object(vm.subprocess, "Popen", return_value=qemu), \
                    patch.object(vm.subprocess, "run", side_effect=subprocess.TimeoutExpired(["ssh"], 10, stderr=b"")), \
                    patch.object(vm.time, "sleep"), \
                    patch.object(vm.time, "monotonic", side_effect=[0, 1, vm.SSH_READINESS_SECONDS]), \
                    self.assertRaises(vm.ReadinessTimeout):
                run.launch()
            joined = notes[-1]
            self.assertTrue(joined.startswith(f"Guest-side boot diagnostics from {root.name}: 1 lines\n"))
            self.assertIn("persourcepenalties yes [private value withheld]", joined)
            self.assertNotIn("super-secret", joined)

    def test_readiness_failure_without_guest_diagnostics_says_so(self):
        import subprocess
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root, "operator")
            run.active = vm.Guest(root, 2222, root / "ssh_config", "127.0.0.1", ["ssh"])
            qemu = Mock()
            qemu.poll.return_value = None
            notes = []
            run.note = notes.append
            with patch.object(vm.subprocess, "Popen", return_value=qemu), \
                    patch.object(vm.subprocess, "run", side_effect=subprocess.TimeoutExpired(["ssh"], 10, stderr=b"")), \
                    patch.object(vm.time, "sleep"), \
                    patch.object(vm.time, "monotonic", side_effect=[0, 1, vm.SSH_READINESS_SECONDS]), \
                    self.assertRaises(vm.ReadinessTimeout):
                run.launch()
            self.assertTrue(notes[-1].endswith("0 lines (the guest wrote none)"))

    def test_serial_failure_still_stops_other_guest(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root / "missing-logs", "recovery")
            processes = []
            for name in ("feature-a", "feature-b"):
                guest_dir = root / name
                guest_dir.mkdir()
                (guest_dir / "serial.log").write_text("boot")
                process = Mock()
                processes.append(process)
                run.guests.append(vm.Guest(guest_dir, 22, guest_dir / "ssh_config", "127.0.0.1", [], process))
            with patch.object(run, "diagnostics"):
                self.assertEqual(run.stop_vms(), ["QEMU/serial", "QEMU/serial"])
            for process in processes:
                process.wait.assert_called_once()
            self.assertEqual(run.guests, [])


class RebootMeasurementTests(unittest.TestCase):
    COORDINATOR, OPENER = "foundry-admission-i.service", "foundry-admission-open-i.service"
    WORKLOADS = ["foundry-app-a-http@1.service", "foundry-app-a-relay@1.service"]

    def state(self, boot="boot-1", health="200", invocation="1", *, coordinator=("active", "exited", "success"),
              opener="success", active=("active", "active"), enabled="enabled", public="http 301 https://app.invalid/\nhttps 200",
              opener_invocation=None):
        rows = [f"Id={self.COORDINATOR}\nActiveState={coordinator[0]}\nSubState={coordinator[1]}\nResult={coordinator[2]}\n"
                f"InvocationID=c{invocation}\nUnitFileState=enabled",
                f"Id={self.OPENER}\nActiveState=inactive\nSubState=dead\nResult={opener}\n"
                f"InvocationID={'o' + invocation if opener_invocation is None else opener_invocation}\nUnitFileState=enabled"]
        rows += [f"Id={unit}\nActiveState={state}\nSubState=running\nResult=success\nInvocationID=w{index}{invocation}\n"
                 f"UnitFileState={enabled}" for index, (unit, state) in enumerate(zip(self.WORKLOADS, active))]
        return ("=== boot ===\n" + boot + "\n=== systemd ===\nsystemd 255 (255.4)\n=== health ===\n" + health
                + "\n=== public ===\n" + public + "\n=== units ===\n" + "\n\n".join(rows) + "\n")

    JOURNAL = "=== coordinator ===\nStarted coordinator\n=== opener ===\nStarted opener\n=== jobs ===\nNo jobs.\n=== failed ===\n0 loaded units listed.\n"

    def check(self, after, journal=None, before=None):
        vm.check_reboot(vm.reboot_state(before or self.state()), vm.reboot_state(after), journal or self.JOURNAL,
                        coordinator=self.COORDINATOR, opener=self.OPENER, workloads=self.WORKLOADS)

    def test_state_parses_boot_health_and_every_unit(self):
        state = vm.reboot_state(self.state())
        self.assertEqual((state["boot_id"], state["health"]), ("boot-1", "200"))
        self.assertEqual(set(state["units"]), {self.COORDINATOR, self.OPENER, *self.WORKLOADS})
        self.assertEqual(state["units"][self.WORKLOADS[0]]["InvocationID"], "w01")
        self.assertIn(shlex.quote(self.WORKLOADS[0]), vm.reboot_state_command([self.COORDINATOR, *self.WORKLOADS], "app.invalid"))

    def test_a_clean_new_boot_passes(self):
        self.check(self.state("boot-2", invocation="2"))

    def test_predicates_reject_the_first_failure(self):
        cases = (
            ("boot ID did not change", self.state("boot-1", invocation="2")),
            ("coordinator", self.state("boot-2", invocation="2", coordinator=("failed", "failed", "exit-code"))),
            ("did not run with Result=success", self.state("boot-2", invocation="2", opener="exit-code")),
            ("did not run with Result=success", self.state("boot-2", invocation="2", opener_invocation="")),
            ("nginx answers differently", self.state("boot-2", invocation="2", public="http 503 \nhttps 503")),
            ("nginx answers differently", self.state("boot-2", invocation="2", public="")),
            ("not active", self.state("boot-2", invocation="2", active=("active", "inactive"))),
            ("no new InvocationID", self.state("boot-2", invocation="1")),
            ("does not serve", self.state("boot-2", invocation="2", health="000")),
        )
        for message, after in cases:
            with self.subTest(message=message), self.assertRaisesRegex(vm.Failure, message):
                self.check(after)
        with self.assertRaisesRegex(vm.Failure, "feature_runtime_refused"):
            self.check(self.state("boot-2", invocation="2"),
                       self.JOURNAL.replace("Started coordinator", "feature_runtime_refused: boot: network_backend_alive"))

    def test_baseline_needs_serving_and_an_enabled_active_workload(self):
        vm.check_reboot_baseline(vm.reboot_state(self.state()), self.WORKLOADS)
        for message, before in (("did not serve", self.state(health="503")),
                                ("no enabled workload", self.state(enabled="disabled")),
                                ("not active", self.state(active=("active", "failed")))):
            with self.subTest(message=message), self.assertRaisesRegex(vm.Failure, message):
                vm.check_reboot_baseline(vm.reboot_state(before), self.WORKLOADS)

    def test_status_with_a_coordinator_problem_is_rejected(self):
        vm.check_reboot_status({"state": {}, "problems": [{"code": "other"}]})
        with self.assertRaisesRegex(vm.Failure, "boot_coordinator_failed"):
            vm.check_reboot_status({"problems": [{"code": "boot_coordinator_failed", "instance_id": "i"}]})

    def run_reboot(self, states, journal=None, reserved="8080,55432,56379\n"):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            run = vm.Run(root, root, "operator")
            run.mode = "feature"
            qemu = Mock()
            run.active = vm.Guest(root, 2222, root / "ssh_config", "127.0.0.1", ["ssh"], qemu)
            order, snapshots = [], list(states)
            def remote(name, command, **kwargs):
                order.append(name)
                if name.endswith("-units") and name != "reboot-journal-units":
                    return 0, snapshots.pop(0)
                if name == "reboot-reserved-ports":
                    return 0, reserved
                return 0, journal or self.JOURNAL if name == "reboot-journal-units" else "running\n"
            def healthy(label, version):
                order.append("healthy-" + label)
                return {"state": {"status": "healthy"}}
            run.note = order.append
            with patch.object(run, "remote", side_effect=remote), patch.object(run, "launch", side_effect=lambda: order.append("launch")), \
                    patch.object(vm.subprocess, "run", side_effect=lambda argv, **_: order.append("reboot:" + argv[-1])), \
                    patch("services.admission_units", return_value=(self.COORDINATOR, self.OPENER)):
                try:
                    run.reboot_serving(healthy, "version", self.WORKLOADS, "i", "app.invalid")
                finally:
                    qemu.wait.assert_called_once()
            return order

    def test_reboot_follows_the_baseline_and_runs_no_management_action_before_the_checks(self):
        order = self.run_reboot([self.state(), self.state("boot-2", invocation="2")])
        steps = [name for name in order if name in ("reboot-before-units", "reboot:sudo -n systemctl reboot", "launch",
                 "reboot-settle", "reboot-after-units", "reboot-journal-units", "healthy-reboot")]
        self.assertEqual(steps, ["reboot-before-units", "reboot:sudo -n systemctl reboot", "launch", "reboot-settle",
                                 "reboot-after-units", "reboot-journal-units", "healthy-reboot"])
        self.assertLess(order.index("reboot-journal-units"), order.index("healthy-reboot"))
        self.assertTrue(any(line.startswith("PASS real reboot: feature instance came up by itself") for line in order))

    def test_a_database_port_that_is_not_reserved_after_the_boot_fails_the_step(self):
        with self.assertRaisesRegex(vm.Failure, "not reserved after a reboot"):
            self.run_reboot([self.state(), self.state("boot-2", invocation="2")], reserved="8080\n")

    def test_an_unchanged_boot_id_fails_the_step_before_status_is_consulted(self):
        with self.assertRaisesRegex(vm.Failure, "boot ID did not change"):
            self.run_reboot([self.state(), self.state("boot-1", invocation="2")])

    def test_the_step_runs_last_and_only_for_the_feature_instance(self):
        import inspect
        source = inspect.getsource(vm.Run.operator)
        self.assertIn('if self.mode == "feature":\n            self.reboot_serving(', source)
        self.assertLess(source.index('"tools-apply"'), source.index("self.reboot_serving("))
        self.assertLess(source.index("real CLI bootstrap, rebuilt releases"), source.index("self.reboot_serving("))

    def test_a_connection_to_another_site_stays_open_from_before_the_first_deploy_until_the_reboot(self):
        import inspect
        source = inspect.getsource(vm.Run.operator)
        steps = ['self.remote("open-connection",', 'invoke("deploy", "deploy", label=f"deploy-{number}"',
                 'invoke("deploy", "tools-apply"', 'self.remote("open-connection-held",', "self.reboot_serving("]
        self.assertEqual(sorted(steps, key=source.index), steps)
        for script in (vm.OPEN_CONNECTION, vm.OPEN_CONNECTION_HELD):
            subprocess.run(["sh", "-n", "-c", script], check=True)
