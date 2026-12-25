#!/usr/bin/env python3
"""Upgrade from the oldest published release at minimum_host_generation on the disposable host."""
import argparse
import json
from pathlib import Path
import stat
import sys

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'lib'))
from contracts import digest
import postgres
import reserved_ports
from topology import instance_units
from upgrades import protocol, tool_bundle
from acceptance_host import check_failed_units
from acceptance_roles import prove_running, second_archive
from acceptance_support import LAUNCHER, fixture, guard, request, run

TOOLS = Path(__file__).resolve().parents[1]


def invoke(action, payload, *, tools=None, error=None):
    argv = [LAUNCHER, action] if tools is None else [sys.executable, '-B', str(tools / 'server/manage.py'), action]
    result = run(argv, input=json.dumps(payload), check=False, timeout=1200)
    answer = json.loads(result.stdout)
    code = answer.get('error', {}).get('code')
    if error:
        assert result.returncode != 0 and code == error, 'Expected ' + error + ', observed ' + str(code)
    else:
        assert result.returncode == 0 and code is None, 'Host action failed: ' + action + ': ' + str(code)
    return answer


def check_report(host, report):
    failed = report['host']['failed_units']
    check_failed_units(host, failed)
    expected = [{'code': 'units_failed'}] if failed else []
    assert report['problems'] == expected, report['problems']


def postgres_invocation(host, unit):
    out = host.run(['systemctl', 'show', unit, '--property=ActiveState,InvocationID,MainPID', '--no-pager']).stdout
    fields = dict(line.split('=', 1) for line in out.splitlines() if '=' in line)
    assert fields.get('ActiveState') == 'active' and fields.get('InvocationID') and int(fields.get('MainPID') or 0) > 0, fields
    return fields


def check_postgres_dpkg_hook(host, unit):
    for target, (expected_bytes, expected_mode) in postgres.dpkg_hook_files(unit).items():
        path = host.paths.p(target)
        assert path.is_file() and not path.is_symlink(), f'Missing owned hook file after tools-apply: {target}'
        assert stat.S_IMODE(path.stat().st_mode) == expected_mode, f'Unexpected mode on {target}'
        assert path.read_bytes() == expected_bytes, f'Unexpected hook raw bytes at {target}'
    dump = host.run(['apt-config', 'dump']).stdout
    assert f'DPkg::Pre-Invoke:: "{postgres.DPKG_HOOK_PATH} pre || true";' in dump
    assert f'DPkg::Post-Invoke:: "{postgres.DPKG_HOOK_PATH} post || true";' in dump


def upgrade(archive, old_tools):
    host, project, profile, entry = fixture()
    baseline = host.read_registry()
    assert baseline['tools']['generation'] == protocol(old_tools)['generation']
    assert baseline['tools']['generation'] >= protocol(TOOLS)['minimum_host_generation']
    assert baseline['tools']['bundle_sha256'] == tool_bundle(old_tools, installed=True)[2]
    registration = baseline['instances'][profile['instance_id']]['client_generation']
    prove_running(host, entry)
    pg_unit = (baseline.get('shared') or {}).get('postgresql', {}).get('unit')
    pg_before = postgres_invocation(host, pg_unit) if pg_unit else None
    current = request(project, profile)
    plan = invoke('tools-plan', current, tools=TOOLS)
    changed = baseline['tools']['bundle_sha256'] != tool_bundle(TOOLS)[2]
    if changed:
        assert plan['upgrade']['from_digest'] == baseline['tools']['bundle_sha256']
        assert plan['upgrade']['generation'] == protocol(TOOLS)['generation']
        assert baseline['tools']['bundle_sha256'] in plan['prune_bundles']
        if pg_unit:
            expected_step = {'kind': 'postgres_dpkg_hook', 'unit': pg_unit, 'changes': [
                {'path': postgres.DPKG_HOOK_PATH, 'action': 'install'},
                {'path': postgres.DPKG_HOOK_APT_CONF, 'action': 'install'},
            ]}
            assert expected_step in plan['upgrade'].get('migration_steps', []), plan['upgrade'].get('migration_steps')
    else:
        assert plan['upgrade'] is None and plan['prune_bundles'] == []
    applied = invoke('tools-apply', {**current, 'plan_token': plan['plan_token']}, tools=TOOLS)
    assert applied['outcome'] == ('succeeded' if changed else 'unchanged')
    assert applied['removed_bundles'] == plan['prune_bundles']
    assert applied['removed_upgrade_journals'] == plan['prune_upgrade_journals']
    if pg_unit:
        check_postgres_dpkg_hook(host, pg_unit)
        assert host.run(['systemctl', 'is-enabled', reserved_ports.UNIT]).stdout.strip() == 'enabled'
        assert postgres_invocation(host, pg_unit) == pg_before, 'tools-apply must not restart PostgreSQL'
    installed = host.read_registry()
    for name in ('postgresql', 'redis'):
        assert installed['shared'][name]['capacity'] == baseline['shared'][name]['capacity'], 'tools-apply must keep the sizes'
    assert installed['tools']['bundle_sha256'] == tool_bundle(TOOLS)[2]
    assert installed['instances'][profile['instance_id']]['client_generation'] == registration
    active = host.paths.p(installed['tools']['active_path'])
    assert list(active.parent.iterdir()) == [active]
    repeated = invoke('tools-plan', current, tools=TOOLS)
    assert repeated['upgrade'] is None and repeated['prune_bundles'] == []
    assert tool_bundle(active, installed=True)[2] == tool_bundle(TOOLS)[2]
    if changed:
        assert all(not (active / name).exists() for name in plan['upgrade']['removed_paths'])
    else:
        assert installed == baseline
    for unit in instance_units(entry).values():
        assert 'ExecStartPre=' not in Path('/etc/systemd/system', unit).read_text()
        loaded = host.run(['systemctl', 'show', unit, '--property=ExecStartPre,NeedDaemonReload', '--all']).stdout
        properties = dict(line.split('=', 1) for line in loaded.splitlines() if '=' in line)
        # systemd 255 omits an empty ExecStartPre even with --all.
        assert properties.get('NeedDaemonReload') == 'no' and properties.get('ExecStartPre', '') == ''
    candidate, version = second_archive(archive, project, profile)
    leftover = active.parent / ('f' * 64)
    leftover.mkdir()
    (leftover / 'prune-fixture.txt').write_text('acceptance-owned leftover\n')
    deployed = invoke('activate', {**current, 'archive': str(candidate), 'archive_sha256': digest(candidate)})
    assert deployed['removed_bundles'] == [leftover.name]
    assert list(active.parent.iterdir()) == [active]
    _, entry = host.require_identity(project, profile)
    assert host.load_state(entry)['current']['version'] == version
    prove_running(host, entry)
    check_report(host, invoke('report', current))
    print('PASS published tools upgrade: candidate inventory, loaded role units, healthy deployment and report', flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--archive', type=Path, required=True)
    parser.add_argument('--tools-root', type=Path, required=True)
    args = parser.parse_args()
    guard()
    upgrade(args.archive, args.tools_root)


if __name__ == '__main__':
    main()
