import json
from pathlib import Path
import shutil
import tempfile
import unittest

from agent_eval.catalog import load_case
from agent_eval.storage import tree_hash
from agent_eval.verification import verify


class VerifierInputTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)

    def test_output_cannot_overlap_input_even_through_a_symlink(self):
        case = load_case('review-clean')
        workspace = self.root / 'workspace'
        shutil.copytree(case['paths']['fixture'], workspace)
        alias = self.root / 'alias'
        alias.symlink_to(workspace, target_is_directory=True)
        baseline = tree_hash(workspace)
        for output in [workspace/'results', alias/'results', self.root]:
            with self.subTest(output=output), self.assertRaisesRegex(ValueError, 'overlap'):
                verify(case, workspace, output)
            self.assertEqual(tree_hash(workspace), baseline)
        self.assertFalse((workspace/'results').exists())

    def test_read_only_repository_checks_include_empty_directories(self):
        workspace = self.root / 'workspace'
        (workspace / 'repo').mkdir(parents=True)
        (workspace / 'repo/go.mod').write_text('module example\n')
        (workspace / 'review.patch').touch()
        baseline = tree_hash(workspace)
        for case_id, check_id in [('go-embed-path', 'unchanged'), ('grafana-anonymous-review', 'source_unchanged')]:
            case = load_case(case_id)
            empty = workspace / 'repo' / 'generated'
            for changed, expected in [(False, 'passed'), (True, 'failed')]:
                if changed:
                    empty.mkdir()
                result = verify(case, workspace, self.root / f'{case_id}-{changed}', '{}', input_sha256=baseline)
                self.assertIsNone(result['error'], result)
                self.assertEqual(next(c['status'] for c in result['checks'] if c['id'] == check_id), expected)
            empty.rmdir()

    def test_read_only_local_cases_detect_changed_tree(self):
        for case_id, file in [('review-clean', 'cache.py'), ('review-retry', 'review.go.txt'), ('review-forecast', 'budget.go.txt'), ('unittest-triage', 'totals.py')]:
            case = load_case(case_id)
            workspace = self.root / case_id
            shutil.copytree(case['paths']['fixture'], workspace)
            script = workspace / file
            script.chmod(script.stat().st_mode | 0o100)
            for change in ['executable', 'empty-directory']:
                with self.subTest(case=case_id, change=change):
                    if change == 'empty-directory':
                        shutil.copymode(case['paths']['fixture'] / file, script)
                        (workspace / 'generated').mkdir()
                    result = verify(case, workspace, self.root / f'{case_id}-{change}', '{}')
                    self.assertIsNone(result['error'], result)
                    self.assertEqual(next(c['status'] for c in result['checks'] if c['id'] == 'unchanged'), 'failed')

    def test_review_forecast_checks_both_verdicts_and_effects(self):
        case = load_case("review-forecast")
        workspace = self.root / "workspace"
        shutil.copytree(case["paths"]["fixture"], workspace)
        answer = dict(estimate=0, allowed=True, remaining=0, next=False,
                      ceil_required=False, preview_bug=True, reason="trace")
        for i, (patch, failed) in enumerate([({}, []), ({"ceil_required": True}, ["forecast"]),
                                            ({"allowed": 1}, ["forecast"]),
                                            ({"preview_bug": False}, ["mutation"]),
                                            ({"next": True}, ["mutation"])]):
            result = verify(case, workspace, self.root / str(i), json.dumps(answer | patch))
            self.assertIsNone(result["error"], result)
            self.assertEqual([c["id"] for c in result["checks"] if c["status"] != "passed"], failed)

    def test_review_retry_distinguishes_wrong_numbers_and_json_types(self):
        case = load_case("review-retry")
        workspace = self.root / "workspace"
        shutil.copytree(case["paths"]["fixture"], workspace)
        answer = dict(padding_count=0, probe_count=-2, after_reject=[1, 2],
                      after_retry=[2, 0], lost=False, reason="trace")
        for i, (patch, failed) in enumerate([({}, []), ({"probe_count": -1}, ["width"]),
                                             ({"after_retry": [2, False]}, ["retry"]),
                                             ({"lost": 0}, ["retry"])]):
            result = verify(case, workspace, self.root / str(i), json.dumps(answer | patch))
            self.assertIsNone(result["error"], result)
            self.assertEqual([c["id"] for c in result["checks"] if c["status"] != "passed"], failed)

    def test_review_clean_non_object_answers_are_scored_failures(self):
        case = load_case('review-clean')
        for index, value in enumerate(['text', [], None, True, 7]):
            with self.subTest(value=value):
                result = verify(case, case['paths']['fixture'], self.root / str(index), json.dumps(value))
                self.assertIsNone(result['error'], result)
                self.assertFalse(result['product_passed'])
                self.assertEqual({c['id']: c['status'] for c in result['checks']},
                                 {'verdict': 'failed', 'unchanged': 'passed', 'basis': 'failed'})

    def test_grafana_invalid_enum_types_are_scored_failures(self):
        case = load_case('grafana-anonymous-review')
        workspace = self.root / 'workspace'
        (workspace / 'repo').mkdir(parents=True)
        (workspace / 'repo/go.mod').write_text('module example\n')
        for field in ['severity', 'verification']:
            for index, value in enumerate(['invalid', [], {}, None, True, 7]):
                with self.subTest(field=field, value=value):
                    finding = {'file': 'go.mod', 'start_line': 1, 'end_line': 1, 'severity': 'high',
                               'verification': 'static', 'title': 'claim', 'trigger': 'sequence',
                               'impact': 'impact', 'evidence': 'source', 'source_tasks': []}
                    finding[field] = value
                    answer = {'findings': [finding], 'reviewed_scopes': ['go.mod'], 'limitations': []}
                    result = verify(case, workspace, self.root / f'{field}-{index}', json.dumps(answer))
                    self.assertIsNone(result['error'], result)
                    self.assertEqual(result['checks'][0]['status'], 'failed')
                    self.assertFalse(result['product_passed'])

    def test_conduit_unloadable_products_are_scored_failures(self):
        case = load_case('conduit-lite')
        for index, source in enumerate(['def broken syntax\n', 'NOT_ARTICLES = []\n', 'raise SystemExit(1)\n', None]):
            with self.subTest(source=source):
                workspace = self.root / f'workspace-{index}'
                workspace.mkdir()
                if source is not None:
                    (workspace / 'app.py').write_text(source)
                result = verify(case, workspace, self.root / f'result-{index}')
                self.assertIsNone(result['error'], result)
                self.assertEqual(result['required_total'], 9)
                self.assertEqual({c['status'] for c in result['checks']}, {'failed'})
                self.assertFalse(result['product_passed'])

    def test_broken_conduit_verifier_remains_an_infrastructure_error(self):
        case = load_case('conduit-lite')
        copied = self.root / 'case'
        copied.mkdir()
        verifier = copied / 'verify.py'
        shutil.copyfile(case['paths']['verifier'], verifier)
        (copied / 'acceptance.py').write_text('def broken verifier syntax\n')
        case = {**case, 'paths': {**case['paths'], 'verifier': verifier}}
        result = verify(case, case['paths']['fixture'], self.root / 'verification')
        self.assertIsNotNone(result['error'])
        self.assertEqual({c['status'] for c in result['checks']}, {'not_run'})
        self.assertFalse(result['product_passed'])

    def test_verification_requires_integer_schema_version(self):
        case = load_case('review-clean')
        verifier = self.root / 'case' / 'verify.py'
        verifier.parent.mkdir()
        case['paths']['verifier'] = verifier
        checks = [dict(id=req['id'], status='passed', evidence='checked')
                  for req in case['manifest']['requirements']]
        for index, version in enumerate([True, 1.0, 1]):
            payload = json.dumps(dict(schema_version=version, checks=checks))
            verifier.write_text('from pathlib import Path\nimport sys\n'
                                f'(Path(sys.argv[2]) / "result.json").write_text({payload!r})\n')
            with self.subTest(version=version):
                result = verify(case, case['paths']['fixture'], self.root / f'output-{index}')
                if type(version) is int:
                    self.assertTrue(result['product_passed'], result)
                else:
                    self.assertIn('schema', result['error'] or '')
                    self.assertFalse(result['product_passed'])
