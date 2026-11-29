#!/usr/bin/env python3
"""Exercise release create/rebuild using gh/git stubs; never publish anything."""
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]


def release_script():
    source = (ROOT / '.github/workflows/docker-build.yml').read_text()
    source = source.split('      - name: Create Release\n', 1)[1]
    source = source.split('        run: |\n', 1)[1]
    source = '\n'.join(line[10:] if line.startswith('          ') else line for line in source.splitlines())
    return source.split('# 上传所有文件到 release', 1)[0]


class ReleaseWorkflowTest(unittest.TestCase):
    def build_notes(self, exists):
        with tempfile.TemporaryDirectory(prefix='ovo-release-test-') as tmp:
            work = Path(tmp)
            (work / 'gh').write_text('''#!/usr/bin/env python3
import json, os, pathlib, sys
args = sys.argv[1:]
if args[:2] == ['release', 'view']:
    sys.exit(0 if os.environ['RELEASE_EXISTS'] == '1' else 1)
if args[:2] not in [['release', 'create'], ['release', 'edit']]:
    raise SystemExit('unexpected external action')
notes = pathlib.Path(args[args.index('--notes-file') + 1]).read_text()
pathlib.Path('captured.json').write_text(json.dumps({'args': args, 'notes': notes}))
''')
            (work / 'git').write_text('''#!/bin/sh
case "$*" in
 *%s*) printf '%s' 'test commit with literal $(touch unexpected)';;
 *%an*) printf '%s' 'Test Author';;
 *%ai*) printf '%s' '2026-11-28 00:00:00 +0000';;
 *) exit 1;;
esac
''')
            for name in ['gh', 'git']:
                (work / name).chmod(0o755)
            script = release_script()
            for key, value in {'needs.check-version.outputs.version': '2.1.34', 'needs.check-version.outputs.image_owner': 'test-owner', 'github.repository': 'test-owner/ovo', 'github.sha': 'abc1234', 'env.REGISTRY': 'ghcr.io'}.items():
                script = script.replace('${{ ' + key + ' }}', value)
            env = dict(os.environ, PATH=tmp + os.pathsep + os.environ['PATH'], GITHUB_SHA='abc1234', RELEASE_EXISTS=str(int(exists)))
            subprocess.run(['bash', '-eu', '-c', script], cwd=tmp, env=env, check=True, capture_output=True)
            self.assertFalse((work / 'unexpected').exists(), 'commit metadata was evaluated as shell')
            return json.loads((work / 'captured.json').read_text())

    def test_create_and_rebuild_use_identical_current_notes(self):
        created, rebuilt = self.build_notes(False), self.build_notes(True)
        self.assertEqual(created['args'][:2], ['release', 'create'])
        self.assertEqual(rebuilt['args'][:2], ['release', 'edit'])
        self.assertEqual(created['notes'], rebuilt['notes'])
        self.assertIn("## What's Changed", rebuilt['notes'])
        self.assertIn('Build 2.1.34 from commit abc1234', rebuilt['notes'])
        self.assertNotIn('d73af7b2', rebuilt['notes'])
        self.assertEqual(rebuilt['notes'].count('sha256sum -c'), 4)

    def test_pages_deploys_the_tested_artifact_with_required_permissions(self):
        source = (ROOT / '.github/workflows/deploy-docs.yml').read_text()
        for text in ['contents: read', 'pages: write', 'id-token: write', 'name: github-pages', 'path: doc/.vitepress/dist']:
            self.assertIn(text, source)
        order = [source.index(text) for text in ['Check online demo before deploy', 'uses: actions/upload-pages-artifact@', 'uses: actions/deploy-pages@', 'Assert live demo version']]
        self.assertEqual(order, sorted(order))
        self.assertNotIn('peaceiris/actions-gh-pages', source)
        for name in ['configure-pages', 'upload-pages-artifact', 'deploy-pages']:
            self.assertRegex(source, r'actions/' + name + r'@[0-9a-f]{40}\b')

    def test_manual_install_and_current_feature_guidance(self):
        manual = (ROOT / 'doc/public/manual/index.html').read_text()
        # Manual install URLs must track the current release version (the
        # canonical source is the skill package version, which the
        # create-release gate asserts equals the tag); a hardcoded version
        # here goes stale on every bump and reds CI for a doc-only change.
        version = json.loads((ROOT / 'skills/ovo-api/package.json').read_text())['version']
        for script in ['install.sh', 'panel_install.sh']:
            self.assertIn('/ovo/releases/download/' + version + '/' + script, manual)
            self.assertIn('sha256sum -c ' + script + '.sha256', manual)
        self.assertNotIn('没有</strong>通行证登录入口', manual)
        self.assertIn('OVO_WEBAUTHN_ORIGIN', manual)
        install = (ROOT / 'doc/guide/install.md').read_text()
        alpine = install.split('Alpine Linux 最小化安装若未包含', 1)[1].split('```bash', 1)[1].split('```', 1)[0]
        self.assertIn('wget -O install.sh ', alpine)
        self.assertIn('sha256sum -c install.sh.sha256', alpine)
        self.assertIn('apk add --no-cache bash', alpine)
        self.assertNotIn('curl ', alpine)


if __name__ == '__main__':
    unittest.main(verbosity=2)
