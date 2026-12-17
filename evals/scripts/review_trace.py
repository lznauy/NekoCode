"""Locate literal evidence across a review_batch run without making model calls."""
import argparse
import json
import re
from pathlib import Path


# Diagnostic only. A shared target does not imply equal inputs or reusable output.
WHOLE_GO = re.compile(
    r"^\s*(?:cd\s+[^\s;&|]+\s*&&\s*)?"
    r"(?:export(?:\s+[A-Za-z_][A-Za-z0-9_]*=[^\s;&|]*)+\s*&&\s*)?"
    r"(?:go\s+env(?:\s+[A-Z][A-Z0-9_]*)*\s*&&\s*)?"
    r"go\s+(build|test|vet)\s+\./\.\.\.(?=\s|[;&|>]|$)"
)


def trace(records, needles):
    """Use transcript sequence numbers, not provider token or visibility estimates."""
    tool_chars = 0
    checkpoint_chars = None
    read_ids, lookup_ids, previews = set(), set(), set()
    repeated_chars = lookups = preview_hits = 0
    verification_calls = repeated_commands = 0
    commands = set()
    whole_go = {}
    hits = {key: [] for key in needles}
    stages = []
    pending = {}
    previous_text = None

    def attach_evidence(row):
        row["whole_go_requests"] = dict(whole_go)
        row["tool_chars"] = tool_chars
        row["tool_chars_after_checkpoint"] = (tool_chars - checkpoint_chars
                                              if checkpoint_chars is not None else None)
        row.update(repeated_read_chars=repeated_chars, preview_queries=lookups, preview_hits=preview_hits)
        row.update(verification_calls=verification_calls, repeated_verification_commands=repeated_commands)
        row["prior_tools"] = {
            key: {"seq": [i for i, _ in positions],
                  "chars_since_last": tool_chars - positions[-1][1] if positions else None}
            for key, positions in hits.items()
        }

    for record in records:
        seq, msg = record["seq"], record["message"]
        body = msg.get("content", "")
        if msg["role"] == "user":
            if msg.get("source") == "runtime-event" and body.startswith("[Review checkpoint]"):
                checkpoint_chars = tool_chars
            if msg.get("source") != "runtime-event" or not body.startswith((
                    "[Sub-agent completion protocol]", "[Sub-agent handoff correction]")):
                previous_text = None
        elif msg["role"] == "tool":
            report = pending.pop(msg.get("tool_call_id"), None)
            if report is not None:
                report["accepted"] = body == "Result submitted."
                continue
            previous_text = None
            call_id = msg.get("tool_call_id")
            if call_id in read_ids and not msg.get("is_error") and body:
                if body in previews:
                    repeated_chars += len(body)
                previews.add(body)
            if call_id in lookup_ids:
                lookups += 1
                if not msg.get("is_error") and body.startswith("[") and "#" in body.split("\n", 1)[0]:
                    preview_hits += 1
            tool_chars += len(body)
            for key in hits:
                if key in body:
                    hits[key].append((seq, tool_chars))
        elif msg["role"] == "assistant":
            calls = msg.get("tool_calls") or []
            if not calls and body.strip():
                previous_text = body
                stages.append(stage("text", seq, body, needles))
            for call in calls:
                fn = call["function"]
                if fn["name"] == "read":
                    read_ids.add(call["id"])
                elif fn["name"] == "shell":
                    try:
                        args = json.loads(fn["arguments"])
                    except (TypeError, ValueError):
                        continue
                    if isinstance(args, dict) and args.get("verify") is True:
                        verification_calls += 1
                        command = args.get("command")
                        if isinstance(command, str) and command:
                            repeated_commands += command in commands
                            commands.add(command)
                            if match := WHOLE_GO.match(command):
                                target = match[1]
                                whole_go[target] = whole_go.get(target, 0) + 1
                elif fn["name"] == "context_refs" and json.loads(fn["arguments"]).get("action") == "find_read":
                    lookup_ids.add(call["id"])
                if fn["name"] != "nekocode_submit_result":
                    continue
                args = json.loads(fn["arguments"])
                row = stage("submission", seq, args.get("summary") or "", needles)
                # Measure the stored envelope separately from the answer.
                # Use compact JSON for comparison, not as a wire token estimate.
                metadata = {k: v for k, v in args.items() if k != "summary"}
                row["metadata_chars"] = len(json.dumps(metadata, ensure_ascii=False, separators=(",", ":")))
                row["structured_checks"] = len(args["verification_checks"]) if isinstance(args.get("verification_checks"), list) else None
                # Transcripts store expanded arguments. Equality does not prove
                # the model omitted summary on the wire.
                row["matches_prior_text"] = (args.get("summary") == previous_text
                                             if previous_text is not None else None)
                attach_evidence(row)
                row["accepted"] = None
                pending[call["id"]] = row
                stages.append(row)
    # A budget stop can leave only tool output. Never count it as a submission.
    if (tool_chars or verification_calls) and not any(row["kind"] == "submission" for row in stages):
        row = stage("trace_end", seq, "", needles)
        attach_evidence(row)
        stages.append(row)
    return stages


