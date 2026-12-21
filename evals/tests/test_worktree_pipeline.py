from importlib.util import module_from_spec, spec_from_file_location
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from agent_eval import worktree_evidence


case = Path(__file__).resolve().parents[1] / "cases" / "worktree-pipeline"
spec = spec_from_file_location("pipeline_verifier", case / "verify.py")
verifier = module_from_spec(spec)
with patch.dict("sys.modules", worktree_evidence=worktree_evidence):
    spec.loader.exec_module(verifier)


class PipelineEvidence(unittest.TestCase):
    def peak(self, modules, missing=None, sequential=False):
        events = []
        for i, name in enumerate(modules):
            worker = f"task-{i}"
            events.append(dict(type="tool_completed", payload=dict(
                tool_name="task_submit", input={"isolation": "snapshot"}, output=f"[Subagent ID: {worker}]")))
            for kind, second in (("started", i * 2), ("ended", i * 2 + (1 if sequential else 12))):
                events.append(dict(type="subagent_" + kind, payload={"id": worker},
                                   time=f"2026-01-01T00:00:{second:02d}Z"))
            files = [name + ".py"]
            if i != missing:
                files.append("registry.py")
            if i % 2:
                for path in files:
                    events.append(dict(type="tool_completed", payload=dict(
                        subagent_id=worker, tool_name="write", input={"path": path})))
            else:
                patch = "\n".join("+++ b/" + path for path in files)
                events.append(dict(type="tool_completed", payload=dict(
                    tool_name="worktree_diff", input={"task_id": worker}, output=patch)))
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "events.jsonl"
            path.write_text("".join(json.dumps(e) + "\n" for e in reversed(events)))
            return verifier.concurrency(path)

    def test_parallel_requires_distinct_modules_and_registry_changes(self):
        self.assertEqual(self.peak(verifier.names), 5)
        self.assertLess(self.peak(verifier.names, missing=2), 5)
        self.assertLess(self.peak(["tax"] * 5), 5)
        self.assertLess(self.peak(verifier.names, sequential=True), 5)
