"""System accounts of the roles that declare a separate one.

The name follows from the instance and the role, so the registry does not record it. The copies of a role share
one account. It can read neither the settings, the secrets nor the data of the instance.
"""
import hashlib

from contracts import PREFIX, marker, require
from runtime_config import isolated_account
from topology import ExecutableRole, has_own_account

HOME = "/nonexistent"
SHELL = "/usr/sbin/nologin"


def account_name(instance_name, unit, role):
    """The account that a unit runs under. systemd accepts at most 31 characters."""
    if not has_own_account(role):
        return instance_name
    digest = hashlib.sha256(f"{unit.instance_id}/{unit.role}".encode()).hexdigest()
    return f"{PREFIX}-{unit.role[:12].rstrip('-_')}-{digest[:10]}"


def _comment(entry, unit):
    return f"{marker(entry)}:role={unit.role}".replace(":", "=")


def _existing(host, entry, unit, name):
    """Numeric user and group, or None before the account exists. Refuses an account of somebody else."""
    found = [host.run(["getent", database, name], check=False) for database in ("passwd", "group")]
    require(all(result.returncode in (0, 2) for result in found), "service_account", "The accounts of this server cannot be read.")
    if all(result.returncode for result in found):
        return None
    fields = found[0].stdout.strip().split(":")
    require(len(fields) == 7 and [fields[0], *fields[4:]] == [name, _comment(entry, unit), HOME, SHELL], "service_account",
            f"The account or group {name} exists on this server, but it is not the account of role {unit.role}.")
    return isolated_account(host, name, fields)


def ids(host, entry, unit, role):
    """Numeric user and group of a unit."""
    if not has_own_account(role):
        return entry["allocations"]["uid"], entry["allocations"]["gid"]
    name = account_name(entry["name"], unit, role)
    found = _existing(host, entry, unit, name)
    require(found is not None, "service_account",
            f"The account {name} of role {unit.role} is missing on this server. A plain ACTION=restart creates it.")
    return found


def missing(host, entry, inventory):
    """The accounts that the units need and the server does not have, by name. Refuses one of somebody else."""
    units = {account_name(entry["name"], unit, inventory.roles[unit.role]): unit
             for unit in inventory.units if has_own_account(inventory.roles[unit.role])}
    return {name: unit for name, unit in units.items() if _existing(host, entry, unit, name) is None}


def prepare(host, entry, inventory):
    """Create the missing accounts. An account stays when its role is gone, as the files of the role do."""
    for name, unit in missing(host, entry, inventory).items():
        host.run(["useradd", "--system", "--user-group", "--home-dir", HOME, "--no-create-home",
                  "--shell", SHELL, "--comment", _comment(entry, unit), name])
        ids(host, entry, unit, inventory.roles[unit.role])


def require_kept_files(previous, topology):
    """Refuse a change of the account that would start a program without files that may not be lost."""
    selected = {role.common.name: role for role in topology.roles}
    for role in previous.roles:
        name = role.common.name
        if isinstance(role, ExecutableRole) and name in selected and has_own_account(selected[name]) != has_own_account(role):
            require(role.state.kind == "disposable", "service_account",
                    f"Role {name} runs with state that is not disposable, and only its present account can open those files. Keep the account, "
                    "declare the program as a new role, or first release the role with disposable state if the files may be lost.")
