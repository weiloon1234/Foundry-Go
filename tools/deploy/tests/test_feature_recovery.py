"""Recovery seams exercise real owners; machine I/O stays inside WiringHost."""
from contextlib import ExitStack, contextmanager, nullcontext
from dataclasses import replace
import copy
import hashlib
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import tempfile
import unittest
from unittest.mock import patch
import uuid

import test_feature_wiring as wiring
import admission
import contracts as c
import feature_lifecycle as lifecycle
import feature_recovery
import operation_lock
import operations
import recovery_rehearsal
import network_confinement
import release
import runtime_config
import services
import upgrades
from topology import parse_profile


class FeatureRecoveryTests(wiring.FeatureWiringFixture):
    def test_dns_cutover_does_not_consume_public_opening_readiness(self):
        import dns
        registry, entry = self.target(running=('relay', 'relay@2'), public=True, copies=2)

        def slow_cutover(*args, **kwargs):
            self.assertTrue(kwargs["private_healthy"])
            self.assertEqual({identity.record_key for _, _, identity in self.host.running.values()},
                             {"relay", "relay@2"})
            self.clock.advance(release.READINESS_SECONDS + 1)

        with self.host.lock('host'):
            self.prepare(registry, entry)
            with patch.object(dns, 'recovery_apply', side_effect=slow_cutover):
                lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertTrue(lifecycle.recovery_ready(self.host, entry, self.journal))
        self.assertTrue(self.host.running)

    def configure_backup(self, entry):
        import backup
        from test_backup import RECIPIENT
        backup._write_private(self.host, self.host.paths.p(backup.REPOSITORY), {
            'endpoint': 'https://backup.example.invalid', 'region': 'auto', 'bucket': 'backup-fixture',
            'access_key_id': 'fixture-access', 'secret_access_key': 'fixture-secret', 'cipher_pass': 'c' * 43,
            'host_id': entry['host_id'], 'cluster_token': 'fixture-cluster'})
        backup._write_private(self.host, backup._instance_settings_path(self.host, entry),
                              {'instance_id': self.profile['instance_id'], 'age_recipients': [RECIPIENT]})

    @contextmanager
    def key_archives(self):
        """The archives that the host uploads, as the holder of an age identity reads them."""
        import backup
        import recover
        captured = []
        def encrypt(host, plain, encrypted, recipients):
            captured.append((recipients, recover.read_archive(plain)))
            encrypted.write_bytes(b'fixture-encrypted')
        # Fake-host runtime files use the temporary root in absolute _FILE paths.
        def paths(name):
            return {**c.instance_paths(name), 'configuration': str(self.host.paths.instance_config(name))}
        host_path = self.host.paths.p
        def rooted(path):
            return Path(path) if Path(path).is_relative_to(self.host.paths.root) else host_path(path)
        with patch.object(backup, 'encrypt_archive', side_effect=encrypt), \
                patch.object(backup, 'upload_archive'), patch.object(backup, 'verify_archive'), \
                patch.object(backup, 'instance_paths', side_effect=paths), \
                patch.object(recover, 'instance_paths', side_effect=paths), \
                patch.object(self.host.paths, 'p', side_effect=rooted):
            yield captured

    def test_a_feature_instance_replaces_its_backup_keys_and_recipients(self):
        import backup
        import recover
        self.build_archive(secrets=True)
        private = {'configuration': {'FOUNDRY_SERVICE_SECRET__RELAY_TOKEN': 'recovery-secret-canary'}}
        plan = self.request('bootstrap-plan', topology=self.topology.projection())
        self.request('bootstrap-apply', topology=self.topology.projection(), plan_token=plan['plan_token'], confirm=True, secrets=private)
        _, entry = self.host.require_identity(self.project, self.profile)
        self.configure_backup(entry)
        self.host.paths.p(backup.CONFIG_DIR).mkdir(mode=0o700, parents=True, exist_ok=True)
        cluster = {'ownership_token': 'fixture-cluster', 'port': 55432, 'data_path': '/var/lib/foundry/postgresql/18/foundry',
                   'socket_directory': '/run/foundry/postgresql'}
        repository = {key: value for key, value in backup._repository_settings(self.host).items()
                      if key in ('endpoint', 'region', 'bucket', 'access_key_id', 'secret_access_key')}
        recipients = ['age1' + 'b' * 58]
        def rotate(action, name, value):
            return self.request(action, confirm=True, secrets={name: value})
        with patch.object(backup, '_cluster', return_value=cluster), self.key_archives() as archives:
            backup._install_configuration(self.host, cluster)
            # Nothing is deployed yet, so there is nothing to recover. The keys are replaced nevertheless.
            self.assertEqual({}, rotate('backup-keys-rotate', 'backup_s3', {**repository, 'access_key_id': 'first-access'})['key_archives'])
            self.assertNotIn('key_archive', rotate('backup-recipients-rotate', 'age_recipients', recipients))
            self.assertEqual(('first-access', recipients), (backup._repository_settings(self.host)['access_key_id'],
                                                             backup._settings(self.host, entry)['age_recipients']))
            self.assertEqual([], archives)
            self.request('activate', archive=str(self.archive), archive_sha256=c.digest(self.archive), confirm=True)
            _, entry = self.host.require_identity(self.project, self.profile)
            _, selection, inventory, _ = lifecycle.load(self.host, entry)
            running = dict(self.host.running)
            receipt = rotate('backup-keys-rotate', 'backup_s3', {**repository, 'access_key_id': 'second-access'})
            self.assertEqual('complete', receipt['key_archives'][self.profile['instance_id']]['status'])
            rotate('backup-recipients-rotate', 'age_recipients', recipients)
            _, entry = self.host.require_identity(self.project, self.profile)
            _, unchanged, current, _ = lifecycle.load(self.host, entry)
            self.assertEqual((selection, inventory.resolution, running), (unchanged, current.resolution, self.host.running))
            self.assertEqual([recipients, recipients], [recipient for recipient, _ in archives])
            for _, archive in archives:
                self.assertEqual('second-access', json.loads(archive['recovery/pgbackrest-repository.json'])['access_key_id'])
                recovered = recover.archive_configuration(self.project, self.profile, archive, entry['topology'])
                self.assertEqual(inventory.resolution, recovered['feature'].resolution)
        self.assertEqual(2, sum('pgbackrest' in args and args[-1] == 'check' for args in self.host.commands))

    def test_feature_key_archive_round_trips_effective_http_allocation(self):
        self.build_archive(unix=True)
        import backup
        import recover
        plan = self.request('bootstrap-plan', topology=self.topology.projection())
        self.request('bootstrap-apply', topology=self.topology.projection(), plan_token=plan['plan_token'], confirm=True)
        _, entry = self.host.require_identity(self.project, self.profile)
        base = self.host.paths.instance_config(entry['name']) / 'app.env'
        original = base.read_bytes()
        self.request('activate', archive=str(self.archive), archive_sha256=c.digest(self.archive))
        _, entry = self.host.require_identity(self.project, self.profile)
        _, _, inventory, _ = lifecycle.load(self.host, entry)
        endpoint = next(e for e in inventory.resolution.endpoints if e.role == 'http' and e.listener == 'http')
        self.assertEqual(entry['allocations']['http_port'], endpoint.port)
        self.assertNotEqual(c.parse_env(original.decode())['APP__HTTP__SERVER__ADDRESS'], f'127.0.0.1:{endpoint.port}')
        self.configure_backup(entry)
        runtime_marker = self.host.paths.p(inventory.resolution.unix_endpoints[0].directory) / 'runtime-only'
        runtime_marker.write_text('not-backup-data')
        with self.key_archives() as archives:
            receipt = backup.archive_keys(self.host, entry)
            [(_, captured)] = archives
            recovered = recover.archive_configuration(self.project, self.profile, captured, entry['topology'])
        self.assertEqual(receipt['status'], 'complete')
        self.assertEqual(recovered['feature'].resolution.unix_endpoints, inventory.resolution.unix_endpoints)
        self.assertTrue(runtime_marker.exists())
        self.assertFalse(any('/run/' in name or name.endswith('runtime-only') for name in captured))
        self.assertEqual(recovered['http_port'], endpoint.port)
        self.assertEqual(recovered['feature'].resolution, inventory.resolution)
        self.assertEqual(recovered['metadata']['allocations']['http_port'], endpoint.port)
        self.assertEqual(base.read_bytes(), original)


    def target(self, *, unix=False, running=('http', 'relay'), holds=(), mode='takeover', public=False, public_binding=False, scheduler=False, copies=1):
        self.build_archive(unix=unix, independent=True, secrets=True, public=public, public_binding=public_binding,
                           rehearsal_safe=mode == 'rehearsal', scheduler=scheduler, copies=copies)
        if mode == 'rehearsal':
            self.build_archive(secrets=True, rehearsal_safe=True, scheduler=scheduler)
        if public:
            wiring.FeatureWiringTests.configure_firewall(self)
        private = {'configuration': {'FOUNDRY_SERVICE_SECRET__RELAY_TOKEN': 'recovery-secret-canary'}}
        plan = self.request('bootstrap-plan', topology=self.topology.projection())
        self.request('bootstrap-apply', topology=self.topology.projection(), plan_token=plan['plan_token'], confirm=True, secrets=private)
        self.request('activate', archive=str(self.archive), archive_sha256=c.digest(self.archive), confirm=True)
        registry, entry = self.host.require_identity(self.project, self.profile)
        _, selected, inventory, launch = lifecycle.load(self.host, entry)
        selected = replace(selected, enabled_roles=tuple(running), maintenance_holds=tuple(holds))
        snapshot = {'deployment': c.record_document(inventory.deployment), 'resolution': c.record_document(inventory.resolution),
                    'selection': c.record_document(selected), 'declaration': launch['declaration'], 'secret_paths': launch['secret_paths']}
        source_profile = copy.deepcopy(self.profile)
        configuration = self.host.paths.instance_config(entry['name'])
        self.source_host = self.host
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.host = wiring.WiringHost(Path(temporary.name))
        self.profile = copy.deepcopy(source_profile)
        self.profile['host'].update(host_id=str(uuid.uuid4()), address='replacement.example.test')
        if public:
            for listener in self.profile['listeners'].values():
                listener['dns']['public_addresses'] = ['203.0.113.11', '2001:db8:42::11']
            wiring.FeatureWiringTests.configure_firewall(self)
        self.profile = parse_profile(self.profile, self.topology).projection()
        self.envelope = wiring.upgrades.protocol_metadata(wiring.TOOLS)
        # Model the already completed resources phase with the normal owners.
        plan = self.request('bootstrap-plan', topology=self.topology.projection())
        self.request('bootstrap-apply', topology=self.topology.projection(), plan_token=plan['plan_token'], confirm=True, secrets=private)
        registry, entry = self.host.require_identity(self.project, self.profile)
        shutil.copytree(configuration, self.host.paths.instance_config(entry['name']), dirs_exist_ok=True)
        # Physical roots are the fake filesystem boundary; real hosts both use /.
        for file in self.host.paths.instance_config(entry['name']).rglob('*'):
            if file.is_file() and file.suffix in ('.json', '.env'):
                file.write_bytes(file.read_bytes().replace(str(self.source_host.paths.root).encode(), str(self.host.paths.root).encode()))
        operation = str(uuid.uuid4())
        entry['configuration_revision'] = inventory.resolution.private_revision
        entry['recovered_from'] = {'operation_id': operation, 'mode': mode, 'release_commit': 'abcdef12'}
        entry['provisioning']['state'] = 'rehearsal' if mode == 'rehearsal' else 'preparing'
        self.host.journal(registry, entry)
        if mode == 'rehearsal':
            self.host.paths.p('/etc/nginx/sites-enabled/foundry-' + entry['name'] + '.conf').unlink()
            # The recovery resources owner disables background work before application validation.
            environment = self.host.paths.instance_config(entry['name']) / 'app.env'
            values = c.parse_env(environment.read_text())
            values[runtime_config.SCHEDULER_ENABLED] = 'false'
            values.pop(runtime_config.SCHEDULER_ENABLED + '_FILE', None)
            self.host.owned_write(environment, c.dump_env(values), mode=0o640, group=entry['name'])
        self.journal = {'intent': {'project': self.project, 'profile': self.profile, 'source_profile': source_profile,
            'effective_profile': self.profile, 'topology': entry['topology'], 'mode': mode, 'operation_id': operation,
            'archive_sha256': c.digest(self.archive), 'bundle': registry['tools']['bundle_sha256'],
            'recovery_enabled_roles': list(running), 'recovery_roles': sorted(set(running) - set(holds)),
            'recovery_maintenance_holds': list(holds), 'deployment_sha256': c.canonical_digest(snapshot['deployment'])},
            'completed': ['resources', 'database'], 'old_server_stopped_confirmed_at': c.now() if mode == 'takeover' else None}
        self.snapshot = snapshot
        # The fake systemd executor runs in this process. The real FD transport is
        # separately exercised; keep the existing caller lock for simulated units.
        original = operation_lock.acquire
        self.enterContext(patch.object(operation_lock, 'lend', side_effect=lambda *_: nullcontext()))
        self.enterContext(patch.object(operation_lock, 'acquire', side_effect=lambda h, r, **kw:
            nullcontext() if r['action'] == 'recover-activate' else original(h, r, **kw)))
        self.enterContext(patch.object(operations, 'Host', return_value=self.host))
        self.enterContext(patch.object(wiring.feature_runtime, 'Host', return_value=self.host))
        return registry, entry

    def prepare(self, registry, entry):
        lifecycle.prepare_recovery(self.host, registry, entry, self.journal, self.snapshot,
                                   self.archive, c.digest(self.archive), wiring.TOOLS)
        self.journal['completed'].append('application')

    def test_unix_recovery_restores_declarations_and_recreates_runtime_directory(self):
        registry, entry = self.target(unix=True)
        directory = self.host.paths.p(c.socket_directory(self.profile['instance_id']))
        self.assertFalse(directory.exists())
        with self.host.lock('host'):
            self.prepare(registry, entry)
            _, selection, inventory, launch = lifecycle.load(self.host, entry)
            self.assertEqual(selection.minimum_generation, upgrades.selection_minimum_generation())
            self.assertEqual(launch['declaration'], self.snapshot['declaration'])
            self.assertEqual(inventory.resolution.unix_endpoints, c.RuntimeResolution.parse(self.snapshot['resolution']).unix_endpoints)
            staged = self.host.paths.root / 'staged-tools'
            staged.mkdir(mode=0o700)
            shutil.copyfile(wiring.TOOLS / 'lib/unix_socket_probe.py', staged / 'unix_socket_probe.py')
            with patch.object(wiring.unix_sockets, '__file__', str(staged / 'unix_sockets.py')):
                lifecycle.activate_recovery(self.host, registry, entry, self.journal)
                self.assertTrue(lifecycle.recovery_ready(self.host, entry, self.journal))
            self.assertTrue(any(args[:1] == ['runuser'] and args[4:7] == ['/usr/bin/python3', '-I', '-c']
                                for args in self.host.commands))
            self.assertEqual(directory.stat().st_mode & 0o777, 0o700)
            self.assertEqual(self.host.started[-2:], ['relay', 'http'])

    def test_recovery_advances_archived_floor_to_protocol_minimum(self):
        registry, entry = self.target()
        self.snapshot['selection']['minimum_generation'] = 14
        with self.host.lock('host'):
            self.prepare(registry, entry)
            self.assertEqual(lifecycle.load(self.host, entry)[1].minimum_generation, upgrades.selection_minimum_generation())
            self.assertEqual(self.snapshot['selection']['minimum_generation'], 14)

    def test_recovery_keeps_current_floor_after_application_rollback(self):
        registry, entry = self.target()
        self.snapshot['selection']['minimum_generation'] = upgrades.protocol()['minimum_client_generation']
        with self.host.lock('host'):
            self.prepare(registry, entry)
            self.assertEqual(lifecycle.load(self.host, entry)[1].minimum_generation, upgrades.selection_minimum_generation())

    def test_recovery_refuses_an_archive_written_by_newer_tools_than_the_host(self):
        registry, entry = self.target()
        self.snapshot['selection']['minimum_generation'] = registry['tools']['generation'] + 1
        with self.host.lock('host'), self.assertRaises(c.DeployError) as caught:
            self.prepare(registry, entry)
        self.assertEqual(caught.exception.code, 'host_upgrade_required')

    def test_public_binding_recovery_uses_replacement_profile(self):
        registry, entry = self.target(public=True, public_binding=True)
        with self.host.lock('host'):
            self.prepare(registry, entry)
            _, selection, inventory, _ = lifecycle.load(self.host, entry)
            self.assertEqual(selection.minimum_generation, upgrades.selection_minimum_generation())
            binding, = inventory.specs[inventory.identity('http')].bindings.public_listeners
            self.assertEqual(binding.public_addresses, ('203.0.113.11', '2001:db8:42::11'))

    def test_takeover_exact_release_enablement_private_health_and_fresh_replay(self):
        registry, entry = self.target(running=('relay',), public=True)
        with self.host.lock('host'):
            self.prepare(registry, entry)
            _, selection, inventory, launch = lifecycle.load(self.host, entry)
            self.assertEqual(services.enabled_units(self.host, inventory.units), inventory.copies('relay'))
            self.assertFalse(self.host.running)
            self.assertEqual(launch['declaration'], self.snapshot['declaration'])
            self.assertNotEqual(launch['profile'], launch['declaration']['profile'])
            result = lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertEqual(result, {'version': inventory.deployment.release})
            self.assertEqual(set(self.host.running), {inventory.units[inventory.identity('relay')]})
            self.assertTrue(lifecycle.recovery_ready(self.host, entry, self.journal))
            before = list(self.host.started)
            self.assertEqual(lifecycle.activate_recovery(self.host, registry, entry, self.journal), result)
            self.assertEqual(self.host.started, before)
            self.host.run(['systemctl', 'stop', inventory.units[inventory.identity('relay')]])
            with self.assertRaises(c.DeployError):
                lifecycle.recovery_ready(self.host, entry, self.journal)
        self.assertFalse(any('migrate' in command or 'db:seed' in command for command in self.host.commands))

    def seed_receipts(self, store, inventory, identity, *, alive):
        for number in (1, 2):
            ident = format(number, '032x')
            process = self.host.proc(7000 + number, ident, alive=True) if alive else c.ProcessIdentity(7000 + number, 42, ident)
            receipt = c.HelperInvocation(admission.boot_id(self.host), identity, process, 'a' * 64, 'b' * 64,
                                         inventory.resolution.id, 1, None)
            store._write(store.runtime / 'admitted' / identity.record_key / (ident + '.json'), receipt)

    def test_activation_preflight_refuses_a_full_receipt_bound_before_the_executor_or_any_grant(self):
        registry, entry = self.target(running=('relay',))
        with self.host.lock('host'):
            self.prepare(registry, entry)
            store, _, inventory, _ = lifecycle.load(self.host, entry)
            self.seed_receipts(store, inventory, inventory.identity('relay'), alive=True)
            with patch.object(admission, 'MAX_ADMITTED_INVOCATIONS', 2), \
                    patch.object(operations, 'prepare', side_effect=AssertionError('executor owner reserved')), \
                    patch.object(release, 'widen_redis_grants', side_effect=AssertionError('grants widened')):
                with self.assertRaises(c.DeployError) as raised:
                    lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertEqual('admission_retained', raised.exception.code)
            self.assertEqual(self.host.started, [])

    def test_activation_preflight_refuses_when_the_executor_owner_would_exceed_the_lifetime_bound(self):
        registry, entry = self.target(running=('relay',))
        with self.host.lock('host'):
            self.prepare(registry, entry)
            store, _, inventory, _ = lifecycle.load(self.host, entry)
            owners = store.durable / 'cleanup'
            owners.mkdir(parents=True, exist_ok=True)
            for number in range(64 - len(list(owners.iterdir()))):
                operation = str(uuid.UUID(int=9000 + number, version=4))
                (owners / (operation + '.json')).write_text(json.dumps(
                    {'schema': 1, 'operation_id': operation, 'invocation_id': '0' * 32, 'status': 'complete'}))
            with patch.object(admission, 'MAX_OPERATION_RECORDS', 64), \
                    patch.object(operations, 'prepare', side_effect=AssertionError('executor owner reserved')):
                with self.assertRaises(c.DeployError) as raised:
                    lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertEqual('operation_cleanup', raised.exception.code)
            self.assertEqual(self.host.started, [])

    def test_activation_preflight_passes_when_the_bound_is_held_by_exited_receipts(self):
        registry, entry = self.target(running=('relay',))
        with self.host.lock('host'):
            self.prepare(registry, entry)
            store, _, inventory, _ = lifecycle.load(self.host, entry)
            identity = inventory.identity('relay')
            self.seed_receipts(store, inventory, identity, alive=False)
            with patch.object(admission, 'MAX_ADMITTED_INVOCATIONS', 2):
                lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertEqual(1, len(list((store.runtime / 'admitted' / identity.record_key).iterdir())))
            self.assertTrue(lifecycle.recovery_ready(self.host, entry, self.journal))

    def test_empty_selection_stays_stopped_and_closed(self):
        registry, entry = self.target(running=())
        with self.host.lock('host'):
            self.prepare(registry, entry)
            lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertTrue(lifecycle.recovery_ready(self.host, entry, self.journal))
        self.assertEqual(self.host.started, [])
        self.assertFalse(self.host.running)

    def test_preparation_replay_keeps_resolution_and_holds(self):
        registry, entry = self.target(holds=('relay',))
        with self.host.lock('host'):
            self.prepare(registry, entry)
            _, selected, inventory, _ = lifecycle.load(self.host, entry)
            self.prepare(registry, entry)
            self.assertEqual(lifecycle.load(self.host, entry)[1], selected)
            lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertTrue(lifecycle.recovery_ready(self.host, entry, self.journal))
            self.assertEqual(set(self.host.running), {inventory.units[inventory.identity('http')]})

    def test_recovery_resumes_exact_launch_on_both_sides_of_last_slot_publication(self):
        import listeners
        registry, entry = self.target()
        store = admission.AdmissionStore(self.host, self.profile['instance_id'])
        root = operations.directory(self.host, self.journal['intent']['operation_id'])
        promote = lifecycle.publish_pending_launch
        def busy(port):
            return listeners.ObservedSocket(listeners.SocketIdentity('tcp', 4, '127.0.0.1', port), ())
        observed = [busy(18000)]
        sockets = listeners.observe_sockets
        with self.host.lock('host'), patch.object(admission, 'MAX_RUNTIME_RESOLUTIONS', 1), \
                patch.object(listeners, 'observe_sockets', side_effect=lambda host: (*sockets(host), *observed)):
            with patch.object(lifecycle, 'publish_pending_launch', side_effect=OSError('before rename')), self.assertRaises(OSError):
                self.prepare(registry, entry)
            record = c.read_json(root / 'recovery.json')
            identifier = record['resolution_id']
            directory = self.host.paths.opt(entry['name']) / 'runtime' / identifier
            expected = (directory / '.pending-launch.json').read_bytes()
            saved_ports = [ep['port'] for ep in json.loads(expected)['resolution']['endpoints']]
            self.assertLess(18000, min(saved_ports))
            observed[:] = [busy(saved_ports[0])]
            with self.assertRaises(c.DeployError) as taken:
                self.prepare(registry, entry)
            self.assertEqual('listener_conflict', taken.exception.code)
            self.assertFalse((directory / 'launch.json').exists())
            observed.clear()  # The new first-free choice differs from the saved, still available endpoints.
            self.assertEqual({}, store.runtime_resolutions(entry).launches)
            def interrupted(*args):
                promote(*args)
                raise OSError('after rename')

            with patch.object(lifecycle, 'publish_pending_launch', side_effect=interrupted), self.assertRaises(OSError):
                self.prepare(registry, entry)
            for _ in range(2):
                self.prepare(registry, entry)
                self.assertEqual({identifier}, set(store.runtime_resolutions(entry).launches))
                self.assertEqual(expected, (directory / 'launch.json').read_bytes())
                self.assertEqual(record, c.read_json(root / 'recovery.json'))

    def test_full_pending_recovery_reports_empty_target_remedy_before_publication(self):
        import recover
        registry, entry = self.target()
        intent = self.journal['intent']
        self.journal.update(phase='application', completed=['preflight', 'resources', 'database'])
        recover._save(self.host, self.journal)
        runtime = self.host.paths.opt(entry['name']) / 'runtime'
        with self.host.lock('host'), patch.object(lifecycle, 'publish_pending_launch', side_effect=OSError('interrupted')), \
                self.assertRaises(OSError):
            self.prepare(registry, entry)
        trail = operations.directory(self.host, intent['operation_id'])
        candidate = runtime / c.read_json(trail / 'recovery.json')['resolution_id']
        saved = (candidate / '.pending-launch.json').read_bytes()
        previous = self.snapshot['resolution']['id']
        shutil.copytree(self.source_host.paths.opt(entry['name']) / 'runtime' / previous, runtime / previous)
        for action in ('release-plan', 'restart'):
            with self.subTest(action=action), self.assertRaises(c.DeployError) as error:
                self.request(action)
            self.assertEqual('recovery_pending', error.exception.code)
        approved = {'plan_token': 'fixture', '_recovered': {'feature': True, 'metadata': {'feature_recovery': self.snapshot}}}
        with patch.object(recover, 'plan', return_value=approved), patch.object(recover, 'read_archive', return_value={}), \
                patch.object(recover.redis_acl, 'prepare'), patch.object(recover.redis_acl, 'provision'), \
                patch.object(admission, 'MAX_RUNTIME_RESOLUTIONS', 1), self.assertRaises(c.DeployError) as error:
            self.request('recover-apply', topology=entry['topology'], mode='takeover', operation_id=intent['operation_id'],
                         archive=str(self.archive), archive_sha256=c.digest(self.archive), recovery_archive=str(self.archive),
                         old_server_gone=True, confirm=True, plan_token='fixture')
        self.assertEqual('network_inventory', error.exception.code)
        self.assertIn('Recreate the replacement server', error.exception.detail)
        self.assertEqual({previous, candidate.name}, {p.name for p in runtime.iterdir()})
        self.assertEqual(saved, (candidate / '.pending-launch.json').read_bytes())
        self.assertFalse((candidate / 'launch.json').exists())

    def test_recovery_preparation_write_prefixes_unchanged(self):
        self.resume_write_prefixes(port_freed=False)

    def test_recovery_preparation_write_prefixes_lower_port_freed(self):
        self.resume_write_prefixes(port_freed=True)

    def resume_write_prefixes(self, port_freed):
        """Resume actual filesystem images captured after each publication on the replacement host."""
        import listeners
        registry, entry = self.target()
        machine = self.host
        root = machine.paths.root
        operation = self.journal['intent']['operation_id']
        trail = operations.directory(machine, operation)
        lower = listeners.ObservedSocket(listeners.SocketIdentity('tcp', 4, '127.0.0.1', 18000), ())
        busy = [lower]
        observe = listeners.observe_sockets
        self.enterContext(patch.object(listeners, 'observe_sockets', side_effect=lambda host: (*observe(host), *busy)))
        images, labels, seen = [], [], set()

        def image_key(state):
            digest = hashlib.sha256()
            for directory, names, files in os.walk(root):
                names.sort()
                for name in sorted((*names, *files)):
                    path = Path(directory) / name
                    mode = path.lstat().st_mode
                    content = (os.readlink(path) if stat.S_ISLNK(mode)
                               else path.read_bytes() if stat.S_ISREG(mode) else None)
                    digest.update(repr((str(path.relative_to(root)), mode, content)).encode())
            # The command and start logs only record history; they do not change what a resume sees.
            digest.update(repr(sorted((k, v) for k, v in state.items() if k not in ('commands', 'started'))).encode())
            return digest.digest()

        with tempfile.TemporaryDirectory() as temporary:
            def capture(label):
                labels.append(label)
                state = {k: copy.deepcopy(v) for k, v in vars(machine).items()
                         if isinstance(v, (dict, list, set, int, str, type(None))) and k != 'host_lock_fd'}
                key = image_key(state)
                if key in seen:
                    return
                seen.add(key)
                image = Path(temporary) / str(len(images))
                shutil.copytree(root, image, symlinks=True)
                images.append((label, image, state))

            def after_write(call, index, *, stream=False):
                def write(*args, **kwargs):
                    result = call(*args, **kwargs)
                    target = args[index].name if stream else args[index]
                    if isinstance(target, (str, Path)) and Path(target).is_relative_to(root):
                        capture(call.__name__ + " " + str(Path(target).relative_to(root)))
                    return result
                return write
            with machine.lock('host'), ExitStack() as hooks:
                # Atomic records, sealed files/tree publication, newly created directories,
                # extracted archive members, and fixture systemd state all survive a manager exit.
                for name, index in (('replace', 1), ('rename', 1), ('mkdir', 0), ('symlink', 1),
                                    ('chmod', 0), ('unlink', 0)):
                    hooks.enter_context(patch.object(os, name, after_write(getattr(os, name), index)))
                hooks.enter_context(patch.object(shutil, 'copyfileobj', after_write(shutil.copyfileobj, 1, stream=True)))
                run = machine.run
                def command(args, **kwargs):
                    result = run(args, **kwargs)
                    if args[:1] == ['systemctl'] and args[1] in ('enable', 'disable', 'daemon-reload'):
                        capture('systemctl ' + args[1])
                    return result
                hooks.enter_context(patch.object(machine, 'run', command))
                self.prepare(registry, entry)
            for expected in ('recovery-source.json', '.pending-launch.json', '/launch.json', 'recovery.json',
                             'selection.json', 'boot.json', 'recovery-prepared.json'):
                self.assertTrue(any(label.endswith(expected) for label in labels), expected)
            for label, image, state in images:
                with self.subTest(write=label):
                    # This is exclusively the replacement host created by target().
                    admission.remove_tree(root)
                    shutil.copytree(image, root, symlinks=True)
                    vars(machine).update(copy.deepcopy(state))
                    registry, entry = machine.require_identity(self.project, self.profile)
                    busy[:] = [] if port_freed else [lower]
                    saved = c.read_json(trail / 'recovery.json') if (trail / 'recovery.json').exists() else None
                    store = admission.AdmissionStore(machine, self.profile['instance_id'])
                    with machine.lock('host'):
                        self.prepare(registry, entry)
                    prepared = c.read_json(trail / 'recovery-prepared.json')
                    if saved:
                        self.assertEqual(saved['resolution_id'], prepared['resolution_id'])
                    launches = set(store.runtime_resolutions(entry).launches)
                    self.assertEqual({prepared['resolution_id']}, launches)
                    self.assertFalse(machine.running)

    def test_wrong_source_release_refuses_before_packages_or_units(self):
        registry, entry = self.target()
        self.snapshot['declaration'] = copy.deepcopy(self.snapshot['declaration'])
        self.snapshot['declaration']['profile']['host']['address'] = 'wrong.example.test'
        before = list(self.host.commands)
        with self.host.lock('host'), self.assertRaises(c.DeployError):
            self.prepare(registry, entry)
        self.assertEqual(self.host.commands, before)

    def test_failed_private_health_closes_all_work_and_never_repeats_startup(self):
        registry, entry = self.target()
        with self.host.lock('host'):
            self.prepare(registry, entry)
            with patch.object(services, 'wait_ready_set', return_value=False), self.assertRaises(c.DeployError):
                lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertFalse(self.host.running)
            before = list(self.host.started)
            with self.assertRaises(c.DeployError):
                lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertEqual(self.host.started, before)
            with self.assertRaises(c.DeployError):
                lifecycle.recovery_ready(self.host, entry, self.journal)

    def test_rehearsal_filters_only_custom_roles_and_keeps_ingress_closed(self):
        registry, entry = self.target(mode='rehearsal')
        with self.host.lock('host'):
            self.prepare(registry, entry)
            _, _, inventory, _ = lifecycle.load(self.host, entry)
            for role in ('http', 'relay'):
                content = self.host.paths.p('/etc/systemd/system/' + inventory.units[inventory.identity(role)]).read_text()
                self.assertEqual('IPAddressDeny=any' in content, role == 'relay')
                self.assertEqual('IPAddressAllow=localhost' in content, role == 'relay')
            with patch.object(network_confinement, 'isolation', return_value={'proven': True}):
                lifecycle.activate_recovery(self.host, registry, entry, self.journal)
                self.assertTrue(lifecycle.recovery_ready(self.host, entry, self.journal))
            self.assertFalse(self.host.paths.p('/run/foundry/nginx/' + inventory.profile.instance_id + '/http-open.conf').exists())

    def test_unproven_rehearsal_never_dispatches_custom_executable(self):
        registry, entry = self.target(mode='rehearsal')
        with self.host.lock('host'):
            self.prepare(registry, entry)
            with patch.object(network_confinement, 'isolation', side_effect=c.DeployError('network_confinement', 'Unsupported BPF')):
                with self.assertRaises(c.DeployError):
                    lifecycle.activate_recovery(self.host, registry, entry, self.journal)
            self.assertFalse(self.host.running)

    def test_rehearsal_with_placed_scheduler_keeps_background_disabled(self):
        registry, entry = self.target(mode='rehearsal', scheduler=True)
        self.assertEqual(entry['profile']['placement']['scheduler'], 1)
        values = runtime_config.validate_runtime_environment(self.host, entry)
        self.assertEqual(values[runtime_config.SCHEDULER_ENABLED], 'false')
        normal = {**entry, 'recovered_from': {**entry['recovered_from'], 'mode': 'takeover'}}
        with self.assertRaises(c.DeployError) as error:
            runtime_config.validate_runtime_environment(self.host, normal)
        self.assertEqual(error.exception.code, 'configuration_identity')
        environment = self.host.paths.instance_config(entry['name']) / 'app.env'
        for setting in ('true', None):
            invalid = dict(values)
            invalid.pop(runtime_config.SCHEDULER_ENABLED)
            if setting is not None:
                invalid[runtime_config.SCHEDULER_ENABLED] = setting
            self.host.owned_write(environment, c.dump_env(invalid), mode=0o640, group=entry['name'])
            with self.subTest(setting=setting), self.assertRaises(c.DeployError) as error:
                runtime_config.validate_runtime_environment(self.host, entry)
            self.assertEqual(error.exception.code, 'configuration_identity')
        self.host.owned_write(environment, c.dump_env(values), mode=0o640, group=entry['name'])
        with self.host.lock('host'):
            self.prepare(registry, entry)
            _, _, inventory, _ = lifecycle.load(self.host, entry)
            self.assertEqual(runtime_config.validate_runtime_environment(self.host, entry)[runtime_config.SCHEDULER_ENABLED], 'false')
            with patch.object(network_confinement, 'isolation', return_value={'proven': True}):
                lifecycle.activate_recovery(self.host, registry, entry, self.journal)
                self.assertTrue(lifecycle.recovery_ready(self.host, entry, self.journal))
            self.assertNotIn(inventory.units[inventory.identity('scheduler')], self.host.running)
            self.assertNotIn(inventory.units[inventory.identity('scheduler')], self.host.enabled)
