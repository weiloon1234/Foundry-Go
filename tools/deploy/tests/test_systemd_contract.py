"""Real manager/kernel contracts. Opt in as root with FOUNDRY_REAL_SYSTEMD=1.

Only probe-owned runtime units are changed. No Redis, app archive, or Go build is
needed. The in-memory state and role binding isolate deployment metadata; command
results, process inspection, cgroups, and all property parsers remain real.
"""
import os
from pathlib import Path
from types import SimpleNamespace
import signal
import socket
import sys
import tempfile
import time
import unittest
from unittest.mock import patch
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'lib'))
import backup
import capacity
from contracts import DeployError, UnitIdentity
from host import Host
import packages
import redis_acl
import release
import report
import services


TEMPLATES = Path(__file__).resolve().parents[1] / 'server/templates'
SCRIPT = Path(__file__).resolve()
EXIT_PROPERTIES = ('LoadState,ActiveState,SubState,MainPID,ControlPID,ControlGroup,Slice,Job,'
                   'Result,ExecMainCode,ExecMainStatus,ExecMainPID,'
                   'ExecMainStartTimestampMonotonic,InvocationID')


class ProbeHost(Host):
    def __init__(self):
        super().__init__()
        self.state = {}

    def load_state(self, entry):
        return self.state


def probe(mode, directory):
    """Small real processes with file barriers instead of timing-dependent sleeps."""
    root = Path(directory)
    if mode in ('admission', 'preparation'):
        import admission
        from contracts import HelperInvocation, ProcessIdentity, UnitIdentity, read_json
        from host import Paths
        state = read_json(root / 'probe-identity.json')
        host = Host(Paths(root))
        store = admission.AdmissionStore(host, state['instance'])
        permit = (root / 'permit-id').read_text() if (root / 'permit-id').exists() else None
        invocation = os.environ['INVOCATION_ID']
        if mode == 'admission':
            process = release._process(Host(), str(os.getpid()))
            record = HelperInvocation(admission.boot_id(host), UnitIdentity(state['instance'], 'http', 1),
                                      ProcessIdentity(os.getpid(), int(process['start']), invocation),
                                      state['bundle'], state['spec'], state['resolution'], 1, None)
            try:
                store.admit(record, permit_id=permit)
            except DeployError:
                raise SystemExit(1) from None
        else:
            record = HelperInvocation.parse(read_json(store.runtime / 'admitted/http' / (invocation + '.json')))
            with store.preparation(record, permit_id=permit):
                (root / ('prepared-' + invocation)).touch()
        return
    if mode == 'bundle-readonly':
        plugin = root / 'view/plugin'
        assert (plugin / 'module.so').read_bytes() == b'module'
        assert (plugin / 'data.txt').read_bytes() == b'companion'
        for path in (plugin / 'module.so', plugin / 'data.txt', plugin / 'new-file'):
            try:
                path.write_bytes(b'forbidden')
            except OSError:
                continue
            raise SystemExit(25)
        (root / 'bundle-checked').touch()
        return
    if mode == 'artifact-view':
        plugin = root / 'view/config/plugin pack'
        assert (plugin / 'data.txt').read_bytes() == b'artifact content'
        (root / 'artifact-checked').touch()
        return
    if mode == 'restart':
        counter = root / 'starts'
        count = int(counter.read_text()) + 1 if counter.exists() else 1
        counter.write_text(str(count))
        if count == 1:
            raise SystemExit(23)
    if mode == 'numbered':
        root.mkdir(exist_ok=True)
        (root / 'identity').write_text(root.name)
    if mode == 'wait':
        (root / 'waiting').touch()
        while not (root / 'continue').exists():
            time.sleep(.02)
        return
    if mode == 'log':
        print(root.name, flush=True)
        (root / 'logged').touch()
        return
    if mode == 'forking':
        read_fd, write_fd = os.pipe()
        if os.fork():
            os.close(write_fd)
            os.read(read_fd, 1)
            return
        os.close(read_fd)
        os.setsid()
        (root / 'daemon.pid').write_text(str(os.getpid()))
        os.write(write_fd, b'1')
        os.close(write_fd)
    if mode == 'notify':
        address = os.environ['NOTIFY_SOCKET']
        with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as connection:
            connection.sendto(b'READY=1', '\0' + address[1:] if address.startswith('@') else address)
    if mode == 'sigint':
        def interrupt(signum, frame):
            (root / 'interrupted').touch()
            raise SystemExit(130)
        signal.signal(signal.SIGINT, interrupt)
    if mode in ('tree', 'stubborn', 'mixed'):
        child = os.fork()
        name = 'parent' if child else 'child'
        def terminate(signum, frame):
            (root / (name + '.term')).touch()
            if mode == 'stubborn' or mode == 'mixed' and name == 'child':
                return
            raise SystemExit(130)
        signal.signal(signal.SIGTERM, terminate)
        (root / (name + '.pid')).write_text(str(os.getpid()))
    else:
        (root / 'ready').touch()
    while True:
        signal.pause()


@unittest.skipUnless(os.environ.get('FOUNDRY_REAL_SYSTEMD') == '1',
                     'requires FOUNDRY_REAL_SYSTEMD=1 and sudo on a systemd host')
class SystemdContractTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if os.geteuid() != 0:
            raise AssertionError('FOUNDRY_REAL_SYSTEMD=1 requires root via sudo')
        if not Path('/run/systemd/system').is_dir() or not Path('/run/systemd/private').is_socket():
            raise AssertionError('Opted-in contract tests require the real system manager')
        if not Path('/sys/fs/cgroup/cgroup.controllers').is_file():
            raise AssertionError('Contract tests require the deployment cgroup-v2 environment')
        if Path('/proc/1/exe').resolve().name != 'systemd':
            raise AssertionError('Contract tests require systemd as PID 1')

    def setUp(self):
        self.host = ProbeHost()
        self.identity = UnitIdentity(str(uuid.uuid4()), 'http', 1)
        self.prefix = 'foundry-contract-probe-' + uuid.uuid4().hex[:12]
        self.units, self.files, self.slices = [], [], set()
        temporary = tempfile.TemporaryDirectory(prefix=self.prefix + '-', dir='/run')
        self.root = Path(temporary.name)
        self.addCleanup(temporary.cleanup)
        self.addCleanup(self.assert_no_probe_files)
        self.addCleanup(self.cleanup_units)

    def assert_no_probe_files(self):
        remaining = sorted(str(path) for path in Path('/run/systemd/system').rglob(self.prefix + '*'))
        remaining += [str(path) for unit in self.units
                      for path in (Path('/run/systemd/system') / unit,
                                   Path('/var/lib/systemd/timers') / ('stamp-' + unit))
                      if path.exists() or path.is_symlink()]
        self.assertEqual([], remaining, 'Probe-owned unit files, enablement links or timer stamps remain')

    def cleanup_units(self):
        # Register ownership before start/enable. Never use unit globs or reset
        # the host's failed-unit list. Cleanup failures must fail this test too.
        for unit in reversed(self.units):
            self.host.run(['systemctl', 'disable', '--runtime', unit], check=False, timeout=10)
            self.host.run(['systemctl', 'stop', unit], check=False, timeout=10)
            value = self.show(unit, 'MainPID,ControlPID,ActiveState')
            self.assertEqual('0', value.get('MainPID', '0'), unit)
            self.assertEqual('0', value.get('ControlPID', '0'), unit)
            self.assertIn(value['ActiveState'], ('inactive', 'failed'), unit)
            if unit.endswith('.timer'):
                self.host.run(['systemctl', 'clean', '--what=state', unit], timeout=5)
            self.host.run(['systemctl', 'reset-failed', unit], check=False, timeout=5)
        for path in reversed(self.files):
            path.unlink()
            if path.parent.name.endswith('.d'):
                path.parent.rmdir()
        self.host.run(['systemctl', 'daemon-reload'], timeout=10)
        for unit in self.slices:
            self.host.run(['systemctl', 'stop', unit], check=False, timeout=5)

    def tearDown(self):
        result = self._outcome.result
        if any(test is self or getattr(test, 'test_case', None) is self
               for test, _ in result.failures + result.errors):
            for unit in self.units:
                print(unit, self.show(unit), file=sys.stderr)
            if self.units:
                logs = self.host.run(['journalctl', *[arg for unit in self.units for arg in ('--unit', unit)],
                                      '--lines=80', '--no-pager', '--output=short-iso'], check=False, timeout=5)
                print(logs.stdout, file=sys.stderr)

    def show(self, unit, properties=EXIT_PROPERTIES):
        result = self.host.run(['systemctl', 'show', unit, '--property=' + properties, '--no-pager'],
                               check=False, timeout=5)
        return dict(line.split('=', 1) for line in result.stdout.splitlines() if '=' in line)

    def wait_for(self, check, *, timeout=5):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            value = check()
            if value:
                return value
            time.sleep(.02)
        self.fail(f'Probe did not reach its barrier within {timeout:.1f} seconds: ' + self.prefix)

    def write_unit(self, name, content, *, instance=None):
        path = Path('/run/systemd/system') / name
        with path.open('x') as stream:
            self.files.append(path)
            stream.write(content)
        unit = instance or name
        self.units.append(unit)
        slices = [line.removeprefix('Slice=') for line in content.splitlines() if line.startswith('Slice=')]
        if slices:
            self.slices.update(slices)
        elif '@' in unit:
            escaped = self.host.run(['systemd-escape', '--', unit.split('@')[0]]).stdout.strip()
            self.slices.add('system-' + escaped + '.slice')
        self.host.run(['systemctl', 'daemon-reload'], timeout=10)
        return unit

    def command(self, mode, directory=None):
        return f'/usr/bin/python3 -I {SCRIPT} --probe {mode} {directory or self.root}'

    def service(self, suffix, *, command='/usr/bin/sleep infinity', options='', template=False, name=None):
        name = name or self.prefix + '-' + suffix
        unit = name + ('@instance-one.service' if template else '.service')
        return self.write_unit(name + ('@.service' if template else '.service'),
                               '[Unit]\nDescription=Foundry contract probe\n'
                               '[Service]\nType=exec\nRestart=no\nTimeoutStopSec=1s\n'
                               'KillMode=control-group\nSuccessExitStatus=130\n'
                               f'ExecStart={command}\n{options}\n'
                               '[Install]\nWantedBy=multi-user.target\n',
                               instance=unit)


    def test_persistent_hold_survives_reload_without_changing_enablement(self):
        marker = self.root / "maintenance.hold"
        marker.write_text("held")
        unit = self.write_unit(self.prefix + '-hold.service',
            '[Unit]\nConditionPathExists=!' + str(marker) + '\n'
            '[Service]\nType=exec\nExecStart=/usr/bin/sleep infinity\n'
            '[Install]\nWantedBy=multi-user.target\n')
        self.host.run(['systemctl', 'enable', '--runtime', unit])
        self.host.run(['systemctl', 'start', unit])
        self.assertEqual(self.show(unit)['ActiveState'], 'inactive')
        self.host.run(['systemctl', 'daemon-reload'])
        self.host.run(['systemctl', 'start', unit])
        self.assertEqual(self.show(unit)['ActiveState'], 'inactive')
        self.assertEqual(self.host.run(['systemctl', 'is-enabled', unit]).stdout.strip(), 'enabled-runtime')
        marker.unlink()
        self.host.run(['systemctl', 'start', unit])
        self.assertEqual(self.show(unit)['ActiveState'], 'active')

    def test_rehearsal_requires_effective_loopback_filters_and_attached_bpf(self):
        from types import SimpleNamespace
        import network_confinement
        unit = self.service('rehearsal-filter', options=network_confinement.FILTER)
        self.host.run(['systemctl', 'start', unit])
        identity = UnitIdentity(str(uuid.uuid4()), 'relay', 1)
        inventory = SimpleNamespace(units={identity: unit})
        proof = network_confinement.isolation(self.host, inventory, identity)
        self.assertTrue(all(proof['programs']))
        unfiltered = self.service('rehearsal-unfiltered')
        self.host.run(['systemctl', 'start', unfiltered])
        with self.assertRaises(DeployError) as raised:
            network_confinement.isolation(self.host, SimpleNamespace(units={identity: unfiltered}), identity)
        self.assertEqual(raised.exception.code, 'network_confinement')

    def assert_code(self, code, action):
        with self.assertRaises(DeployError) as raised:
            action()
        self.assertEqual(code, raised.exception.code)

    def admission_fixture(self):
        # Only fixture-owned state; the helper reads the real kernel boot/PID IDs.
        from dataclasses import replace
        import admission
        from contracts import (ClosureEvidence, Deployment, DeploymentSelection, ReleaseDeclaration,
                               RoleBindings, RuntimeResolution, UnitSpec, atomic_json, canonical_digest, record_document)
        import feature_lifecycle
        import runtime_config
        from host import Paths
        from test_admission import attempt
        from test_host_capabilities import INSTANCE, DIGEST, OTHER, CURRENT, selection, resolution, closure
        (self.root / 'proc').symlink_to('/proc')
        host = Host(Paths(self.root))
        from test_contracts import fixture, registry
        from topology import parse_profile, parse_topology, selected_units, validate_topology
        from contracts import identity
        project, _, entry = fixture(project_slug='probe-' + self.prefix[-12:])
        entry['profile']['instance_id'] = INSTANCE
        # Database and Redis allocations derive from the instance ID.
        entry['allocations'].update(identity(project, entry['profile'])['allocations'])
        topology = parse_topology({'schema': 2, 'roles': [{'name': 'http', 'kind': 'builtin'}], 'artifacts': {}})
        profile = parse_profile({**entry['profile'], 'schema': 3, 'placement': {'http': 1}, 'listeners': {}}, topology)
        entry.update(profile=profile.projection(), topology=validate_topology(topology.projection()), configuration_revision=7)
        host.write_registry(registry(entry))
        self.admission_unit = next(iter(selected_units(entry, 'http').values())).removesuffix('.service')
        spec = UnitSpec(UnitIdentity(INSTANCE, 'http', 1), '/usr/bin/python3', DIGEST, (),
                        canonical_digest(topology.projection()['roles'][0]), RoleBindings('http', (), (), ()), OTHER)
        deployment = Deployment(INSTANCE, attempt()['release'], 2, topology.sha256,
                                canonical_digest(profile.projection()), (spec,))
        resolved = RuntimeResolution.parse(resolution())
        environments = runtime_config.effective_environments(host, entry, CURRENT, resolved.roles, resolved.endpoints, values={})
        resolved = replace(resolved, deployment_sha256=canonical_digest(record_document(deployment)), environments=environments,
                           bindings_sha256=canonical_digest([record_document(spec.bindings)]))
        inventory = services.UnitInventory(entry['name'], topology, profile, deployment, resolved)
        declaration = ReleaseDeclaration.parse({'schema': 2, 'topology': topology.projection(), 'profile': profile.projection(),
            'topology_sha256': topology.sha256, 'inventory': [{'path': 'config/deploy.toml', 'sha256': OTHER, 'size': 0, 'kind': 'config'}],
            'artifacts': [], 'application_executables': {}})
        feature_lifecycle.save_launch(host, entry, inventory, declaration, {}, {spec.identity: {}})
        selected = DeploymentSelection.parse(selection())
        selected = replace(selected, admission=replace(selected.admission, deployment_sha256=resolved.deployment_sha256))
        store = admission.AdmissionStore(host, INSTANCE)
        store.record_operation(attempt())
        store.begin(selected, resolved)
        evidence = replace(ClosureEvidence.parse(closure()), boot_id=admission.boot_id(host))
        store.record_boot_closure(evidence)
        atomic_json(self.root / 'probe-identity.json', {'instance': INSTANCE, 'bundle': OTHER,
                                                      'spec': canonical_digest(record_document(spec)), 'resolution': CURRENT})
        return store, evidence

    def test_pending_gate_prevents_preparation_and_committed_restart_admits_new_invocation(self):
        from test_admission import attempt
        store, _ = self.admission_fixture()
        unit = self.service('admission', name=self.admission_unit, command=self.command('restart'), options=
                            f'ExecCondition={self.command("admission")}\nExecStartPre={self.command("preparation")}\n'
                            f'Restart=on-failure\nRestartSec=50ms\nSlice={self.prefix}.slice')
        self.host.run(['systemctl', 'start', unit])
        self.assertFalse((self.root / 'starts').exists())
        self.assertFalse(list(self.root.glob('prepared-*')))
        store.record_operation(attempt('succeeded'))
        store.commit()
        self.host.run(['systemctl', 'enable', '--runtime', unit])
        self.host.run(['systemctl', 'start', unit])
        self.wait_for(lambda: (self.root / 'starts').exists() and (self.root / 'starts').read_text() == '2')
        self.assertEqual(2, len(list(self.root.glob('prepared-*'))))
        self.host.run(['systemctl', 'stop', unit])
        (store.runtime / 'boot.json').unlink()
        self.host.run(['systemctl', 'start', unit])
        self.assertEqual('2', (self.root / 'starts').read_text())

    def test_pending_validation_allowance_cannot_restart_candidate_automatically(self):
        import admission
        from contracts import ProcessIdentity, ValidationPermit
        from test_host_capabilities import PERMIT, OPERATION, CURRENT
        store, evidence = self.admission_fixture()
        owner = self.service('operation-owner')
        self.host.run(['systemctl', 'start', owner])
        observed = self.show(owner, 'MainPID,InvocationID')
        process = release._process(Host(), observed['MainPID'])
        permit = ValidationPermit(PERMIT, OPERATION, admission.boot_id(store.host), CURRENT, evidence.id,
                                  ProcessIdentity(int(observed['MainPID']), int(process['start']), observed['InvocationID']), evidence.units)
        store.issue_permit(permit, evidence)
        (self.root / 'permit-id').write_text(PERMIT)
        unit = self.service('single-start', command=self.command('restart'), options=
                            f'ExecCondition={self.command("admission")}\nExecStartPre={self.command("preparation")}\n'
                            'Restart=on-failure\nRestartSec=50ms')
        self.host.run(['systemctl', 'start', unit])
        self.wait_for(lambda: (self.root / 'starts').exists())
        self.wait_for(lambda: self.show(unit)['ActiveState'] == 'inactive')
        self.assertEqual('1', (self.root / 'starts').read_text())
        self.assertEqual(1, len(list(self.root.glob('prepared-*'))))

    def test_bundle_namespace_keeps_module_and_companion_data_read_only(self):
        source, target = self.root / 'artifact', self.root / 'view/plugin'
        source.mkdir()
        target.mkdir(parents=True)
        (source / 'module.so').write_bytes(b'module')
        (source / 'data.txt').write_bytes(b'companion')
        unit = self.service('bundle', command=self.command('bundle-readonly'), options=
                            f'BindReadOnlyPaths={source}:{target}\nNoNewPrivileges=yes\n'
                            'PrivateDevices=yes\nProtectSystem=strict\n'
                            f'ReadWritePaths={self.root}\nRemainAfterExit=yes')
        self.host.run(['systemctl', 'start', unit])
        self.wait_for(lambda: self.show(unit)['SubState'] == 'exited')
        self.assertTrue((self.root / 'bundle-checked').exists())
        self.assertEqual(b'module', (source / 'module.so').read_bytes())

    def test_rendered_artifact_view_bind_exposes_content_to_service(self):
        from dataclasses import replace
        from test_services import inventory_fixture
        from test_host_capabilities import DIGEST
        from topology import ArtifactMount
        inventory, entry, _ = inventory_fixture()
        identity = inventory.identity('relay')
        role = inventory.roles[identity.role]
        mount = ArtifactMount.parse({'artifact': 'extension', 'bundle': 'plugin',
                                     'area': 'config', 'path': 'plugin pack'})
        inventory.roles[identity.role] = replace(role, common=replace(role.common, artifact_mounts=(('plugin', mount),)))
        paths = services.ServicePaths(str(self.root), str(self.root / 'state'))
        source, target = self.root / 'artifact pack', Path(paths.bundle(mount))
        source.mkdir()
        target.mkdir(parents=True)
        (source / 'data.txt').write_bytes(b'artifact content')
        view = services.BundleView('plugin', str(source), str(target), DIGEST, ())
        spec = inventory.specs[identity]
        inventory.specs[identity] = replace(spec, arguments=('--config', paths.config('settings', 'recreate')))
        with patch.object(services.ServicePaths, 'for_unit', return_value=paths):
            rendered = services.render_unit(inventory, identity, entry, DIGEST, views=(view,))
        # Keep the production bind text verbatim; isolate account/admission setup
        # in a probe-owned unit while systemd and the mount namespace remain real.
        binds = '\n'.join(line for line in rendered.splitlines() if line.startswith('BindReadOnlyPaths='))
        self.assertTrue(binds)
        unit = self.service('artifact-view', command=self.command('artifact-view'), options=
                            binds + '\nExecCondition=+/usr/bin/true\nExecStartPre=+/usr/bin/true\n'
                            'NoNewPrivileges=yes\nPrivateDevices=yes\nProtectSystem=strict\n'
                            f'ReadWritePaths={self.root}\nRemainAfterExit=yes')
        self.host.run(['systemctl', 'start', unit])
        self.wait_for(lambda: self.show(unit)['SubState'] == 'exited')
        self.assertTrue((self.root / 'artifact-checked').exists())
        self.assertFalse((target / 'data.txt').exists())

    def test_a_start_check_sees_an_empty_shared_directory_and_leaves_the_live_one(self):
        import pwd
        import shared_directories
        from contracts import shared_directory_path
        from test_shared_directories import shared_inventory
        account, instance = pwd.getpwnam('nobody'), self.identity.instance_id
        topology, ids = shared_inventory()[0].topology, (account.pw_uid, account.pw_gid)
        live = Path(shared_directory_path(instance, 'render-cache'))
        for created in reversed([path for path in live.parents if not path.exists()]):
            self.addCleanup(created.rmdir)
        self.addCleanup(shared_directories.discard, self.host, topology, instance, *ids)
        shared_directories.prepare(self.host, topology, instance, *ids)
        (live / 'frame').write_bytes(b'live')
        command = ['runuser', '-u', account.pw_name, '--', 'sh', '-c',
                   'ls -A "$0" && echo own > "$0/frame" && cat "$0/frame" && ! head -c 1048577 /dev/zero > "$0/frame"', str(live)]
        self.assertNotEqual(0, self.host.run(command, check=False).returncode, 'The host tree must stay closed for the account')
        mounts = Path('/proc/self/mountinfo').read_text()
        view = shared_directories.empty(self.host, topology, instance, 'http', *ids)
        self.assertEqual('own\n', self.host.run([*view, *command]).stdout)
        self.assertEqual(mounts, Path('/proc/self/mountinfo').read_text())
        self.assertEqual({'frame': b'live'}, {path.name: path.read_bytes() for path in live.iterdir()})

    def test_template_and_plain_cgroups_running_and_stopped(self):
        self.assertGreater(capacity.memory_mib(self.host), 0)
        for template in (False, True):
            with self.subTest(template=template):
                unit = self.service('placement', template=template)
                self.host.run(['systemctl', 'start', unit])
                live = release.service(self.host, unit)
                self.assertEqual(('loaded', 'active', 'running', '0'),
                                 tuple(live[key] for key in ('LoadState', 'ActiveState', 'SubState', 'NRestarts')))
                self.assertTrue(release._matches_executable(live, Path('/usr/bin/sleep')))
                escaped = self.host.run(['systemd-escape', '--', unit.split('@')[0]]).stdout.strip()
                expected_slice = 'system-' + escaped + '.slice' if template else 'system.slice'
                expected_group = '/system.slice/' + (expected_slice + '/' if template else '') + unit
                self.assertEqual(expected_group, live['ControlGroup'])
                self.assertEqual(expected_slice, self.show(unit)['Slice'])
                self.assertIn(live['MainPID'], Path('/sys/fs/cgroup' + expected_group, 'cgroup.procs').read_text().split())
                invocation = self.show(unit, 'InvocationID')['InvocationID']
                self.assertRegex(invocation, r'^[a-f0-9]{32}$')
                self.assertTrue(capacity._running_invocation(capacity._unit_state(self.host, unit)))
                self.assertEqual(live['MainPID'], packages._service(self.host, unit)['MainPID'])
                self.host.run(['systemctl', 'restart', unit])
                self.assertNotEqual(invocation, self.show(unit, 'InvocationID')['InvocationID'])
                with patch.object(release, 'selected_units', return_value={self.identity: unit}):
                    release.stop(self.host, {'profile': {'instance_id': self.identity.instance_id}}, role='http')
                stopped = self.show(unit)
                self.assertEqual(('inactive', 'dead', '0', '0', '', 'success'),
                                 tuple(stopped[key] for key in ('ActiveState', 'SubState', 'MainPID',
                                                               'ControlPID', 'ControlGroup', 'Result')))
                self.assertIn(stopped['Job'], ('', '0'))

    def test_numbered_instances_grow_and_shrink_with_exit_proof(self):
        units = {}
        for ordinal in range(1, 5):
            unit = self.write_unit(self.prefix + f'-copies@{ordinal}.service',
                '[Service]\nType=exec\nRestart=no\nKillMode=control-group\nTimeoutStopSec=1s\n'
                f'ExecStart={self.command("numbered", self.root / "%i")}\n')
            units[ordinal] = unit
            self.host.run(['systemctl', 'start', unit], timeout=10)
            self.wait_for(lambda: (self.root / str(ordinal) / 'ready').exists())
            if ordinal == 3:
                original = {n: release.service(self.host, value) for n, value in units.items()}
        for ordinal, before in original.items():
            live = release.service(self.host, units[ordinal])
            self.assertEqual(before['MainPID'], live['MainPID'])
            self.assertEqual(before['process'], live['process'])
        groups = {self.show(unit)['ControlGroup'] for unit in units.values()}
        self.assertEqual(4, len(groups))
        self.assertEqual(1, len({self.show(unit)['Slice'] for unit in units.values()}))
        for ordinal in (4, 3):
            unit = units[ordinal]
            with self.assertRaises(DeployError):
                services.stopped_unit(self.host, unit)
            self.host.run(['systemctl', 'stop', unit], timeout=10)
            proof = services.stopped_unit(self.host, unit)
            self.assertEqual(('0', '0', ''), tuple(proof[key] for key in ('MainPID', 'ControlPID', 'ControlGroup')))
            path = Path('/run/systemd/system') / unit
            path.unlink()
            self.files.remove(path)
            self.host.run(['systemctl', 'daemon-reload'], timeout=10)
            self.assertEqual('not-found', services.stopped_unit(self.host, unit)['LoadState'])
            self.assertEqual(str(ordinal), (self.root / str(ordinal) / 'identity').read_text())
        for ordinal in (1, 2):
            live = release.service(self.host, units[ordinal])
            self.assertEqual(original[ordinal]['MainPID'], live['MainPID'])
            self.assertEqual(original[ordinal]['process'], live['process'])

    def test_numbered_readiness_uses_one_real_stability_deadline(self):
        from contracts import digest
        identities = [UnitIdentity(self.identity.instance_id, 'copies', n) for n in range(1, 4)]
        units = {identity: self.service('copies', name=self.prefix + f'-copies@{identity.ordinal}')
                 for identity in identities}
        for unit in units.values():
            self.host.run(['systemctl', 'start', unit], timeout=10)
        executable = str(Path('/usr/bin/sleep').resolve())
        spec = SimpleNamespace(executable=executable, executable_sha256=digest(Path(executable)))
        inventory = SimpleNamespace(units=units, specs=dict.fromkeys(identities, spec),
            roles={'copies': SimpleNamespace(common=SimpleNamespace(name='copies', confinement='none'))},
            resolution=SimpleNamespace(endpoints=(), unix_endpoints=()),
            identity=lambda role: UnitIdentity(self.identity.instance_id, role, 1))
        started = time.monotonic()
        self.assertFalse(services.wait_ready_set(self.host, inventory, identities, started + .75))
        self.assertLess(time.monotonic() - started, 1.5, 'Each copy received a separate readiness budget')
        self.assertTrue(services.wait_ready_set(self.host, inventory, identities, time.monotonic() + 8))
        self.host.run(['systemctl', 'stop', units[identities[-1]]], timeout=10)
        self.assertFalse(services.wait_ready_set(self.host, inventory, identities, time.monotonic() + .75))

    def test_loaded_fragment_dropins_reload_and_enablement(self):
        unit = self.service('metadata', template=True)
        # Inactive units can be garbage-collected and freshly loaded by show.
        # Keep this unit active so the edit really differs from a retained load.
        self.host.run(['systemctl', 'start', unit])
        properties = 'LoadState,ActiveState,FragmentPath,MainPID,UnitFileState,DropInPaths,NeedDaemonReload'
        initial = self.show(unit, properties)
        self.assertEqual(str(self.files[0]), initial['FragmentPath'])
        self.assertEqual(('', 'no', 'disabled'),
                         tuple(initial[key] for key in ('DropInPaths', 'NeedDaemonReload', 'UnitFileState')))
        with patch.object(redis_acl, 'REDIS_UNIT', unit):
            observed = redis_acl._unit(self.host)
        self.assertEqual(initial['FragmentPath'], observed['FragmentPath'])
        # Set a distinctly later mtime: no dependence on filesystem timestamp resolution.
        path = self.files[0]
        path.write_text(path.read_text().replace('Description=Foundry contract probe',
                                                'Description=Foundry contract edited'))
        stamp = path.stat().st_mtime + 2
        os.utime(path, (stamp, stamp))
        self.wait_for(lambda: self.show(unit, properties)['NeedDaemonReload'] == 'yes')
        self.assertEqual('Foundry contract probe', self.show(unit, 'Description')['Description'])
        dropin = Path('/run/systemd/system') / (unit + '.d') / 'probe.conf'
        dropin.parent.mkdir()
        with dropin.open('x') as stream:
            self.files.append(dropin)
            stream.write('[Service]\nEnvironment=FOUNDRY_CONTRACT_PROBE=1\n')
        self.host.run(['systemctl', 'daemon-reload'])
        self.assertEqual(str(dropin), self.show(unit, properties)['DropInPaths'])
        self.assertEqual('no', self.show(unit, properties)['NeedDaemonReload'])
        self.assertEqual('Foundry contract edited', self.show(unit, 'Description')['Description'])
        self.host.run(['systemctl', 'enable', '--runtime', unit])
        self.assertEqual('enabled-runtime', self.host.run(['systemctl', 'is-enabled', unit]).stdout.strip())
        with patch.object(release, 'instance_units', return_value={self.identity: unit}):
            self.assertEqual([self.identity],
                             release.enabled_roles(self.host, {}))
        self.host.run(['systemctl', 'disable', '--runtime', unit])
        self.assertNotEqual(0, self.host.run(['systemctl', 'is-enabled', unit], check=False).returncode)
        with patch.object(release, 'instance_units', return_value={self.identity: unit}):
            self.assertEqual([], release.enabled_roles(self.host, {}))
        missing = self.prefix + '-missing.service'
        self.assertEqual('not-found', packages._service(self.host, missing)['LoadState'])
        masked = self.prefix + '-masked.service'
        mask = Path('/run/systemd/system') / masked
        mask.symlink_to('/dev/null')
        self.files.append(mask)
        self.host.run(['systemctl', 'daemon-reload'])
        self.assertEqual('masked', packages._service(self.host, masked)['LoadState'])


    def test_pending_control_process_and_oneshot_completion(self):
        unit = self.service('pending', command='/usr/bin/true',
                            options=f'ExecStartPre={self.command("wait")}\nRemainAfterExit=yes')
        self.host.run(['systemctl', 'start', '--no-block', unit])
        self.wait_for(lambda: (self.root / 'waiting').exists())
        value = self.show(unit)
        self.assertEqual('activating', value['ActiveState'])
        self.assertGreater(int(value['ControlPID']), 0)
        self.assertNotIn(value['Job'], ('', '0'))
        self.assert_code('capacity_restart_pending', lambda: capacity._unit_state(self.host, unit))
        (self.root / 'continue').touch()
        self.wait_for(lambda: self.show(unit)['SubState'] == 'exited')
        self.assertEqual('active', self.show(unit)['ActiveState'])
        backup._stop_drill(self.host, unit)
        self.assertEqual('inactive', self.show(unit)['ActiveState'])
        oneshot = self.write_unit(self.prefix + '-oneshot.service',
                                  '[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/usr/bin/true\n')
        self.assertEqual('static', self.show(oneshot, 'UnitFileState')['UnitFileState'])
        self.assertEqual('0', self.show(oneshot)['ExecMainStartTimestampMonotonic'])
        self.host.run(['systemctl', 'start', oneshot])
        value = self.show(oneshot)
        self.assertEqual(('active', 'exited', 'success', '1', '0', '0'),
                         tuple(value[key] for key in ('ActiveState', 'SubState', 'Result',
                                                     'ExecMainCode', 'ExecMainStatus', 'MainPID')))
        self.assertGreater(int(value['ExecMainStartTimestampMonotonic']), 0)
        backup._stop_drill(self.host, oneshot)

    def test_failed_main_and_clean_exit_130(self):
        unit = self.service('exit', command='/usr/bin/sh -c "exit 23"')
        self.host.run(['systemctl', 'start', unit], check=False)
        self.wait_for(lambda: self.show(unit)['ActiveState'] == 'failed')
        value = self.show(unit)
        self.assertEqual(('exit-code', '1', '23'),
                         tuple(value[key] for key in ('Result', 'ExecMainCode', 'ExecMainStatus')))
        self.assertGreater(int(value['ExecMainPID']), 0)
        self.assertGreater(int(value['ExecMainStartTimestampMonotonic']), 0)
        clean = self.service('clean', command='/usr/bin/sh -c "exit 130"', options='RemainAfterExit=yes')
        self.host.run(['systemctl', 'start', clean])
        self.wait_for(lambda: self.show(clean)['SubState'] == 'exited')
        self.assertEqual('success', self.show(clean)['Result'])
        self.assertEqual('130', self.show(clean)['ExecMainStatus'])
        self.host.run(['systemctl', 'stop', clean])
        self.assertEqual('inactive', self.show(clean)['ActiveState'])

    def test_automatic_restart_counter_and_invocation(self):
        unit = self.service('restart', command=self.command('restart'),
                            options='Restart=on-failure\nRestartSec=50ms')
        self.host.run(['systemctl', 'start', unit])
        self.wait_for(lambda: (self.root / 'ready').exists())
        value = release.service(self.host, unit)
        self.assertEqual(('active', 'running', '1'),
                         tuple(value[key] for key in ('ActiveState', 'SubState', 'NRestarts')))
        self.assertEqual('2', (self.root / 'starts').read_text())
        self.assertTrue(capacity._running_invocation(capacity._unit_state(self.host, unit)))
        self.host.run(['systemctl', 'stop', unit])
        self.assertEqual('inactive', self.show(unit)['ActiveState'])

    def test_explicit_interrupt_signal(self):
        unit = self.service('interrupt', command=self.command('sigint'), options='KillSignal=SIGINT')
        self.host.run(['systemctl', 'start', unit])
        self.wait_for(lambda: (self.root / 'ready').exists())
        self.host.run(['systemctl', 'stop', unit])
        self.assertTrue((self.root / 'interrupted').exists())
        self.assertEqual('inactive', self.show(unit)['ActiveState'])

    def test_stop_owns_children_and_reports_timeout(self):
        for mode in ('tree', 'stubborn', 'mixed'):
            with self.subTest(mode=mode):
                for path in self.root.iterdir():
                    path.unlink()
                unit = self.service(mode, command=self.command(mode),
                                    options='TimeoutStopSec=300ms\n' + ('KillMode=mixed\n' if mode == 'mixed' else ''))
                self.host.run(['systemctl', 'start', unit])
                self.wait_for(lambda: all((self.root / (name + '.pid')).is_file()
                                          and (self.root / (name + '.pid')).read_text().isdigit()
                                          for name in ('parent', 'child')))
                pids = [int((self.root / (name + '.pid')).read_text()) for name in ('parent', 'child')]
                self.host.run(['systemctl', 'stop', unit])
                value = self.show(unit)
                self.assertTrue((self.root / 'parent.term').exists())
                self.assertEqual(mode != 'mixed', (self.root / 'child.term').exists())
                for pid in pids:
                    self.wait_for(lambda pid=pid: not Path(f'/proc/{pid}').exists())
                if mode == 'stubborn':
                    self.assertEqual(('timeout', '2', '9'),
                                     tuple(value[key] for key in ('Result', 'ExecMainCode', 'ExecMainStatus')))
                if mode == 'tree':
                    self.assertEqual('inactive', self.show(unit)['ActiveState'])


    def test_notify_and_forking_service_readiness(self):
        for mode in ('notify', 'forking'):
            with self.subTest(mode=mode):
                unit = self.write_unit(self.prefix + '-' + mode + '.service',
                                       f'[Service]\nType={mode}\nExecStart={self.command(mode)}\n'
                                       'TimeoutStartSec=5s\nTimeoutStopSec=1s\n'
                                       + (f'PIDFile={self.root}/daemon.pid\n' if mode == 'forking' else ''))
                self.host.run(['systemctl', 'start', unit])
                self.assertTrue(capacity._running_invocation(capacity._unit_state(self.host, unit)))
                self.assertGreater(int(packages._service(self.host, unit)['MainPID']), 0)
                self.host.run(['systemctl', 'stop', unit])
                self.assertEqual('inactive', self.show(unit)['ActiveState'])

    def test_timer_templates_execstart_and_journal_selection(self):
        for kind in ('backup', 'certbot-renew'):
            with self.subTest(kind=kind):
                name = self.prefix + '-' + kind
                service = name + '.service'
                timer = name + '.timer'
                content = (TEMPLATES / ('foundry-' + kind + '.timer')).read_text()
                content = content.replace('foundry-backup-@TASK@-@IDENTITY@.service', service)
                content = content.replace('@TASK@', 'full').replace('@IDENTITY@', 'contract')
                content = content.replace('@CALENDAR@', 'Sun *-*-* 02:00:00 UTC').replace('@JITTER_SECONDS@', '0')
                # Keep the production calendar/persistence syntax; an additional
                # monotonic trigger exercises dispatch without waiting for a date.
                # Zero random delay does not override the default 1-minute accuracy.
                content += '\n[Timer]\nOnActiveSec=200ms\nRandomizedDelaySec=0\nAccuracySec=1ms\n'
                directory = self.root / (name + '-message')
                directory.mkdir()
                probe_command = self.command('log', directory)
                self.write_unit(service, '[Service]\nType=oneshot\nStandardOutput=journal\n'
                                f'ExecStart={probe_command}\n')
                self.write_unit(timer, content)
                command = self.host.run(['systemctl', 'show', service, '--property=ExecStart', '--value']).stdout
                self.assertIn(probe_command, command)
                selected = self.host.run(['systemctl', 'show', timer, '--property=Unit', '--value']).stdout.strip()
                self.assertEqual(service, selected)
                self.host.run(['systemctl', 'enable', '--runtime', '--now', timer])
                self.assertEqual(0, self.host.run(['systemctl', 'is-active', '--quiet', timer]).returncode)
                self.assertEqual(0, self.host.run(['systemctl', 'is-enabled', timer]).returncode)
                deadline = time.monotonic() + 12
                self.wait_for(lambda: (directory / 'logged').exists(), timeout=12)
                def journal():
                    return self.host.run(['journalctl', '--unit', service, '--lines=100', '--no-pager',
                                          '--output=short-iso'], timeout=5).stdout
                self.wait_for(lambda: directory.name in journal(), timeout=max(0, deadline - time.monotonic()))
                self.assertRegex(journal(), r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d')


class AdmissionFixtureTests(unittest.TestCase):
    def test_contract_fixture_saves_launch_before_pending_admission(self):
        import admission
        import feature_lifecycle
        from contracts import canonical_digest, record_document
        from dataclasses import replace
        from test_host_capabilities import BOOT
        with tempfile.TemporaryDirectory() as root:
            fixture = SystemdContractTests('test_pending_gate_prevents_preparation_and_committed_restart_admits_new_invocation')
            fixture.root = Path(root).resolve()
            fixture.prefix = 'foundry-contract-probe-' + uuid.uuid4().hex[:12]
            # Only the Linux boot observation is substituted. Evidence reads,
            # writes, deployment hashes and copy membership checks remain real.
            with patch.object(admission, 'boot_id', return_value=BOOT):
                store, evidence = fixture.admission_fixture()
            selected, resolution = store._selection()
            entry = store.host.read_registry()['instances'][store.instance_id]
            inventory, launch = feature_lifecycle.load_resolution(store.host, entry, resolution.id)
            self.assertEqual(set(inventory.units), set(evidence.units))
            self.assertEqual(resolution.deployment_sha256, canonical_digest(record_document(inventory.deployment)))
            self.assertEqual(set(launch['descriptors']), {'http'})
            with self.assertRaises(DeployError) as raised:
                store.begin(replace(selected, enabled_roles=('http', 'relay@2')), resolution)
            self.assertEqual(raised.exception.code, 'admission_selection')
            path = store.host.paths.opt(entry['name']) / 'runtime' / resolution.id / 'launch.json'
            path.unlink()
            with self.assertRaises(DeployError) as raised:
                store.begin(selected, resolution)
            self.assertEqual(raised.exception.code, 'admission_missing')


if __name__ == '__main__':
    if len(sys.argv) == 4 and sys.argv[1] == '--probe':
        probe(sys.argv[2], sys.argv[3])
    else:
        unittest.main()
