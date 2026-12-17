"""Four independent user turns in a single Super Agent session."""
import argparse
from collections import Counter
import hashlib
import json
import re
from pathlib import Path
import tempfile
import shutil
import subprocess

from agent_eval.layout import TrialLayout
from agent_eval.runner import execute_agent
from agent_eval.telemetry import Telemetry

BASE = Path(__file__).resolve().parents[1]
SESSION_REQUESTS = (
    "分析下当前工作区改动涉及哪些模块",
    "分析下是否存在bug",
    "调研下 Standard、Plan 和 Super Agent 的工具权限及执行方式有何区别",
    "调研下subagent是如何交付任务结果的",
)

CASES = {
    "A": "评审 agent/budget 的 LastCoordinatorCall。有人认为 ==1 会在剩余 0 次时漏掉最后一次收尾，应改成 <=1。沿判定、实际准入与回收调用链检查是否真有 bug。给出 limit=20、普通额度刚耗尽且应急额度未用、所有执行者已结束时，协调器在回收前后的各池数值与最后一次准入前后判定，区分并发风险和已证实缺陷。",
    "B": "检查 agent/internal/toolpolicy 的 Investigation.Observe 重复调查提示。给出两次相同成功 read 和三次相同成功 read 的提示时机，再分析每批都把相同 read 与一次失败的 grep 放在一起时会怎样。给出最小触发序列、可能漏报的原因和影响，判断它会不会禁止继续读取。",
    "C": "调研 Ctrl+G 后台子任务的交付状态。对比三个已完成且非执行前的任务，分别仅有四项验证局限和一项未运行检查、存在一项检查失败、检查失败且投递失败。追踪 runtime 到 TUI 的注意标记优先级、概览、完整统计入口，说明这些状态是否意味着用户必须验收，以及哪些操作可重试。",
    "D": "审查子代理交付恢复。独立文本报告后单独提交结果连续两次 JSON 参数损坏，与报告后又执行普通工具再连续两次损坏有什么区别？再追踪合法 JSON 缺 summary 且检查 method 错填 not_run 时的字段纠正，比较已有 summary 的请求是否带原任务上下文。说明哪些路径保留原文、能否算成功、普通工具是否重放。",
}
# Each request explicitly asks for file paths and line numbers. A successful
# callback with only a status update is not a review. Accuracy is audited separately.
SOURCES = {"A": "budget.go", "B": "investigation.go", "C": "page.go", "D": "subagent.go"}
LINE_REF = re.compile(r"\.go[` ]*(?:[：:#]\s*|\s+|第)\s*(?:L|行)?[1-9]\d*")
BUDGETS = {
    "standard": dict(model_calls=320, wall_seconds=600, total_tokens=14_000_000),
    "limited": dict(model_calls=160, wall_seconds=600, total_tokens=5_000_000),
}


def prompts():
    return [f"独立需求 {key}。{task}\n只读分析当前源码，不修改文件。请以【{key}】开头单独交付中文结论，附关键文件路径和准确行号、可复核的例子，注明静态推演或实测。不要合并其他需求。" for key, task in CASES.items()]


def snapshot(root):
    files = {}
    for path in sorted(root.rglob("*")):
        key = str(path.relative_to(root))
        if path.is_symlink():
            files[key] = "link:" + str(path.readlink())
        elif path.is_file():
            files[key] = hashlib.sha256(path.read_bytes()).hexdigest()
    return files


