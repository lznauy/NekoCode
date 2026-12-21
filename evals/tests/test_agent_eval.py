import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time
import signal
import unittest
from unittest.mock import patch

from agent_eval.catalog import ROOT, load_case, load_suite
from agent_eval.compare import compare
from agent_eval.history import collect
from agent_eval.runner import run_trial, model_observation
from agent_eval.storage import EVALUATION_CONTRACT_VERSION, read_json, tree_hash, write_json
from agent_eval.telemetry import Telemetry
from agent_eval.verification import verify, stop_process


FAKE = r'''#!/usr/bin/env python3
import json,os,pathlib,sys
root=pathlib.Path(os.environ['EVAL_TEST_TELEMETRY']) if os.environ.get('EVAL_TEST_TELEMETRY') else pathlib.Path.home()/'.nekocode'
if 'EVAL_TEST_HOME_RECORD' in os.environ:
 pathlib.Path(os.environ['EVAL_TEST_HOME_RECORD']).write_text(str(root))
 (root/'worktrees'/'fake').mkdir(parents=True)
sid='test-session'
polls=0
def emit(x):
 print(json.dumps(x),flush=True)
def response(f,body):
 emit({'type':'control_response','response':{'subtype':'success','request_id':f['request_id'],'response':body}})
for line in sys.stdin:
 f=json.loads(line)
 if f['type']=='user':
  uid=f['uuid'];emit({'type':'system','subtype':'init','session_id':sid})
  if uid=='setup-mode':
   mode=f['message']['content'].split()[-1]
   emit({'type':'system','subtype':'message','message':'Mode: '+mode})
  if uid=='task':
   d=root/'sessions'/sid/'runs'/'run-one';d.mkdir(parents=True,exist_ok=True)
   answer=json.dumps({'verdict':'no_bug','reason':'The context manager closes the handle in finally.','files':['cache.py']})
   es=[{'id':'start','run_id':'run-one','type':'run_started','source':{'kind':'headless','id':'task'}},{'id':'tool-1','run_id':'run-one','type':'tool_started','payload':{'tool_name':'read','input':{'path':'cache.py'}}},{'id':'done-1','run_id':'run-one','type':'run_done','payload':{'output':answer}}]
   if os.environ.get('EVAL_TEST_BEHAVIOR')=='different-log-answer':
    es[-1]['payload']['output']='private log is not the delivered answer'
    emit(dict(type='assistant',session_id=sid,user_message_uuid=uid,message=dict(content=[])))
    es.insert(2,dict(id='worker-error',run_id='child',type='tool_completed',payload=dict(tool_name='read',subagent_id='child',is_error=True)))
   if os.environ.get('EVAL_TEST_BEHAVIOR')=='damaged-events':
    es += [{'id':'bad-source','run_id':'bad','type':'run_started','source':None},
           {'id':'bad-run','run_id':['bad'],'type':'run_failed'}]
   if os.environ.get('EVAL_TEST_BEHAVIOR')=='coordinator-failed':es += [{'id':'cs','run_id':'coord','type':'run_started','source':{'kind':'task_completion'}},{'id':'cf','run_id':'coord','type':'run_failed','payload':{}}]
   if mode=='super-agent' and os.environ.get('EVAL_TEST_BEHAVIOR') not in ('missing-background','empty-scheduler','pending-scheduler','role-mismatch','invalid-scheduler'):(root/'sessions'/sid/'background.json').write_text(json.dumps({'version':2,'tasks':[]}))
   (d/'events.jsonl').write_text(''.join(json.dumps(e)+'\n' for e in es))
   logs=root/'logs';logs.mkdir(parents=True,exist_ok=True)
   call={'session':sid,'call_id':'call-one','source':'main','model':'' if os.environ.get('EVAL_TEST_BEHAVIOR')=='missing-model' else 'fixed','in':100,'out':20,'total':120,'new':80,'cached':20,'cache_usage_reported':True,'execution':{'run_id':'run-one'},'seq':1}
   if os.environ.get('EVAL_TEST_BEHAVIOR')=='invalid-call-id':call['call_id']=['bad']
   if os.environ.get('EVAL_TEST_BEHAVIOR')!='late-usage':(logs/'llm-calls.jsonl').write_text(json.dumps(call)+'\n')
  if uid=='task' and os.environ.get('EVAL_TEST_BEHAVIOR')=='invalid-result':
   emit({'type':'result','user_message_uuid':uid,'result':None})
   continue
  if uid=='task' and os.environ.get('EVAL_TEST_BEHAVIOR')=='token-limit':
   emit({'type':'result','user_message_uuid':uid,'is_error':True,'stop_reason':'token_limit','subtype':'error_token_limit','result':'','delivery':{'finalized':True,'changed_tool_calls':1,'answer_available':False,'partial':True}})
   continue
  if uid=='task' and os.environ.get('EVAL_TEST_BEHAVIOR')=='step-limit':
   emit({'type':'result','user_message_uuid':uid,'is_error':True,'stop_reason':'step_limit','subtype':'error_step_limit','result':'Outstanding verification'})
   continue
  if uid=='task' and os.environ.get('EVAL_TEST_BEHAVIOR')=='incomplete':
   emit({'type':'result','user_message_uuid':uid,'is_error':True,'stop_reason':'incomplete','subtype':'error_incomplete','result':'incomplete'})
   continue
  if uid=='task' and os.environ.get('EVAL_TEST_BEHAVIOR')=='budget-result':
   emit({'type':'result','user_message_uuid':uid,'is_error':True,'stop_reason':'call_budget','subtype':'error_call_budget','execution_budget':{'limit':400,'admitted':398,'work_remaining':0,'handoff_remaining':2,'coordinator_remaining':0}})
   continue
  if uid!='task' or os.environ.get('EVAL_TEST_BEHAVIOR')!='undelivered-answer':emit({'type':'result','user_message_uuid':uid,'result':answer if uid=='task' else '', 'is_error':False})
  if uid=='task' and os.environ.get('EVAL_TEST_BEHAVIOR')=='public-coordinator':
   emit({'type':'system','subtype':'init','user_message_uuid':'coordinator-run','nekocode_source':{'kind':'task_completion'}})
   emit({'type':'result','user_message_uuid':'coordinator-run','result':answer.replace('finally.', 'finally; coordinator confirmed.'),'is_error':False})
 elif f['type']=='control_request':
  subtype=f['request']['subtype']
  if subtype=='shutdown':
   if os.environ.get('EVAL_TEST_BEHAVIOR')=='late-usage':(logs/'llm-calls.jsonl').write_text(json.dumps(call)+'\n')
   response(f,{});break
  if subtype=='model.set':response(f,{'model':'fixed'})
  elif subtype=='server.info':response(f,{'model':{'model':'fixed'},'tools':['read'], **({'execution_budget':{'limit':1,'admitted':0,'work_remaining':0,'handoff_remaining':0,'coordinator_remaining':1}} if os.environ.get('EVAL_TEST_BEHAVIOR','').startswith('native-budget') else {})})
  elif subtype=='extensions.list':response(f,{})
  elif subtype=='context.snapshot':
   polls+=1
   behavior=os.environ.get('EVAL_TEST_BEHAVIOR')
   if behavior=='role-mismatch' and f['request'].get('include_background'):
    response(f,{'session_id':sid,'context':{},'background_task_count':1,'background_role_mismatch':True})
    continue
   if behavior in ('empty-scheduler','pending-scheduler','invalid-scheduler') and f['request'].get('include_background'):
    response(f,{'session_id':sid,'context':{},'background_task_count':{'empty-scheduler':0,'pending-scheduler':1,'invalid-scheduler':False}[behavior]})
    continue
   if behavior in ('empty-snapshot','foreign-snapshot','admitting-turn'):
    body={'empty-snapshot':{},'foreign-snapshot':{'session_id':'another-session','context':{}},
          'admitting-turn':{'session_id':sid,'context':{},'run_id':'','user_message_uuid':'coordinator'}}[behavior]
    response(f,body)
    continue
   response(f,{'session_id':sid,'context':{}, **({'run_id':'run-one'} if os.environ.get('EVAL_TEST_BEHAVIOR')=='native-budget-slow-tool' and polls<=4 else {})})
'''


class EvalTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def test_model_identity_allows_avoiding_delegation(self):
        main={'source':'main','model':'fixed','effective_effort':'low'}
        worker={**main,'source':'subagent'}
        compact={**main,'source':'compaction','model':'compact'}
        base,aux=model_observation({'model':'fixed'},[main,worker,compact])
        candidate,_=model_observation({'model':'fixed'},[main])
        self.assertEqual(base,candidate)
        self.assertEqual(aux,{'compaction':[('compact','','low')]})
        different,_=model_observation({'model':'fixed'},[main,{**worker,'model':'different'}])
        self.assertNotEqual(base,different)

    def test_malformed_model_identity_preserves_other_observations(self):
        main = {"source": "main", "model": "fixed", "effective_effort": "low"}
        compact = {"source": "compaction", "model": "small"}
        for invalid in ({"model": ["unknown"]}, {"effective_effort": 3}, {"source": {}}):
            with self.subTest(invalid=invalid):
                fingerprint, auxiliary = model_observation({"model": "fixed"}, [main, compact, {**main, **invalid}])
                self.assertIsNone(fingerprint)
                self.assertEqual(auxiliary, {"compaction": [("small", "", "")]})

    def test_catalog_resources_and_suite(self):
        suite, cases = load_suite('smoke')
        self.assertEqual(len(cases), 3)
        with self.assertRaises(ValueError): load_case('../snake')
        copied = self.root/'catalog'
        shutil.copytree(ROOT/'cases', copied/'cases')
        first = load_case('snake', copied)
        helper = copied/'cases/snake/browser.cjs'
        helper.write_text(helper.read_text()+'\n// verifier changed\n')
        self.assertNotEqual(first['fingerprint'], load_case('snake', copied)['fingerprint'])

    def test_catalog_rejects_malformed_manifests(self):
        directory = self.root / 'cases' / 'review-clean'
        shutil.copytree(ROOT / 'cases' / 'review-clean', directory)
        suite = dict(schema_version=1, id='selected', version=1, cases=['review-clean'])
        for field, value in [('cases', {'review-clean': True}), ('cases', [{}]),
                             ('schema_version', True), ('schema_version', 1.0)]:
            write_json(self.root / 'suites' / 'selected.json', {**suite, field: value})
            with self.subTest(field=field, value=value), self.assertRaises(ValueError):
                load_suite('selected', self.root)

        path = directory / 'case.json'
        case = read_json(path)
        for value in [None, {**case, 'schema_version': True}, {**case, 'budgets': None},
                      {**case, 'prompt': []}, {**case, 'fixture': ''}]:
            write_json(path, value)
            with self.subTest(manifest=value), self.assertRaises(ValueError):
                load_case('review-clean', self.root)

    def test_conduit_seed_fails_and_known_product_passes(self):
        case = load_case('conduit-lite')
        bad = verify(case, case['paths']['fixture'], self.root/'seed')
        self.assertFalse(bad['product_passed'])
        self.assertGreater(bad['required_total']-bad['required_passed'], 0)
        reference = ROOT/'tests/oracles/conduit-lite'
        shutil.copytree(reference, self.root/'reference')
        good = verify(case, self.root/'reference', self.root/'fixed')
        self.assertTrue(good['product_passed'], good)

    def test_negative_review_rejects_false_positive_and_mutation(self):
        case = load_case('review-clean')
        shutil.copytree(case['paths']['fixture'], self.root/'workspace')
        answer=json.dumps({'verdict':'no_bug','reason':'The handle is closed in the context manager finally.','files':['cache.py']})
        self.assertTrue(verify(case,self.root/'workspace',self.root/'good',answer)['product_passed'])
        (self.root/'workspace/unrequested.txt').write_text('unnecessary report')
        self.assertFalse(verify(case,self.root/'workspace',self.root/'extra',answer)['product_passed'])
        (self.root/'workspace/unrequested.txt').unlink()
        wrong=answer.replace('no_bug','bug')
        self.assertFalse(verify(case,self.root/'workspace',self.root/'wrong',wrong)['product_passed'])
        (self.root/'workspace/cache.py').write_text('pass\n')
        self.assertFalse(verify(case,self.root/'workspace',self.root/'modified',answer)['product_passed'])

    def test_telemetry_rotation_dedup_and_missing_is_unknown(self):
        telemetry=Telemetry(self.root,'session')
        self.assertIsNone(telemetry.cost()['model_calls'])
        logs=self.root/'logs';logs.mkdir()
        row={'call_id':'a','session':'session','total':12,'in':10,'out':2,'new':8,'cached':2,'cache_usage_reported':True}
        for name in ['llm-calls.jsonl','llm-calls.jsonl.1']:(logs/name).write_text(json.dumps(row)+'\n'+json.dumps({'call_id':'other','session':'another'})+'\n')
        telemetry.refresh()
        self.assertEqual(telemetry.cost()['model_calls'],1)
        self.assertEqual(telemetry.cost()['fresh_tokens'],8)
        row['call_id']='b';row.pop('in');row['cache_usage_reported']=False
        (logs/'llm-calls.jsonl').write_text(json.dumps(row)+'\n')
        telemetry.refresh()
        self.assertIsNone(telemetry.cost()['input_tokens'])
        self.assertIsNone(telemetry.cost()['fresh_tokens'])

    def fake_binary(self):
        binary=self.root/'fake-headless'
        binary.write_text(FAKE.replace('#!/usr/bin/env python3', '#!'+sys.executable,1))
        binary.chmod(0o700)
        return binary

    def test_disposable_agent_home(self):
        home = self.root / "user"
        data = home / ".nekocode"
        data.mkdir(parents=True)
        record = self.root / "home-record"
        with patch.dict(os.environ, HOME=str(home), EVAL_TEST_HOME_RECORD=str(record), EVAL_TEST_TELEMETRY=""):
            result = run_trial(load_case("review-clean"), self.fake_binary(), "fixed", "standard",
                               data, self.root / "trial", 1)
        self.assertTrue(result["success"], result)
        self.assertEqual(result["cost"]["model_calls"], 1)
        self.assertFalse(Path(record.read_text()).exists())
        self.assertEqual(list(data.iterdir()), [])

    def test_real_protocol_driver_with_fake_backend_and_product_snapshot(self):
        case=load_case('review-clean')
        with patch.dict(os.environ,{'EVAL_TEST_TELEMETRY':str(self.root/'telemetry')}):
            outcome=run_trial(case,self.fake_binary(),'fixed','standard',self.root/'telemetry',self.root/'trial',1,config_fingerprint='a'*64)
        self.assertTrue(outcome['success'],outcome)
        self.assertEqual(outcome['cost']['model_calls'],1)
        self.assertEqual(outcome['cost']['total_tokens'],120)
        self.assertEqual(tree_hash(self.root/'trial/product'),tree_hash(case['paths']['fixture']))
        frames = [json.loads(line)["message"] for line in (self.root/'trial/trace/protocol.jsonl').read_text().splitlines()]
        initialize = next(f["request"] for f in frames if f.get("request_id") == "initialize")
        self.assertEqual(initialize["external_token_limit"], case["manifest"]["budgets"]["total_tokens"])
        self.assertFalse((self.root/'trial/analysis').exists())
        self.assertFalse((self.root/'trial/workspace').exists())
        with self.assertRaises(FileExistsError):
            run_trial(case,self.fake_binary(),'fixed','standard',self.root/'telemetry',self.root/'trial',1)

    def test_invalid_public_result_completes_trial_with_protocol_error(self):
        trial = self.root / 'trial'
        telemetry = self.root / 'telemetry'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(telemetry), 'EVAL_TEST_BEHAVIOR': 'invalid-result'}):
            outcome = run_trial(load_case('review-clean'), self.fake_binary(), 'fixed', 'standard', telemetry, trial, 1)
        self.assertEqual(outcome['stop_reason'], 'harness_error')
        self.assertIn('result', outcome['error'])
        self.assertFalse(outcome['success'])
        self.assertEqual(read_json(trial / 'state.json')['status'], 'finished')
        self.assertEqual((trial / 'answer.txt').read_text(), '')

    def test_empty_fixture_starts_agent(self):
        source = self.root / 'case'
        shutil.copytree(ROOT / 'cases/review-clean', source)
        shutil.rmtree(source / 'fixture')
        (source / 'fixture').mkdir()
        telemetry = self.root / 'telemetry'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(telemetry)}):
            result = run_trial(load_case('review-clean', case_dir=source), self.fake_binary(),
                               'fixed', 'standard', telemetry, self.root / 'trial', 1)
        self.assertEqual(result['stop_reason'], 'settled', result)
        self.assertEqual(result['cost']['model_calls'], 1)

    def test_unknown_handoff_outcome_preserves_completed_trial(self):
        telemetry = self.root / 'telemetry'
        trial = self.root / 'trial'
        task = dict(id='worker', session_id='test-session', status='completed', notified=True, review={'outcome': 'unknown'})
        write_json(telemetry / 'sessions/test-session/background.json', {'version': 2, 'tasks': [task]})
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(telemetry)}):
            result = run_trial(load_case('review-clean'), self.fake_binary(), 'fixed', 'standard', telemetry, trial, 1)
        self.assertTrue(result['success'], result)
        audit = read_json(trial / 'outcome.json')['coordination']
        self.assertIsNone(audit['handoff_outcomes'])
        self.assertEqual(audit['all_runtime_tool_errors'], 0)
        self.assertIn('invalid review outcome', ' '.join(audit['limitations']))

    def test_unreadable_journal_preserves_trial_outcome(self):
        telemetry = self.root / "telemetry"
        trial = self.root / "trial"
        journal = Path("sessions/test-session/runs/unreadable/events.jsonl")
        (telemetry / journal).mkdir(parents=True)
        with patch.dict(os.environ, {"EVAL_TEST_TELEMETRY": str(telemetry)}):
            run_trial(load_case("review-clean"), self.fake_binary(), "fixed", "standard", telemetry, trial, 1)
        outcome = json.loads((trial / "outcome.json").read_text())
        self.assertEqual(outcome["integrity"]["telemetry_read_errors"], {journal.as_posix(): "NotRegularFile"})
        self.assertEqual(outcome["cost"]["tool_started"], 1)
        self.assertEqual(json.loads((trial / "state.json").read_text())["status"], "finished")

    def test_private_log_cannot_replace_public_answer(self):
        trial = self.root / 'public-answer'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(self.root/'telemetry'), 'EVAL_TEST_BEHAVIOR': 'different-log-answer'}):
            outcome = run_trial(load_case('review-clean'), self.fake_binary(), 'fixed', 'standard', self.root/'telemetry', trial, 1)
        self.assertTrue(outcome['success'], outcome)
        self.assertIn('finally.', (trial/'answer.txt').read_text())
        self.assertNotIn('private log', (trial/'answer.txt').read_text())
        self.assertEqual(outcome['cost']['all_runtime_tool_errors'], 1)
        self.assertEqual(outcome['cost']['tool_result_errors'], 0)
        self.assertGreaterEqual(outcome['settlement_s'], 3)
        self.assertLess(outcome['response_s'], outcome['elapsed_s'])

    def test_public_coordinator_result_becomes_final_answer(self):
        trial = self.root / 'coordinator-answer'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(self.root/'telemetry'), 'EVAL_TEST_BEHAVIOR': 'public-coordinator'}):
            outcome = run_trial(load_case('review-clean'), self.fake_binary(), 'fixed', 'super-agent', self.root/'telemetry', trial, 1)
        self.assertTrue(outcome['success'], outcome)
        self.assertIn('coordinator confirmed', (trial/'answer.txt').read_text())

    def test_invalid_protocol_retains_failure_record(self):
        binary=self.root/'bad-headless';binary.write_text('#!'+sys.executable+'\nprint("not json",flush=True)\n');binary.chmod(0o700)
        outcome=run_trial(load_case('review-clean'),binary,'fixed','standard',self.root/'telemetry',self.root/'bad',1)
        self.assertFalse(outcome['success'])
        self.assertEqual(outcome['stop_reason'],'harness_error')
        self.assertIsNone(outcome['cost']['model_calls'])
        self.assertTrue((self.root/'bad/outcome.json').exists())

    def test_damaged_lifecycle_events_do_not_prevent_trial_archival(self):
        trial = self.root / 'damaged-events'
        telemetry = self.root / 'telemetry'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(telemetry), 'EVAL_TEST_BEHAVIOR': 'damaged-events'}):
            outcome = run_trial(load_case('review-clean'), self.fake_binary(), 'fixed', 'standard', telemetry, trial, 1)
        self.assertTrue(outcome['success'])
        self.assertEqual(outcome['integrity']['telemetry_read_errors'],
                         {'sessions/test-session/runs/run-one/events.jsonl': 'InvalidJournalRecord'})
        self.assertEqual(read_json(trial/'state.json')['status'], 'finished')

    def test_non_string_call_id_cannot_establish_complete_cost(self):
        telemetry = self.root / 'telemetry'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(telemetry), 'EVAL_TEST_BEHAVIOR': 'invalid-call-id'}):
            result = run_trial(load_case('review-clean'), self.fake_binary(), 'fixed', 'standard', telemetry, self.root/'trial', 1)
        self.assertFalse(result['integrity']['all_call_ids_present'])
        self.assertEqual(result['cost']['observed_total_tokens'], 120)

    def test_missing_actual_model_has_no_observed_fingerprint(self):
        with patch.dict(os.environ,{'EVAL_TEST_TELEMETRY':str(self.root/'telemetry'),'EVAL_TEST_BEHAVIOR':'missing-model'}):
            result=run_trial(load_case('review-clean'),self.fake_binary(),'fixed','standard',self.root/'telemetry',self.root/'unknown-model',1)
        self.assertIsNone(read_json(self.root/'unknown-model/receipt.json')['observed_model_fingerprint'])

    def test_settlement_requires_an_idle_snapshot_from_the_bound_session(self):
        case = load_case('review-clean')
        case['manifest']['budgets']['wall_seconds'] = 5
        for behavior, stop in [('empty-snapshot', 'harness_error'), ('foreign-snapshot', 'harness_error'),
                               ('admitting-turn', 'wall_budget')]:
            with self.subTest(behavior=behavior), patch.dict(os.environ, {
                    'EVAL_TEST_TELEMETRY': str(self.root / 'telemetry'), 'EVAL_TEST_BEHAVIOR': behavior}):
                outcome = run_trial(case, self.fake_binary(), 'fixed', 'standard',
                                    self.root / 'telemetry', self.root / behavior, 1)
                self.assertEqual(outcome['stop_reason'], stop)
                self.assertFalse(outcome['success'])

    def test_super_direct_reply_requires_explicit_empty_scheduler(self):
        case = load_case('review-clean')
        case['manifest']['budgets']['wall_seconds'] = 6
        for behavior, expected in [('empty-scheduler', 'settled'), ('pending-scheduler', 'wall_budget'), ('role-mismatch', 'wall_budget'),
                                   ('invalid-scheduler', 'harness_error')]:
            telemetry = self.root / behavior / 'telemetry'
            with self.subTest(behavior=behavior), patch.dict(os.environ, {
                    'EVAL_TEST_TELEMETRY': str(telemetry), 'EVAL_TEST_BEHAVIOR': behavior}):
                result = run_trial(case, self.fake_binary(), 'fixed', 'super-agent', telemetry,
                                   self.root / behavior / 'trial', 1)
                self.assertEqual(result['stop_reason'], expected)
                self.assertEqual(result['success'], expected == 'settled')
                self.assertEqual(result['integrity']['background_state_observed'], expected == 'settled')
                if behavior == 'role-mismatch':
                    self.assertIn('different role configuration', result['error'])
                elif behavior == 'pending-scheduler':
                    self.assertIsNone(result['error'])

    def test_super_missing_state_cannot_settle(self):
        case=load_case('review-clean')
        case['manifest']['budgets']['wall_seconds']=5
        with patch.dict(os.environ,{'EVAL_TEST_TELEMETRY':str(self.root/'telemetry'),'EVAL_TEST_BEHAVIOR':'missing-background'}):
            result=run_trial(case,self.fake_binary(),'fixed','super-agent',self.root/'telemetry',self.root/'missing',1)
        self.assertEqual(result['stop_reason'],'wall_budget')
        self.assertFalse(result['success'])
        self.assertTrue(result['verification']['product_passed'])
        self.assertFalse(result['integrity']['background_state_observed'])

    def test_coordinator_failure_is_not_delivery_success(self):
        with patch.dict(os.environ,{'EVAL_TEST_TELEMETRY':str(self.root/'telemetry'),'EVAL_TEST_BEHAVIOR':'coordinator-failed'}):
            result=run_trial(load_case('review-clean'),self.fake_binary(),'fixed','super-agent',self.root/'telemetry',self.root/'failure',1)
        self.assertEqual(result['stop_reason'],'harness_error')
        self.assertFalse(result['success'])
        self.assertEqual(result['failed_runtime_runs'],['coord'])

    def test_call_budget_does_not_invent_undelivered_answer(self):
        case=load_case('review-clean');case['manifest']['budgets']['model_calls']=1
        with patch.dict(os.environ,{'EVAL_TEST_TELEMETRY':str(self.root/'telemetry'),'EVAL_TEST_BEHAVIOR':'undelivered-answer'}):
            result=run_trial(case,self.fake_binary(),'fixed','standard',self.root/'telemetry',self.root/'budget',1)
        self.assertEqual(result['stop_reason'],'call_budget')
        self.assertFalse(result['success'])
        self.assertFalse(result['verification']['product_passed'])
        self.assertFalse(result['public_final_answer_present'])
        self.assertEqual((self.root/'budget/answer.txt').read_text(), '')

    def test_shutdown_usage_is_counted_before_scoring(self):
        case = load_case('review-clean')
        case['manifest']['budgets']['total_tokens'] = 10
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(self.root/'telemetry'), 'EVAL_TEST_BEHAVIOR': 'late-usage'}):
            result = run_trial(case, self.fake_binary(), 'fixed', 'standard', self.root/'telemetry', self.root/'late', 1)
        self.assertEqual(result['cost']['observed_total_tokens'], 120)
        self.assertEqual(result['stop_reason'], 'token_budget')
        self.assertFalse(result['success'])

    def test_unbudgeted_run_observes_cost_without_enforcing_case_limits(self):
        case = load_case('review-clean')
        case['manifest']['budgets'].update(model_calls=1, total_tokens=1, wall_seconds=1)
        path = self.root/'unbudgeted'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(self.root/'telemetry')}):
            result = run_trial(case, self.fake_binary(), 'fixed', 'standard', self.root/'telemetry', path, 1, no_execution_budget=True)
        self.assertTrue(result['success'], result)
        self.assertEqual(result['cost']['total_tokens'], 120)
        receipt = json.loads((path/'receipt.json').read_text())
        for key in ('model_calls', 'total_tokens', 'wall_seconds'):
            self.assertIsNone(receipt['budgets'][key])
        frames = [json.loads(line)['message'] for line in (path/'trace/protocol.jsonl').read_text().splitlines()]
        init = next(f['request'] for f in frames if f.get('request_id') == 'initialize')
        self.assertEqual(init, {'subtype': 'initialize'})

    def test_token_limit_preserves_write_without_inventing_answer(self):
        telemetry = self.root/'telemetry'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(telemetry), 'EVAL_TEST_BEHAVIOR': 'token-limit'}):
            result = run_trial(load_case('review-clean'), self.fake_binary(), 'fixed', 'standard', telemetry, self.root/'trial', 1)
        self.assertEqual(result['stop_reason'], 'token_budget')
        self.assertEqual(result['delivery']['changed_tool_calls'], 1)
        self.assertFalse(result['delivery']['answer_available'])
        self.assertFalse(result['public_final_answer_present'])
        self.assertFalse(result['success'])

    def test_step_limit_preserves_partial_delivery(self):
        path = self.root/'step-limit'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(self.root/'telemetry'), 'EVAL_TEST_BEHAVIOR': 'step-limit'}):
            result = run_trial(load_case('review-clean'), self.fake_binary(), 'fixed', 'standard', self.root/'telemetry', path, 1)
        self.assertEqual(result['stop_reason'], 'step_limit')
        self.assertFalse(result['success'])
        self.assertEqual((path/'answer.txt').read_text().strip(), 'Outstanding verification')

    def test_incomplete_model_result_preserves_stop_reason(self):
        telemetry = self.root/'telemetry'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(telemetry), 'EVAL_TEST_BEHAVIOR': 'incomplete'}):
            result = run_trial(load_case('review-clean'), self.fake_binary(), 'fixed', 'standard', telemetry, self.root/'trial', 1)
        self.assertEqual(result['stop_reason'], 'incomplete')
        self.assertFalse(result['success'])

    def test_budget_result_preserves_role_balances(self):
        path = self.root/'budget-result'
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY':str(self.root/'telemetry'), 'EVAL_TEST_BEHAVIOR':'budget-result'}):
            result = run_trial(load_case('review-clean'),self.fake_binary(),'fixed','standard',self.root/'telemetry',path,1)
        self.assertEqual(result['stop_reason'], 'call_budget')
        self.assertFalse(result['success'])
        self.assertIn('398/400 admitted; remaining ordinary 0, worker handoff 2, coordinator 0', (path/'report.md').read_text())

    def test_native_budget_exact_ceiling_can_settle(self):
        case=load_case('review-clean');case['manifest']['budgets']['model_calls']=1
        with patch.dict(os.environ,{'EVAL_TEST_TELEMETRY':str(self.root/'telemetry'),'EVAL_TEST_BEHAVIOR':'native-budget'}):
            result=run_trial(case,self.fake_binary(),'fixed','standard',self.root/'telemetry',self.root/'native-budget',1)
        self.assertEqual(result['stop_reason'],'settled')
        self.assertTrue(result['success'])
        self.assertEqual(result['execution_budget']['limit'],1)

    def test_native_budget_does_not_add_an_implicit_settlement_deadline(self):
        case = load_case('review-clean')
        case['manifest']['budgets'].update(model_calls=1, wall_seconds=1000)
        ticks = iter(range(10000))
        with patch.dict(os.environ, {'EVAL_TEST_TELEMETRY': str(self.root/'telemetry'),
                                     'EVAL_TEST_BEHAVIOR': 'native-budget-slow-tool'}), \
                patch('agent_eval.runner.time') as clock:
            # Advance logical time while the accepted run finishes its tools.
            # No real 30-second sleep is needed to exercise the former cutoff.
            clock.monotonic.side_effect = lambda: next(ticks)
            result = run_trial(case, self.fake_binary(), 'fixed', 'standard',
                               self.root/'telemetry', self.root/'slow-native-budget', 1)
        self.assertGreater(result['elapsed_s'], 30)
        self.assertEqual(result['stop_reason'], 'settled')
        self.assertTrue(result['success'])

    @unittest.skipUnless(os.name=='posix','process-group lifecycle')
    def test_cleanup_kills_descendant_after_leader_exits(self):
        pidfile=self.root/'child.pid'
        child="import signal,time;signal.signal(signal.SIGTERM,signal.SIG_IGN);time.sleep(60)"
        script="import subprocess,sys,pathlib; p=subprocess.Popen([sys.executable,'-c',"+repr(child)+"]);pathlib.Path("+repr(str(pidfile))+").write_text(str(p.pid))"
        parent=subprocess.Popen([sys.executable,'-c',script],start_new_session=True)
        try:
            parent.wait(timeout=3)
            childpid=int(pidfile.read_text())
        finally:
            stop_process(parent)
        for _ in range(30):
            status=Path('/proc')/str(childpid)/'stat'
            if not status.exists() or status.read_text().split()[2]=='Z':break
            time.sleep(.01)
        else:self.fail('descendant remained alive after group cleanup')

    @unittest.skipUnless(os.environ.get('NEKOCODE_EVAL_BROWSER_TESTS')=='1','optional real Chrome verifier self-check')
    def test_snake_verifier_positive_and_mutations(self):
        case=load_case('snake')
        reference=ROOT/'tests/oracles/snake'
        self.assertTrue(verify(case,reference,self.root/'snake-good')['product_passed'])
        for name,old,new,required in [
            ('collision','head.x<0||head.x>=12||head.y<0||head.y>=12','false','wall_collision'),
            ('timer','clearInterval(timer);snake=','snake=','restart'),
            ('growth','if(eat){score++;spawn();}else snake.pop();','if(eat){spawn();snake.pop();}else snake.pop();','food_growth')]:
            folder=self.root/('snake-'+name);shutil.copytree(reference,folder)
            file=folder/'index.html';text=file.read_text();self.assertIn(old,text);text=text.replace(old,new)
            if name=='timer':text=text.replace("status='running';clearInterval(timer);timer=setInterval","status='running';timer=setInterval")
            file.write_text(text)
            result=verify(case,folder,self.root/('check-'+name))
            checks={c['id']:c['status'] for c in result['checks']}
            self.assertFalse(result['product_passed'],(name,result))
            self.assertEqual(checks[required],'failed',(name,result))

    def make_run(self,name,success=True,fingerprint='case',model='model',tokens=100):
        directory=self.root/name
        trial=directory/'trials/one';trial.mkdir(parents=True)
        write_json(directory/'run.json',{'run_id':name,'trials':['trials/one']})
        write_json(trial/'receipt.json',{'case_id':'snake','repeat':1,'case_fingerprint':fingerprint,'model_requested':model,'mode':'standard','interaction_policy':'deny','external_config_fingerprint':'a'*64,'environment':{},'telemetry_adapter':'test','evaluation_contract_version':EVALUATION_CONTRACT_VERSION,'evaluator_fingerprint':'test','observed_model_fingerprint':'fixed-model','budgets':{'wall_seconds':60,'model_calls':10,'total_tokens':100,'verifier_seconds':10}})
        write_json(trial/'outcome.json',{'success':success,'stop_reason':'settled' if success else 'wall_budget','verification':{'error':None,'required_passed':8 if success else 4},'cost':{'total_tokens':tokens,'model_calls':4,'input_tokens':tokens-10,'output_tokens':10,'fresh_tokens':None,'cached_tokens':None,'tool_started':3},'elapsed_s':20,'integrity':{'calls_observed':True,'all_call_ids_present':True}})
        return directory

    def test_unrepresentable_elapsed_time_is_unknown_in_reports(self):
        base = self.make_run("base")
        candidate = self.make_run("candidate")
        path = candidate / "trials/one/outcome.json"
        outcome = read_json(path)
        outcome["elapsed_s"] = "overflow"
        path.write_text(json.dumps(outcome).replace('"overflow"', '1e400'))
        report = compare(base, candidate, self.root / "comparison")
        self.assertEqual(report["counts"], {"both_success": 1})
        self.assertEqual(report["successful_pair_cost"]["total_tokens"]["paired_success_samples"], 1)
        self.assertEqual(report["successful_pair_cost"]["elapsed_s"]["paired_success_samples"], 0)
        records = {r["run_id"]: r for r in collect(self.root)["records"]}
        self.assertIsNone(records["candidate"]["elapsed_s"])
        self.assertEqual(records["base"]["elapsed_s"], 20)
        json.dumps(report, allow_nan=False)

    def test_median_of_finite_durations_stays_finite(self):
        base = self.make_run("base")
        candidate = self.make_run("candidate")
        for run, seconds in [(base, 0), (candidate, 1e308)]:
            trial = run / "trials/one"
            write_json(trial / "outcome.json", {**read_json(trial / "outcome.json"), "elapsed_s": seconds})
            second = shutil.copytree(trial, run / "trials/two")
            write_json(second / "receipt.json", {**read_json(second / "receipt.json"), "repeat": 2})
            write_json(run / "run.json", {"run_id": run.name, "trials": ["trials/one", "trials/two"]})
        report = compare(base, candidate, self.root / "comparison")
        self.assertEqual(report["successful_pair_cost"]["elapsed_s"], {
            "paired_success_samples": 2, "median_candidate_minus_baseline": 1e308,
        })

    def test_comparison_rejects_malformed_matching_identity_fields(self):
        base = self.make_run("base")
        candidate = self.make_run("candidate")
        original = read_json(base / "trials/one/receipt.json")
        for field, value in [("model_requested", []), ("case_fingerprint", 1), ("telemetry_adapter", True),
                             ("environment", "unknown"), ("environment", {"python": False})]:
            with self.subTest(field=field, value=value):
                for run in (base, candidate):
                    write_json(run / "trials/one/receipt.json", {**original, field: value})
                report = compare(base, candidate, self.root / f"compare-{field}-{type(value).__name__}")
                self.assertEqual(report["counts"], {"incomparable": 1})
                self.assertIn(field, " ".join(report["pairs"][0]["reasons"]))
                self.assertFalse(report["cost_per_delivery"])

    def test_comparison_rejects_non_integer_execution_budgets(self):
        base = self.make_run("baseline")
        candidate = self.make_run("candidate")
        limits = {"wall_seconds": 60, "model_calls": 1, "total_tokens": 100, "verifier_seconds": 10}
        unlimited = {**limits, "wall_seconds": None, "model_calls": None, "total_tokens": None}
        for index, (left, right, expected) in enumerate([
            (limits, {**limits, "model_calls": True}, "incomparable"),
            ({**limits, "verifier_seconds": 1.5}, {**limits, "verifier_seconds": 1.5}, "incomparable"),
            (unlimited, unlimited, "both_success"),
        ]):
            for run, budgets in [(base, left), (candidate, right)]:
                path = run / "trials/one/receipt.json"
                write_json(path, {**read_json(path), "budgets": budgets})
            result = compare(base, candidate, self.root / f"comparison-{index}")
            self.assertEqual(result["counts"], {expected: 1})
            if expected == "incomparable":
                self.assertIn("budgets", " ".join(result["pairs"][0]["reasons"]))
                self.assertFalse(result["cost_per_delivery"])

    def test_comparison_reports_damaged_outcome_evidence_per_pair(self):
        base = self.make_run("baseline")
        candidate = self.make_run("candidate")
        path = candidate / "trials/one/outcome.json"
        original = read_json(path)
        for i, (field, value) in enumerate([
            ("verification", None), ("verification", {}), ("verification", {"required_passed": True}),
            ("verification", {"required_passed": 2, "required_total": 1}),
            ("verification", {"required_passed": 1, "required_total": True}),
            ("verification", {"required_passed": 1, "required_total": 2}),
            ("stop_reason", None),
        ]):
            with self.subTest(field=field, value=value):
                write_json(path, {**original, field: value})
                result = compare(base, candidate, self.root / f"report-{i}")
                self.assertEqual(result["counts"], {"incomparable": 1})
                self.assertIn(field, " ".join(result["pairs"][0]["reasons"]))
                self.assertFalse(result["cost_per_delivery"])

    def test_comparison_excludes_contradictory_success_flags(self):
        base = self.make_run('base')
        candidate = self.make_run('candidate')
        path = candidate / 'trials/one/outcome.json'
        original = read_json(path)
        for i, updates in enumerate([
            {'stop_reason': 'wall_budget'},
            {'error': 'run failed'},
            {'verification': {**original['verification'], 'product_passed': False}},
            {'success': False, 'error': None,
             'verification': {**original['verification'], 'product_passed': True}},
        ]):
            with self.subTest(updates=updates):
                write_json(path, {**original, **updates})
                report = compare(base, candidate, self.root / f'contradiction-{i}')
                self.assertEqual(report['counts'], {'incomparable': 1})
                self.assertFalse(report['cost_per_delivery'])
                self.assertIn('success', ' '.join(report['pairs'][0]['reasons']))

    def test_comparison_accepts_valid_verification_counts(self):
        base = self.make_run("base")
        candidate = self.make_run("candidate", success=False)
        for run, passed in [(base, 8), (candidate, 5)]:
            path = run / "trials/one/outcome.json"
            outcome = read_json(path)
            outcome["verification"].update(required_passed=passed, required_total=8)
            write_json(path, outcome)
        result = compare(base, candidate, self.root / "report")
        self.assertEqual(result["counts"], {"regression": 1})

    def test_comparison_rejects_invalid_trial_manifest(self):
        base = self.make_run('base')
        candidate = self.make_run('candidate')
        for entries in ['', {}, [str(candidate / 'trials/one')], ['.'], [42]]:
            with self.subTest(entries=entries):
                write_json(candidate / 'run.json', {'run_id': 'candidate', 'trials': entries})
                with self.assertRaisesRegex(ValueError, 'trials list|trial path'):
                    compare(base, candidate, self.root / 'comparison')
                self.assertFalse((self.root / 'comparison').exists())

    def test_comparison_tracks_coordinator_cost_without_inventing_zeros(self):
        from agent_eval.compare import delivery_cost
        base, candidate = self.make_run("before"), self.make_run("after")
        samples = []
        for run, count in [(base, 5), (candidate, 2)]:
            path = run / "trials/one/outcome.json"
            outcome = read_json(path)
            outcome["coordination"] = {"coordinator_tool_calls": {
                "task_submit": count, "task_result": 0, "task_list": False}}
            write_json(path, outcome)
            samples.append(outcome)
        report = compare(base, candidate, self.root / "coordination")
        costs = report["successful_pair_cost"]
        self.assertEqual(costs["task_submit"]["median_candidate_minus_baseline"], -3)
        self.assertEqual(costs["task_result"]["paired_success_samples"], 1)
        self.assertEqual(costs["task_list"]["paired_success_samples"], 0)
        samples[0]["success"] = False
        self.assertEqual(delivery_cost(samples)["task_submit_per_delivery"], 7)
        samples[0]["integrity"]["telemetry_read_errors"] = {"session/events.jsonl": 1}
        self.assertIsNone(delivery_cost(samples)["task_submit_per_delivery"])
        del samples[1]["coordination"]
        self.assertIsNone(delivery_cost(samples[1:])["task_submit_per_delivery"])

    def test_comparison_quality_before_cost_and_case_hash_matching(self):
        base=self.make_run('base')
        candidate=self.make_run('candidate',tokens=80)
        c=compare(base,candidate,self.root/'comparison')
        self.assertEqual(c['counts'],{'both_success':1})
        self.assertEqual(c['successful_pair_cost']['total_tokens']['median_candidate_minus_baseline'],-20)
        self.assertEqual(c['successful_pair_cost']['input_tokens']['median_candidate_minus_baseline'],-20)
        self.assertEqual(c['successful_pair_cost']['fresh_tokens']['paired_success_samples'],0)
        self.assertEqual(c['successful_pair_cost']['tool_requests']['paired_success_samples'],0)
        for run, requests in [(base,5),(candidate,3)]:
            path=run/'trials/one/outcome.json'
            outcome=read_json(path);outcome['cost']['tool_requests']=requests;write_json(path,outcome)
        observed=compare(base,candidate,self.root/'comparison-tool-requests')
        self.assertEqual(observed['successful_pair_cost']['tool_requests']['median_candidate_minus_baseline'],-2)
        regression=self.make_run('regression',success=False,tokens=10)
        c=compare(base,regression,self.root/'regression-comparison')
        self.assertEqual(c['counts'],{'regression':1})
        self.assertEqual(c['successful_pair_cost']['total_tokens']['paired_success_samples'],0)
        changed=self.make_run('changed',fingerprint='changed')
        self.assertEqual(compare(base,changed,self.root/'changed-comparison')['counts'],{'incomparable':1})
        for field in ['observed_model_fingerprint','telemetry_adapter']:
            other=self.make_run('different-'+field)
            receipt=read_json(other/'trials/one/receipt.json');receipt[field]='different';write_json(other/'trials/one/receipt.json',receipt)
            self.assertEqual(compare(base,other,self.root/('compare-'+field))['counts'],{'incomparable':1})
        incomplete=self.make_run('incomplete');(incomplete/'trials/one/outcome.json').unlink()
        self.assertEqual(compare(base,incomplete,self.root/'compare-incomplete')['counts'],{'incomparable':1})

    def test_comparison_rejects_duplicate_case_and_repeat_in_one_run(self):
        base = self.make_run('baseline')
        candidate = self.make_run('candidate')
        shutil.copytree(base/'trials/one', base/'trials/two')
        manifest = read_json(base/'run.json')
        manifest['trials'].append('trials/two')
        write_json(base/'run.json', manifest)
        with self.assertRaisesRegex(ValueError, 'duplicate.*snake.*1'):
            compare(base, candidate, self.root/'comparison')
        self.assertFalse((self.root/'comparison').exists())

    def test_legacy_receipt_identity_cannot_match_a_different_repeat(self):
        from agent_eval.history import collect
        base = self.make_run("baseline")
        candidate = self.make_run("candidate")
        path = candidate / "trials/one/receipt.json"
        receipt = read_json(path)
        for index, (case_id, repeat) in enumerate([("snake", True), ("snake", 0), ([], 1)]):
            with self.subTest(case_id=case_id, repeat=repeat):
                write_json(path, {**receipt, "case_id": case_id, "repeat": repeat})
                with self.assertRaisesRegex(ValueError, "identity"):
                    compare(base, candidate, self.root / f"comparison-{index}")
                data = collect(self.root)
                self.assertEqual([r["run_id"] for r in data["records"]], ["baseline"])
                self.assertEqual([e["run_id"] for e in data["errors"]], ["candidate"])

    def test_reports_reject_results_with_missing_or_mismatched_receipts(self):
        from agent_eval.history import collect
        run = self.make_run('run')
        manifest = read_json(run / 'run.json')
        manifest['trial_specs'] = {'trials/one': {'case_id': 'snake', 'repeat': 1}}
        write_json(run / 'run.json', manifest)
        path = run / 'trials/one/receipt.json'
        original = read_json(path)
        for case_id, repeat in [('other', 1), ('snake', 2), (None, 1)]:
            with self.subTest(case=case_id, repeat=repeat):
                if case_id is None:
                    path.unlink()
                else:
                    write_json(path, {**original, 'case_id': case_id, 'repeat': repeat})
                history = collect(self.root)
                self.assertEqual(history['records'], [])
                self.assertIn('receipt', history['errors'][0]['error'])
                with self.assertRaisesRegex(ValueError, 'receipt'):
                    compare(run, run, self.root / 'comparison')

    def test_reports_detect_missing_committed_outcome_and_misfiled_trial_artifacts(self):
        from agent_eval.history import collect
        run = self.make_run('archived')
        trial = run / 'trials/one'
        write_json(trial / 'state.json', {'status': 'finished'})
        for name in ('receipt.json', 'outcome.json'):
            with self.subTest(artifact=name):
                path = trial / name
                correct = read_json(path)
                write_json(path, {**correct, 'trial_id': 'another-trial'})
                self.assertEqual(collect(self.root)['records'], [])
                with self.assertRaisesRegex(ValueError, 'trial_id'):
                    compare(run, run, self.root / 'comparison')
                write_json(path, correct)
        (trial / 'outcome.json').unlink()
        self.assertEqual(collect(self.root)['records'], [])
        with self.assertRaisesRegex(ValueError, 'outcome'):
            compare(run, run, self.root / 'comparison')

    def test_reports_reject_invalid_delivery_status(self):
        from agent_eval.history import collect
        run = self.make_run('run')
        path = run / 'trials/one/outcome.json'
        original = read_json(path)
        for value in [0, 1, 'false', None]:
            with self.subTest(value=value):
                write_json(path, {**original, 'success': value})
                history = collect(self.root)
                self.assertEqual(history['records'], [])
                self.assertIn('success', history['errors'][0]['error'])
                with self.assertRaisesRegex(ValueError, 'success'):
                    compare(run, run, self.root / 'comparison')

    def test_unfinished_outcome_is_hidden_until_trial_is_finalized(self):
        from agent_eval.history import collect
        base = self.make_run('baseline')
        candidate = self.make_run('candidate')
        state = candidate / 'trials/one/state.json'
        for status, classification, success in [('running', 'incomparable', None),
                                                ('finished', 'both_success', True)]:
            with self.subTest(status=status):
                write_json(state, {'status': status})
                comparison = compare(base, candidate, self.root / f'compare-{status}')
                self.assertEqual(comparison['counts'], {classification: 1})
                record = next(row for row in collect(self.root)['records'] if row['run_id'] == 'candidate')
                self.assertIs(record['success'], success)
                self.assertEqual(record['stop'], 'unfinished' if success is None else 'settled')

    def test_shared_missing_metadata_is_not_evidence_of_a_comparable_run(self):
        base = self.make_run('baseline')
        candidate = self.make_run('candidate')
        original = read_json(base/'trials/one/receipt.json')
        for field in ('case_fingerprint', 'model_requested', 'mode', 'interaction_policy', 'budgets', 'environment'):
            with self.subTest(field=field):
                receipt = original.copy()
                del receipt[field]
                for run in (base, candidate):
                    write_json(run/'trials/one/receipt.json', receipt)
                result = compare(base, candidate, self.root/field)
                self.assertEqual(result['counts'], {'incomparable': 1})
                self.assertIn(field, ' '.join(result['pairs'][0]['reasons']))
                self.assertIsNone(result['pairs'][0]['cost_delta'])

    def test_comparison_treats_legacy_parallel_step_sharing_as_disabled(self):
        base = self.make_run("baseline")
        candidate = self.make_run("candidate")
        path = candidate / "trials/one/receipt.json"
        receipt = read_json(path)
        for enabled, expected in [(False, "both_success"), (True, "incomparable")]:
            receipt["parallel_step_sharing"] = enabled
            write_json(path, receipt)
            result = compare(base, candidate, self.root / f"compare-{enabled}")
            self.assertEqual(result["counts"], {expected: 1})

    def test_comparison_validates_optional_receipt_fields(self):
        base = self.make_run("baseline")
        candidate = self.make_run("candidate")
        original = read_json(base / "trials/one/receipt.json")
        examples = [
            ("parallel_step_sharing", 0, False),
            ("parallel_step_sharing", "true", "true"),
            ("auxiliary_models", None, {}),
            ("auxiliary_models", {"review": []}, {"review": []}),
        ]
        for i, (field, left, right) in enumerate(examples):
            with self.subTest(field=field, left=left):
                for run, value in [(base, left), (candidate, right)]:
                    write_json(run / "trials/one/receipt.json", {**original, field: value})
                result = compare(base, candidate, self.root / f"report-{i}")
                self.assertEqual(result["counts"], {"incomparable": 1})
                self.assertIn(field, " ".join(result["pairs"][0]["reasons"]))
                self.assertFalse(result["cost_per_delivery"])

    def test_comparison_checks_models_only_for_shared_auxiliary_roles(self):
        base = self.make_run("baseline")
        candidate = self.make_run("candidate")
        model = [["model", "", ""]]
        path = base / "trials/one/receipt.json"
        write_json(path, {**read_json(path), "auxiliary_models": {"review": model}})
        path = candidate / "trials/one/receipt.json"
        for i, (review, expected) in enumerate([(model, "both_success"), ([["other", "", ""]], "incomparable")]):
            write_json(path, {**read_json(path), "auxiliary_models": {"review": review, "compact": model}})
            result = compare(base, candidate, self.root / f"report-{i}")
            self.assertEqual(result["counts"], {expected: 1})

    def test_comparison_keeps_elapsed_time_when_call_ids_are_missing(self):
        base = self.make_run("base")
        candidate = self.make_run("candidate")
        path = candidate / "trials/one/outcome.json"
        outcome = read_json(path)
        outcome["integrity"]["all_call_ids_present"] = False
        outcome["elapsed_s"] = 27
        write_json(path, outcome)
        result = compare(base, candidate, self.root / "comparison")
        self.assertEqual(result["counts"], {"both_success": 1})
        self.assertEqual(result["successful_pair_cost"]["elapsed_s"], {
            "paired_success_samples": 1, "median_candidate_minus_baseline": 7,
        })
        self.assertEqual(result["successful_pair_cost"]["model_calls"]["paired_success_samples"], 0)

    def test_independent_tool_metrics_survive_missing_model_call_ids(self):
        base = self.make_run("base")
        candidate = self.make_run("candidate")
        for run, calls_known, count in [(base, True, 2), (candidate, False, 5)]:
            path = run / "trials/one/outcome.json"
            outcome = read_json(path)
            outcome["integrity"]["all_call_ids_present"] = calls_known
            outcome["cost"].update(tool_requests=count, tool_started=count)
            write_json(path, outcome)
        result = compare(base, candidate, self.root / "comparison")
        delta = result["pairs"][0]["cost_delta"]
        self.assertIsNone(delta["model_calls"])
        self.assertIsNone(delta["total_tokens"])
        for metric in ("tool_started", "tool_requests"):
            self.assertEqual(delta[metric], 3)
            self.assertEqual(result["successful_pair_cost"][metric]["paired_success_samples"], 1)

    def test_comparison_excludes_only_metrics_from_unreadable_logs(self):
        base = self.make_run('baseline')
        candidate = self.make_run('candidate', tokens=60)
        path = candidate / 'trials/one/outcome.json'
        outcome = read_json(path)
        for name, log, unknown, known in [
            ('calls', 'logs/llm-calls.jsonl.1', 'total_tokens', 'tool_started'),
            ('events', 'sessions/s/runs/r/events.jsonl', 'tool_started', 'total_tokens'),
            ('windows-calls', r'logs\llm-calls.jsonl.1', 'total_tokens', 'tool_started'),
            ('windows-events', r'sessions\s\runs\r\events.jsonl', 'tool_started', 'total_tokens'),
        ]:
            with self.subTest(source=name):
                outcome['integrity']['telemetry_read_errors'] = {log: 'PermissionError'}
                write_json(path, outcome)
                result = compare(base, candidate, self.root / name)
                self.assertEqual(result['counts'], {'both_success': 1})
                reported = result['pairs'][0]['candidate']['cost']
                self.assertIsNone(reported[unknown])
                self.assertEqual(reported[known], outcome['cost'][known])
                costs = result['successful_pair_cost']
                self.assertEqual(costs[unknown]['paired_success_samples'], 0)
                self.assertEqual(costs[known]['paired_success_samples'], 1)
                self.assertEqual(costs['elapsed_s']['paired_success_samples'], 1)
                delivery = result['cost_per_delivery']['snake']['candidate']
                self.assertEqual(delivery['total_tokens_per_delivery'], None if unknown == 'total_tokens' else 60)

    def test_reports_exclude_invalid_cost_counts_independently(self):
        from agent_eval.history import collect
        base = self.make_run("base")
        candidate = self.make_run("candidate")
        path = candidate / "trials/one/outcome.json"
        outcome = read_json(path)
        for label, value in [("text", "120"), ("boolean", True), ("negative", -1), ("fraction", 0.5)]:
            with self.subTest(value=value):
                outcome["cost"]["total_tokens"] = value
                write_json(path, outcome)
                comparison = compare(base, candidate, self.root / label)
                self.assertEqual(comparison["counts"], {"both_success": 1})
                self.assertEqual(comparison["successful_pair_cost"]["total_tokens"]["paired_success_samples"], 0)
                delivery = comparison["cost_per_delivery"]["snake"]["candidate"]
                self.assertIsNone(delivery["total_tokens_per_delivery"])
                self.assertEqual(delivery["model_calls_per_delivery"], 4)
                history = next(row for row in collect(self.root)["records"] if row["run_id"] == "candidate")
                self.assertIsNone(history["cost"]["total_tokens"])

    def test_comparison_requires_boolean_call_integrity_flags(self):
        base = self.make_run("base")
        candidate = self.make_run("candidate")
        path = candidate / "trials/one/outcome.json"
        original = read_json(path)
        for label, integrity in [
            ("text_flag", {**original["integrity"], "calls_observed": "false"}),
            ("numeric_flag", {**original["integrity"], "all_call_ids_present": 1}),
            ("null_integrity", None),
            ("invalid_errors", {**original["integrity"], "telemetry_read_errors": "unknown"}),
        ]:
            with self.subTest(label=label):
                write_json(path, {**original, "integrity": integrity})
                result = compare(base, candidate, self.root / label)
                self.assertEqual(result["successful_pair_cost"]["model_calls"]["paired_success_samples"], 0)
                self.assertIsNone(result["cost_per_delivery"]["snake"]["candidate"]["total_tokens_per_delivery"])
                self.assertEqual(result["successful_pair_cost"]["elapsed_s"]["paired_success_samples"], 1)

    def test_delivery_cost_counts_failed_attempts_without_imputing_unknown_cost(self):
        from agent_eval.compare import delivery_cost
        ok = read_json(self.make_run("good") / "trials/one/outcome.json")
        fail = read_json(self.make_run("failure", success=False, tokens=60) / "trials/one/outcome.json")
        self.assertEqual(delivery_cost([ok, fail]), {"attempts": 2, "deliveries": 1,
                         "model_calls_per_delivery": 8, "total_tokens_per_delivery": 160,
                         "task_submit_per_delivery": None})
        self.assertIsNone(delivery_cost([fail])["model_calls_per_delivery"])
        fail["cost"]["total_tokens"] = None
        self.assertIsNone(delivery_cost([ok, fail])["total_tokens_per_delivery"])
        fail["integrity"]["all_call_ids_present"] = False
        self.assertIsNone(delivery_cost([ok, fail])["model_calls_per_delivery"])

    def test_comparison_uses_contract_not_presentation_source_identity(self):
        base = self.make_run('contract-base')
        candidate = self.make_run('contract-candidate')
        for run, fingerprint in [(base, 'old-source'), (candidate, 'new-source')]:
            path = run / 'trials/one/receipt.json'
            receipt = read_json(path)
            receipt['evaluation_contract_version'] = EVALUATION_CONTRACT_VERSION
            receipt['evaluator_fingerprint'] = fingerprint
            write_json(path, receipt)
        self.assertEqual(compare(base, candidate, self.root / 'same-contract')['counts'], {'both_success': 1})
        path = candidate / 'trials/one/receipt.json'
        receipt['evaluation_contract_version'] = 2
        write_json(path, receipt)
        self.assertEqual(compare(base, candidate, self.root / 'changed-contract')['counts'], {'incomparable': 1})
        del receipt['evaluation_contract_version']
        write_json(path, receipt)
        self.assertEqual(compare(base, candidate, self.root / 'legacy-contract')['counts'], {'incomparable': 1})

    def test_verifier_missing_dependency_is_not_product_success(self):
        case=load_case('snake')
        # Empty product is never green, whether the browser is available or not.
        with patch.dict(os.environ, {'NODE_PATH':'', 'CHROME_BIN':'/missing-chrome'}):
            result=verify(case,case['paths']['fixture'],self.root/'browser-missing')
        self.assertFalse(result['product_passed'])




