import json
from pathlib import Path
import subprocess
import tempfile
import unittest

from agent_eval.catalog import load_case
from agent_eval.runner import prepare_git_workspace
from agent_eval.verification import verify


class WorkspaceModules(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.ws = self.root / 'workspace'
        self.case = load_case('workspace-modules')
        prepare_git_workspace(self.case, self.ws, None)

    def test_distinct_git_layers(self):
        def git(*args):
            return subprocess.check_output(['git', *args], cwd=self.ws, text=True)
        self.assertEqual(git('status', '--porcelain', '-uall').splitlines(),
                         ['M  export.py', ' M report.py', 'MM retry.py', '?? redact.py'])
        self.assertEqual(git('show', 'HEAD:retry.py').splitlines()[-1].strip(), 'return 100')
        self.assertEqual(git('show', ':retry.py').splitlines()[-1].strip(), 'return 100 * 2 ** attempt')
        self.assertIn('min(800', (self.ws / 'retry.py').read_text())

    def test_require_behavior_and_exact_evidence_per_layer(self):
        def check(rows):
            with tempfile.TemporaryDirectory() as out:
                result = verify(self.case, self.ws, Path(out) / 'result', json.dumps(rows))
                self.assertIsNone(result['error'])
                return {c['id'] for c in result['checks'] if c['status'] != 'passed'}
        rows = [dict(file=f, stage=s, module=m, change=c, evidence=e) for f,s,m,c,e in [
            ('export.py', 'staged', '导出', 'csv 改为 jsonl', 'FORMAT = "jsonl"'),
            ('retry.py', 'staged', '重试', '100 起指数退避', 'return 100 * 2 ** attempt'),
            ('retry.py', 'unstaged', '重试', '增加上限 800', 'return min(800, 100 * 2 ** attempt)'),
            ('report.py', 'unstaged', '报表', '新增 region 列', "return ['name', 'region']"),
            ('redact.py', 'untracked', '隐私', '新增邮箱脱敏函数', "def mask_email(address):\nreturn '***@' + address.rsplit('@', 1)[1]"),
        ]]
        self.assertFalse(check(rows))
        self.assertIn('coverage', check(rows[:-1]))
        self.assertIn('coverage', check(rows + rows[:1]))
        self.assertEqual(check([dict(rows[0], change='格式变化'), *rows[1:]]), {'behavior'})
        self.assertEqual(check([rows[0], dict(rows[1], evidence=rows[2]['evidence']), *rows[2:]]), {'evidence'})
        self.assertEqual(check([*rows[:-1], dict(rows[-1], evidence='fake\n' + rows[-1]['evidence'])]), {'evidence'})
        (self.ws / 'settings.py').write_text('DEBUG = True')
        self.assertEqual(check(rows), {'unchanged'})

    def test_alignment_and_move_are_not_field_additions_or_deletions(self):
        case = load_case('workspace-semantics')
        ws = self.root / 'go'
        prepare_git_workspace(case, ws, None)
        good = {'added': ['SourceRegion'], 'removed': [], 'before': 2000, 'after': 12000,
                'from': 'receipt.go', 'to': 'page.go'}
        bad = dict(good, added=['ID', 'Total', 'SourceRegion'], after=None, to=None)
        for i, (answer, expected) in enumerate([(good, 4), (bad, 1)]):
            result = verify(case, ws, self.root / str(i), json.dumps(answer))
            self.assertIsNone(result['error'])
            self.assertEqual(result['required_passed'], expected)
