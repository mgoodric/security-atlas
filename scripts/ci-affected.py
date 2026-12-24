#!/usr/bin/env python3
"""Pick the integration packages of one shard leg that a change can affect (#3380).

Prints the arguments for `go test`, one per line: the affected packages of the
leg, nothing when the leg has none, or the leg's manifest entries unchanged
when the answer cannot be worked out. A non-zero exit also means "run all".

    CHANGED='["internal/x/x.go"]' python3 scripts/ci-affected.py --leg A

Selection is the changed packages, everything that imports them, and every
package whose tests import any of those. docs/ci/FULL_CI.md says what that
misses.
"""

import argparse
import json
import os
import subprocess
import sys

# Files no integration test reads. Embedded files and testdata are placed first,
# and READ_BY before that.
UNREAD_PREFIXES = (
    "changelog.d/",
    "docs/audit-log/",
    "docs-site/",
    "Plans/",
    "isa/",
    "docs/openapi.yaml",
    "cmd/scripts/coverage-thresholds.json",
)
# Files outside any Go package that an integration test does read.
READ_BY = {
    "docs/runbooks/user-roles-canonical-user-id.md": "internal/db",
    "web/lib/contracts/check-enums.golden.json": "internal/db",
}


class RunAll(Exception):
    pass


def parse_go_list(text):
    decoder, at, out = json.JSONDecoder(), 0, []
    text = text.strip()
    while at < len(text):
        obj, at = decoder.raw_decode(text, at)
        out.append(obj)
        while at < len(text) and text[at].isspace():
            at += 1
    return out


def affected(changed, packages, root):
    """Return the repo-relative directories of the affected packages."""
    if not changed:
        raise RunAll("no changed files listed")
    by_dir, path_of, embeds = {}, {}, {}
    for pkg in packages:
        rel = os.path.relpath(pkg["Dir"], root)
        path = pkg["ImportPath"]
        by_dir[rel], path_of[path] = path, rel
        for key in ("EmbedFiles", "TestEmbedFiles", "XTestEmbedFiles"):
            for name in pkg.get(key) or []:
                embeds.setdefault(os.path.join(rel, name), set()).add(path)

    code, tests_only = set(), set()
    for name in changed:
        directory = os.path.dirname(name)
        if name in READ_BY:
            if READ_BY[name] not in by_dir:
                raise RunAll(f"no package at {READ_BY[name]}")
            tests_only.add(by_dir[READ_BY[name]])
        elif name in embeds:
            # Tests read data/ and catalogs/ from disk without importing them.
            if not name.startswith("internal/"):
                raise RunAll(f"{name}: tests elsewhere can read it from disk")
            code |= embeds[name]
        elif name.endswith(".go"):
            if directory not in by_dir:
                raise RunAll(f"{name}: no package in that directory")
            (tests_only if name.endswith("_test.go") else code).add(by_dir[directory])
        elif "/testdata/" in name:
            raise RunAll(f"{name}: testdata can be read from another package")
        elif name.endswith(".md") or name.startswith(UNREAD_PREFIXES):
            continue
        elif name.startswith("web/") and not name.startswith("web/lib/contracts/"):
            continue
        else:
            raise RunAll(f"{name}: not a file this selector can place")

    importers, test_importers = {}, {}
    for pkg in packages:
        for dep in pkg.get("Imports") or []:
            importers.setdefault(dep, set()).add(pkg["ImportPath"])
        for key in ("TestImports", "XTestImports"):
            for dep in pkg.get(key) or []:
                test_importers.setdefault(dep, set()).add(pkg["ImportPath"])

    reached, queue = set(code), list(code)
    while queue:
        for parent in importers.get(queue.pop(), ()):
            if parent not in reached:
                reached.add(parent)
                queue.append(parent)
    chosen = reached | tests_only
    for path in reached:
        chosen |= test_importers.get(path, set())
    return {path_of[p] for p in chosen if p in path_of}


def leg_entries(manifest, leg):
    entries = []
    with open(manifest, encoding="utf-8") as handle:
        for line in handle:
            fields = line.split()
            if len(fields) >= 2 and fields[0] == leg:
                entries.append(fields[1])
    if not entries:
        sys.exit(f"ci-affected: leg {leg} has no packages in {manifest}")
    return entries


def in_leg(directory, entries):
    for entry in entries:
        base = entry.removeprefix("./")
        if base.endswith("/..."):
            base = base.removesuffix("/...")
            if directory == base or directory.startswith(base + "/"):
                return True
        elif directory == base:
            return True
    return False


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--leg", required=True)
    parser.add_argument("--manifest", default="scripts/integration-shards.txt")
    parser.add_argument("--go-list", help="read `go list -json` output from a file")
    parser.add_argument("--root", default=os.getcwd())
    args = parser.parse_args()
    entries = leg_entries(args.manifest, args.leg)
    try:
        try:
            changed = json.loads(os.environ.get("CHANGED", ""))
        except ValueError:
            raise RunAll("the changed-file list is not JSON") from None
        if not isinstance(changed, list) or not all(isinstance(c, str) for c in changed):
            raise RunAll("the changed-file list is not a list of paths")
        if args.go_list:
            with open(args.go_list, encoding="utf-8") as handle:
                text = handle.read()
        else:
            text = subprocess.run(
                ["go", "list", "-tags=integration", "-json", "./..."],
                cwd=args.root,
                capture_output=True,
                text=True,
                check=True,
            ).stdout
        chosen = affected(changed, parse_go_list(text), os.path.realpath(args.root))
    except RunAll as why:
        print(f"ci-affected: running all of leg {args.leg}: {why}", file=sys.stderr)
        print("\n".join(entries))
        return
    picked = sorted(d for d in chosen if in_leg(d, entries))
    print(f"ci-affected: leg {args.leg}: {len(picked)} affected package(s)", file=sys.stderr)
    for directory in picked:
        print(f"./{directory}")


if __name__ == "__main__":
    main()
