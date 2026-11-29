#!/usr/bin/env python3
"""Check the 318-review handoff, lookback matrix and confirmed-finding closure."""
import argparse
import collections
import copy
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
PHASE = ROOT / 'audit/evidence/phase3'
FIELDS = ('file', 'function', 'line', 'sink', 'expr')


def read(path):
    return json.loads(path.read_text())


def identity(row):
    return tuple(row[k] for k in FIELDS)


def require(condition, message):
    if not condition:
        raise ValueError(message)


def check(data, functions):
    baseline, manual, dispositions, review, lookback, closure, families = data
    expected = {r['id'] for r in baseline['items']}
    require(baseline['total'] == len(expected) == 318, 'remaining baseline must contain 318 unique IDs')
    require(set(manual) == expected, 'missing/extra manual review')
    by_identity = collections.defaultdict(list)
    for row in dispositions:
        by_identity[identity(row)].append(row)
    require(not any(r['review_level'] == 'inherited-disposition' for r in dispositions), 'inherited review remains')
    for ident, row in manual.items():
        require(row['id'] == ident and row['basis'] and row['inspected_functions'], 'empty manual review')
        require(not row['verdict'].startswith('needs-remediation'), 'unresolved review')
        found = by_identity[identity(row['current_identity'])]
        require(len(found) == 1, 'missing/duplicate final disposition')
        require(found[0]['basis'] == row['basis'] and found[0]['verdict'] == row['verdict'], 'changed review conclusion')
        require(found[0]['review_level'] == 'current-return-chain-review', 'wrong review method')
    symbols = {(r['file'], r['name'], r['line'], hashlib.sha256(r['body'].encode()).hexdigest()) for r in functions}
    for chain in review['chains'].values():
        for helper in chain.get('helpers', []):
            require((helper['file'], helper['name'], helper['line'], helper['body_sha256']) in symbols, 'changed helper body')
        for path, expected_hash in chain['source_files'].items():
            require(hashlib.sha256((ROOT / path).read_bytes()).hexdigest() == expected_hash, 'changed reviewed source')
    concerns = lookback['concerns']
    pairs = {(r['partition'], r['dimension']) for r in concerns}
    partitions = {r['partition'] for r in concerns}
    dimensions = {r['dimension'] for r in concerns}
    require(len(concerns) == len(pairs) == 210 and len(partitions) == 30 and len(dimensions) == 7, 'incomplete lookback matrix')
    require(all(sum(r['partition'] == p for r in concerns) == 7 for p in partitions), 'missing partition dimension')
    require(all(r['review'] and r['source'] and r['status'] == 'reviewed-with-declared-boundaries' for r in concerns), 'empty lookback concern')
    for path, expected_hash in lookback['source_files'].items():
        require(hashlib.sha256((ROOT / path).read_bytes()).hexdigest() == expected_hash, 'changed lookback entry')
    require(closure['complete'] and closure['unresolved_P0_P1'] == 0, 'closure incomplete')
    require({r['id'] for r in closure['findings']} == {f'N{i:02d}' for i in range(1, 8)}, 'missing confirmed finding')
    passes = set(closure['completed_regressions'])
    for row in closure['findings']:
        require(row['status'] == 'fixed' and row['regressions'] and set(row['regressions']) <= passes, 'unfixed/unvalidated finding')
    require(not closure['family_difference'], 'unreviewed family difference')
    require(not families['family_difference'], 'unreviewed direct caller')
    for root, family in families['roots'].items():
        actual = {f['name'] for f in functions if any(c['name'] == root for c in (f.get('calls') or []))}
        require(actual == set(family['reviewed_callers']) == set(family['observed_callers']), 'changed family caller set')
    for path, expected_hash in families['source_files'].items():
        require(hashlib.sha256((ROOT / path).read_bytes()).hexdigest() == expected_hash, 'changed family source')


def main():
    args = argparse.ArgumentParser(description=__doc__)
    args.add_argument('--selftest', action='store_true')
    options = args.parse_args()
    data = [read(PHASE / 'remaining-baseline.json'), read(PHASE / 'manual-reviews.json'),
            read(ROOT / 'audit/evidence/current/raw-error-reviewed.json'), read(PHASE / 'reviewed-chains.json'),
            read(PHASE / 'lookback-checklist.json'), read(PHASE / 'finding-closure.json'), read(PHASE / 'return-family-review.json')]
    with tempfile.TemporaryDirectory(prefix='ovo-phase3-check-') as output:
        subprocess.run(['go', 'run', str(ROOT / 'audit/tools/census.go'), str(ROOT), output], cwd=ROOT, check=True)
        functions = read(Path(output) / 'functions.json')
    check(data, functions)
    if options.selftest:
        variants = []
        v = copy.deepcopy(data); v[1].pop(next(iter(v[1]))); variants.append(('missing review', v))
        v = copy.deepcopy(data); v[1][next(iter(v[1]))]['basis'] = 'unreviewed'; variants.append(('changed conclusion', v))
        v = copy.deepcopy(data); next(c for c in v[3]['chains'].values() if c.get('helpers'))['helpers'][0]['body_sha256'] = '0'*64; variants.append(('changed helper body', v))
        v = copy.deepcopy(data); v[4]['concerns'].pop(); variants.append(('missing lookback dimension', v))
        v = copy.deepcopy(data); v[5]['findings'][0]['status'] = 'open'; variants.append(('unfixed finding', v))
        v = copy.deepcopy(data); next(iter(v[6]['roots'].values()))['reviewed_callers'].pop(); variants.append(('changed caller set', v))
        for label, variant in variants:
            try:
                check(variant, functions)
            except (ValueError, KeyError):
                print('selftest: rejected ' + label)
            else:
                raise RuntimeError('failed to reject ' + label)
    print('PASS: 318 newly reviewed identities; zero inherited dispositions; 210 lookback concerns; N01-N07 closed with recorded regressions')
    print('Checks recorded execution/analysis consistency; does not replace independent review or external acceptance.')


if __name__ == '__main__':
    main()