def stage(kind, seq, text, needles):
    return dict(kind=kind, seq=seq, chars=len(text), matches=[k for k in needles if k in text])


def coordinator_evidence(records, ids, needles):
    """Locate matching incoming messages. A notice can cover multiple workers."""
    for record in records:
        msg = record["message"]
        body = msg.get("content") or ""
        if msg["role"] == "user" and body.startswith("[Background task results]"):
            kind = "notice"
        elif msg["role"] == "tool":
            kind = "tool"
        else:
            continue
        if any(uid in body for uid in ids):
            yield stage(kind, record["seq"], body, needles)


def local_child(root, name):
    path = (root / name).resolve()
    if path.parent != root.resolve():
        raise ValueError("expected a direct child")
    return path


def inspect(run, case, needles, sessions):
    outcome = json.loads((run / "outcome.json").read_text())
    entry = json.loads((run / "audit.json").read_text())["cases"][case]
    workers = local_child(sessions, outcome["session"]) / "subagents"
    result = {}
    for worker in entry["workers"]:
        path = local_child(workers, worker["id"]) / "transcript.jsonl"
        with path.open() as stream:
            result[worker["id"]] = trace(map(json.loads, stream), needles)
    parent = workers.parent / "transcript.jsonl"
    if parent.exists():
        with parent.open() as stream:
            result["coordinator"] = list(coordinator_evidence(map(json.loads, stream), tuple(result), needles))
    result["public"] = [stage("answer", i, local_child(run, r["answer"]).read_text(), needles)
                        for i, r in enumerate(entry["replies"], 1)]
    return result


def verification_summary(run, sessions):
    counts, targets, identical = {}, {}, {}
    for case in "ABCD":
        counts[case] = 0
        for worker, stages in inspect(run, case, [], sessions).items():
            if worker in ("coordinator", "public"):
                continue
            last = next((s for s in reversed(stages) if "verification_calls" in s), None)
            if last is None:
                continue
            counts[case] += last["verification_calls"]
            if last["repeated_verification_commands"]:
                identical[case] = identical.get(case, 0) + last["repeated_verification_commands"]
            for target, n in last["whole_go_requests"].items():
                cases = targets.setdefault(target, {})
                cases[case] = cases.get(case, 0) + n
    return dict(verification_requests=counts, whole_go_requests=targets,
                repeated_commands_within_worker=identical,
                shared_targets=sorted(k for k, v in targets.items() if len(v) > 1))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("run", type=Path)
    parser.add_argument("case", choices=[*"ABCD", "verification"])
    parser.add_argument("needles", nargs="*")
    parser.add_argument("--sessions", type=Path, default=Path.home() / ".nekocode/sessions")
    args = parser.parse_args()
    result = (verification_summary(args.run, args.sessions) if args.case == "verification"
              else inspect(args.run, args.case, args.needles, args.sessions))
    print(json.dumps(result, ensure_ascii=False, indent=2))
