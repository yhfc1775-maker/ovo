#!/usr/bin/env python3
"""Check the recorded source census and its review cardinality without rewriting it."""

import argparse
import collections
import copy
import json
from pathlib import Path
import subprocess
import tempfile


ROOT = Path(__file__).resolve().parents[2]
SNAPSHOT = ROOT / "audit/evidence/current"
IDENTITY = ("file", "function", "line", "sink", "expr")


def read(directory, name):
    return json.loads((directory / name).read_text())


def identity(row):
    return tuple(row[key] for key in IDENTITY)


def check(captured, fresh):
    errors = []
    for name in ("source-files.json", "source-counts.json", "registration-sites.json", "function-index.json", "raw-error-candidates.json"):
        if captured[name] != fresh[name]:
            errors.append(f"{name}: source or census changed; perform a new review before replacing the snapshot")

    candidates = captured["raw-error-candidates.json"]
    reviewed = captured["raw-error-reviewed.json"]
    if not candidates or not captured["source-files.json"]:
        errors.append("source/candidate census is empty")
    counts = collections.Counter(identity(row) for row in candidates)
    dispositions = collections.Counter(identity(row) for row in reviewed)
    if counts - dispositions:
        errors.append(f"missing dispositions: {list((counts - dispositions).elements())[:3]}")
    if dispositions - counts:
        errors.append(f"stale dispositions: {list((dispositions - counts).elements())[:3]}")
    duplicates = sum(value - 1 for value in dispositions.values())
    if duplicates:
        errors.append(f"duplicate dispositions: {duplicates}")
    for row in reviewed:
        if not all(row.get(key) for key in ("verdict", "basis", "review_level", "provenance")):
            errors.append(f"incomplete disposition: {identity(row)}")

    summary = captured["raw-error-reconciliation.json"]
    expected = {
        "status": "reconciled",
        "candidate_count": len(candidates),
        "reviewed_count": len(reviewed),
        "candidate_minus_reviewed": [],
        "reviewed_minus_candidate": [],
        "duplicates": duplicates,
        "class_counts": dict(collections.Counter(row["verdict"] for row in reviewed)),
        "review_level_counts": dict(collections.Counter(row["review_level"] for row in reviewed)),
    }
    for key, value in expected.items():
        if summary.get(key) != value:
            errors.append(f"raw-error-reconciliation.json: {key} does not match its inputs")
    return errors


def selftest(captured, fresh):
    variants = []
    missing = copy.deepcopy(captured)
    missing["raw-error-reviewed.json"].pop()
    variants.append(("missing review", missing, "missing dispositions"))
    duplicate = copy.deepcopy(captured)
    duplicate["raw-error-reviewed.json"].append(copy.deepcopy(duplicate["raw-error-reviewed.json"][0]))
    variants.append(("duplicate review", duplicate, "duplicate dispositions"))
    helper = copy.deepcopy(captured)
    helper["source-files.json"][0]["sha256"] = "0" * 64
    variants.append(("changed helper/source", helper, "source-files.json"))
    stale = copy.deepcopy(captured)
    stale["raw-error-reviewed.json"][0]["expr"] = "unreviewed_expression"
    variants.append(("stale expression", stale, "stale dispositions"))
    empty = copy.deepcopy(captured)
    empty["raw-error-candidates.json"] = []
    variants.append(("empty census", empty, "census is empty"))
    for label, variant, expected in variants:
        errors = check(variant, fresh)
        if not any(expected in message for message in errors):
            raise RuntimeError(f"selftest failed to reject {label}: {errors}")
        print(f"selftest: rejected {label}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--selftest", action="store_true")
    args = parser.parse_args()
    names = (
        "source-files.json", "source-counts.json", "registration-sites.json", "function-index.json",
        "raw-error-candidates.json", "raw-error-reviewed.json", "raw-error-reconciliation.json",
    )
    captured = {name: read(SNAPSHOT, name) for name in names}
    with tempfile.TemporaryDirectory(prefix="ovo-audit-census-") as output:
        directory = Path(output)
        subprocess.run(["go", "run", str(ROOT / "audit/tools/census.go"), str(ROOT), output], cwd=ROOT, check=True)
        fresh = {name: read(directory, name) for name in names if name not in ("function-index.json", "raw-error-reviewed.json", "raw-error-reconciliation.json")}
        fresh["function-index.json"] = [
            {key: row[key] for key in ("file", "name", "line", "end", "params")}
            for row in read(directory, "functions.json")
        ]
    errors = check(captured, fresh)
    if errors:
        for error in errors:
            print(f"FAIL: {error}")
        return 1
    if args.selftest:
        selftest(captured, fresh)
    print(f"PASS: {len(captured['source-files.json'])} source files; {len(captured['raw-error-candidates.json'])} candidates; no missing/stale/duplicate dispositions")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
