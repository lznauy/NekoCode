import unittest

from scripts.review_batch import audit, prompts


class ReviewBatchTest(unittest.TestCase):
    def test_routing_and_concurrency(self):
        self.assertEqual(len(set(prompts())), 4)
        frames, events, tasks = [], [], []

        def frame(seconds, kind, **data):
            frames.append(dict(direction="agent", elapsed_s=seconds, message=dict(type=kind, **data)))

        for i, key in enumerate("ABCD", 1):
            uid = "task" if i == 1 else f"task-{i}"
            frame(0, "system", subtype="input_queued", accepted_uuid=uid)
            frame(i, "result", user_message_uuid=uid, run_id=key, result=f"【{key}】派发成功")
            tasks.append(dict(id=uid, group_id=key, status="completed", delivery="delivered"))
            # File order differs from chronological order.
            events.extend([dict(sequence=i, type="subagent_started", payload=dict(id=uid, status="running")),
                           dict(sequence=i + 4, type="subagent_ended", payload=dict(id=uid))])
        for key in "DBA":
            frame(6, "system", subtype="init", user_message_uuid=key,
                  nekocode_source=dict(kind="task_completion", id=key))
            frame(7, "result", user_message_uuid=key, result={"B":"【D】错题", "A":"【A】已确认，稍后补充", "D":"【D】见 subagent.go:517"}[key],
                  delivery=dict(finalized=True, answer_available=True))
        for uid, tool, child in [("task", "task_submit", None), ("D", "task_result", None),
                                 ("A", "read", None), ("A", "read", None), ("B", "read", "child")]:
            frame(7, "assistant", user_message_uuid=uid, nekocode_subagent_id=child,
                  message={"content": [{"type": "tool_use", "id": "call", "name": tool}]})
        for uid in ("task", "task-2"):
            frames.append(dict(direction="host", message=dict(type="user", uuid=uid, message={"content":"原文"})))
        tasks[0]["prompt"] = "原文"
        tasks[1]["prompt"] = "改写内容"
        result = audit(frames, events, tasks)
        self.assertEqual(result["coordinator_tools"], {
            "dispatch": {"task_submit": 1}, "review": {"read": 1, "task_result": 1}})
        self.assertEqual(result["peak_groups"], 4)
        self.assertTrue(result["submitted_together"])
        cases = result["cases"]
        self.assertTrue(cases["A"]["verbatim"])
        self.assertFalse(cases["B"]["verbatim"])
        self.assertEqual(cases["B"]["request_chars"], 2)
        self.assertEqual(cases["B"]["delegated_chars"], 4)
        self.assertIsNone(cases["C"]["verbatim"])
        self.assertTrue(cases["A"]["finalized"] and cases["D"]["labeled"])
        self.assertTrue(cases["D"]["cited"])
        self.assertFalse(cases["A"]["cited"])
        self.assertFalse(cases["B"]["labeled"])
        self.assertFalse(cases["C"]["finalized"])
        self.assertEqual(cases["C"]["replies"], [])
        frames[0]["elapsed_s"] = 10
        self.assertFalse(audit(frames, events, tasks)["submitted_together"])


