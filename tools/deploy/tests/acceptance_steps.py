"""Let a step of the real host acceptance meet the same deploy tools on a simulated host.

The virtual machines need most of an hour, so a mistake in a step itself must show here.
"""
from contextlib import redirect_stderr
import io
import json
import shutil

from contracts import DeployError
from release_output import refused_statement
import vm_acceptance as vm

SOURCES = ("config/deploy.toml", "internal/app/builder.go")
# The fixture gives these answers. The acceptance itself proves that it does.
REFUSED = json.dumps({"can_start": False, "error": "register provider fixture.refusal failed",
                      "diagnostic": {"types": ["*safeerror.redacted", "*errors.errorString"]}})


def unmigrated():
    return refused_statement("deploy-acceptance", "000003_added", 1, "42P01", "undefined_table", applied=["000002_added"])


class Steps:
    """`build(label)` returns a version, and `request(action, label, options)` the result of a deploy command."""

    def __init__(self, root, mode, *, build, request, remote):
        self.snapshot, self.sources = root / "snapshot", {}
        for name in SOURCES:
            (self.snapshot / name).parent.mkdir(parents=True)
            shutil.copyfile(vm.FIXTURE / name, self.snapshot / name)
        self.run = vm.Run(root, root)
        self.run.mode, self.run.remote, self.run.note = mode, remote, lambda message: None
        self._build, self._request = build, request

    def refused_start(self, units, good):
        self.run.refused_start(self.snapshot, self.build, self.invoke, units, good)

    def failed_migration(self, healthy, good):
        return self.run.failed_migration(self.snapshot, self.build, self.invoke, healthy, good)

    def read(self):
        return {name: (self.snapshot / name).read_text() for name in SOURCES}

    def build(self, label):
        self.sources[label] = self.read()
        return self._build(label)

    def invoke(self, command, action, *, label=None, fails=None, refusal=None, **options):
        code = 0
        try:
            with redirect_stderr(io.StringIO()):
                output = json.dumps(self._request(action, label or action, options))
        except DeployError as error:
            code, output = 1, f"Deployment stopped: {error.code}: {error.detail}\n"
        if fails:
            vm.check_cli_failure(code, output, fails)
        elif refusal:
            vm.check_cli_refusal(code, output, refusal)
        elif code:
            raise AssertionError(output)
        return output
