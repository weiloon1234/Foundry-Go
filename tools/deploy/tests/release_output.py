"""What the program of a release prints, emitted by the Go packages that own the formats."""
import copy
import functools
import json
from pathlib import Path
import subprocess


@functools.cache
def documents():
    result = subprocess.run(["go", "run", "./tools/deploy/tests/fixtures/release-output"],
                            cwd=Path(__file__).resolve().parents[3], check=True, text=True, capture_output=True, timeout=120)
    return json.loads(result.stdout)


def refused_statement(origin, identity, statement, sqlstate, condition, *, applied=()):
    """Return the report of a run that PostgreSQL stopped at this migration."""
    report = copy.deepcopy(documents()["refused-statement"])
    target, = report["targets"]
    target.update(applied=[{"origin": origin, "id": name} for name in applied], interrupted={"origin": origin, "id": identity})
    target["failure"].update(statement=statement, sqlstate=sqlstate, condition=condition)
    return json.dumps(report)
