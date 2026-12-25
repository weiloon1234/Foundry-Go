#!/usr/bin/env python3
"""Run every deployment unit test, several test files at once.

Each file runs in its own process, as `python3 -m unittest FILE` would run it.
Large files are split: part I of N runs every Nth test, so each test runs exactly once.
"""
import argparse
import concurrent.futures
import os
import subprocess
import sys
import time
import unittest
from pathlib import Path

PART_BYTES = 60_000
# Files whose tests take long for their size: start them first, in this many parts.
SLOW_PARTS = {"test_feature_reconcile": 6, "test_feature_recovery": 4, "test_operations": 2, "test_feature_copies": 2,
              "test_feature_open_connections": 2, "test_feature_interruptions": 2}


def plan(directory):
    """Return (module, part, parts) for every test file, longest work first."""
    files = {path.stem: path.stat().st_size for path in directory.glob("test_*.py")}
    missing = sorted(SLOW_PARTS.keys() - files.keys())
    if not files or missing:
        raise SystemExit(f"no deployment tests to run in {directory}" if not files else f"unknown SLOW_PARTS entries: {missing}")
    names = sorted(files, key=lambda name: (-SLOW_PARTS.get(name, 1), -files[name], name))
    return [(name, part, parts) for name in names
            for parts in [SLOW_PARTS.get(name) or -(-files[name] // PART_BYTES) or 1] for part in range(parts)]


def shard(value):
    index, separator, total = value.partition("/")
    if not (separator and index.isdecimal() and total.isdecimal() and 1 <= int(index) <= int(total)):
        raise argparse.ArgumentTypeError("a shard is INDEX/TOTAL, counted from 1")
    return int(index), int(total)


def flatten(suite):
    for test in suite:
        if isinstance(test, unittest.TestSuite):
            yield from flatten(test)
        else:
            yield test


def run_part(module, part, parts):
    tests = list(flatten(unittest.defaultTestLoader.loadTestsFromName(module)))
    result = unittest.TextTestRunner().run(unittest.TestSuite(tests[part::parts]))
    # The parent reads this line; a process that dies early never prints it.
    print(f"\npart-result tests={result.testsRun} skipped={len(result.skipped)}", flush=True)
    return 0 if result.wasSuccessful() else 1


def start(directory, module, part, parts):
    began = time.monotonic()
    done = subprocess.run([sys.executable, "-B", __file__, "--part", module, str(part), str(parts)],
                          cwd=directory, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    counts = None
    for line in done.stdout.splitlines():
        if line.startswith("part-result "):
            counts = [int(field.partition("=")[2]) for field in line.split()[1:]]
    return done.returncode == 0 and counts is not None, counts or [0, 0], time.monotonic() - began, done.stdout


def main(arguments=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--jobs", type=int, default=min(8, os.cpu_count() or 1), help="test processes at a time")
    parser.add_argument("--shard", type=shard, default="1/1", metavar="INDEX/TOTAL",
                        help="run one share of the parts; every part belongs to exactly one shard")
    parser.add_argument("--directory", type=Path, default=Path(__file__).resolve().parent, help=argparse.SUPPRESS)
    parser.add_argument("--part", nargs=3, help=argparse.SUPPRESS)
    options = parser.parse_args(arguments)
    if options.part:
        sys.path.insert(0, os.getcwd())
        return run_part(options.part[0], int(options.part[1]), int(options.part[2]))
    if options.jobs < 1:
        parser.error("--jobs must be at least 1")
    began, tests, skipped, failed = time.monotonic(), 0, 0, []
    index, total = options.shard
    work = plan(options.directory)[index - 1::total]
    if not work:
        parser.error(f"shard {index}/{total} holds no tests")
    with concurrent.futures.ThreadPoolExecutor(options.jobs) as pool:
        running = {pool.submit(start, options.directory, *item): item for item in work}
        for future in concurrent.futures.as_completed(running):
            module, part, parts = running[future]
            name = module if parts == 1 else f"{module} ({part + 1}/{parts})"
            passed, counts, seconds, output = future.result()
            tests, skipped = tests + counts[0], skipped + counts[1]
            print(f"{'ok  ' if passed else 'FAIL'} {name}  {counts[0]} tests  {seconds:.1f}s", flush=True)
            if not passed:
                failed.append(name)
                print(output, flush=True)
    print(f"\nRan {tests} deployment tests of shard {index}/{total} in {time.monotonic() - began:.1f}s, "
          f"{skipped} skipped, {len(failed)} failed parts")
    if failed:
        print("Failed: " + ", ".join(sorted(failed)))
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main())
