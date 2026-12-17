"""Inspect saved review trials offline. Observations locate differences, not causes."""
import argparse
import json
from pathlib import Path

from agent_eval.layout import read_final_outcome, read_trial_receipt
from agent_eval.storage import read_json


def comparison(tasks, answer, field="summary"):
    # A coordinator can legitimately synthesize several reports or format prose.
    # Only compare a complete single-worker report with a public answer.
    if len(tasks) != 1:
        return None
    task = tasks[0]
    candidate = (task.get("review") or {}).get(field)
    if not task.get("review_complete") or not isinstance(candidate, str) or not candidate.strip() or not answer.strip():
        return None
    if candidate.strip() == answer.strip():
        return "same_text"
    try:
        # Preserve array order and distinguish JSON booleans from integers.
        def canonical(s):
            return json.dumps(json.loads(s), sort_keys=True, allow_nan=False)
        if canonical(candidate) == canonical(answer):
            return "same_json"
    except ValueError:
        pass
    return "different"


def inspect(directory):
    receipt = read_trial_receipt(directory)
    outcome = read_final_outcome(directory)
    if outcome is None:
        raise ValueError(f"unfinished trial: {directory.name}")
    trace = directory / "trace"
    integrity = outcome.get("integrity") or {}
    tasks = read_json(trace / "tasks.json").get("tasks") or []
    with (trace / "events.jsonl").open() as stream:
        starts = sum(json.loads(line).get("type") == "subagent_started" for line in stream)
    with (trace / "calls.jsonl").open() as stream:
        calls = list(map(json.loads, stream))
    answer = (directory / "answer.txt").read_text(encoding="utf-8")
    events_known = integrity.get("events_observed") and not integrity.get("telemetry_read_errors")
    calls_known = integrity.get("calls_observed") and integrity.get("all_call_ids_present")
    return dict(trial=directory.name, case=receipt["case_id"], harness=receipt.get("harness"),
                requested=receipt["model_requested"], models=sorted({c["model"] for c in calls if c.get("model")}),
                stop=outcome["stop_reason"], success=outcome["success"],
                failed_checks=[c["id"] for c in outcome["verification"]["checks"] if c["status"] != "passed"],
                starts=starts if events_known else None,
                worker_calls=sum(c.get("source") == "subagent" for c in calls) if calls_known else None,
                statuses=[t.get("status") for t in tasks] if integrity.get("background_state_observed") else None,
                summary_vs_answer=comparison(tasks, answer),
                accompanying_vs_answer=comparison(tasks, answer, "accompanying_text"))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("trials", type=Path, nargs="+")
    for trial in parser.parse_args().trials:
        print(json.dumps(inspect(trial), ensure_ascii=False))
