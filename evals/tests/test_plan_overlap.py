import unittest

from scripts.plan_overlap import assess, fixture


class PlanOverlapTest(unittest.TestCase):
    def test_dispatch_resume_counts_distinct_calls_by_original_owner(self):
        def resume(uid, call, prompt):
            block = dict(type="tool_use", name="task_submit", id=call,
                         input=dict(resume_id="worker", prompt=prompt))
            return dict(type="assistant", user_message_uuid=uid, message=dict(content=[block]))

        frames = [
            dict(type="result", user_message_uuid="task", run_id="A"),
            resume("task-2", "first", "continue"), resume("task-2", "first", "continue"),
            resume("task-2", "retry", "reworded"),
            dict(type="assistant", user_message_uuid="task-2",
                 message=dict(content=[dict(type="tool_use", name="task_result", id="read", input={})])),
            resume("task-2", "again", "after read"),
            dict(type="result", user_message_uuid="task-2", run_id="B"),
            dict(type="system", subtype="init", user_message_uuid="reply",
                 nekocode_source=dict(kind="task_completion", id="A")),
            resume("reply", "valid", "continue"),
        ]
        tasks = [dict(id="worker", group_id="A", status="completed", delivery="delivered", attempt_seq=2)]
        report = assess("follow", [dict(direction="agent", elapsed_s=i, message=m)
                                   for i, m in enumerate(frames)], [], tasks)
        self.assertEqual(report["dispatch_resumes"], [dict(request="B", owner="A", task="worker", calls=3, longest_streak=2)])

    def test_dispatch_duplicates_and_cross_plan_results(self):
        frames = []

        def send(kind, seconds, **fields):
            frames.append(dict(direction="agent", elapsed_s=seconds, message=dict(type=kind, **fields)))

        tasks = []
        for key, uid in (("A", "task"), ("B", "task-2")):
            send("system", 0, subtype="input_queued", accepted_uuid=uid)
            send("result", 1, user_message_uuid=uid, run_id=key, result="【A】VK482" if key == "A" else "waiting")
            tasks.append(dict(id=uid, group_id=key, status="completed", delivery="delivered", attempt_seq=1))
        for key, text in (("B", "【A】VK482\n【B】QX937"), ("A", "【A】VK482")):
            send("system", 2, subtype="init", user_message_uuid=key, nekocode_source=dict(kind="task_completion", id=key))
            send("result", 3, user_message_uuid=key, result=text, delivery=dict(finalized=True, answer_available=True))
        report = assess("chain", frames, [], tasks)
        self.assertTrue(report["submitted_together"])
        a, b = report["cases"].values()
        self.assertTrue(a["exact"] and b["final_marker"])
        self.assertTrue(a["dispatch_marker"])
        self.assertFalse(b["dispatch_marker"])
        self.assertEqual(a["answer_frames"], 2)
        self.assertEqual(b["foreign_frames"], 1)
        self.assertFalse(a["clean"] or b["clean"])
        self.assertFalse(assess("follow", frames, [], tasks)["cases"]["A"]["owner_ok"])

    def test_repeated_callback_is_not_an_early_answer(self):
        def frames():
            yield dict(type="result", user_message_uuid="task", run_id="origin", result="waiting")
            for uid in ("first", "second"):
                yield dict(type="system", subtype="init", user_message_uuid=uid,
                           nekocode_source=dict(kind="task_completion", id="origin"))
                yield dict(type="result", user_message_uuid=uid, result="【A】VK482",
                           delivery=dict(finalized=True, answer_available=True))

        rows = (dict(direction="agent", elapsed_s=i, message=m) for i, m in enumerate(frames()))
        tasks = [dict(id="worker", group_id="origin", status="completed", delivery="delivered", attempt_seq=2)]
        a = assess("follow", rows, [], tasks)["cases"]["A"]
        self.assertTrue(a["exact"] and a["owner_ok"])
        self.assertFalse(a["dispatch_marker"] or a["clean"])
        self.assertEqual(a["answer_frames"], 2)

    def test_missing_receipt_and_clean_delivery(self):
        self.assertNotIn("node-5.txt", fixture("blocked")[0])
        frames = [
            dict(type="result", user_message_uuid="task", run_id="origin", result="waiting"),
            dict(type="system", subtype="init", user_message_uuid="reply",
                 nekocode_source=dict(kind="task_completion", id="origin")),
            dict(type="result", user_message_uuid="reply", result="【A】缺失：/tmp/example/node-5.txt",
                 delivery=dict(finalized=True, answer_available=True)),
        ]
        tasks = [dict(id="worker", group_id="origin", status="partial", delivery="delivered", attempt_seq=1)]
        report = assess("blocked", [dict(direction="agent", elapsed_s=i, message=m)
                                    for i, m in enumerate(frames)], [], tasks)
        self.assertTrue(report["cases"]["A"]["clean"])
        self.assertFalse(report["cases"]["B"]["clean"])