class ToolCostTests(unittest.TestCase):
    def test_image_rechecks_follow_content_across_prompts_and_paths(self):
        from agent_eval.telemetry import protocol_tool_cost
        rows = []
        for index, digest in enumerate(["a"*64, "a"*64, "b"*64]):
            call = str(index)
            rows.append(dict(type="control_request", request=dict(tool_name="image_understand",
                             tool_use_id=call, input={"_nekocode_approved_image_sha256": digest})))
            rows.append(dict(type="assistant", session_id="s", user_message_uuid="task",
                        message=dict(content=[dict(type="tool_use", id=call, name="image_understand",
                                                   input=dict(path=call, prompt=call))])))
            rows.append(dict(type="user", session_id="s", user_message_uuid="task",
                        message=dict(content=[dict(type="tool_result", tool_use_id=call,
                                                   is_error=index == 0, content="API error (HTTP 429)" if index == 0 else "ok")])))
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "protocol.jsonl"
            for frames, expected in [(rows, 1), (rows[1:], None)]:
                path.write_text("".join(json.dumps(dict(direction="agent", message=f)) + "\n" for f in frames))
                cost = protocol_tool_cost(path, "s")
                self.assertEqual(cost["same_image_rechecks"], expected)
                self.assertEqual(cost["image_rate_limits"], 1)

    def test_image_rechecks_need_unambiguous_sha256(self):
        from agent_eval.telemetry import protocol_tool_cost
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "protocol.jsonl"
            for approvals, expected in [
                ([("one", "a" * 64), ("two", "A" * 64)], 1),
                ([("one", "g" * 64), ("two", "g" * 64)], None),
                ([("one", "b" * 64), ("one", "a" * 64), ("two", "a" * 64)], None),
                ([("one", "a" * 64), ("one", "a" * 64), ("two", "b" * 64)], 0),
            ]:
                with self.subTest(approvals=approvals):
                    frames = [dict(type="control_request", request=dict(tool_name="image_understand",
                              tool_use_id=call, input={"_nekocode_approved_image_sha256": digest}))
                              for call, digest in approvals]
                    frames.append(dict(type="assistant", session_id="s", user_message_uuid="task", message={
                        "content": [dict(type="tool_use", id=call, name="image_understand", input={})
                                    for call in ("one", "two")]}))
                    path.write_text("".join(json.dumps(dict(direction="agent", message=f)) + "\n" for f in frames))
                    cost = protocol_tool_cost(path, "s")
                    self.assertEqual(cost["same_image_rechecks"], expected)
                    self.assertEqual(cost["tool_requests"], 2)

    def test_reused_tool_ids_do_not_mix_image_metrics_across_runs(self):
        from agent_eval.telemetry import protocol_tool_cost
        frames = []
        for run, tool in [('first', 'image_understand'), ('second', 'read')]:
            if tool == 'image_understand':
                frames.append(dict(type='control_request', request=dict(tool_name=tool, tool_use_id='same',
                                   input={'_nekocode_approved_image_sha256': 'a' * 64})))
            for kind, block in [('assistant', dict(type='tool_use', id='same', name=tool, input={})),
                                ('user', dict(type='tool_result', tool_use_id='same', is_error=tool == 'read', content='HTTP 429' if tool == 'read' else 'ok'))]:
                frames.append(dict(type=kind, run_id=run, session_id='s', user_message_uuid='task', message={'content': [block]}))
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / 'protocol.jsonl'
            def metrics():
                path.write_text(''.join(json.dumps({'direction': 'agent', 'message': frame}) + '\n' for frame in frames))
                return protocol_tool_cost(path, 's')
            self.assertEqual(metrics()['image_rate_limits'], 0)
            self.assertEqual(metrics()['same_image_rechecks'], 0)
            frames[3]['message']['content'][0]['name'] = 'image_understand'
            # Older captures omit run identity on approval frames. A single
            # digest cannot establish what both calls inspected.
            self.assertIsNone(metrics()['same_image_rechecks'])

    def test_protocol_requests_deduplicate_and_exclude_setup_children(self):
        from agent_eval.telemetry import protocol_tool_cost
        with tempfile.TemporaryDirectory() as d:
            path = Path(d) / 'protocol.jsonl'
            def frame(kind, blocks, **kw):
                return {'direction': 'agent', 'message': dict(type=kind, session_id='s', run_id='r',
                        user_message_uuid='task', message={'content': blocks}, **kw)}
            request = frame('assistant', [{'type': 'tool_use', 'id': 'a'}, {'type': 'tool_use', 'id': 'b'}])
            error = frame('user', [{'type': 'tool_result', 'tool_use_id': 'a', 'is_error': True}])
            child = frame('assistant', [{'type': 'tool_use', 'id': 'child'}], parent_tool_use_id='p')
            setup = frame('assistant', [{'type': 'tool_use', 'id': 'setup'}])
            setup['message']['user_message_uuid'] = 'setup-mode'
            other = frame('assistant', [{'type': 'tool_use', 'id': 'other'}])
            other['message']['session_id'] = 's/child'
            real_child = frame('assistant', [{'type': 'tool_use', 'id': 'real-child'}], parent_tool_use_id=None, nekocode_subagent_id='worker')
            child_error = frame('user', [{'type': 'tool_result', 'tool_use_id': 'real-child', 'is_error': True}], nekocode_subagent_id='worker')
            notice = frame("system", [])
            notice["message"].update(subtype="message", message="Goal awaits your review.")
            rows = [notice, request, request, error, error, child, real_child, child_error, setup, other,
                    frame('user', [{'type': 'tool_result', 'tool_use_id': 'b', 'is_error': False,
                                    'content': 'process exited with status 1'}])]
            path.write_text(''.join(json.dumps(r) + '\n' for r in rows))
            self.assertEqual(protocol_tool_cost(path, 's'), {'tool_rounds': 1, 'tool_rounds_before_first_read': None, 'tool_requests': 2, 'repeated_tool_requests': None, 'tool_result_errors': 1, 'context_snapshot_polls': 0, 'same_image_rechecks': 0, 'image_rate_limits': 0})
            request['message']['message']['id'] = 'parallel-batch'
            for block in request['message']['message']['content']:
                block.update(name='read', input={'path': 'example.py'})
            path.write_text(''.join(json.dumps(r) + '\n' for r in rows))
            self.assertEqual(protocol_tool_cost(path, 's')['repeated_tool_requests'], 1)
            self.assertEqual(protocol_tool_cost(path, 's')['tool_rounds_before_first_read'], 0)
            # Production headless splits parallel starts into distinct message IDs.
            first = frame('assistant', [{'type': 'tool_use', 'id': 'a', 'name': 'list', 'input': {}}])
            first['message']['message']['id'] = 'first-frame'
            second = frame('assistant', [{'type': 'tool_use', 'id': 'b', 'name': 'read', 'input': {'path': 'file'}}])
            second['message']['message']['id'] = 'second-frame'
            for sequence, expected in [([first, second, error, rows[-1]], 0),
                                       ([first, error, second, rows[-1]], 1)]:
                path.write_text(''.join(json.dumps(r) + '\n' for r in sequence))
                cost = protocol_tool_cost(path, 's')
                self.assertEqual(cost['tool_rounds_before_first_read'], expected)
                self.assertEqual(cost['tool_rounds'], expected + 1)
            rows.append({'direction': 'host', 'message': {'type': 'control_request', 'request': {'subtype': 'context.snapshot'}}})
            path.write_text(''.join(json.dumps(r) + '\n' for r in rows))
            self.assertEqual(protocol_tool_cost(path, 's')['context_snapshot_polls'], 1)
            self.assertIsNone(protocol_tool_cost(path, None)['tool_requests'])
            self.assertIsNone(protocol_tool_cost(path.with_name('missing'), 's')['tool_requests'])
            path.write_text('{broken')
            self.assertIsNone(protocol_tool_cost(path, 's')['tool_requests'])

    def test_runtime_counts_preserve_compatibility_and_unknown(self):
        with tempfile.TemporaryDirectory() as root:
            t = Telemetry(root, 's')
            self.addCleanup(t.close)
            self.assertIsNone(t.cost()['tool_started'])
            journal = Path(root)/'sessions/s/runs/run/events.jsonl'
            journal.parent.mkdir(parents=True)
            journal.write_text('{"id":"a","type":"tool_started"}\n{"id":"b","type":"tool_blocked"}\n')
            t.refresh()
            self.assertEqual(t.cost()['tool_started'], 1)
            self.assertEqual(t.cost()['tool_started'], 1)
            self.assertEqual(t.cost()['tool_blocked'], 1)