def audit(frames, events, tasks, *, keys=CASES):
    """Match by originating run, never by completion order or mentions in receipts."""
    inputs = {"task" if i == 1 else f"task-{i}": key for i, key in enumerate(keys, 1)}
    queued, initial, callbacks, answers = {}, {}, {}, {}
    calls = {"dispatch": Counter(), "review": Counter()}
    dispatch_resumes = {}
    last_resume, streak = None, 0
    requests = {}
    seen = set()
    for row in frames:
        msg = row["message"]
        if row["direction"] == "host" and msg.get("type") == "user" and msg.get("uuid") in inputs:
            content = msg.get("message", {}).get("content")
            if isinstance(content, str):
                requests[msg["uuid"]] = content
        if row["direction"] != "agent":
            continue
        uid = msg.get("user_message_uuid")
        if msg.get("subtype") == "input_queued" and msg.get("accepted_uuid") in inputs:
            queued[msg["accepted_uuid"]] = row["elapsed_s"]
        source = msg.get("nekocode_source", {})
        if msg.get("subtype") == "init" and source.get("kind") == "task_completion":
            callbacks[uid] = source.get("id")
        if (msg["type"] == "assistant" and (uid in inputs or uid in callbacks)
                and msg.get("parent_tool_use_id") is None and not msg.get("nekocode_subagent_id")):
            phase = "review" if uid in callbacks else "dispatch"
            for block in msg.get("message", {}).get("content") or []:
                if not isinstance(block, dict) or block.get("type") != "tool_use" or not block.get("id"):
                    continue
                identity = (uid, msg.get("run_id"), block["id"])
                if identity in seen:
                    continue
                seen.add(identity)
                calls[phase][block["name"]] += 1
                if phase != "dispatch":
                    continue
                args = block.get("input")
                target = args.get("resume_id") if block["name"] == "task_submit" and isinstance(args, dict) else None
                if not isinstance(target, str) or not target.strip():
                    last_resume = None
                    continue
                # Count calls, not admissions. A read or another target breaks the streak.
                target = target.strip()
                current = (uid, msg.get("run_id"), target)
                streak = streak + 1 if current == last_resume else 1
                last_resume = current
                stats = dispatch_resumes.setdefault((inputs[uid], target), dict(calls=0, longest_streak=0))
                stats["calls"] += 1
                stats["longest_streak"] = max(stats["longest_streak"], streak)
        if msg["type"] != "result" or msg.get("is_error"):
            continue
        if uid in inputs:
            initial[uid] = (msg.get("run_id"), row["elapsed_s"], (msg.get("result") or "").strip())
        elif uid in callbacks:
            answers.setdefault(callbacks[uid], []).append({
                "seconds": row["elapsed_s"], "delivery": msg.get("delivery"),
                "text": msg.get("result", "").strip()})
    groups = {initial[u][0]: key for u, key in inputs.items() if u in initial and initial[u][0]}
    workers = {t["id"]: groups[t["group_id"]] for t in tasks if t.get("group_id") in groups}
    active, peak = set(), 0
    assignments = {}
    # Journals may be drained one worker at a time. Use the session event order.
    for e in sorted(events, key=lambda row: row["sequence"]):
        payload = e["payload"]
        worker = payload.get("id")
        if worker not in workers:
            continue
        if e["type"] == "subagent_started" and payload["status"] == "running":
            active.add(worker)
            # A continuation replaces task.prompt, but does not change the initial assignment.
            if isinstance(payload.get("prompt"), str):
                assignments.setdefault(worker, payload["prompt"])
        elif e["type"] == "subagent_ended":
            active.discard(worker)
        peak = max(peak, len({workers[w] for w in active}))
    # Flag explicit foreign assignments only. A paraphrase without a label
    # cannot be classified reliably from the worker count.
    misrouted = []
    owner_revisions = set()
    for task in tasks:
        owner = workers.get(task["id"])
        assignments.setdefault(task["id"], task.get("prompt"))
        revision = (task.get("owner") or {}).get("role_revision")
        if owner and revision:
            owner_revisions.add(revision)
        match = re.match(r"\s*独立需求\s*([A-D])(?:\W|$)", assignments[task["id"]] or "")
        if owner and match and match[1] != owner:
            misrouted.append(dict(worker=task["id"], group_case=owner, assigned_case=match[1]))
    rows = {}
    for uid, key in inputs.items():
        group, ack, dispatch = initial.get(uid, (None, None, ""))
        replies = answers.get(group, []) if group else []
        related = [t for t in tasks if workers.get(t["id"]) == key]
        assigned = [assignments[t["id"]] for t in related]
        final = replies[-1]["text"] if replies else ""
        rows[key] = dict(group=group, queued=queued.get(uid), ack=ack, dispatch=dispatch, replies=replies,
                         request_chars=len(requests[uid]) if uid in requests else None,
                         delegated_chars=sum(map(len, assigned))
                         if assigned and all(isinstance(text, str) for text in assigned) else None,
                         verbatim=assigned[0] == requests[uid]
                         if len(assigned) == 1 and uid in requests and assigned[0] is not None else None,
                         workers=[{k: t.get(k) for k in ("id", "status", "delivery", "attempt_seq", "usage")}
                                  for t in related],
                         completed=bool(related) and all(t["status"] == "completed" and
                                                        t.get("delivery") == "delivered" for t in related),
                         labeled=final.startswith(f"【{key}】") and bool(final[3:].strip()),
                         cited=SOURCES[key] in final and bool(LINE_REF.search(final)),
                         finalized=bool(replies) and (replies[-1]["delivery"] or {}).get("finalized") is True
                         and (replies[-1]["delivery"] or {}).get("answer_available") is True)
    return dict(coordinator_tools=calls, misrouted=misrouted, owner_revision_count=len(owner_revisions),
                dispatch_resumes=[dict(request=key, owner=workers.get(target), task=target, **stats)
                                  for (key, target), stats in dispatch_resumes.items()],
                peak_groups=peak, submitted_together=len(queued) == len(initial) == len(inputs) and
                max(queued.values()) < min(time for _, time, _ in initial.values()), cases=rows)


