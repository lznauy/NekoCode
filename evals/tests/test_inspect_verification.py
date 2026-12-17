import json
from pathlib import Path
import tempfile
import unittest

from agent_eval.catalog import load_case
from agent_eval.verification import verify


class InspectVerification(unittest.TestCase):
    def test_answer_alone_or_wrong_process_is_not_execution(self):
        case = load_case("inspect-verification")
        answer = json.dumps(dict(empty="original-28", replacement="new-73", passed=True))

        def event(tool, worker, code=0):
            process = dict(task="process_1", state="exited", exit_code_known=True, exit_code=code)
            return json.dumps(dict(type="tool_completed", payload=dict(
                subagent_id=worker, tool_name=tool, evidence=dict(executions=[dict(process=process)]),
                input={"command": "go test -v .", "verify": True},
                output='' if tool == 'shell' else 'input="" result="original-28"\ninput="new-73" result="new-73"\n--- PASS: TestRetention')))

        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            events = root / "events.jsonl"
            launch = event("shell", "a")
            for i, (rows, expected) in enumerate([
                ([], 2), ([launch, event("process", "b")], 2),
                ([launch, event("process", "a", 1)], 2),
                ([launch, event("process", "a")], 3),
            ]):
                events.write_text("\n".join(rows))
                result = verify(case, case["paths"]["fixture"], root / str(i), answer, events_path=events)
                self.assertIsNone(result["error"])
                self.assertEqual(result["required_passed"], expected)
