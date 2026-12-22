"""Acceptance entrypoint selection without Docker or host mutations."""
import importlib.util
import io
import tarfile
from contextlib import ExitStack
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, patch

import acceptance_host
import acceptance_nginx
import build_acceptance
from test_contracts import fixture


class AcceptanceWiringTests(unittest.TestCase):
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

    def test_upgrade_precedes_ordinary_host_exercises(self):
        runner = Path(__file__).with_name('run_acceptance.sh').read_text()
        phases = runner[runner.index('phase foreign-baseline '):runner.index('# Set before invocation:')]
        ordinary = ['foreign-baseline', 'host', 'roles', 'capacity', 'backup', 'nginx', 'edge', 'uploads']
        for enabled, expected in ((0, ordinary), (1, [ordinary[0], 'upgrade-prepare', 'upgrade',
                                                    *ordinary[1:]])):
            with self.subTest(upgrade=enabled):
                result = subprocess.run(['bash', '-c',
                    'set -eu\nphase() { echo "$*"; }\nmode=foreign\nfeature_preview=0\nupgrade=' + str(enabled) + '\n' + phases],
                    capture_output=True, text=True, check=True, timeout=5)
                calls = [line.split() for line in result.stdout.splitlines()]
                self.assertEqual(expected, [call[0] for call in calls])
                for call in calls:
                    if call[0] == 'host':
                        self.assertEqual(bool(enabled), '--after-upgrade' in call)
                    if call[0] == 'upgrade-prepare':
                        self.assertIn('--prepare-upgrade', call)
                        self.assertIn('--tools-root', call)
                    if '/verification/old-deploy' in call:
                        self.assertIn(call[0], ('upgrade-prepare', 'upgrade'))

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

    def test_package_upgrade_runs_permanently_in_fresh_mode_only(self):
        runner = Path(__file__).with_name('run_acceptance.sh').read_text()
        self.assertIn('acceptance_package_upgrade.py', runner)
        self.assertNotIn('FOUNDRY_ACCEPTANCE_PACKAGE_MEASURE', runner)
        phases = runner[runner.index('phase foreign-baseline '):runner.index('# Set before invocation:')]
        foreign_expected = ['foreign-baseline', 'host', 'roles', 'capacity', 'backup', 'nginx', 'edge', 'uploads']
        fresh_expected = ['foreign-baseline', 'host', 'package-upgrade', 'roles', 'capacity', 'backup', 'nginx', 'edge', 'uploads']
        for mode, expected in (('foreign', foreign_expected), ('fresh', fresh_expected)):
            with self.subTest(mode=mode):
                script = (
                    'set -eu\nphase() { echo "$*"; }\n'
                    f'mode={mode}\nfeature_preview=0\nupgrade=0\n'
                    + phases
                )
                result = subprocess.run(['bash', '-c', script], capture_output=True, text=True, check=True, timeout=5)
                calls = [line.split() for line in result.stdout.splitlines()]
                self.assertEqual(expected, [call[0] for call in calls])
                if mode == 'fresh':
                    phase_call = next(call for call in calls if call[0] == 'package-upgrade')
                    self.assertIn('/verification/deploy/tests/acceptance_package_upgrade.py', phase_call)


if __name__ == '__main__':
    unittest.main()
