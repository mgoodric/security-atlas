#!/usr/bin/env python3
"""Fail unless the Playwright shards ran exactly the unsharded test list (#3380).

Usage: check-e2e-shards.py LIST.json SHARD_COUNT RESULT.json...

LIST.json is `playwright test --list --reporter=json`; each RESULT.json is one
shard's JSON report. Tests are compared as (project, file, describe path,
title), counted, so a missing, extra or twice-run test fails. A test with no
result did not run. Skipped tests are printed.

Exit 0 complete, 1 incomplete, 2 unusable input.
Self-test: bash scripts/check-e2e-shards_test.sh
"""

import collections
import json
import sys


def tests(path):
    try:
        with open(path) as f:
            report = json.load(f)
        found = []

        def walk(suite, titles):
            for spec in suite.get("specs", []):
                for t in spec["tests"]:
                    key = (t["projectName"], spec["file"], *titles, spec["title"])
                    found.append((key, t))
            for child in suite.get("suites", []):
                walk(child, [*titles, child["title"]])

        # The top-level suite of each file is titled with the file name.
        for suite in report["suites"]:
            walk(suite, [])
    except (OSError, ValueError, KeyError, TypeError) as e:
        print(f"check-e2e-shards: cannot read {path}: {e!r}", file=sys.stderr)
        sys.exit(2)
    return found


def name(key):
    return f"[{key[0]}] {' > '.join(key[1:])}"


def main(argv):
    if len(argv) < 2 or not argv[1].isdigit():
        print(__doc__, file=sys.stderr)
        return 2
    listed = collections.Counter(key for key, _ in tests(argv[0]))
    count, results = int(argv[1]), argv[2:]
    if not listed:
        print("check-e2e-shards: the unsharded list is empty", file=sys.stderr)
        return 2
    problems = []
    if len(results) != count:
        problems.append(f"{count} shards, {len(results)} result files")
    ran = collections.Counter()
    skipped = []
    for path in results:
        for key, t in tests(path):
            if not t.get("results"):
                problems.append(f"did not run: {name(key)}")
                continue
            ran[key] += 1
            if t.get("status") == "skipped":
                skipped.append(name(key))
    problems += [f"missing: {name(k)}" for k in sorted(listed - ran)]
    problems += [f"extra or twice: {name(k)}" for k in sorted(ran - listed)]
    for s in sorted(skipped):
        print(f"skipped: {s}")
    print(
        f"check-e2e-shards: {sum(listed.values())} listed, {sum(ran.values())} ran "
        f"in {len(results)} shards, {len(skipped)} of them skipped"
    )
    for p in problems:
        print(f"check-e2e-shards: {p}", file=sys.stderr)
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
