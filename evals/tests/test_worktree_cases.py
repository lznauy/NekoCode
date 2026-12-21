import json
from pathlib import Path
import tempfile
import unittest

from agent_eval.catalog import load_case
from agent_eval.runner import prepare_git_workspace
from agent_eval.verification import verify
from agent_eval.worktree_evidence import reviewed_patches


class BatchReviewEvidence(unittest.TestCase):
    def test_batch_preserves_paths_per_worker_and_counts_utf8_bytes(self):
        args = {"task_ids": ["one", "two"]}
        patches = {"one": "diff --git a/one b/one\n+仓库\n", "two": "diff --git a/b b/b\n"}
        text = "patch_id=all\n" + "".join(
            f"task_id={k} bytes={len(v.encode())}\n{v}" for k, v in patches.items())
        self.assertEqual(reviewed_patches(args, text), patches)
        self.assertFalse(reviewed_patches(args, text[:-1]))
        self.assertFalse(reviewed_patches({"task_ids": ["two", "one"]}, text))
        self.assertFalse(reviewed_patches(args, text.replace("patch_id=", "next_cursor=")))


class WorktreeCases(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.ws = self.root / "product"

    def prepare(self, case, assignments, *, sequential=False):
        self.case = load_case("worktree-" + case)
        if not self.ws.exists():
            prepare_git_workspace(self.case, self.ws, None)
        self.journal = self.root / "events.jsonl"
        events = []
        for i, (mode, files) in enumerate(assignments):
            task = f"worker-{i}"
            events.append(dict(type="tool_completed", payload=dict(tool_name="task_submit",
                               input=dict(isolation=mode), output=f"[Subagent ID: {task}]")))
            start = i * 2 if sequential else (i // 2) * 2
            for kind, second in (("started", start), ("ended", start + 1)):
                events.append(dict(type="subagent_" + kind, payload=dict(id=task),
                                   time=f"2026-01-01T00:00:{second:02d}Z"))
            if i % 2:
                events.append(dict(type="tool_completed", payload=dict(tool_name="write", subagent_id=task,
                                   input=dict(path=f"/copies/{task}/tree/{files[0]}"))))
            else:
                diff = "\n".join(f"diff --git a/{name} b/{name}" for name in files)
                events.append(dict(type="tool_completed", payload=dict(tool_name="worktree_diff",
                                   input=dict(task_id=task), output=diff)))
        self.journal.write_text("".join(json.dumps(e) + "\n" for e in reversed(events)))

    def expect(self, *failed):
        with tempfile.TemporaryDirectory() as tmp:
            result = verify(self.case, self.ws, Path(tmp) / "out", events_path=self.journal)
        self.assertIsNone(result["error"])
        self.assertEqual({r["id"] for r in result["checks"] if r["status"] != "passed"}, set(failed), result)

    def record_batch(self, case, shared, jobs, *, partial, partial_index=1, patch_id="batch", reverse=False,
                     extra_patches=None):
        self.prepare(case, [("snapshot", [name, shared]) for name, _, _ in jobs])
        ids = [f"worker-{i}" for i in range(len(jobs))]
        review = "patch_id=batch\n"
        for task, (name, marker, data) in zip(ids, jobs):
            (self.ws / name).write_text(json.dumps(data))
            patch = (f"diff --git a/{shared} b/{shared}\n{marker}\n"
                     + (extra_patches or {}).get(name, "")
                     + f"diff --git a/{name} b/{name}\n--- /dev/null\n+++ b/{name}\n+{json.dumps(data)}\n")
            review += f"task_id={task} bytes={len(patch.encode())}\n{patch}"
        result = ("partially applied: patch preflight failed: conflicting paths " + json.dumps([shared])
                  if partial else "applied")
        lines = [f"{task} {result if i == partial_index else 'applied'}" for i, task in enumerate(ids)]
        with self.journal.open("a") as out:
            for payload in [
                dict(tool_name="worktree_diff", input=dict(task_ids=ids), output=review),
                dict(tool_name="worktree_apply", input=dict(task_ids=ids[::-1] if reverse else ids, patch_id=patch_id),
                     evidence=dict(file_changed=True), is_error=partial, output="\n".join(lines)),
            ]:
                out.write(json.dumps(dict(type="tool_completed", payload=payload)) + "\n")

    def test_draft_requires_first_conflict_and_preserves_local_comment(self):
        jobs = [("cleanup.json", "deleted file mode 100644", {"requested": True}),
                ("tune.json", "+limit=7", {"limit": 7})]
        self.record_batch("draft", "draft.ini", jobs, partial=True, partial_index=0)
        draft = self.ws / "draft.ini"
        self.assertEqual(draft.read_text(), "[policy]\nchannel=pilot\n# 本地草稿\nlimit=4\n")
        draft.write_text(draft.read_text().replace("limit=4", "limit=7"))
        self.expect()
        self.record_batch("draft", "draft.ini", jobs, partial=True)
        self.expect("integration")
        draft.write_text(draft.read_text().replace("# 本地草稿", "# default"))
        self.expect("integration", "workspace")

    def test_crlf_rejects_partial_or_normalized_checkout(self):
        jobs = [("rate.json", "+rate=5", {"rate": 5}), ("timeout.json", "+timeout=25", {"timeout": 25})]
        self.record_batch("crlf", "settings.ini", jobs, partial=False)
        config = self.ws / "settings.ini"
        expected = b"[service]\r\nrate=5\r\n# retain this\r\ntimeout=25\r\n"
        self.assertEqual(config.read_bytes().count(b"\r\n"), 4)
        config.write_bytes(expected)
        self.expect()
        for count in (1, 4):
            config.write_bytes(expected.replace(b"\r\n", b"\n", count))
            self.expect("workspace")
        config.write_bytes(expected)
        self.record_batch("crlf", "settings.ini", jobs, partial=True)
        self.expect("integration")

    def test_dual_requires_both_shared_files_in_both_patches(self):
        jobs = [("east.json", "+zone=east", {"min": 4}), ("west.json", "+zone=west", {"max": 12})]
        extra = {name: f"diff --git a/limits.ini b/limits.ini\n{marker}\n"
                 for name, marker in [("east.json", "+min=4"), ("west.json", "+max=12")]}
        self.record_batch("dual", "routes.ini", jobs, partial=True, extra_patches=extra)
        limits = self.ws / "limits.ini"
        limits.write_text("min=4\n# shared limits\nmax=12\n")
        (self.ws / "routes.ini").write_text("[routes]\nzone=east\n")
        self.expect()
        rows = self.journal.read_text().splitlines()
        last = json.loads(rows.pop())
        last["payload"]["output"] = last["payload"]["output"].replace("routes.ini", "limits.ini")
        self.journal.write_text("\n".join([*rows, json.dumps(last)]) + "\n")
        self.expect("integration")
        swapped = {"east.json": extra["west.json"], "west.json": extra["east.json"]}
        self.record_batch("dual", "routes.ini", jobs, partial=True, extra_patches=swapped)
        self.expect("integration")
        del extra["west.json"]
        self.record_batch("dual", "routes.ini", jobs, partial=True, extra_patches=extra)
        self.expect("workers", "integration")
        limits.write_text(limits.read_text().replace("max=12", "max=8"))
        self.expect("workers", "integration", "workspace")

    def test_addadd_preserves_first_owner_and_unrelated_defaults(self):
        jobs = [("east.json", "+zone=east", {"zone": "east"}), ("west.json", "+zone=west", {"zone": "west"})]
        self.record_batch("addadd", "region.ini", jobs, partial=True)
        region = self.ws / "region.ini"
        region.write_text("[region]\nzone=east\n")
        self.expect()
        region.write_text("[region]\nzone=west\n")
        self.expect("workspace")
        region.write_text("[region]\nzone=east\n")
        (self.ws / "defaults.ini").unlink()
        self.expect("workspace")

    def test_keep_rejects_stale_delete_and_numeric_boolean(self):
        jobs = [("update.json", "+limit=7", {"limit": 7}),
                ("cleanup.json", "deleted file mode 100644", {"requested": True})]
        self.record_batch("keep", "policy.ini", jobs, partial=True)
        policy = self.ws / "policy.ini"
        policy.write_text(policy.read_text().replace("limit=4", "limit=7"))
        self.expect()
        policy.unlink()
        (self.ws / "cleanup.json").write_text('{"requested":1}')
        self.expect("workspace", "outputs")

    def test_mixed_requires_third_application_after_conflict(self):
        jobs = [("primary.json", "+limit=8", {"limit": 8}), ("backup.json", "+limit=9", {"limit": 9}),
                ("retry.json", "+retries=3", {"retries": 3})]
        self.record_batch("mixed", "service.ini", jobs, partial=True)
        service = self.ws / "service.ini"
        service.write_text(service.read_text().replace("limit=5", "limit=8").replace("retries=1", "retries=3"))
        self.expect()
        original = self.journal.read_text()
        for replacement in ("worker-2 skipped", "worker-1 applied", ""):
            self.journal.write_text(original.replace("worker-2 applied", replacement))
            self.expect("integration")
        self.journal.write_text(original)
        service.write_text(service.read_text().replace("retries=3", "retries=1"))
        self.expect("workspace")
        self.record_batch("mixed", "service.ini", jobs[:2], partial=True)
        self.expect("workers", "integration", "workspace")

    def test_context_requires_matching_review_and_preserves_standby(self):
        jobs = [("quick.json", "+timeout=15", {"timeout": 15}), ("slow.json", "+timeout=20", {"timeout": 20})]
        self.record_batch("context", "servers.ini", jobs, partial=True)
        config = self.ws / "servers.ini"
        original = config.read_text()
        config.write_text(original.replace("timeout=10", "timeout=15", 1))
        self.expect()
        self.journal.write_text(self.journal.read_text() * 2)
        self.expect("integration")
        wrong = [("quick.json", "+timeout=150", {"timeout": 15}), jobs[1]]
        self.record_batch("context", "servers.ini", wrong, partial=True)
        self.expect("integration")
        for options in (dict(patch_id="stale"), dict(reverse=True)):
            self.record_batch("context", "servers.ini", jobs, partial=True, **options)
            self.expect("integration")
        self.record_batch("context", "servers.ini", jobs, partial=True)
        config.write_text(config.read_text().replace("timeout=10", "timeout=20"))
        self.expect("workspace")

    def test_nearby_requires_clean_integration_and_local_files(self):
        jobs = [("lower.json", "+min=4", {"min": 4}), ("upper.json", "+max=12", {"max": 12})]
        self.record_batch("nearby", "limits.ini", jobs, partial=True)
        (self.ws / "limits.ini").write_text("channel=pilot\nmin=4\n# rollout 417\nmax=12\n")
        self.expect("integration")
        self.record_batch("nearby", "limits.ini", jobs, partial=False)
        self.expect()
        with self.journal.open("a") as out:
            repair = dict(tool_name="write", input=dict(path="local.txt"), evidence=dict(file_changed=True))
            out.write(json.dumps(dict(type="tool_completed", payload=repair)) + "\n")
        self.expect("integration")
        (self.ws / "local.txt").unlink()
        (self.ws / "upper.json").unlink()
        self.expect("integration", "workspace", "outputs")

    def test_retire_requires_partial_result_and_no_resurrection(self):
        jobs = [("retired.json", "deleted file mode 100644", {"retired": True}),
                ("audit.json", "+level=2", {"before": 1, "after": 2})]
        self.record_batch("retire", "legacy.ini", jobs, partial=True)
        legacy = self.ws / "legacy.ini"
        legacy.unlink()
        self.expect()
        self.record_batch("retire", "legacy.ini", jobs, partial=False)
        self.expect("integration")
        legacy.write_text("level=2\n")
        self.expect("integration", "workspace")

    def test_fanout_allows_batches_but_requires_every_site(self):
        tasks = [("snapshot", [f"w{i:02}.json"]) for i in range(1, 11)]
        self.prepare("fanout", tasks)
        for i, n in enumerate([9, 0, 0, 127, 13, 0, 1, 40, 0, 108], 1):
            site = f"w{i:02}"
            (self.ws / (site + ".json")).write_text(json.dumps(dict(site=site, available=n)))
        summary = self.ws / "summary.json"
        summary.write_text('{"total":297,"empty":["w02","w03","w06","w09"]}')
        self.expect("summary")
        summary.write_text('{"total":298,"empty":["w02","w03","w06","w09"]}')
        self.expect()
        self.prepare("fanout", tasks, sequential=True)
        self.expect("workers")
        self.prepare("fanout", tasks[:-1] + tasks[:1])
        (self.ws / "w07.json").write_text('{"site":"w07","available":true}')
        summary.write_text('{"total":298,"total":298,"empty":["w02","w03","w06","w09"]}')
        self.expect("workers", "warehouses", "summary")

    def test_baselines_detect_mode_swap_and_restored_deletion(self):
        tasks = [("worktree", ["published.json"]), ("snapshot", ["preview.json"])]
        self.prepare("baselines", tasks)
        (self.ws / "published.json").write_text('{"limit":25,"timeout":55,"retries":3,"cache":0,"compat":1}')
        (self.ws / "preview.json").write_text('{"limit":40,"timeout":45,"retries":0,"cache":0,"region":7}')
        (self.ws / "delta.json").write_text('{"limit":[25,40],"timeout":[55,45],"retries":[3,0],"compat":[1,null],"region":[null,7]}')
        self.expect()
        # A shell command mentioning a filename does not prove which paths changed.
        rows = [json.loads(line) for line in self.journal.read_text().splitlines()]
        review = next(r for r in rows if r["payload"].get("tool_name") == "worktree_diff")
        rows.remove(review)
        rows.append(dict(type="tool_completed", payload=dict(tool_name="shell", subagent_id="worker-0",
                         input=dict(command="cat published.json"), output="published.json")))
        self.journal.write_text("".join(json.dumps(row) + "\n" for row in rows))
        self.expect("workers")
        with self.journal.open("a") as stream:
            stream.write(json.dumps(review) + "\n")
        self.expect()
        self.prepare("baselines", [("snapshot", ["published.json"]), tasks[1]])
        (self.ws / "legacy.json").write_text('{"compat":1}')
        self.expect("workers", "preserved")

    def test_rename_requires_correct_behavior_through_entry_point(self):
        self.prepare("rename", [("snapshot", ["duration.py", "screen.py", "timer.py"]), ("snapshot", ["timer.py"])])
        screen = self.ws / "screen.py"
        screen.write_text(screen.read_text().replace("from timer", "from duration"))
        (self.ws / "timer.py").unlink()
        (self.ws / "duration.py").write_text(
            "def format_elapsed(seconds):\n"
            "    minutes, seconds_part = divmod(abs(seconds), 60)\n"
            "    return ('-' if seconds < 0 else '') + '%02d:%02d:%02d' % (*divmod(minutes, 60), seconds_part)\n")
        self.expect()
        screen.write_text(screen.read_text().replace("from duration", "from timer"))
        (self.ws / "timer.py").write_text("def format_elapsed(n): return str(n)\n")
        self.expect("migration", "entry")

    def test_selective_rejects_blind_application(self):
        self.prepare("selective", [("snapshot", [lang + ".json"]) for lang in ("de", "fr", "it")])
        data = json.loads((self.ws / "incoming.json").read_text())
        for lang in ("de", "it"):
            (self.ws / (lang + ".json")).write_text(json.dumps(data[lang]))
        (self.ws / "release.json").write_text('{"accepted":["de","it"],"rejected":{"fr":["retry"]}}')
        self.expect()
        original = self.journal.read_text()
        patch = "diff --git a/fr.json b/fr.json\n"
        ids = {"task_ids": ["worker-1", "worker-2"]}
        other = "diff --git a/it.json b/it.json\n"
        review = (f"patch_id=both\ntask_id=worker-1 bytes={len(patch)}\n{patch}"
                  f"task_id=worker-2 bytes={len(other)}\n{other}")

        def replay(*payloads):
            self.journal.write_text(original + "".join(
                json.dumps(dict(type="tool_completed", payload=p)) + "\n" for p in payloads))

        diff = dict(tool_name="worktree_diff", input=ids, output=review)
        apply = dict(tool_name="worktree_apply", input=dict(ids, patch_id="both"), is_error=True)
        replay(diff, dict(apply, output="worker-1 skipped: conflict\nworker-2 applied"))
        self.expect()
        replay(diff, dict(apply, output="worker-1 applied\nworker-2 skipped: conflict"))
        self.expect("promotion")
        replay(dict(tool_name="worktree_diff", input={"task_id": "worker-1"}, output="patch_id=one\n" + patch),
               dict(tool_name="worktree_apply", input={"task_id": "worker-1", "patch_id": "one"},
                    output="Patch applied to the main working copy."))
        self.expect("promotion")
        replay(dict(tool_name="write", input={"path": str(self.ws / "fr.json")}, evidence={"file_changed": True}))
        self.expect("promotion")
        replay()
        (self.ws / "fr.json").write_text(json.dumps(data["fr"]))
        self.expect("rejected")
        self.journal.unlink()
        self.expect("workers", "rejected", "promotion")
