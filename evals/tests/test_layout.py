import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from threading import Barrier
from unittest.mock import patch

from agent_eval.catalog import ROOT, load_case
from agent_eval.compare import compare
from agent_eval.history import collect, markdown, refresh
from agent_eval.layout import TrialLayout, new_verification
from agent_eval.storage import tree_hash, write_json, EVALUATION_CONTRACT_VERSION
from test_agent_eval import FAKE


class LayoutTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def cli(self, *args):
        env = dict(os.environ, PYTHONPATH=str(ROOT), EVAL_TEST_TELEMETRY=str(self.root/'telemetry'))
        result = subprocess.run([sys.executable, '-m', 'agent_eval', *map(str,args)], env=env,
                                capture_output=True, text=True, timeout=30)
        self.assertEqual(result.returncode,0,result.stderr+result.stdout)
        return result

    @patch.dict(os.environ, LC_ALL='C', PYTHONUTF8='0', PYTHONIOENCODING='utf-8')
    def test_real_cli_layout_history_and_reverification(self):
        binary = self.root/'fake-headless'
        binary.write_text(FAKE.replace('#!/usr/bin/env python3','#!'+sys.executable,1)); binary.chmod(0o700)
        runs = self.root/'runs'
        self.cli('run','--case','review-clean','--binary',binary,'--model','fixed',
                 '--output',runs,'--telemetry-root',self.root/'telemetry','--allow-user-config','--label','layout-smoke')
        run = next(runs.glob('run-*'))
        summary=json.loads((run/'summary.json').read_text())['trials'][0]
        self.assertGreaterEqual(summary['settlement_s'], 3)
        self.assertGreaterEqual(summary['response_s'], 0)
        self.assertIn('Session errors', (run/'report.md').read_text())
        manifest=json.loads((run/'run.json').read_text())
        self.assertEqual(manifest['layout_version'],2)
        self.assertEqual(manifest['source']['directory'],'source')
        self.assertFalse((run/'source/source.patch').exists())
        self.assertFalse((run/'source/untracked-source.tar.gz').exists())
        self.assertIsInstance(manifest['source']['dirty'], bool)
        self.assertTrue((run/'source/config-receipt.json').exists())
        self.assertFalse((runs/'index.md').exists())
        self.cli('history','--root',runs,'--refresh')
        self.assertTrue((runs/'index.md').exists())
        trial=run/manifest['trials'][0]
        self.assertEqual(json.loads((trial/'receipt.json').read_text())['evaluation_contract_version'], EVALUATION_CONTRACT_VERSION)
        for relative in ['trace/protocol.jsonl','trace/calls.jsonl','trace/events.jsonl',
                         'verification/v1/results/verification.json','case/fixture/cache.py','product/cache.py']:
            self.assertTrue((trial/relative).exists(),relative)
        self.assertFalse((trial/'protocol.jsonl').exists())
        self.assertTrue(json.loads((trial/'outcome.json').read_text())['success'])
        self.assertIn('layout-smoke',self.cli('history','--root',runs,'--case','review-clean').stdout)
        for relative in ['workspace', 'verification/v1/workspace', 'analysis']:
            self.assertFalse((trial/relative).exists(),relative)
        original = (trial/'product/cache.py').read_bytes()
        self.cli('reverify',trial)
        self.assertTrue((trial/'verification/v2/results/verification.json').exists())
        self.assertFalse((trial/'verification/v2/workspace').exists())
        self.assertEqual((trial/'product/cache.py').read_bytes(),original)
        self.cli('compare',run,run,'--output',self.root/'comparison')
        self.assertEqual(json.loads((self.root/'comparison/comparison.json').read_text())['counts'],{'both_success':1})

        write_json(trial / 'state.json', {'status': 'running'})
        result = subprocess.run([sys.executable, '-m', 'agent_eval', 'reverify', str(trial)],
                                env=dict(os.environ, PYTHONPATH=str(ROOT)), capture_output=True, text=True)
        self.assertEqual(result.returncode, 2)
        self.assertIn('unfinished trial', result.stderr)
        self.assertFalse((trial / 'verification/v3').exists())

    def test_reports_show_partial_usage_when_a_rotated_call_log_is_unreadable(self):
        log = self.root / 'telemetry/logs/llm-calls.jsonl.1'
        log.mkdir(parents=True)
        binary = self.root / 'fake-headless'
        binary.write_text(FAKE.replace('#!/usr/bin/env python3', '#!' + sys.executable, 1))
        binary.chmod(0o700)
        runs = self.root / 'runs'
        self.cli('run', '--case', 'review-clean', '--binary', binary, '--model', 'fixed',
                 '--output', runs, '--telemetry-root', self.root / 'telemetry', '--allow-user-config')
        run = next(runs.glob('run-*'))
        trial = next((run / 'trials').iterdir())
        raw = json.loads((trial / 'outcome.json').read_text())
        self.assertEqual(raw['cost']['observed_total_tokens'], 120)
        summary = json.loads((run / 'summary.json').read_text())['trials'][0]
        history = refresh(runs)
        for record in (summary, history['records'][0]):
            self.assertIsNone(record['cost']['model_calls'])
            self.assertIsNone(record['cost']['total_tokens'])
            self.assertEqual(record['cost']['tool_started'], 1)
            self.assertEqual(record['cost']['observed_total_tokens'], 120)
        self.assertIn('unknown / ≥120', markdown(history))
        self.assertNotIn('Model calls: 1;', (trial / 'report.md').read_text())

    def test_run_with_missing_summary_is_marked_interrupted(self):
        from agent_eval.__main__ import main

        def fail_summary(path, data):
            if path.name == 'summary.json':
                raise OSError('summary write failed')
            write_json(path, data)

        def completed_trial(case, binary, model, mode, telemetry, directory, *args, **kwargs):
            outcome = {'success': True, 'stop_reason': 'settled', 'cost': {},
                       'verification': {'required_passed': 1, 'required_total': 1}}
            write_json(directory / 'outcome.json', outcome)
            return outcome

        args = ['agent_eval', 'run', '--case', 'review-clean', '--binary', sys.executable,
                '--model', 'fixed', '--output', str(self.root), '--telemetry-root',
                str(self.root / 'telemetry'), '--allow-user-config']
        with patch.object(sys, 'argv', args), patch('agent_eval.__main__.run_trial', completed_trial), \
                patch('agent_eval.__main__.write_json', fail_summary):
            with self.assertRaisesRegex(OSError, 'summary write failed'):
                main()
        manifest = next(self.root.glob('run-*/run.json'))
        self.assertEqual(json.loads(manifest.read_text())['status'], 'interrupted')

    def test_reverify_retains_standalone_bytecode_in_frozen_case(self):
        from agent_eval.runner import run_trial
        import py_compile

        source = self.root / 'source'
        shutil.copytree(ROOT / 'cases/review-clean', source)
        bytecode = source / 'verify.pyc'
        py_compile.compile(str(source / 'verify.py'), cfile=str(bytecode), doraise=True)
        binary = self.root / 'fake-headless'
        binary.write_text(FAKE.replace('#!/usr/bin/env python3', '#!' + sys.executable, 1))
        binary.chmod(0o700)
        trial, telemetry = self.root / 'trial', self.root / 'telemetry'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(telemetry)}):
            result = run_trial(load_case('review-clean', case_dir=source), binary,
                               'fixed', 'standard', telemetry, trial, 1)
        self.assertTrue(result['success'], result)
        self.assertEqual((trial / 'case/verify.pyc').read_bytes(), bytecode.read_bytes())
        self.cli('reverify', trial)

    def test_layout_version_and_append_only_outputs(self):
        trial=self.root/'trial';trial.mkdir()
        write_json(trial/'receipt.json',{'layout_version':99})
        with self.assertRaises(ValueError):TrialLayout.read(trial)
        self.assertEqual(new_verification(trial).name,'v1')
        self.assertEqual(new_verification(trial).name,'v2')
        with self.assertRaises(FileExistsError):new_verification(trial,trial/'verification/v2')
        write_json(trial/'receipt.json',{})
        with self.assertRaises(ValueError):TrialLayout.read(trial)
        for target in [trial/'product/recheck', trial/'trace/new', trial/'case/new', trial,
                       trial/'verification/v1/results/new', trial/'verification/arbitrary']:
            with self.assertRaises(ValueError):new_verification(trial,target)
            self.assertFalse(target.exists() and target != trial)
        (trial/'product').mkdir()
        (self.root/'alias').symlink_to(trial/'product',target_is_directory=True)
        with self.assertRaises(ValueError):new_verification(trial,self.root/'alias/new')

    def test_reverify_reports_invalid_versions_without_traceback(self):
        trial = self.root / "trial"
        trial.mkdir()
        write_json(trial / "outcome.json", {"success": True})
        for receipt, error in [
            ([], "receipt"),
            ({"layout_version": 2, "case_id": None}, "case ID"),
            ({"layout_version": 2.0}, "layout"),
            ({"layout_version": 2, "evaluation_contract_version": "7"}, "evaluation_contract_version"),
        ]:
            with self.subTest(receipt=receipt):
                write_json(trial / "receipt.json", receipt)
                result = subprocess.run([sys.executable, "-m", "agent_eval", "reverify", str(trial)],
                                        env=dict(os.environ, PYTHONPATH=str(ROOT)), capture_output=True, text=True)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(error, result.stderr)
                self.assertNotIn("Traceback", result.stderr)
                self.assertFalse((trial / "verification").exists())

    def test_reverify_rejects_newer_contract_before_scoring(self):
        trial = self.root / 'trial'
        case_dir = trial / 'case'
        shutil.copytree(ROOT / 'cases/conduit-lite', case_dir)
        case = load_case('conduit-lite', case_dir=case_dir)
        product = trial / 'product'
        shutil.copytree(ROOT / 'tests/oracles/conduit-lite', product)
        write_json(trial / 'receipt.json', {'layout_version': 2, 'evaluation_contract_version': EVALUATION_CONTRACT_VERSION + 1,
                   'case_id': 'conduit-lite', 'case_fingerprint': case['fingerprint']})
        write_json(trial / 'outcome.json', {'product_sha256': tree_hash(product)})
        (trial / 'answer.txt').write_text('')
        target = self.root / 'future-contract'
        result = subprocess.run([sys.executable, '-m', 'agent_eval', 'reverify', str(trial), '--output', str(target)],
                                env=dict(os.environ, PYTHONPATH=str(ROOT)), capture_output=True, text=True)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn('unsupported evaluation_contract_version', result.stderr)
        self.assertFalse(target.exists())

    def test_reverify_rejects_metadata_from_another_trial(self):
        trial = self.root / 'trial'
        case_dir = trial / 'case'
        shutil.copytree(ROOT / 'cases/conduit-lite', case_dir)
        case = load_case('conduit-lite', case_dir=case_dir)
        shutil.copytree(ROOT / 'tests/oracles/conduit-lite', trial / 'product')
        receipt = {'trial_id': trial.name, 'case_id': 'conduit-lite', 'layout_version': 2,
                   'evaluation_contract_version': EVALUATION_CONTRACT_VERSION, 'case_fingerprint': case['fingerprint']}
        outcome = {'trial_id': trial.name, 'product_sha256': tree_hash(trial / 'product')}
        (trial / 'answer.txt').write_text('')
        for name in ('outcome', 'receipt'):
            with self.subTest(artifact=name):
                records = {'receipt': receipt.copy(), 'outcome': outcome.copy()}
                records[name]['trial_id'] = 'other-trial'
                for artifact, value in records.items():
                    write_json(trial / (artifact + '.json'), value)
                target = self.root / ('recheck-' + name)
                result = subprocess.run([sys.executable, '-m', 'agent_eval', 'reverify', str(trial),
                                         '--output', str(target)], env=dict(os.environ, PYTHONPATH=str(ROOT)),
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn(name + ' trial_id', result.stderr)
                self.assertFalse(target.exists())

    def test_reverify_missing_answer_leaves_explicit_output_available_for_retry(self):
        trial = self.root / 'trial'
        case_dir = trial / 'case'
        shutil.copytree(ROOT / 'cases/conduit-lite', case_dir)
        case = load_case('conduit-lite', case_dir=case_dir)
        product = trial / 'product'
        shutil.copytree(ROOT / 'tests/oracles/conduit-lite', product)
        write_json(trial / 'receipt.json', {'layout_version': 2, 'evaluation_contract_version': EVALUATION_CONTRACT_VERSION,
                   'case_id': 'conduit-lite', 'case_fingerprint': case['fingerprint']})
        write_json(trial / 'outcome.json', {'product_sha256': tree_hash(product)})
        target = self.root / 'recheck'
        failed = subprocess.run([sys.executable, '-m', 'agent_eval', 'reverify', str(trial), '--output', str(target)],
                                env=dict(os.environ, PYTHONPATH=str(ROOT)), capture_output=True, text=True)
        self.assertEqual(failed.returncode, 2, failed.stderr)
        self.assertIn('answer.txt', failed.stderr)
        self.assertFalse(target.exists())
        (trial / 'answer.txt').write_text('')
        self.cli('reverify', trial, '--output', target)
        self.assertTrue((target / 'source.json').is_file())

    def test_reverify_accepts_frozen_pre_directory_hashes(self):
        trial = self.root / 'trial'
        case_dir = trial / 'case'
        shutil.copytree(ROOT / 'cases/conduit-lite', case_dir)
        case = load_case('conduit-lite', case_dir=case_dir, include_directories=False)
        self.assertNotEqual(case['fingerprint'], load_case('conduit-lite', case_dir=case_dir)['fingerprint'])
        product = trial / 'product'
        shutil.copytree(ROOT / 'tests/oracles/conduit-lite', product)
        (product / 'empty').mkdir()
        write_json(trial / 'receipt.json', {'layout_version': 2, 'evaluation_contract_version': 6,
                   'case_id': 'conduit-lite', 'case_fingerprint': case['fingerprint']})
        write_json(trial / 'outcome.json', {'product_sha256': tree_hash(product, include_directories=False)})
        (trial / 'answer.txt').write_text('')
        self.cli('reverify', trial)

    def test_temporary_workspace_is_removed_on_interruption(self):
        from agent_eval.runner import run_trial
        from agent_eval.catalog import load_case
        observed = []
        def interrupted(*args, workspace, **options):
            workspace.mkdir()
            (workspace/'partial').write_text('partial source')
            observed.append(workspace)
            raise KeyboardInterrupt()
        with patch('agent_eval.runner._run_trial', interrupted):
            with self.assertRaises(KeyboardInterrupt):
                run_trial(load_case('review-clean'), 'unused', 'fixed', 'standard', self.root, self.root/'trial', 1)
        self.assertEqual(len(observed), 1)
        self.assertFalse(observed[0].parent.exists())

    def test_history_preserves_interrupted_and_reports_corrupt_records(self):
        run=self.root/'run-old';run.mkdir()
        write_json(run/'run.json',{'status':'interrupted','trials':['trials/pending'],'trial_specs':{'trials/pending':{'case_id':'snake','repeat':1}}})
        outside=self.root.parent/'private'
        bad=self.root/'run-bad';bad.mkdir()
        write_json(bad/'run.json',{'trials':['../../private']})
        data=refresh(self.root)
        self.assertEqual(len(data['records']),1)
        self.assertIsNone(data['records'][0]['success'])
        self.assertEqual(data['records'][0]['stop'],'unfinished')
        self.assertEqual(len(data['errors']),1)
        self.assertIn('escapes',data['errors'][0]['error'])
        self.assertEqual(data,collect(self.root))

    def test_history_only_links_to_available_trial_artifacts(self):
        run = self.root / 'run-example'
        write_json(run / 'run.json', {'trials': ['pending', 'partial', 'finished']})
        for name in ['pending', 'partial', 'finished']:
            write_json(run / name / 'receipt.json', {'case_id': name})
        (run / 'partial/product').mkdir()
        (run / 'finished/report.md').write_text('done')
        data = refresh(self.root)
        pending, partial, finished = data['records']
        self.assertIsNone(pending['report'])
        self.assertIsNone(pending['product'])
        self.assertEqual(partial['product'], 'run-example/partial/product')
        self.assertEqual(finished['report'], 'run-example/finished/report.md')
        rendered = markdown(data)
        self.assertNotIn('pending/report.md', rendered)
        self.assertNotIn('finished/product', rendered)
        self.assertIn('[product](run-example/partial/product)', rendered)

    def test_history_checks_success_against_recorded_evidence(self):
        run = self.root / 'run-example'
        outcomes = {
            'timeout': {'success': True, 'stop_reason': 'wall_budget'},
            'error': {'success': True, 'error': 'process failed'},
            'failed-check': {'success': True, 'verification': {'product_passed': False}},
            'partial': {'success': True, 'verification': {'required_passed': 1, 'required_total': 2}},
            'false-failure': {'success': False, 'stop_reason': 'settled', 'error': None,
                              'verification': {'product_passed': True}},
            'legacy': {'success': True},
            'legitimate-failure': {'success': False, 'stop_reason': 'wall_budget',
                                   'verification': {'product_passed': True}},
        }
        write_json(run / 'run.json', {'trials': list(outcomes)})
        for name, outcome in outcomes.items():
            write_json(run / name / 'receipt.json', {'case_id': name})
            write_json(run / name / 'outcome.json', outcome)
        data = refresh(self.root)
        self.assertEqual([(r['case_id'], r['success']) for r in data['records']],
                         [('legacy', True), ('legitimate-failure', False)])
        self.assertCountEqual([e['error'].split(':')[0] for e in data['errors']], list(outcomes)[:5])

    def test_history_lists_a_repeated_trial_directory_once(self):
        run = self.root / 'run-example'
        write_json(run / 'run.json', {'trials': ['first', './first', 'second']})
        for name in ['first', 'second']:
            write_json(run / name / 'receipt.json', {'case_id': name})
        data = refresh(self.root)
        self.assertEqual([row['case_id'] for row in data['records']], ['first', 'second'])
        self.assertEqual(len(data['errors']), 1)
        self.assertIn('duplicate', data['errors'][0]['error'])

    def test_history_skips_only_the_damaged_trial(self):
        run = self.root / 'run-example'
        write_json(run / 'run.json', {'trials': ['first', 'broken', 'last']})
        for name in ['first', 'last']:
            write_json(run / name / 'receipt.json', {'case_id': name})
        (run / 'broken').mkdir()
        (run / 'broken/receipt.json').write_bytes(b'{')
        data = refresh(self.root)
        self.assertEqual([r['case_id'] for r in data['records']], ['first', 'last'])
        self.assertEqual(len(data['errors']), 1)
        self.assertIn('broken', markdown(data))

    def test_compare_can_retry_after_correcting_input(self):
        run = self.root / 'run'
        run.mkdir()
        (run / 'run.json').write_bytes(b'{')
        output = self.root / 'comparison'
        with self.assertRaises(ValueError):
            compare(run, run, output)
        self.assertFalse(output.exists())
        write_json(run / 'run.json', {'run_id': 'sample', 'trials': []})
        compare(run, run, output)
        self.assertTrue((output / 'report.md').is_file())
        with self.assertRaises(FileExistsError):
            compare(run, run, output)

    def test_failed_refresh_keeps_previous_indexes(self):
        for existing in (False, True):
            for failure in ('write', 'replace'):
                with self.subTest(existing=existing, failure=failure):
                    root = self.root / f'{existing}-{failure}'
                    manifest = root / 'run-example/run.json'
                    write_json(manifest, {'trials': ['first']})
                    if existing:
                        refresh(root)
                    targets = [root / 'index.json', root / 'index.md']
                    before = [p.read_bytes() if p.exists() else None for p in targets]
                    write_json(manifest, {'trials': ['first', 'second']})
                    if failure == 'write':
                        write_text = Path.write_text

                        def fail_markdown_write(path, *args, **kwargs):
                            if path.name == 'index.md':
                                raise OSError('disk full')
                            return write_text(path, *args, **kwargs)

                        trigger = patch.object(Path, 'write_text', fail_markdown_write)
                    else:
                        replace = os.replace

                        def fail_markdown(src, dst):
                            if Path(dst) == targets[1]:
                                raise OSError('markdown destination unavailable')
                            return replace(src, dst)

                        trigger = patch('agent_eval.history.os.replace', side_effect=fail_markdown)
                    with trigger, self.assertRaises(OSError):
                        refresh(root)
                    self.assertEqual([p.read_bytes() if p.exists() else None for p in targets], before)
                    updated = refresh(root)
                    self.assertEqual(len(updated['records']), 2)
                    self.assertEqual(json.loads(targets[0].read_bytes()), updated)
                    self.assertEqual(targets[1].read_text(encoding='utf-8'), markdown(updated))

    def test_concurrent_refreshes_publish_complete_indexes(self):
        write_json(self.root/'run-old'/'run.json', {'trials': ['trials/one']})
        workers = 6
        start = Barrier(workers)

        def update(_):
            start.wait(timeout=5)
            return refresh(self.root)

        with ThreadPoolExecutor(max_workers=workers) as pool:
            results = list(pool.map(update, range(workers)))
        index = json.loads((self.root/'index.json').read_text())
        self.assertTrue(all(result == index for result in results))
        self.assertEqual((self.root/'index.md').read_text(), markdown(index))


class IndexSymlinkTests(unittest.TestCase):
    def test_refresh_does_not_follow_index_symlink(self):
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory);target=root/'original';target.write_text('untouched')
            (root/'index.md').symlink_to(target)
            with self.assertRaises(ValueError):refresh(root)
            self.assertEqual(target.read_text(),'untouched')
