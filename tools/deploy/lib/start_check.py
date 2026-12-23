"""Ask the built-in roles of a release whether they can start, before the running release stops.

A role answers through the --check-start flag of its own command: it loads its configuration and builds its
application, and ends where the application would start. Nothing connects, listens or runs.
"""
import shlex

from contracts import DeployError, parse_json
from host import CommandTimeout
from topology import BUILTIN_COMMANDS, BuiltinRole

FLAG = "--check-start"
TIMEOUT = 90
UNSUPPORTED, SKIPPED = "start_check_unsupported", "start_check_skipped"


def standard(host, entry, release_path, roles, env_file=None):
    """Check roles of a standard instance with the settings of their units, or with a candidate for these."""
    import release
    settings = env_file or host.paths.instance_config(entry["name"]) / "app.env"
    questions = []
    for identity in roles:
        arguments = [BUILTIN_COMMANDS[identity.role]]
        if identity.role == "worker":
            arguments += ["--connection", release.worker_connection(host, entry, release_path, env_file=settings)]
        arguments += ["--config", str(release_path / "config/deploy.toml"), "--env-file", str(settings)]
        questions.append((identity.role, arguments, {}))
    # A refused candidate is removed, so its command cannot be repeated.
    return _check(host, entry, release_path, questions, repeatable=env_file is None)


def feature(host, entry, release_path, inventory, launch, enabled):
    """Check the built-in roles of a feature instance with the arguments and the descriptor of their units."""
    questions, skipped = [], []
    for identity in sorted(enabled):
        if not isinstance(inventory.roles[identity.role], BuiltinRole):
            continue
        spec = inventory.specs[identity]
        # Only the unit sees its bundles: their mount points on the host are empty. A new shared directory exists
        # only once the units are installed.
        if spec.bindings.bundles or any(not host.paths.p(directory.path).exists()
                                        for directory in spec.bindings.shared_directories):
            skipped = [SKIPPED]
            continue
        questions.append((identity.role, list(spec.arguments),
                          {"FOUNDRY_DEPLOY_RUNTIME_FILE": launch["descriptors"][identity.record_key]}))
    return [*_check(host, entry, release_path, questions), *skipped]


def _check(host, entry, release_path, questions, *, repeatable=True):
    """Refuse a release with a role that cannot start. Return a warning when a role cannot tell."""
    refusals, repeat, warnings = [], "", []
    for role, arguments, environment in questions:
        answer = _ask(host, entry, release_path, arguments, environment)
        if answer is None:
            warnings = [UNSUPPORTED]
        elif not answer["can_start"]:
            refusals.append(f"{role}: {_reason(answer)}")
            repeat = repeat or _command(host, entry, release_path, arguments, environment)
    if refusals:
        raise DeployError("role_start_refused", f"Release {release_path.name} cannot start. {'; '.join(refusals)}. "
                          "Nothing was stopped or switched." +
                          (f" To repeat the check on the server, run as root: {repeat}" if repeatable else ""))
    return warnings


def _ask(host, entry, release_path, arguments, environment):
    """Return the answer of a role, or None when its command does not know the flag."""
    import release

    def run(*flags):
        return release.artisan(host, entry, release_path, [FLAG, arguments[0], *flags, *arguments[1:]], environment,
                               timeout=TIMEOUT, check=False, errors="replace")
    try:
        answer = _answer(run().stdout)
        silence = "the start check ended without an answer"
    except CommandTimeout:
        answer, silence = None, f"the start check did not end within {TIMEOUT} seconds"
    # A command that knows the flag shows its help. An older release refuses the flag here too.
    if answer is None and run("--help").returncode == 0:
        answer = {"can_start": False, "error": silence}
    return answer


def _answer(stdout):
    """Return the line that ends a start check. The application may log to the same output before it."""
    try:
        value = parse_json(stdout.strip().split("\n")[-1])
    except (AttributeError, DeployError):
        return None
    return value if isinstance(value, dict) and type(value.get("can_start")) is bool else None


def _reason(answer):
    """Describe a refusal. An answer holds framework texts and Go type names, never the text of an application error."""
    from release import _bounded_head
    text = "an error of the application"
    try:
        diagnostic = answer.get("diagnostic", {})
        faults = [fault["message"] for fault in diagnostic.get("faults", [])]
        text = answer.get("error") or ", ".join(faults[:4]) or text
        if faults and faults[-1] not in text:
            text += ": " + faults[-1]  # The innermost one is the most exact.
        details = [name for name in diagnostic.get("types", []) if not name.startswith(("*safeerror.", "*fault."))][:4]
        details += [f"panic in {frame['function']} {frame['file']}:{frame['line']}" for frame in diagnostic.get("frames", [])[:1]]
        text = f"{text} ({', '.join(details)})" if details else text
    except (AttributeError, KeyError, TypeError):
        pass  # The answer comes from the release, so it can have any shape.
    return " ".join(_bounded_head(str(text), 512).split())


def _command(host, entry, release_path, arguments, environment):
    import release
    settings = release.artisan_environment(entry, release_path, environment)
    return f"cd {shlex.quote(str(host.paths.data(entry['name'])))} && " + shlex.join(
        ["runuser", "-u", entry["name"], "--", "env", *(f"{key}={value}" for key, value in settings.items()),
         str(release_path / "artisan"), FLAG, *arguments])
