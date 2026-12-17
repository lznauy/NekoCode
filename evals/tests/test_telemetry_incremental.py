import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from agent_eval.compare import comparable_cost
from agent_eval.telemetry import Telemetry


class IncrementalTelemetryTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        (self.root/'logs').mkdir()
        self.log = self.root/'logs/llm-calls.jsonl'
        self.telemetry = Telemetry(self.root, 'session')
        self.addCleanup(self.telemetry.close)

    def test_settlement_uses_one_public_observation(self):
        with patch.object(self.telemetry, "background", side_effect=AssertionError("journal read")):
            for status in ("settled", "pending", "delivery_failed"):
                view = {"background_task_count": 2, "background_settlement": status}
                self.assertEqual(self.telemetry.settlement(view, "super-agent"), status)
            with self.assertRaises(RuntimeError):
                self.telemetry.settlement({"background_settlement": "unknown"}, "super-agent")
        self.assertEqual(self.telemetry.settlement({}, "super-agent"), "unknown")

    def row(self, name, session='session'):
        return json.dumps({'call_id':name,'session':session,'total':10})+'\n'

    def test_invalid_call_id_cannot_overwrite_valid_id_with_same_spelling(self):
        self.log.write_text(self.row("123") + self.row(123))
        self.telemetry.refresh()
        self.assertEqual(self.telemetry.cost()['model_calls'], 2)
        self.assertEqual(self.telemetry.cost()['observed_total_tokens'], 20)
        self.assertFalse(self.telemetry.all_call_ids_present)
        self.assertEqual(self.telemetry.read_errors, {'logs/llm-calls.jsonl': 'InvalidJournalRecord'})

    def test_invalid_token_counts_do_not_reduce_observed_budget(self):
        self.telemetry.calls = {
            'ok': {'total': 120, 'in': 100, 'out': 20},
            'bad': {'total': -100, 'in': 5, 'out': -105, 'usage_reported': True},
        }
        cost = self.telemetry.cost()
        self.assertEqual(cost['observed_total_tokens'], 120)
        self.assertIsNone(cost['total_tokens'])
        self.assertIsNone(cost['output_tokens'])
        self.assertEqual(cost['input_tokens'], 105)

    def test_cache_counters_require_an_explicit_boolean_report(self):
        self.telemetry.calls = {'call': {'total': 8, 'new': 0, 'cached': 8, 'cache_usage_reported': 'false'}}
        self.assertIsNone(self.telemetry.cost()['cached_tokens'])

    def test_unchanged_history_is_not_reparsed_and_partial_lines_are_retained(self):
        self.log.write_text(self.row('a'))
        with patch('agent_eval.telemetry.json.loads', wraps=json.loads) as parse:
            self.telemetry.refresh()
            self.assertEqual(parse.call_count,1)
            parse.reset_mock()
            self.telemetry.refresh()
            self.assertEqual(parse.call_count,0)
            row=self.row('unicode-中文')
            with self.log.open('ab') as stream:
                stream.write(row.encode()[:-2])
            self.telemetry.refresh()
            self.assertEqual(parse.call_count,0)
            with self.log.open('ab') as stream:
                stream.write(row.encode()[-2:])
            self.telemetry.refresh()
            self.assertEqual(parse.call_count,1)
        self.assertEqual(set(self.telemetry.calls),{'a','unicode-中文'})

    def test_partial_final_record_excludes_cost_until_the_record_is_complete(self):
        second = self.row('second')
        self.log.write_text(self.row('first') + second[:-3])
        self.telemetry.refresh(live=True)
        self.assertFalse(self.telemetry.read_errors)
        self.telemetry.refresh()
        cost = comparable_cost({'cost': self.telemetry.cost(),
                                'integrity': {'telemetry_read_errors': self.telemetry.read_errors}})
        self.assertIsNone(cost['model_calls'])
        with self.log.open('a') as stream:
            stream.write(second[-3:])
        self.telemetry.refresh()
        self.assertEqual(self.telemetry.cost()['model_calls'], 2)
        self.assertFalse(self.telemetry.read_errors)

    def test_permission_error_is_reported_and_retried(self):
        self.log.write_text(self.row("a"))
        with patch.object(Path, "open", side_effect=PermissionError):
            self.telemetry.refresh(live=True)
        self.assertEqual(self.telemetry.read_errors, {"logs/llm-calls.jsonl": "PermissionError"})
        self.telemetry.refresh()
        self.assertEqual(set(self.telemetry.calls), {"a"})
        self.assertEqual(self.telemetry.read_errors, {})

    def test_complete_invalid_rows_keep_affected_metrics_out_of_comparisons(self):
        self.log.write_text(self.row('a') + '{broken}\n' + self.row('b'))
        journal = self.root/'sessions/session/runs/r/events.jsonl'
        journal.parent.mkdir(parents=True)
        journal.write_text('[]\n{"run_id":"r","sequence":1,"type":"tool_started"}\n')
        self.telemetry.refresh()
        self.telemetry.refresh()
        cost = self.telemetry.cost()
        self.assertEqual((cost['model_calls'], cost['tool_started']), (2, 1))
        checked = comparable_cost({'cost': cost, 'integrity': {'telemetry_read_errors': self.telemetry.read_errors}})
        self.assertIsNone(checked['model_calls'])
        self.assertIsNone(checked['tool_started'])

    def test_nil_tasks_require_explicit_empty_scheduler(self):
        path = self.root / "sessions/session/background.json"
        path.parent.mkdir(parents=True)
        path.write_text('{"version":2,"tasks":null}')
        self.assertIsNone(self.telemetry.background())
        self.assertEqual(self.telemetry.background(scheduler_empty=True)["tasks"], [])
        for bad in ['{}', 'invalid', '{"version":2}', '{"version":2,"tasks":false}', '{"version":3,"tasks":null}']:
            path.write_text(bad)
            self.assertIsNone(self.telemetry.background(scheduler_empty=True))

    def test_invalid_background_version_is_unknown(self):
        state = self.root/'sessions/session/background.json'
        state.parent.mkdir(parents=True)
        for version in [[], {}, True, 2.0]:
            with self.subTest(version=version):
                state.write_text(json.dumps({'version': version, 'tasks': []}))
                self.assertIsNone(self.telemetry.background())

    def test_rotation_replacement_and_copytruncate_preserve_observed_cost(self):
        self.log.write_text(self.row('a'))
        self.telemetry.refresh()
        self.log.rename(self.log.with_suffix('.jsonl.1'))
        self.log.write_text(self.row('b'))
        self.telemetry.refresh()
        self.assertEqual(set(self.telemetry.calls),{'a','b'})
        # Truncate and grow beyond the previous offset, without replacing inode.
        self.log.write_text(self.row('c')+self.row('d'))
        self.telemetry.refresh()
        self.assertEqual(set(self.telemetry.calls),{'a','b','c','d'})
        replacement=self.root/'replacement'
        replacement.write_text(self.row('e'))
        replacement.replace(self.log)
        self.telemetry.refresh()
        self.assertEqual(set(self.telemetry.calls),{'a','b','c','d','e'})

    def test_session_change_clears_scope_and_replays_only_matching_data(self):
        self.log.write_text(self.row('a')+self.row('foreign','another'))
        self.telemetry.refresh()
        self.assertEqual(set(self.telemetry.calls),{'a'})
        self.telemetry.session='another'
        self.telemetry.refresh()
        self.assertEqual(set(self.telemetry.calls),{'foreign'})

    def test_poll_stops_at_the_observed_end_when_the_writer_appends(self):
        self.log.write_text(self.row('first'))
        rows = self.telemetry._rows(self.log)
        self.assertEqual(next(rows)['call_id'], 'first')
        with self.log.open('a') as writer:
            writer.write(self.row('second'))
        self.assertEqual(list(rows), [])
        self.assertEqual([r['call_id'] for r in self.telemetry._rows(self.log)], ['second'])

    def test_live_backlog_resumes_and_final_export_deduplicates_rotated_rows(self):
        journal = self.root/'sessions/session/runs/r/events.jsonl'
        journal.parent.mkdir(parents=True)
        rows = [{'run_id':'r', 'id': str(i), 'sequence':i, 'type':'step'} for i in range(4)]
        def store(items):
            journal.write_text(''.join(json.dumps(item)+'\n' for item in items))
        store(rows)
        with patch('agent_eval.telemetry.time.monotonic', side_effect=[0, 0.01, 0.11]):
            self.telemetry.refresh(live=True)
        self.assertEqual(list(self.telemetry.event_rows()), rows[:1])
        self.telemetry.refresh()
        self.assertEqual(list(self.telemetry.event_rows()), rows)
        # A rewritten journal may correct a previously observed ID. Keep its
        # original position and retain the observations removed by rotation.
        updated = {**rows[0], 'type':'tool_blocked'}
        store([updated, {'run_id':'r', 'id':'extra', 'type':'tool_started'}])
        self.telemetry.refresh()
        events = list(self.telemetry.event_rows())
        self.assertEqual(events[:-1], [updated, *rows[1:]])
        self.assertEqual(len(events), 5)
        self.assertEqual(self.telemetry.cost()['tool_blocked'], 1)
        self.telemetry.session = 'other'
        self.telemetry.refresh()
        self.assertEqual(list(self.telemetry.event_rows()), [])
