"""Discover Go fuzz targets and run one timed campaign at a time."""

import os
import re
import subprocess
import sys
from pathlib import Path


TEST_FILES = (
    '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}'
    r'{{range .TestGoFiles}}{{"\t"}}{{$.Dir}}/{{.}}{{end}}'
    r'{{range .XTestGoFiles}}{{"\t"}}{{$.Dir}}/{{.}}{{end}}{{end}}'
)


def discover(go, module, packages):
    listing = subprocess.check_output(
        [go, "list", "-mod=readonly", "-f", TEST_FILES, *packages],
        cwd=module,
        text=True,
    )
    for line in sorted(listing.splitlines()):
        if not line:
            continue
        package, *files = line.split("\t")
        # A Go fuzz target must contain "Fuzz" in an active test file.
        # Avoid compiling unrelated packages. Go decides which names are targets.
        if not any(b"Fuzz" in Path(path).read_bytes() for path in files):
            continue
        names = subprocess.check_output(
            [go, "test", "-mod=readonly", "-list", "^Fuzz", package],
            cwd=module,
            text=True,
        )
        for name in sorted(names.splitlines()):
            if re.fullmatch(r"Fuzz\w*", name):
                yield package, name, Path(files[0]).parent.relative_to(Path.cwd())


def main():
    go, timeout, *modules = sys.argv[1:]
    shard = os.environ.get("FUZZ_SHARD") or "1/1"
    match = re.fullmatch(r"([0-9]+)/([0-9]+)", shard)
    if not match or not 1 <= int(match[1]) <= int(match[2]):
        sys.exit("FUZZ_SHARD must be INDEX/TOTAL with 1 <= INDEX <= TOTAL")
    index, total = map(int, match.groups())
    fuzztime = os.environ["FUZZTIME"]
    packages = os.environ.get("FUZZ_PACKAGES", "").split()
    if packages:
        modules = ["."]
    targets = [
        (module, package, name, directory)
        for module in modules
        for package, name, directory in discover(go, module, packages or ["./..."])
    ]
    if not targets:
        sys.exit("No Go fuzz targets found")
    selected = targets[index - 1 :: total]
    print(f"Fuzz shard {shard}: {len(selected)} of {len(targets)} targets ({fuzztime} each)", flush=True)
    for module, package, name, directory in selected:
        print(f"Fuzzing {directory}: {name}", flush=True)
        subprocess.run(
            [
                go, "test", "-mod=readonly", f"-timeout={timeout}", "-run", "^$",
                "-fuzz", f"^{name}$", f"-fuzztime={fuzztime}", package,
            ],
            cwd=module,
            check=True,
        )


if __name__ == "__main__":
    try:
        main()
    except subprocess.CalledProcessError as error:
        if error.stdout:
            print(error.stdout, end="", file=sys.stderr)
        sys.exit(error.returncode)
