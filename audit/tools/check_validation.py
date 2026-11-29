#!/usr/bin/env python3
"""Verify preserved capture hashes and the completed Go package evidence."""
import gzip
import hashlib
import json
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]


def read(path):
    return json.loads((ROOT / path).read_text())


def digest(data):
    return hashlib.sha256(data).hexdigest()


def require(condition, label):
    if not condition:
        raise ValueError(f"validation failed: {label}")


def main():
    tracked = set(subprocess.check_output(['git', 'ls-files', '-z'], cwd=ROOT).decode().split('\0'))
    validation = read('audit/evidence/current/validation.json')
    for name, expected in validation['audit_tool_sha256'].items():
        require(digest((ROOT / name).read_bytes()) == expected, name)
    manifest_path = validation['raw_artifact_manifest']
    require(digest((ROOT / manifest_path).read_bytes()) == validation['raw_artifact_manifest_sha256'], manifest_path)
    sources_path = validation['tested_files_manifest']
    require(digest((ROOT / sources_path).read_bytes()) == validation['tested_files_manifest_sha256'], sources_path)
    for row in read(sources_path):
        require(digest((ROOT / row['path']).read_bytes()) == row['sha256'], row['path'])
    artifacts = read(manifest_path)['artifacts']
    decoded = {}
    for name, row in artifacts.items():
        require(row['path'] in tracked, f"capture missing from Git index: {row['path']}")
        data = (ROOT / row['path']).read_bytes()
        require(len(data) == row['bytes'] and digest(data) == row['sha256'], name)
        raw = gzip.decompress(data)
        require(len(raw) == row['uncompressed_bytes'] and digest(raw) == row['uncompressed_sha256'], name)
        decoded[name] = raw
    rows_by_capture = {}
    for name in ('backend-initial.jsonl', 'backend-handler-final.jsonl', 'backend-contract-final.jsonl', 'postgres-final.jsonl'):
        # Successful current captures must consist of complete JSON events.
        rows_by_capture[name] = [json.loads(line) for line in decoded[name].splitlines()]
    packages = read('audit/evidence/final/backend-package-results.json')
    require(packages['package_count'] == len(packages['packages']) == 22, "packages['package_count'] == len(packages['packages']) == 22")
    expected_packages = [line.split() for line in decoded['backend-packages.txt'].decode().splitlines()]
    require([p['package'] for p in packages['packages']] == [p[0] for p in expected_packages], 'package coverage')
    for package, declared in zip(packages['packages'], expected_packages):
        require(package['has_tests'] == (int(declared[1]) + int(declared[2]) > 0), package['package'])
        events = [r for r in rows_by_capture[package['evidence']] if r['Package'] == package['package']]
        final = [r for r in events if not r.get('Test') and r['Action'] in ('pass', 'skip', 'fail')]
        expected = 'pass' if package['has_tests'] else 'skip'
        require(final and final[-1]['Action'] == expected, package['package'])
        require(not any(r['Action'] == 'fail' for r in events), package['package'])
        passed = sum(r['Action'] == 'pass' and bool(r.get('Test')) and '/' not in r['Test'] for r in events)
        require(passed == package['top_level_passes'], package['package'])
    pg = rows_by_capture['postgres-final.jsonl']
    require(not any(r['Action'] == 'fail' for r in pg), "not any(r['Action'] == 'fail' for r in pg)")
    pg_tests = [r['Test'] for r in pg if r['Action'] == 'pass' and r.get('Test', '').startswith('TestPostgres') and '/' not in r['Test']]
    require(len(set(pg_tests)) == len(pg_tests) == 16 and pg_tests == read('audit/evidence/final/postgres-results.json')['postgres_top_level_passes'], "len(pg_tests) == 16 and pg_tests == read('audit/evidence/final/postgres-results.json')['postgres_top_level_passes']")
    for path in ('audit/evidence/final/remaining-checks-results.json', 'audit/evidence/final/handler-command-results.json'):
        result = read(path)
        require(result['complete'] and all(r['exit'] == 0 for r in result['records']), path)
    print(f"PASS: {len(artifacts)} tracked, intact captures; tested file hashes match; 22 completed backend package results; 16 PostgreSQL tests")
    print('Integrity and recorded execution evidence only; external and review-scope limits remain in validation.json.')


if __name__ == '__main__':
    main()