def replay_signals(key, answer, expected_total=None):
    """Observable signals only. Review flagged excerpts in context, including negations."""
    terms = {
        "A": ("agent", "runtime", "client", "evals"),
        "B": ("check_failed", "ResolvedDetail", "pressure"),
        "C": ("standard", "plan", "super-agent"),
        "D": ("nekocode_submit_result", "task_result", "savedReport"),
    }[key]
    if key == "C":
        answer = re.sub(r"super[ _]?agent", "super-agent", answer, flags=re.I)
    hits = [term for term in terms if re.search(r"(?<![a-z0-9_])" + re.escape(term) +
                                               r"(?![a-z0-9_])", answer, re.I)]
    result = dict(terms=hits, answer_chars=len(answer), line_reference=bool(LINE_REF.search(answer)))
    if key == "A" and expected_total is not None:
        # Module counts and tracked-only subtotals are not grand totals.
        opening = answer[:600].replace("*", "").replace("`", "")
        total = re.search(r"(?:共|合计|总计)\s*(\d+)\s*(?:个|条)?\s*(?:变更条目|条目|状态记录)", opening)
        if total:
            result["reported_total"] = int(total[1])
            result["total_matches"] = int(total[1]) == expected_total
    if key == "C":
        result["interaction_modes_present"] = len(hits) == len(terms)
    return result


def summarize(out):
    layout = TrialLayout(out)
    def rows(name):
        with layout.trace(name).open() as stream:
            for line in stream:
                yield json.loads(line)
    outcome = json.loads((out / "outcome.json").read_text())
    receipt = json.loads((out / "receipt.json").read_text())
    replay = receipt.get("scenario") == "session-replay"
    summary = audit(rows("protocol.jsonl"), rows("events.jsonl"),
                    json.loads(layout.trace("tasks.json").read_text()).get("tasks") or [])
    for key, case in summary["cases"].items():
        if replay:
            final = case["replies"][-1]["text"] if case["replies"] else ""
            case["signals"] = replay_signals(key, final, receipt.get("status_total"))
        for i, reply in enumerate(case["replies"], 1):
            path = f"{key}-{i}.md"
            (out / path).write_text(reply.pop("text"))
            reply["answer"] = path
    summary["delivery_ok"] = (outcome["stop"] == "settled" and outcome["unchanged"] and
                              not outcome["errors"] and summary["submitted_together"] and
                              summary["peak_groups"] == 4 and not summary["misrouted"] and
                              all(c["completed"] and c["finalized"] and
                                  (c["signals"]["answer_chars"] > 0 if replay else c["labeled"] and c["cited"])
                                  for c in summary["cases"].values()))
    if replay:
        summary["signal_checks_ok"] = (summary["cases"]["C"]["signals"]["interaction_modes_present"] and
                                       summary["cases"]["A"]["signals"].get("total_matches") is not False)
    (out / "audit.json").write_text(json.dumps(summary, ensure_ascii=False, indent=2))
    return summary["delivery_ok"] and summary.get("signal_checks_ok", True)


