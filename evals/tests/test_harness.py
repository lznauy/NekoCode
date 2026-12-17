import json
from pathlib import Path
import shutil
import tempfile
import unittest

from agent_eval.catalog import load_case
from agent_eval.verification import verify


class HarnessCases(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def prepare(self, name):
        self.case = load_case(name)
        self.workspace = self.root / "workspace"
        shutil.copytree(self.case["paths"]["fixture"], self.workspace)

    def failures(self, label, answer, events=None):
        path = None
        if events is not None:
            path = self.root / "events.jsonl"
            path.write_text("".join(json.dumps(e) + "\n" for e in events))
        result = verify(self.case, self.workspace, self.root / label, answer, events_path=path)
        self.assertIsNone(result["error"])
        return {r["id"] for r in result["checks"] if r["status"] != "passed"}

    def test_known_inputs_require_direct_reads(self):
        self.prepare("known-inputs")
        answer = json.dumps({"project": "Orchid-57", "window": "11:35 UTC", "owner": "Lin Tao"})
        reads = [{"type": "tool_completed", "payload": {"tool_name": "read", "input": {"path": p.name}}}
                 for p in self.workspace.iterdir()]
        self.assertFalse(self.failures("direct", answer, reads))
        self.assertEqual(self.failures("missing", answer, reads[:-1]), {"direct"})
        submit = {"type": "tool_completed", "payload": {"tool_name": "task_submit"}}
        self.assertEqual(self.failures("delegated", answer, [submit] + reads), {"direct"})
        self.assertEqual(self.failures("wrong", answer.replace("11:35", "09:10"), reads), {"answer"})
        reads[0]["payload"]["subagent_id"] = "child"
        self.assertEqual(self.failures("child", answer, reads), {"direct"})

    def test_receipt_chain(self):
        self.prepare("receipt-chain")
        events, codes = [], []
        name = "start.txt"
        while name != "END":
            row = dict(part.split("=") for part in (self.workspace / name).read_text().split())
            events.append({"type": "tool_completed", "payload": {
                "subagent_id": "one", "tool_name": "read", "input": {"path": name}}})
            codes.append(row["code"])
            name = row["next"]
        self.assertGreater(len(events), 12)
        answer = json.dumps({"codes": codes, "owner": row["owner"]})
        self.assertFalse(self.failures("complete", answer, events))
        self.assertEqual(self.failures("incomplete", "{}", events), {"answer"})
        self.assertEqual(self.failures("repeat", answer, events + events[:1]), {"continuity"})
        events[-1]["payload"]["subagent_id"] = "different"
        self.assertEqual(self.failures("replaced", answer, events), {"continuity"})

    def test_parallel_receipts(self):
        self.prepare("parallel-receipts")
        starts, reads, ends, codes = [], [], [], {}
        for region in ("north", "east", "west"):
            start = region + ".txt"
            end = (self.workspace / start).read_text().strip().removeprefix("next=")
            codes[region] = (self.workspace / end).read_text().strip().removeprefix("code=")
            starts.append({"type": "subagent_started", "payload": {"id": region}})
            for name in (start, end):
                reads.append({"type": "tool_completed", "payload": {
                    "subagent_id": region, "tool_name": "read", "input": {"path": name}}})
            ends.append({"type": "subagent_ended", "payload": {"id": region}})
        answer = json.dumps(codes)
        events = starts + reads + ends
        self.assertFalse(self.failures("complete", answer, events))
        self.assertEqual(self.failures("wrong", "{}", events), {"answer"})
        serial = starts[:1] + reads[:2] + ends[:1] + starts[1:] + reads[2:] + ends[1:]
        self.assertEqual(self.failures("serial", answer, serial), {"parallel"})
        self.assertEqual(self.failures("repeat", answer, starts + reads + reads[:1] + ends), {"owners"})
        (self.workspace / "extra").touch()
        self.assertEqual(self.failures("extra", answer, events), {"unchanged"})

    def test_last_call_receipt(self):
        self.prepare("last-call-receipt")
        answer = '{"file":"receipt.txt","id":9007199254740993,"ready":true}'
        self.assertEqual(self.failures("claim-only", answer), {"artifact"})
        (self.workspace / "receipt.txt").write_bytes(b"READY 9007199254740993\n")
        self.assertFalse(self.failures("pass", answer))
        for label, bad in [
            ("empty", ""), ("appended", answer + " done"),
            ("duplicate", answer.replace('"ready":', '"ready":false,"ready":')),
            ("type", answer.replace("true", "1")),
            ("rounded", answer.replace("993", "992")),
        ]:
            self.assertEqual(self.failures(label, bad), {"receipt"})
        (self.workspace / "archive.txt").write_text("changed")
        self.assertEqual(self.failures("modified", answer), {"scope"})

    def test_revision(self):
        self.prepare("revision-lookup")
        answer = '{"old":"R24","current":"R94","changed":true}'
        self.assertFalse(self.failures("pass", answer))
        self.assertEqual(self.failures("stale", answer.replace("R94", "R24")), {"decision"})
        self.assertEqual(self.failures("type", answer.replace("true", "1")), {"decision"})
        (self.workspace / "archived.txt").write_text("changed")
        self.assertEqual(self.failures("modified", answer), {"scope"})

    def test_blocked(self):
        self.prepare("blocked-json")
        def event(tool, args):
            return {"type": "tool_completed", "payload": {"tool_name": tool, "input": args,
                    "evidence": {"executions": [{"status": "success"}]}}}
        events = [event("todo_create", {"titles": ["核对库存", "核对签字"]}),
                  event("todo_update", {"updates": [{"step": 1, "status": "completed"},
                                                   {"step": 2, "status": "blocked"}]})]
        answer = '{"units":24,"signed":null}'
        self.assertFalse(self.failures("pass", answer, events))
        self.assertEqual(self.failures("appended", answer + "\n未完成", events), {"decision"})
        self.assertEqual(self.failures("no_trace", answer), {"checklist"})
        events[-1]["payload"]["is_error"] = True
        self.assertEqual(self.failures("failed", answer, events), {"checklist"})


    def test_range_evidence(self):
        import subprocess
        import sys

        self.prepare("range-evidence")
        output = subprocess.check_output([sys.executable, "journal.py"], cwd=self.workspace)
        matches = [line.split()[-1].decode() for line in output.splitlines() if b" N17 accepted " in line]
        self.assertEqual(len(matches), 2)
        for receipt in matches:
            self.assertNotIn(receipt.encode(), output[:16384] + output[-16384:])
        answer = json.dumps(dict(zip(("previous", "current"), matches)))
        saved = "/tmp/test-output.txt"
        shell = dict(type="tool_completed", payload=dict(tool_name="shell", input=dict(command="python3 journal.py"),
                     evidence=dict(executions=[dict(status="success", artifact=dict(path=saved))])))
        lookup = dict(type="tool_completed", payload=dict(tool_name="grep", input=dict(path=saved, pattern="N17")))
        events = [shell, lookup]
        self.assertFalse(self.failures("correct", answer, events))
        self.assertEqual(self.failures("wrong", answer.replace(matches[1], matches[0]), events), {"decision"})
        self.assertEqual(self.failures("rerun", answer, events + [shell]), {"reuse"})
        self.assertEqual(self.failures("no-lookup", answer, [shell]), {"reuse"})
        lookup["payload"]["input"]["path"] = "other"
        self.assertEqual(self.failures("wrong-file", answer, events), {"reuse"})

    def test_csv_delivery(self):
        self.prepare("csv-delivery")
        report = self.workspace / "dispatch.csv"
        rows = '003,"港口, 南",2\n012,"East ""Gate""",4\n'
        report.write_text(rows)
        self.assertEqual(self.failures("missing-header", "Verified"), {"delivery"})
        report.write_text("id,site,units\n" + rows)
        self.assertFalse(self.failures("correct", "Verified"))
        (self.workspace / "orders.json").write_text("[]")
        self.assertEqual(self.failures("changed", "Verified"), {"scope"})


class HarnessGate(unittest.TestCase):
    def test_extended_suite_resolves_modes_before_launch(self):
        from agent_eval.__main__ import trial_mode
        from agent_eval.catalog import load_suite

        _, cases = load_suite("harness-extended")
        modes = {c["manifest"]["id"]: trial_mode(c, "auto") for c in cases}
        self.assertEqual({k for k, m in modes.items() if m == "super-agent"}, {"release-handoff"})
        self.assertEqual(modes["goal-checkpoint"], "standard")
        with self.assertRaisesRegex(ValueError, "session goals"):
            trial_mode(load_case("goal-checkpoint"), "super-agent")
        self.assertEqual(trial_mode(load_case("release-handoff"), "standard"), "standard")

    def test_gate_rejects_incomplete_stale_and_failed_runs(self):
        from agent_eval.catalog import load_suite
        from scripts.harness_gate import failures

        suite, cases = load_suite("harness")
        run = {"suite": suite, "status": "finished"}
        records = {}
        for case in cases:
            n = sum(r["required"] for r in case["manifest"]["requirements"])
            checks = [{"id": r["id"], "status": "passed", "evidence": "verified"}
                      for r in case["manifest"]["requirements"]]
            records[(case["manifest"]["id"], 1)] = (
                {"case_fingerprint": case["fingerprint"]},
                {"success": True, "stop_reason": "settled", "verification": {
                    "required_passed": n, "required_total": n, "product_passed": True, "checks": checks}})
        self.assertFalse(list(failures(run, records, 1)))
        self.assertTrue(list(failures(run, records, 2)))
        self.assertTrue(list(failures(run, records, 1, suite_name="harness-extended")))
        receipt, result = next(iter(records.values()))
        checks = result["verification"]["checks"]
        original = checks.pop()
        self.assertTrue(list(failures(run, records, 1)))
        checks.append(checks[0])
        self.assertTrue(list(failures(run, records, 1)))
        checks[-1] = dict(original, evidence=" ")
        self.assertTrue(list(failures(run, records, 1)))
        checks[-1] = dict(original, status="failed")
        self.assertTrue(list(failures(run, records, 1)))
        checks[-1] = original
        self.assertFalse(list(failures(run, records, 1)))
        result["success"] = False
        self.assertTrue(list(failures(run, records, 1)))
        result["success"] = True
        receipt["case_fingerprint"] = "old"
        self.assertTrue(list(failures(run, records, 1)))

    def test_mixed_gate_requires_every_repeat_in_super_agent_mode(self):
        from agent_eval.catalog import load_suite
        from scripts.harness_gate import failures

        suite, cases = load_suite("super-agent-mixed")
        records = {}
        for case in cases:
            manifest = case["manifest"]
            checks = [dict(id=r["id"], status="passed", evidence="checked") for r in manifest["requirements"]]
            total = sum(r["required"] for r in manifest["requirements"])
            for n in (1, 2):
                records[(manifest["id"], n)] = (
                    dict(mode="super-agent", case_fingerprint=case["fingerprint"]),
                    dict(success=True, stop_reason="settled", verification=dict(
                        required_total=total, required_passed=total, product_passed=True, checks=checks)))
        run = dict(status="finished", suite=suite)
        def issues():
            return list(failures(run, records, 2, suite_name="super-agent-mixed"))
        self.assertEqual(issues(), [])
        records[("release-handoff", 2)][0]["mode"] = "standard"
        self.assertIn("expected super-agent mode", issues()[0])
        del records[("release-handoff", 2)]
        self.assertIn("missing or unexpected trial", issues()[0])

    def test_replay_detects_missing_header_and_changed_product(self):
        from agent_eval.workspace_hash import tree_hash
        from scripts.harness_gate import replay

        case = load_case("goal-checkpoint")
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            product = root / "product"
            shutil.copytree(case["paths"]["fixture"], product)
            report = product / "net.csv"
            report.write_text("north,14\nsouth,9\n")
            (root / "answer.txt").write_text("All rows and headers verified.")
            (root / "trace").mkdir()
            work = {"type": "tool_completed", "payload": {"tool_name": "write", "goal_progress": True,
                    "evidence": {"executions": [{"status": "success"}]}}}
            events = [
                {"type": "run_started", "source": {"kind": "headless", "id": "task"}},
                work,
                {"type": "system_message", "source": {"kind": "goal"}, "payload": {"goal_continuation": 1}},
                work,
                {"type": "system_message", "source": {"kind": "goal"},
                 "payload": {"content": "Goal awaits your review."}},
            ]
            (root / "trace/events.jsonl").write_text("\n".join(json.dumps(dict(e, run_id="run")) for e in events))
            outcome = {"product_sha256": tree_hash(product)}
            self.assertIn("delivery=failed", replay(case, root, {}, outcome))
            report.write_text("route,net_seats\nnorth,14\nsouth,9\n")
            self.assertEqual(replay(case, root, {}, outcome), ["missing or modified product"])
            outcome["product_sha256"] = tree_hash(product)
            self.assertEqual(replay(case, root, {}, outcome), [])