class ReviewTraceTest(unittest.TestCase):
    def test_evidence_is_counted_only_before_each_submission(self):
        from scripts.review_trace import trace

        def record(seq, role, text, **extra):
            return dict(seq=seq, message=dict(role=role, content=text, **extra))

        call = dict(id="report", function=dict(name="nekocode_submit_result",
                                              arguments='{"summary":"wrong"}'))
        rows = trace([
            record(1, "user", "late"),
            record(2, "tool", "source"),
            record(3, "tool", "中文"),
            record(4, "assistant", "wrong draft"),
            record(5, "assistant", "", tool_calls=[call]),
            record(6, "tool", "invalid", tool_call_id="report"),
            record(7, "tool", "late"),
            record(8, "assistant", "", tool_calls=[call]),
            record(9, "tool", "Result submitted.", tool_call_id="report"),
        ], ["source", "wrong", "late"])
        self.assertEqual(rows[0]["matches"], ["wrong"])
        self.assertIsNone(rows[1]["tool_chars_after_checkpoint"])
        checkpoint = trace([record(1, "tool", "earlier"),
                            record(2, "user", "[Review checkpoint] verify", source="runtime-event"),
                            record(3, "tool", "补查"),
                            record(4, "assistant", "", tool_calls=[call])], [])
        self.assertEqual(checkpoint[0]["tool_chars_after_checkpoint"], 2)
        self.assertFalse(rows[1]["matches_prior_text"])
        self.assertIsNone(rows[2]["matches_prior_text"])
        same = trace([record(1, "assistant", "wrong"),
                      record(2, "user", "[Sub-agent completion protocol]", source="runtime-event"),
                      record(3, "assistant", "", tool_calls=[call])], [])
        self.assertTrue(same[1]["matches_prior_text"])
        self.assertEqual(same[1]["metadata_chars"], 2)
        self.assertIsNone(same[1]["structured_checks"])
        rich = dict(id="report", function=dict(name="nekocode_submit_result",
                    arguments='{"summary":"独立结论","verification_checks":[{"name":"检查"}]}'))
        submission = trace([record(1, "assistant", "", tool_calls=[rich])], [])[0]
        self.assertEqual(submission["structured_checks"], 1)
        self.assertEqual(submission["metadata_chars"], len('{"verification_checks":[{"name":"检查"}]}'))
        self.assertFalse(rows[1]["accepted"])
        self.assertTrue(rows[2]["accepted"])
        self.assertEqual(rows[1]["prior_tools"]["source"], {"seq": [2], "chars_since_last": 2})
        self.assertIsNone(rows[1]["prior_tools"]["late"]["chars_since_last"])
        self.assertEqual(rows[2]["prior_tools"]["late"]["seq"], [7])

    def test_read_reuse_and_preview_hits(self):
        from scripts.review_trace import trace

        records = []

        def append_call(name, args, result):
            uid = str(len(records))
            call = dict(id=uid, function=dict(name=name, arguments=args))
            records.append(dict(seq=len(records)+1, message=dict(role="assistant", tool_calls=[call])))
            records.append(dict(seq=len(records)+1, message=dict(role="tool", tool_call_id=uid, content=result)))

        append_call("read", "{}", "abc")
        append_call("read", "{}", "abc")
        append_call("context_refs", '{"action":"find_read"}', "[a#123]\n2:abc")
        append_call("context_refs", '{"action":"find_read"}', "No match")
        append_call("nekocode_submit_result", '{"summary":"ok"}', "Result submitted.")
        row, = trace(records, [])
        self.assertEqual(row["preview_queries"], 2)
        self.assertEqual(row["preview_hits"], 1)
        self.assertEqual(row["repeated_read_chars"], 3)

    def test_evidence_without_a_submission(self):
        from scripts.review_trace import trace

        self.assertEqual(trace([], []), [])
        row, = trace([dict(seq=7, message=dict(role="tool", content="bot_harness.go"))],
                     ["bot_harness.go"])
        self.assertEqual(row["kind"], "trace_end")
        self.assertEqual(row["prior_tools"]["bot_harness.go"]["seq"], [7])
        self.assertNotIn("accepted", row)

    def test_shared_go_targets_are_diagnostics_only(self):
        import json
        from unittest.mock import patch
        from scripts.review_trace import trace, verification_summary

        def sample(*commands):
            calls = [dict(id=str(i), function=dict(name="shell", arguments=json.dumps(
                dict(command=cmd, verify=True)))) for i, cmd in enumerate(commands)]
            return trace([dict(seq=1, message=dict(role="assistant", tool_calls=calls))], [])

        cases = {"A": sample("cd /tmp/tree && go env GOFLAGS GOCACHE GOTOOLCHAIN && go build ./... 2>&1 | head",
                             "go vet ./...", "go vet ./..."),
                 "B": sample("cd /tmp/tree && export GOCACHE=$TMPDIR/go GOPROXY=off && go build ./... | tail", "go test ./pkg/...", "echo go vet ./...")}
        with patch("scripts.review_trace.inspect",
                   side_effect=lambda run, key, *_: {"worker": cases.get(key, [])}):
            result = verification_summary(None, None)
        self.assertEqual(result["shared_targets"], ["build"])
        self.assertEqual(result["whole_go_requests"], {"build": {"A": 1, "B": 1}, "vet": {"A": 2}})
        self.assertEqual(result["verification_requests"], dict(A=3, B=3, C=0, D=0))
        self.assertEqual(result["repeated_commands_within_worker"], {"A": 1})

    def test_verification_counts_are_cumulative_at_submission(self):
        from scripts.review_trace import trace

        def call(seq, args, name="shell"):
            fn = dict(name=name, arguments=args)
            return dict(seq=seq, message=dict(role="assistant", tool_calls=[dict(id=str(seq), function=fn)]))

        probe = '{"verify":true,"command":"go test"}'
        first, second = trace([
            call(1, '{"command":"go test"}'), call(2, probe),
            call(3, "{}", "nekocode_submit_result"), call(4, probe),
            call(5, '{"verify":true,"command":"go test ./..."}'),
            call(6, "invalid"), call(7, "{}", "nekocode_submit_result"),
        ], [])
        self.assertEqual([r["verification_calls"] for r in (first, second)], [1, 3])
        self.assertEqual([r["repeated_verification_commands"] for r in (first, second)], [0, 1])

    def test_coordinator_evidence_excludes_answer_and_other_tasks(self):
        from scripts.review_trace import coordinator_evidence

        records = [dict(seq=i, message=dict(role=role, content=text)) for i, (role, text) in enumerate([
            ("user", "[Background task results]\nworker-a"),
            ("tool", "worker-b 19/1"), ("tool", "worker-a 19/1"),
            ("assistant", "worker-a 18/1"), ("user", "worker-a 18/1"),
        ])]
        rows = coordinator_evidence(records, ["worker-a"], ["19/1", "18/1"])
        self.assertEqual([(r["seq"], r["matches"]) for r in rows], [(0, []), (2, ["19/1"])])

    def test_foreign_assignment_in_second_request(self):
        frames = [dict(direction="agent", elapsed_s=1, message=dict(
            type="result", run_id="second", user_message_uuid="task-2"))]
        tasks = [dict(id=str(i), group_id="second", prompt=text, status="completed", delivery="delivered")
                 for i, text in enumerate(["独立需求 B。分析", "独立需求 A（只读）", "请区别独立需求 A", "未标记"])]
        for task, revision in zip(tasks, ("one", "two", "two")):
            task["owner"] = dict(role_revision=revision)
        result = audit(frames, [], tasks)
        self.assertEqual(result["owner_revision_count"], 2)
        self.assertEqual(result["misrouted"],
                         [dict(worker="1", group_case="B", assigned_case="A")])

    def test_replay_preserves_questions_and_distinguishes_modes(self):
        from scripts.review_batch import SESSION_REQUESTS, replay_signals

        self.assertEqual(len(SESSION_REQUESTS), 4)
        self.assertEqual(SESSION_REQUESTS[2], "调研下 Standard、Plan 和 Super Agent 的工具权限及执行方式有何区别")
        self.assertTrue(replay_signals("C", "Standard / Plan / Super-Agent")["interaction_modes_present"])
        for wrong in ("auto / lean / guided", "standard plan", ""):
            self.assertFalse(replay_signals("C", wrong)["interaction_modes_present"])
        self.assertEqual(replay_signals("B", "check_failed 分支仍存在")["terms"], ["check_failed"])

    def test_replay_git_copy_preserves_staging_and_excludes_ignored(self):
        import subprocess
        import tempfile
        from pathlib import Path
        from scripts.review_batch import copy_review_workspace

        with tempfile.TemporaryDirectory() as tmp:
            src, dst = Path(tmp) / "source", Path(tmp) / "dest"
            src.mkdir()
            def git(*args):
                return subprocess.check_output(["git", "-C", src, *args])
            git("init", "-q")
            (src / ".gitignore").write_text("ignored\n")
            (src / "tracked").write_text("base")
            git("add", ".")
            git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "fixture")
            (src / "tracked").write_text("staged")
            git("add", "tracked")
            (src / "tracked").write_text("unstaged")
            (src / "untracked").write_text("extra")
            (src / "ignored").write_text("local")
            copy_review_workspace(src, dst)
            self.assertEqual((dst / "tracked").read_text(), "unstaged")
            self.assertEqual((dst / "untracked").read_text(), "extra")
            self.assertFalse((dst / "ignored").exists())
            self.assertEqual(subprocess.check_output(["git", "-C", dst, "show", ":tracked"]), b"staged")

    def test_resume_does_not_replace_initial_assignment_in_audit(self):
        frames = [dict(direction="host", message=dict(type="user", uuid="task", message={"content": "original"})),
                  dict(direction="agent", elapsed_s=1, message=dict(type="result", user_message_uuid="task", run_id="a"))]
        tasks = [dict(id="one", group_id="a", prompt="follow-up", status="completed", delivery="delivered")]
        events = [dict(type="subagent_started", sequence=i, payload=dict(id="one", status="running", prompt=text))
                  for i, text in enumerate(["original", "follow-up"])]
        row = audit(frames, events, tasks)["cases"]["A"]
        self.assertTrue(row["verbatim"])
        self.assertEqual(row["delegated_chars"], len("original"))

    def test_worktree_total_does_not_treat_subtotals_as_totals(self):
        from scripts.review_batch import replay_signals

        wrong = replay_signals("A", "共 427 个条目：267 M，10 D，160 ??", 437)
        self.assertFalse(wrong["total_matches"])
        self.assertTrue(replay_signals("A", "合计 **437** 条状态记录", 437)["total_matches"])
        self.assertNotIn("total_matches", replay_signals("A", "共 277 个已跟踪文件", 437))
