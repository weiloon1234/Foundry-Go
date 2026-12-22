"""Child process for the boot refusal tests; it imports only what the trampoline needs."""
import importlib.util
import json
import os
import sys
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

TOOLS = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(TOOLS / "lib"))
import boot_admission as diag
import contracts as c
import feature_runtime
from host import Host, Paths


def refusal_process(root, phase, code, mode, pin, entry):
    """Run the frozen trampoline as a oneshot, with only its host paths and root identity mapped."""
    host = Host(Paths(root))
    pin, entry = json.loads(pin), json.loads(entry)
    instance = entry["profile"]["instance_id"]
    host.read_registry = lambda: {"instances": {instance: entry}}
    spec = importlib.util.spec_from_file_location("runtime_v1", TOOLS / "server/runtime_v1.py")
    trampoline = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(trampoline)
    trampoline.os = feature_runtime.os = SimpleNamespace(**{**vars(os), "geteuid": lambda: 0})
    trampoline.ROOT = trampoline.PINS = Path(root) / "pins"
    trampoline.owned = lambda path: path
    trampoline.pin_directory = lambda path: None
    trampoline.Path = lambda name: host.paths.p(name) if str(name).startswith("/proc/") else Path(name)
    os.environ["INVOCATION_ID"] = pin["process"]["invocation_id"]
    launch = Path(root) / "launch.json"
    launch.write_text("{}")
    c.atomic_json(trampoline.PINS / instance / "http" / (os.environ["INVOCATION_ID"] + ".json"),
                  {"helper": pin, "launch_file": str(launch)})
    feature_runtime.Host = lambda: host
    def action(*args):
        if code == "success":
            return 0
        if code == "unexpected":
            raise RuntimeError("token=private-canary")
        raise c.DeployError(code, "token=private-canary")
    feature_runtime._run = action
    # Audit the actual OS calls, including process creation through subprocess.
    def audit(event, args):
        if event in ("os.fork", "os.forkpty", "os.posix_spawn", "subprocess.Popen", "os.system"):
            (Path(root) / "unexpected-call").write_text(event)
            raise AssertionError(event)
    sys.addaudithook(audit)
    record_failure = diag.record_failure
    def record(*args):
        with (Path(root) / "attempt").open("ab") as attempt:
            attempt.write((Path(root) / "stderr").read_bytes() + b"\0")
        def fail_replace(*args):
            raise OSError("private-canary")
        def fail_fsync(*args):
            (Path(root) / "unexpected-call").write_text("fsync")
            raise AssertionError("fsync")
        with patch.object(os, "fsync", side_effect=fail_fsync), patch.object(
                os, "replace", side_effect=fail_replace if mode == "error" else os.replace):
            return record_failure(*args)
    diag.record_failure = record
    sys.stderr.reconfigure(line_buffering=False, write_through=False)
    return trampoline.main([phase, instance, "http", "1", pin["resolution_id"],
                            pin["bundle_sha256"], pin["unit_spec_sha256"]])
