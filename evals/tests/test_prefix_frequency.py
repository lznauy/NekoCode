import json
import tempfile
import unittest
from pathlib import Path

from scripts.prefix_frequency import audit, summarize


def record(call, session="project", *, system="s", tools="t", model="m", cold=False):
    return {"source": "main", "call_id": call, "session": session, "model": model,
            "ts": "2026-12-10T12:00:00Z", "in": 100, "cached": 80, "new": 20,
            "cache_usage_reported": True,
            "prefix": {"system_hash": system, "tools_hash": tools,
                       "changed_parts": ["cold-start" if cold else "tail/provider"]}}


class PrefixFrequencyTest(unittest.TestCase):
    def test_changes_and_discontinuities(self):
        rows = [record("1", cold=True), record("2", system="other"),
                record("3", system="other", tools="new"), record("4", cold=True),
                record("5", model="next"), record("6", model="next", tools=""),
                record("7"), dict(record("8"), err="timeout"), record("9")]
        rows[2].update(cached=0, new=100)
        result = summarize({"project": rows}, 8)
        self.assertEqual((result["pairs"], result["system_changes"], result["tools_changes"]), (2, 1, 1))
        self.assertEqual((result["complete_cache_pairs"], result["cached_drops"]), (2, 1))
        self.assertEqual(summarize({"project": rows}, 9)["sessions"], 0)

    def test_scope_rotation_and_dedup(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            projects = root / "projects"
            (root / "logs").mkdir()
            runs = root / "runs"
            trace = runs / "trial/trace"
            trace.mkdir(parents=True)
            (trace / "calls.jsonl").write_text(json.dumps({"session": "evaluation"}))
            for sid, cwd in [("project", projects), ("evaluation", projects), ("temp", root / "tmp")]:
                folder = root / "sessions" / sid
                folder.mkdir(parents=True)
                (folder / "session.json").write_text(json.dumps({"cwd": str(cwd)}))
            rows = [record("1"), record("2"), record("3", "evaluation"), record("4", "evaluation"),
                    record("5", "temp"), record("6", "temp"), record("7", "")]
            def journal(name, records):
                (root / "logs" / name).write_text("".join(json.dumps(r) + "\n" for r in records))
            journal("llm-calls.jsonl.1", rows[:1])
            journal("llm-calls.jsonl", rows)
            result = audit(root, projects, runs, 2)
            self.assertEqual((result["main"], result["unnamed"], result["named_sessions"]), (7, 1, 3))
            self.assertEqual(result["named_including_tests"]["pairs"], 3)
            self.assertEqual(result["persisted_local_project"]["pairs"], 1)
