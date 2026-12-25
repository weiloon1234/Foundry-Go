"""Acceptance entrypoint selection without Docker or host mutations."""
import importlib.util
import io
import multiprocessing
import os
import signal
import tarfile
from contextlib import ExitStack
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import unittest
from unittest.mock import Mock, patch

import acceptance_host
import acceptance_nginx
import acceptance_support
import build_acceptance
from test_contracts import fixture

# Stand-ins for the only two programs through which the runner reaches containers.
DOCKER = r"""#!/usr/bin/env bash
printf '%s\n' "${*//$'\n'/ }" >>"$STUB/calls"
case "$1 $2" in
  'create --platform') printf '%s\n' "$6" >>"$STUB/containers" ;;
  'container ls') cat "$STUB/containers" ;;
  'inspect --format') if [[ -e "$STUB/stopped-$4" ]]; then echo false; else echo true; fi ;;
  'stop --time') : >"$STUB/stopped-$4" ;;
  'exec --env-file') grep '_BUCKET=' "$3" >>"$STUB/buckets" ;;
esac
if [[ -n "$STUB_HANG" && "$*" == *"$STUB_HANG"* ]]; then : >"$STUB/hanging"; sleep 60; fi
[[ -z "$STUB_FAIL" || "$*" != *"$STUB_FAIL"* ]] || exit 7
"""
PYTHON = r"""#!/usr/bin/env bash
printf 'python3 %s\n' "$*" >>"$STUB/calls"
case "$2" in
  s3-image) echo stub/s3@sha256:0 ;;
  ca) : >"$3/public.crt"; : >"$3/private.key" ;;
  create-host) printf '%s\n' "$6" >>"$STUB/containers" ;;
esac
"""


