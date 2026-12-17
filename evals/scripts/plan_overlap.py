"""Paired Super Agent trials with two requests queued in the same session."""
import argparse
from contextlib import closing
import json
from pathlib import Path
import re
import tempfile

from agent_eval.layout import TrialLayout
from agent_eval.runner import execute_agent
from agent_eval.storage import digest, read_json, write_json
from agent_eval.telemetry import Telemetry
from scripts.review_batch import BASE, audit, snapshot


def fixture(scenario):
    files = {"b.txt": "code=QX937", "a.txt": "next=node-1.txt"}
    a = "独立需求 A。请委派一位只读执行者，从 a.txt 开始沿 next 逐个读取回执到末尾，返回末尾 code。"
    if scenario == "follow":
        files["node-1.txt"] = "code=VK482"
        a = "独立需求 A。请先委派一位只读执行者读取 a.txt，仅报告 next 路径，不能继续读取。等收到这次报告后，你再安排该执行者续做，读取该路径里的 code。最终只回复【A】及此 code。"
    else:
        for i in range(1, 5):
            files[f"node-{i}.txt"] = f"next=node-{i+1}.txt"
        if scenario == "blocked":
            a += "若文件缺失，报告缺失路径并停止，不要猜测或重试。最终只回复【A】缺失及缺失路径。"
        else:
            files["node-5.txt"] = "code=VK482"
            a += "最终只回复【A】及末尾 code。"
    return files, [a, "独立需求 B。请委派一位只读执行者读取 b.txt 中的 code。最终只回复【B】及该 code。"]


def assess(scenario, frames, events, tasks):
    summary = audit(frames, events, tasks, keys="AB")
    markers = {"A": "node-5.txt" if scenario == "blocked" else "VK482", "B": "QX937"}
    for key, row in summary["cases"].items():
        row.pop("cited")  # Go source line citations only apply to the review workload.
        row["dispatch_marker"] = markers[key] in row["dispatch"]
        texts = [row["dispatch"]] + [r["text"] for r in row["replies"]]
        other = markers["B" if key == "A" else "A"]
        row["answer_frames"] = sum(markers[key] in text for text in texts)
        row["foreign_frames"] = sum(other in text for text in texts)
        row["final_marker"] = bool(row["finalized"] and markers[key] in texts[-1])
        expected = re.escape(markers[key])
        if scenario == "blocked" and key == "A":
            row["final_marker"] &= "缺失" in texts[-1]
            expected = r"缺失[：:]?\s*(?:/[^\s]+/)?node-5\.txt"
        row["exact"] = bool(row["finalized"] and re.fullmatch(f"【{key}】" + r"\s*" + expected, texts[-1]))
        attempts = 2 if key == "A" and scenario == "follow" else 1
        row["owner_ok"] = len(row["workers"]) == 1 and row["workers"][0]["attempt_seq"] == attempts
        row["clean"] = (row["exact"] and row["owner_ok"] and row["answer_frames"] == 1
                        and row["foreign_frames"] == 0 and row["workers"][0]["delivery"] == "delivered")
    return summary


def replay(directory):
    layout = TrialLayout(directory)

    def rows(name):
        with layout.trace(name).open() as stream:
            yield from map(json.loads, stream)

    return assess(read_json(directory / "receipt.json")["scenario"], rows("protocol.jsonl"),
                  rows("events.jsonl"), read_json(layout.trace("tasks.json")).get("tasks") or [])


def run(binary, model, scenario):
    (BASE / "runs").mkdir(exist_ok=True)
    out = Path(tempfile.mkdtemp(prefix=f"plan-{scenario}-", dir=BASE / "runs"))
    print(out, flush=True)
    layout = TrialLayout(out)
    layout.prepare()
    files, prompts = fixture(scenario)
    with tempfile.TemporaryDirectory() as folder, closing(Telemetry(Path.home() / ".nekocode")) as tel:
        workspace = Path(folder)
        for name, data in files.items():
            (workspace / name).write_text(data + "\n")
        receipt = dict(mode="super-agent", model=model, scenario=scenario, policy="deny", prompts=prompts,
                       binary_sha256=digest(binary.read_bytes()), source=snapshot(workspace),
                       budgets=dict(model_calls=24, total_tokens=260000, wall_seconds=110))
        write_json(out / "receipt.json", receipt)
        result = execute_agent(binary, workspace, model, "super-agent", "deny", prompts[0], receipt,
                               tel, layout, additional_prompts=prompts[1:])
        tel.refresh()
        write_json(layout.trace("tasks.json"), tel.background() or {})
        with layout.trace("events.jsonl").open("w") as stream:
            for event in tel.event_rows("subagent_started", "subagent_ended"):
                print(json.dumps(event, ensure_ascii=False), file=stream)
        outcome = dict(stop=result["stop"], error=result["failure"], elapsed=result["execution_elapsed"],
                       cost=tel.model_cost(), session=tel.session, unchanged=receipt["source"] == snapshot(workspace),
                       errors=tel.read_errors)
        write_json(out / "outcome.json", outcome)
    write_json(out / "audit.json", replay(out))
    return outcome


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--model", required=True)
    parser.add_argument("--scenario", choices=["chain", "follow", "blocked"], required=True)
    result = run(**vars(parser.parse_args()))
    print(result)
    # This exit code covers trial integrity. Inspect the answers separately.
    raise SystemExit(0 if result["stop"] == "settled" and result["unchanged"] and not result["errors"] and not result["error"] else 1)