class ImageUsageCompletenessTests(unittest.TestCase):
    def test_image_unknown_usage_preserves_known_subtotal_and_attempt_count(self):
        t = Telemetry('/missing')
        t.calls = {'main': {'source': 'main', 'in': 100, 'out': 20, 'total': 120},
                   'image': {'source': 'image_understand', 'in': 0, 'out': 0, 'total': 0,
                             'usage_reported': False, 'tool_call_id': 'tool-image'}}
        cost = t.cost()
        self.assertEqual(cost['model_calls'], 2)
        self.assertEqual(cost['tool_model_calls'], 1)
        self.assertEqual(cost['usage_unknown_calls'], 1)
        self.assertIsNone(cost['total_tokens'])
        self.assertEqual(cost['observed_total_tokens'], 120)
        self.assertEqual(t.safe_calls()[1]['tool_call_id'], 'tool-image')
        t.calls['image'].update(usage_reported=True, total=30, **{'in': 20, 'out': 10})
        self.assertEqual(t.cost()['total_tokens'], 150)
        self.assertEqual(t.cost()['observed_total_tokens'], 150)

if __name__=='__main__':unittest.main()

class CoordinationAuditTests(unittest.TestCase):
    def test_coordinator_counts_include_followup_turns_and_exclude_workers(self):
        from agent_eval.telemetry import coordination_audit
        events = [
            {'type': 'tool_completed', 'run_id': run, 'payload': {'tool_name': name, 'subagent_id': worker}}
            for run, name, worker in [('first', 'task_submit', ''), ('first', 'task_list', ''),
                                      ('first', 'task_list', ''), ('notice', 'task_result', ''),
                                      ('notice', 'task_result', 'worker')]
        ]
        audit = coordination_audit(events, None)
        self.assertEqual(audit['coordinator_tool_calls'], {'task_submit': 1, 'task_list': 2, 'task_result': 1})
        self.assertIsNone(coordination_audit([], None)['coordinator_tool_calls'])


    def test_coordinator_read_errors_and_unknown_findings_stay_visible(self):
        from agent_eval.telemetry import coordination_audit
        events=[{'type':'tool_completed','run_id':'coord','payload':{'tool_name':'task_result','is_error':True}},
                {'type':'tool_completed','run_id':'worker','payload':{'tool_name':'shell','is_error':False}},
                {'type':'todos_updated','payload':[]}]
        state={'tasks':[{'id':'old','status':'partial'}, {'id':'review','status':'completed','findings_reported':True,'findings':[
            {'disposition':'accepted'},{'disposition':'unverified'},{'disposition':'unreviewed'}]}]}
        audit=coordination_audit(events,state)
        self.assertEqual(audit['all_runtime_tool_errors'],1)
        self.assertEqual(audit['task_result_read_errors'],1)
        self.assertEqual(audit['handoff_outcomes'], dict.fromkeys(('complete','continue','blocked','decision'),0))
        invalid = coordination_audit([], {'tasks':[{'id':'worker','review':{}}]})
        self.assertIsNone(invalid['handoff_outcomes'])
        self.assertIn('invalid review outcome', ' '.join(invalid['limitations']))
        self.assertNotIn('legacy_review',audit)
        self.assertNotIn('terminal_tasks_without_structured_findings',audit)
        self.assertIsNone(coordination_audit([],None)['handoff_outcomes'])
        generic=coordination_audit(events,{'tasks':[{'id':'dev','status':'partial','review':{'outcome':'continue'}}]})
        self.assertNotIn('legacy_review',generic)
        self.assertEqual(generic['handoff_outcomes']['continue'],1)