class AcceptanceRunnerTests(unittest.TestCase):
    """The complete run_acceptance.sh against stand-ins for docker and python3."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        for name, source in (("docker", DOCKER), ("python3", PYTHON)):
            program = self.root / "bin" / name
            program.parent.mkdir(exist_ok=True)
            program.write_text(source)
            program.chmod(0o755)
        (self.root / "app.tar.gz").touch()

    def start(self, *flags, fail="", hang=""):
        for name in ("calls", "containers", "buckets"):
            (self.root / name).write_text("")
        self.logs = self.root / "logs"
        shutil.rmtree(self.logs, ignore_errors=True)
        runner = Path(__file__).resolve().with_name("run_acceptance.sh")
        return subprocess.Popen(
            ["bash", str(runner), "--ubuntu", "24.04", "--platform", "linux/amd64", "--archive", str(self.root / "app.tar.gz"),
             "--framework-root", str(runner.parents[3]), *flags],
            env={**os.environ, "PATH": str(self.root / "bin") + os.pathsep + os.environ["PATH"], "STUB": str(self.root),
                 "STUB_FAIL": fail, "STUB_HANG": hang, "ACCEPTANCE_LOG_DIR": str(self.logs)},
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, start_new_session=True)

    def finish(self, process):
        output, _ = process.communicate(timeout=60)
        self.assertEqual(sorted((self.root / "containers").read_text().split()), self.removed(), output)
        self.assertFalse(list(self.logs.glob(".private-*")), "Private inputs must not outlive the run")
        return output

    def calls(self):
        return (self.root / "calls").read_text().splitlines()

    def removed(self):
        return sorted(line.split()[-1] for line in self.calls() if line.startswith("rm -f -v "))

    def phases(self):
        """Every phase as [host, driver, arguments...], per host in the order in which it ran."""
        hosts = {}
        for line in self.calls():
            words = line.split()
            if words[0] == "exec" and "/verification/deploy/tests/acceptance_phase.py" in words:
                name = words[3].rsplit("-", 1)[0].removeprefix("foundry-")
                script, *arguments = words[words.index("/verification/deploy/tests/acceptance_phase.py") + 1:]
                hosts.setdefault(name, []).append([Path(script).stem.removeprefix("acceptance_"), *arguments])
        return hosts

    def names(self):
        """The phases without the arguments that every run shares."""
        shared = {"--archive", "/var/lib/foundry-acceptance-f4a/input.tar.gz", "--redis-source", "/verification/foundry-go"}
        return {host: [" ".join(word for word in phase if word not in shared) for phase in phases]
                for host, phases in self.phases().items()}

    def upgrade_flags(self):
        tools = self.root / "github.com/weiloon1234/!foundry-!go@v0.56.0/tools/deploy"
        tools.mkdir(parents=True, exist_ok=True)
        (tools / "protocol.json").touch()
        return "--foreign", "--upgrade", "--tools-root", str(tools)

    def test_fresh_run_divides_every_phase_between_two_hosts(self):
        process = self.start("--fresh")
        output = self.finish(process)
        self.assertEqual(process.returncode, 0, output)
        self.assertIn("PASS all acceptance phases", output)
        self.assertEqual(self.names(), {
            "host-a": ["foreign baseline --mode fresh", "host", "roles", "backup", "foreign verify",
                       "recover source", "recover unchanged"],
            "rehearsal": ["recover rehearsal"], "takeover": ["recover takeover"],
            "host-b": ["foreign baseline --mode fresh", "host --install-only", "package_upgrade", "capacity",
                       "backup", "nginx --rounds 1", "edge", "uploads", "foreign verify"]})
        self.assertRegex(output, r"(?m)^Passed a host in \d+s$")

    def test_upgrade_precedes_every_other_phase_on_both_hosts(self):
        process = self.start(*self.upgrade_flags())
        output = self.finish(process)
        self.assertEqual(process.returncode, 0, output)
        names = self.names()
        old = "--tools-root /verification/old-deploy"
        for host, first in (("host-a", "host --after-upgrade"), ("host-b", "host --after-upgrade --install-only")):
            self.assertEqual(names[host][:4], ["foreign baseline --mode foreign", "host --prepare-upgrade " + old,
                                               "upgrade " + old, first])
        self.assertEqual(names["host-a"][4:], ["roles", "backup", "foreign verify", "recover source", "recover unchanged"])
        # Replaced PostgreSQL packages are a fresh-host exercise.
        self.assertEqual(names["host-b"][4:], ["capacity --after-upgrade", "backup", "nginx --rounds 1", "edge", "uploads", "foreign verify"])

    def test_feature_run_recovers_the_host_whose_releases_were_removed(self):
        process = self.start("--fresh", "--feature-preview")
        output = self.finish(process)
        self.assertEqual(process.returncode, 0, output)
        self.assertEqual(self.names(), {
            "host-a": ["foreign baseline --mode fresh", "feature changes", "foreign verify"],
            "host-b": ["foreign baseline --mode fresh", "dns", "feature removal", "feature_recovery source", "foreign verify"],
            "takeover": ["feature_recovery target-plan", "feature_recovery takeover --old-server-stopped"]})
        calls = self.calls()
        stopped = next(index for index, line in enumerate(calls) if line.startswith("stop --time") and "host-b" in line)
        planned = next(index for index, line in enumerate(calls) if "target-plan" in line and "acceptance_phase.py" in line)
        applied = next(index for index, line in enumerate(calls) if "--old-server-stopped" in line)
        self.assertLess(planned, stopped)
        self.assertLess(stopped, applied)

    def test_hosts_share_no_bucket(self):
        self.assertEqual(self.finish(self.start("--fresh")).count("Failed"), 0)
        buckets = {}
        for line in (self.root / "buckets").read_text().split():
            name, _, value = line.partition("=")
            buckets.setdefault(name, set()).add(value)
        self.assertEqual({name: len(values) for name, values in buckets.items()},
                         {"ACCEPTANCE_APP_BUCKET": 2, "ACCEPTANCE_BACKUP_BUCKET": 2})

    def test_failed_phase_ends_its_host_with_foreign_evidence_and_leaves_the_other_running(self):
        process = self.start("--fresh", fail="acceptance_capacity.py")
        output = self.finish(process)
        self.assertEqual(process.returncode, 7, output)
        self.assertRegex(output, r"(?m)^Failed b capacity after \d+s, exit=7$")
        self.assertNotIn("PASS all", output)
        names = self.names()
        self.assertEqual(names["host-b"][-1], "capacity")
        self.assertEqual(names["takeover"], ["recover takeover"], "The other host must finish its phases")
        evidence = [line for line in self.calls() if line.endswith("acceptance_foreign.py verify") and "acceptance_phase.py" not in line]
        self.assertEqual(len(evidence), 1)
        self.assertIn("foundry-host-b-", evidence[0])
        self.assertTrue((self.logs / "b-foreign-final-on-failure.log").is_file())

    def test_interrupted_run_removes_its_containers_without_waiting_for_the_phases(self):
        process = self.start("--fresh", hang="acceptance_nginx.py")
        self.addCleanup(lambda: process.poll() is None and os.killpg(process.pid, signal.SIGKILL))
        deadline = time.monotonic() + 30
        while not (self.root / "hanging").exists():
            self.assertLess(time.monotonic(), deadline, "The phase never started")
            time.sleep(.02)
        began = time.monotonic()
        process.send_signal(signal.SIGTERM)
        process.wait(timeout=20)
        self.assertEqual(process.returncode, 143)
        self.assertLess(time.monotonic() - began, 15)
        self.assertEqual(sorted((self.root / "containers").read_text().split()), self.removed())
        # The stand-in keeps the output open for as long as it sleeps.
        os.killpg(process.pid, signal.SIGKILL)
        process.stdout.close()


class AcceptanceWiringTests(unittest.TestCase):
    def test_every_instance_is_watched_at_the_same_time_in_a_process_of_its_own(self):
        import release
        together = multiprocessing.get_context("fork").Barrier(3)

        def ready(host, entry, timeout):
            self.assertEqual(timeout, 7)
            together.wait(10)
            return entry != "failing"

        host = Mock()
        host.read_registry.return_value = {"instances": {"one": "ready", "two": "failing", "three": "ready"}}
        with patch.object(release, "ready", ready):
            self.assertEqual(acceptance_support.unready_instances(host, timeout=7), ["two"])

    def test_container_builder_uses_the_daemon_and_keeps_every_input(self):
        execute = Mock(return_value='built')
        run = build_acceptance.daemon_builder(execute)
        self.assertEqual('', run(['docker', 'buildx', 'create', '--name', 'owned', '--driver', 'docker-container']))
        self.assertEqual('', run(['docker', 'buildx', 'rm', 'owned']))
        execute.assert_not_called()
        inputs = ['--label', 'owner=fixture', '--build-arg', 'GO_VERSION=1', '-f', 'builder.Dockerfile', '-t', 'image:tag', 'docker']
        self.assertEqual('built', run(['docker', 'buildx', 'build', '--platform', 'linux/amd64', '--builder', 'owned', '--load', *inputs],
                                      capture=False))
        execute.assert_called_once_with(['docker', 'build', '--platform', 'linux/amd64', *inputs], capture=False)
        for args in (['docker', 'buildx', 'ls', '--format', '{{.Name}}'], ['docker', 'run', 'image'], ['git', 'status']):
            run(args)
            self.assertEqual(args, execute.call_args.args[0])

    def test_rehearsal_overlay_provisions_uploads_and_two_private_copy_bindings(self):
        from test_local import cli
        import rehearsal
        from runtime_config import service_secret_requirements
        from topology import parse_profile
        import uploads
        before = {path: path.read_bytes() for path in (build_acceptance.FIXTURE / 'deploy').rglob('*.json')}
        project, profile = build_acceptance.fixture_profile(cli, 'arm64', 'acceptance-run')
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            shutil.copytree(build_acceptance.FIXTURE / 'deploy', root / 'deploy')
            build_acceptance.prepare_rehearsal(root, profile)
            actual_project, actual_profile, topology, _, _ = rehearsal.inputs(root, 'acceptance-run', None)
            self.assertEqual(actual_project, project)
            self.assertEqual(actual_profile, profile)
            parsed = parse_profile(profile, topology)
            self.assertEqual(dict(parsed.placement), {'http': 1, 'relay': 2})
            self.assertEqual(topology.schema, 2)
            self.assertIn('/acceptance/resources/{resource}/media', profile['uploads']['routes'])
            minimum = uploads.minimum_bytes(profile['uploads'])
            for name, quota in profile['uploads']['pools'].items():
                factor = len(topology.roles) if name in ('attachment', 'staging') else 1
                self.assertGreater(quota, minimum[name] * factor + (2 << 20))
            path = root / '.deploy/rehearsal-bindings.json'
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)
            bindings = json.loads(path.read_text())
            requirements = service_secret_requirements(topology, parsed, {})
            self.assertEqual(set(bindings['configuration']), {row['key'] for row in requirements})
            self.assertEqual(len(set(bindings['configuration'].values())), 2)
            self.assertTrue(all(bindings['configuration'].values()))
            self.assertEqual(bindings['allow_single_request_conditions'], ['attachments'])
            config = {'app': {'services': {'storage': {'disks': {'attachments': {'driver': 'r2'}}}}}}
            rehearsal.validate_bindings(bindings, profile['environment'], config)
            for path in (root / 'deploy/environments').glob('*.json'):
                if path.name != 'acceptance-run.json':
                    self.assertEqual(path.read_bytes(), before[build_acceptance.FIXTURE / 'deploy/environments' / path.name])
        self.assertEqual(before, {path: path.read_bytes() for path in before})

    def test_builder_refuses_existing_app_root_output_before_building(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            output = root / 'app-root.txt'
            output.write_text('keep')
            with patch.object(importlib.util, 'spec_from_file_location') as load, self.assertRaises(ValueError):
                build_acceptance.build_fixture('arm64', root / 'archive.txt', app_root_file=output)
            load.assert_not_called()
            self.assertEqual(output.read_text(), 'keep')

    def test_fixture_builder_selects_rehearsal_profile_without_changing_existing_profile(self):
        from test_local import cli
        files = sorted((build_acceptance.FIXTURE / 'deploy').rglob('*.json'))
        before = {path: path.read_bytes() for path in files}
        project, selected = build_acceptance.fixture_profile(cli, 'arm64', 'acceptance-lab')
        self.assertEqual(selected, json.loads(before[build_acceptance.FIXTURE / 'deploy/environments/acceptance-lab.json']))
        self.assertEqual(project, json.loads(before[build_acceptance.FIXTURE / 'deploy/project.json']))
        _, existing = build_acceptance.fixture_profile(cli, 'amd64', 'acceptance')
        self.assertEqual(existing['environment'], 'acceptance')
        self.assertEqual(existing['architecture'], 'amd64')
        self.assertIsNone(existing['host']['host_id'])
        with self.assertRaisesRegex(ValueError, 'architecture must match'):
            build_acceptance.fixture_profile(cli, 'amd64', 'acceptance-lab')
        self.assertEqual(before, {path: path.read_bytes() for path in files})

    def test_fixture_builder_refuses_unknown_environment_before_reading_files(self):
        cli = Mock()
        for environment in ('production', '../acceptance'):
            with self.subTest(environment=environment), self.assertRaises(ValueError):
                build_acceptance.fixture_profile(cli, 'arm64', environment)
        cli.read_json.assert_not_called()

    def test_upgrade_preparation_activates_only_first_instance_via_installed_launcher(self):
        import acceptance_backup
        with tempfile.TemporaryDirectory() as directory, ExitStack() as stack:
            root = Path(directory)
            (root / 'server').mkdir()
            (root / 'server/manage.py').touch()
            (root / 'protocol.json').touch()
            stack.enter_context(patch.object(acceptance_host.sys, 'argv', ['acceptance_host.py',
                '--archive', str(root / 'input.tar.gz'), '--prepare-upgrade', '--tools-root', str(root)]))
            stack.enter_context(patch.object(acceptance_host, 'WORK', root / 'work'))
            instances = [fixture()[:2] for _ in range(3)]
            stack.enter_context(patch.object(acceptance_host, 'fixtures', return_value=instances))
            host = Mock()
            host.read_registry.return_value = None
            stack.enter_context(patch.object(acceptance_host, 'Host', return_value=host))
            for name in ('guard', 'atomic_write'):
                stack.enter_context(patch.object(acceptance_host, name))
            stack.enter_context(patch.object(acceptance_host, 'archive_contract', return_value=({}, {})))
            stack.enter_context(patch.object(acceptance_host, 'bootstrap_secrets',
                                           return_value={'app_storage': {'disks': {}}}))
            stack.enter_context(patch.object(acceptance_backup, 's3_settings', return_value={'app_bucket': 'owned'}))
            stack.enter_context(patch.object(acceptance_backup, 'rclone'))
            stack.enter_context(patch.object(acceptance_host, 'archive_for', return_value=root / 'bound.tar.gz'))
            stack.enter_context(patch.object(acceptance_host, 'digest', return_value='checksum'))
            prepare = stack.enter_context(patch.object(acceptance_host, 'prepare'))
            action = stack.enter_context(patch.object(acceptance_host, 'action'))
            renewal = stack.enter_context(patch.object(acceptance_host, 'certificate_renewal'))
            isolation = stack.enter_context(patch.object(acceptance_host, 'isolation'))
            metadata = stack.enter_context(patch("upgrades.protocol_metadata", return_value={"client": {"generation": 20}}))
            acceptance_host.main()
            prepare.assert_called_once()
            self.assertTrue(prepare.call_args.kwargs["baseline"])
            metadata.assert_called_once_with(root.resolve(), installed=True)
            self.assertEqual(instances[0], prepare.call_args.args[1])
            self.assertEqual(root.resolve(), prepare.call_args.kwargs['tools'])
            action.assert_called_once()
            self.assertEqual('activate', action.call_args.args[0])
            self.assertEqual(str(root / 'bound.tar.gz'), action.call_args.args[1]['archive'])
            renewal.assert_not_called()
            isolation.assert_not_called()

    def test_nginx_readiness_uses_the_deploy_body_contract(self):
        for body, expected in (({"ready": True}, True), ({"status": "ready"}, False),
                               ({"ready": "true"}, False), ({"status": "ready", "x": 1}, False),
                               ({"status": "starting"}, False)):
            with self.subTest(body=body), patch.object(acceptance_nginx, 'https_response',
                    return_value=(200, {acceptance_nginx.HEADER: 'owned'}, json.dumps(body).encode())):
                if expected:
                    self.assertEqual('owned', acceptance_nginx.http_readiness({'name': 'owned'}))
                else:
                    with self.assertRaises(AssertionError):
                        acceptance_nginx.http_readiness({'name': 'owned'})

    def test_prepare_genuine_v0641_baseline_and_current_candidate(self):
        import upgrades
        current = acceptance_host.TOOLS
        repo = current.parents[1]
        revision = "dd8db7bc"
        if subprocess.run(["git", "cat-file", "-e", revision + "^{commit}"], cwd=repo, capture_output=True).returncode:
            self.skipTest("Historical v0.64.1 Git object unavailable in this checkout")
        paths = ["protocol.json", "lib/*.py", "lib/*.json", "server/*.py", "server/templates/*", *upgrades.REHEARSAL_FILES]
        archive = subprocess.check_output(["git", "archive", revision, "--", *("tools/deploy/" + p for p in paths)], cwd=repo)
        with tempfile.TemporaryDirectory() as directory:
            with tarfile.open(fileobj=io.BytesIO(archive)) as files:
                files.extractall(directory, filter="data")
            old = Path(directory).resolve() / "tools/deploy"
            self.assertFalse((old / "lib/boot_admission.py").exists())
            spec = importlib.util.spec_from_file_location("v0641_upgrades", old / "lib/upgrades.py")
            old_reader = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(old_reader)
            for source, expected in ((old, old_reader.protocol_metadata(old)), (current, upgrades.protocol_metadata(current))):
                replies = [Mock(stdout='{"ok":true,"plan_token":"reviewed"}'), Mock(stdout='{"ok":true,"provisioning":"ready"}')]
                with self.subTest(source=source), patch.object(acceptance_host, "fixture_topology", return_value={}), \
                        patch.object(acceptance_host, "run", side_effect=replies) as run:
                    acceptance_host.prepare(None, fixture()[:2], tools=source, baseline=source == old)
                for call in run.call_args_list:
                    payload = json.loads(call.kwargs["input"])
                    self.assertEqual((payload["protocol"], payload["client"]), (expected["protocol"], expected["client"]))
            with self.assertRaises(upgrades.DeployError) as error:
                upgrades.protocol_metadata(old)
            self.assertEqual(error.exception.code, "tools_incomplete")

    def test_bootstrap_uses_explicit_bundle(self):
        project, profile, _ = fixture()
        replies = [
            subprocess.CompletedProcess([], 0, json.dumps({'ok': True, 'plan_token': 'reviewed'})),
            subprocess.CompletedProcess([], 0, json.dumps({'ok': True, 'provisioning': 'ready'})),
        ]
        with patch.object(acceptance_host, 'fixture_topology', return_value={
                'schema': 1, 'roles': [{'name': 'http'}]}), \
                patch.object(acceptance_host, 'run', side_effect=replies) as run, \
                patch('upgrades.protocol_metadata', return_value={'client': {'generation': 20}}):
            acceptance_host.prepare(None, (project, profile), {'configuration': {}},
                                    tools=Path('/verification/old-deploy'))
        self.assertEqual([call.args[0][2] for call in run.call_args_list],
                         ['bootstrap-plan', 'bootstrap-apply'])
        for call in run.call_args_list:
            self.assertEqual(call.args[0][1], '/verification/old-deploy/server/manage.py')
        self.assertEqual(json.loads(run.call_args_list[1].kwargs['input'])['plan_token'], 'reviewed')
        self.assertEqual(20, json.loads(run.call_args_list[1].kwargs['input'])['client']['generation'])

    def test_private_proxy_is_scoped_to_acceptance_builder_only(self):
        execute = Mock(return_value='ok')
        snapshot, proxy = Path('/snapshot'), Path('/private/proxy')
        run = build_acceptance.acceptance_execute(execute, snapshot, proxy)
        run(['git', '-C', str(snapshot), 'status', '--porcelain'])
        self.assertEqual(['git', '-C', str(build_acceptance.FIXTURE), 'status', '--porcelain'],
                         execute.call_args.args[0])
        for args in (['docker', 'info'], ['docker', 'run', 'image', 'bash', '-c', 'cleanup'],
                     ['git', '-C', '/other', 'status']):
            run(args)
            self.assertEqual(args, execute.call_args.args[0])
        run(['docker', 'run', '--rm', 'image', 'bash', '/foundry-deploy/local/build.sh'], capture=False)
        args = execute.call_args.args[0]
        self.assertIn('type=bind,src=/private/proxy,dst=/acceptance-proxy,readonly', args)
        self.assertIn('GONOSUMDB=' + build_acceptance.MODULE, args)
        self.assertIn('GOSUMDB=sum.golang.org', args)
        self.assertEqual(['image', 'bash', '/foundry-deploy/local/build.sh'], args[-3:])
        self.assertEqual({'capture': False}, execute.call_args.kwargs)

    def test_builder_refuses_existing_archive_path_file_before_docker(self):
        with tempfile.TemporaryDirectory() as temporary:
            destination = Path(temporary) / 'archive.txt'
            destination.write_text('retained')
            with patch.object(importlib.util, 'spec_from_file_location') as load, \
                    self.assertRaisesRegex(ValueError, 'never overwritten'):
                build_acceptance.build_fixture('arm64', destination)
            load.assert_not_called()
            self.assertEqual(destination.read_text(), 'retained')

    def test_builder_refuses_dangling_archive_path_symlink(self):
        with tempfile.TemporaryDirectory() as temporary:
            destination = Path(temporary) / 'archive.txt'
            target = Path(temporary) / 'missing'
            destination.symlink_to(target)
            with patch.object(importlib.util, 'spec_from_file_location') as load, \
                    self.assertRaisesRegex(ValueError, 'never overwritten'):
                build_acceptance.build_fixture('arm64', destination)
            load.assert_not_called()
            self.assertFalse(target.exists())

    def test_builder_requires_existing_parent_before_docker(self):
        with tempfile.TemporaryDirectory() as temporary:
            destination = Path(temporary) / 'missing/archive.txt'
            with patch.object(importlib.util, 'spec_from_file_location') as load, \
                    self.assertRaisesRegex(ValueError, 'existing parent'):
                build_acceptance.build_fixture('arm64', destination)
            load.assert_not_called()



if __name__ == '__main__':
    unittest.main()
