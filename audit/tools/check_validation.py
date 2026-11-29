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
    require(validation['status'].startswith('completed-'), 'full validation is not complete; prior results are retained separately')
    for name, expected in validation.get('phase3_closure_files', {}).items():
        require(digest((ROOT / name).read_bytes()) == expected, name)
    for name, expected in validation['audit_tool_sha256'].items():
        require(digest((ROOT / name).read_bytes()) == expected, name)
    require(digest((ROOT / 'audit/evidence/current/source-files.json').read_bytes()) == validation['source_files_manifest_sha256'], 'source snapshot manifest')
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
    packages = read(validation.get('backend_package_results', 'audit/evidence/final/backend-package-results.json'))
    captures = {p['evidence'] for p in packages['packages']} | {'postgres-final.jsonl'}
    rows_by_capture = {
        name: [json.loads(line) for line in decoded[name].splitlines()]
        for name in captures
    }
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
    require(len(set(pg_tests)) == len(pg_tests) == 16 and pg_tests == read(validation.get('postgres_test_results', 'audit/evidence/final/postgres-results.json'))['postgres_top_level_passes'], "len(pg_tests) == 16 and pg_tests == read(validation.get('postgres_test_results', 'audit/evidence/final/postgres-results.json'))['postgres_top_level_passes']")
    for path in validation.get('completed_command_records', ('audit/evidence/final/remaining-checks-results.json', 'audit/evidence/final/handler-command-results.json')):
        result = read(path)
        require(result['complete'] and all(r['exit'] == 0 for r in result['records']), path)
    review_path = validation.get('manual_return_chain_reviews')
    if review_path:
        require(digest((ROOT / review_path).read_bytes()) == validation['manual_return_chain_reviews_sha256'], review_path)
        review = read(review_path)
        dispositions = read('audit/evidence/current/raw-error-reviewed.json')
        fields = ('file', 'function', 'line', 'sink', 'expr')
        identity = lambda r: tuple(r[k] for k in fields)
        require(review['fresh_dispositions'] == len(review['dispositions']), review_path)
        for chain in review['chains'].values():
            for name, expected in chain['source_files'].items():
                require(digest((ROOT / name).read_bytes()) == expected, name)
        for row in review['dispositions']:
            matched = [r for r in dispositions if identity(r) == identity(row['identity'])]
            require(len(matched) == 1 and matched[0].get('review_family') == row['family'], row['identity'])
            # The inherited label is allowed only when the row's provenance cites the
            # prior31 body reconciliation (unchanged entry body, recomputed hashes);
            # it must never become a free dodge from re-review.
            level = matched[0]['review_level']
            require(level == 'current-return-chain-review' or (
                level == 'inherited-justified-by-unchanged-body'
                and 'prior31-body-reconciliation.json' in matched[0].get('provenance', '')), row['identity'])
            require(matched[0]['basis'] == row['conclusion'], row['identity'])
    print(f"PASS: {len(artifacts)} tracked, intact captures; tested file hashes match; 22 completed backend package results; 16 recorded PostgreSQL tests")
    print('Integrity and recorded execution evidence only; external and review-scope limits remain in validation.json.')


if __name__ == '__main__':
    main()
