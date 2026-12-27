"""A program with a system account of its own, on a real server: what it can open and what stays closed to it."""
import os
from pathlib import Path
import pwd

from acceptance_support import run
from contracts import read_json
import release
import role_accounts
import runtime_config
import services

# The confined program of the feature scenario uses neither a shared directory nor a Unix socket.
ROLE = "wildcard"
SECRET = "relay-template-token"


def declare(role):
    assert role["name"] == ROLE
    role.update(account="separate", secret_files={"TOKEN_FILE": SECRET})


def installed(inventory, entry):
    """The account and the unit that names it exist, whether or not the program runs."""
    identity = inventory.identity(ROLE)
    account = pwd.getpwnam(role_accounts.account_name(entry["name"], identity, inventory.roles[ROLE]))
    unit = run(["systemctl", "cat", inventory.units[identity]]).stdout.splitlines()
    assert {"User=" + account.pw_name, "Group=" + account.pw_name} <= set(unit), "The unit names another account"
    if inventory.roles[ROLE].separate_account:
        assert (account.pw_dir, account.pw_shell) == ("/nonexistent", "/usr/sbin/nologin"), "The account can sign in"
    return account


def check(host, inventory, entry, *, returned=False):
    """Check the running program under the account that the current release declares.

    returned: the program ran under this account before. The file that it wrote then must still be there.
    """
    identity, role = inventory.identity(ROLE), inventory.roles[ROLE]
    instance, own = pwd.getpwnam(entry["name"]), installed(inventory, entry)
    assert role.separate_account is (own.pw_uid != instance.pw_uid) is (own.pw_gid != instance.pw_gid)
    state = Path(services.ServicePaths.for_unit(identity, inventory.resolution.id, role).state)
    pid = release.service(host, inventory.units[identity])["MainPID"]
    process = Path("/proc") / pid
    status = dict(line.split(":", 1) for line in (process / "status").read_text().splitlines())
    assert status["Uid"].split() == [str(own.pw_uid)] * 4 and status["Gid"].split() == [str(own.pw_gid)] * 4
    assert set(status["Groups"].split()) <= {str(own.pw_gid)}, "The program has a further group"

    def execute(account, *command, **options):
        """Run one command as an account inside the mount namespace of the program."""
        return run(["nsenter", "--target", pid, "--mount", "--", "runuser", "-u", account.pw_name, "--", *map(str, command)],
                   timeout=10, **options)

    def may(account, access, path):
        return execute(account, "test", access, path, check=False).returncode == 0

    kept = state / "data/kept"
    if returned:
        assert kept.read_text() == own.pw_name, "A change of the account lost a file of the program"
    else:
        execute(own, "tee", kept, input=own.pw_name)
    if not role.separate_account:
        return
    environment = dict(part.split("=", 1) for part in (process / "environ").read_text().split("\0") if "=" in part)
    secret, descriptor = Path(environment["TOKEN_FILE"]), Path(environment["FOUNDRY_DEPLOY_RUNTIME_FILE"])
    source = Path(runtime_config.service_secret_snapshot(host, entry)[SECRET])
    assert Path(os.readlink(process / "cwd")) == state / "data", "The program starts in another directory"
    assert secret.read_bytes() == source.read_bytes(), "The copy of the secret differs"
    for path in (secret, descriptor):
        assert may(own, "-r", path) and not may(own, "-w", path), path
    assert may(own, "-w", state / "data")
    # What belongs to the instance stays closed to the program, and the other way round.
    configuration = host.paths.instance_config(entry["name"])
    for path in (source, configuration / "app.env", read_json(descriptor)["env_file"], descriptor.with_name("launch.json"),
                 entry["allocations"]["paths"]["data"]):
        assert may(instance, "-r", path) and not may(own, "-r", path), path
    for path in (secret, state / "data", process / "environ"):
        assert not may(instance, "-r", path), path