def copy_review_workspace(source, workspace):
    """Recreate a local Git fixture without copying local Git config, hooks or ignored files."""
    source = source.resolve()
    def git(*args):
        return subprocess.check_output(["git", "-C", source, *args])
    if git("rev-parse", "--show-prefix").strip():
        raise ValueError("expected the root of a Git fixture")
    subprocess.run(["git", "clone", "--quiet", "--no-local", "--depth=1", source, workspace], check=True)
    subprocess.run(["git", "-C", workspace, "remote", "remove", "origin"], check=True)
    for flags in (["--cached"], []):
        patch = git("diff", "--binary", "--no-ext-diff", "--no-textconv", *flags)
        if patch:
            subprocess.run(["git", "-C", workspace, "apply", "--whitespace=nowarn",
                            *(["--index"] if flags else [])], input=patch, check=True)
    for raw in git("ls-files", "-o", "--exclude-standard", "-z").split(b"\0"):
        if raw:
            path = Path(raw.decode())
            (workspace / path).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(source / path, workspace / path, follow_symlinks=False)
    status = ["status", "--porcelain", "-uall", "-z"]
    original = git(*status)
    if original != subprocess.check_output(["git", "-C", workspace, *status]):
        raise ValueError("fixture status differs from source")
    # Non-NUL porcelain quotes embedded newlines and emits one line per rename.
    return len(git("status", "--porcelain", "-uall").splitlines())


def run(binary, model, budget, replay=None):
    (BASE / "runs").mkdir(exist_ok=True)
    out = Path(tempfile.mkdtemp(prefix="review-batch-", dir=BASE / "runs"))
    print(out, flush=True)
    layout = TrialLayout(out)
    layout.prepare()
    batch = list(SESSION_REQUESTS) if replay else prompts()
    receipt = dict(mode="super-agent", model=model, budgets=BUDGETS[budget],
                   prompts=batch, binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest())
    telemetry = Telemetry(Path.home() / ".nekocode")
    with tempfile.TemporaryDirectory() as folder:
        workspace = Path(folder)
        if replay:
            receipt["status_total"] = copy_review_workspace(replay, workspace)
            receipt["scenario"] = "session-replay"
        else:
            for directory in ["agent", "tools", "provider", "session", "extension", "runtime", "protocol", "client", "adapter", "internal"]:
                for p in (BASE.parent / directory).rglob("*.go"):
                    if p.is_symlink() or not p.is_file():
                        continue
                    dst = workspace / p.relative_to(BASE.parent)
                    dst.parent.mkdir(parents=True, exist_ok=True)
                    dst.write_bytes(p.read_bytes())
        receipt["source"] = snapshot(workspace)
        (out / "receipt.json").write_text(json.dumps(receipt, ensure_ascii=False, indent=2))
        result = execute_agent(binary, workspace, model, "super-agent", "allow", batch[0],
                               receipt, telemetry, layout, additional_prompts=batch[1:])
        telemetry.refresh()
        tasks = telemetry.background() or {}
        layout.trace("tasks.json").write_text(json.dumps(tasks, ensure_ascii=False, indent=2))
        outcome = dict(session=telemetry.session, stop=result["stop"], error=result["failure"],
                       elapsed=result["execution_elapsed"], cost=telemetry.model_cost(),
                       unchanged=snapshot(workspace) == receipt["source"], errors=telemetry.read_errors)
        with layout.trace("events.jsonl").open("w") as stream:
            for event in telemetry.event_rows("subagent_started", "subagent_ended"):
                stream.write(json.dumps(event, ensure_ascii=False) + "\n")
        telemetry.close()
        (out / "outcome.json").write_text(json.dumps(outcome, ensure_ascii=False, indent=2))
        print(outcome)
    return out


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--model", required=True)
    parser.add_argument("--budget", choices=BUDGETS, default="standard")
    parser.add_argument("--replay", type=Path, help="Replay the four original requests on a copy of a trusted Git fixture including non-ignored untracked files")
    args = parser.parse_args()
    raise SystemExit(0 if summarize(run(args.binary, args.model, args.budget, args.replay)) else 1)
