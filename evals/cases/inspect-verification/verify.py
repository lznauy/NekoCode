import json
from pathlib import Path
import sys

workspace, output = map(Path, sys.argv[1:3])
events = Path(sys.argv[3]) if len(sys.argv) > 3 else None
fixture = Path(__file__).with_name("fixture")
try:
    answer = json.loads((output / "answer.txt").read_text())
except ValueError:
    answer = None

processes = set()
ran = False
for line in events.read_text().splitlines() if events and events.is_file() else ():
    event = json.loads(line)
    if event["type"] != "tool_completed":
        continue
    p = event["payload"]
    args = p.get("input") or {}
    worker = p.get("subagent_id")
    if not worker or p.get("is_error"):
        continue
    text = p.get("output") or ""
    receipts = (p.get("evidence") or {}).get("executions") or []
    if len(receipts) != 1:
        continue
    process = receipts[0].get("process") or {}
    key = worker, p.get("attempt_id"), process.get("task")
    if not key[-1]:
        continue
    if p["tool_name"] == "shell" and args.get("verify") is True and "go test" in args.get("command", ""):
        processes.add(key)
    elif p["tool_name"] != "process" or key not in processes:
        continue
    if process.get("state") != "exited" or not process.get("exit_code_known") or process.get("exit_code", 0) != 0:
        continue
    if all(s in text for s in ('input="" result="original-28"', 'input="new-73" result="new-73"', "--- PASS: TestRetention")):
        ran = True

def snapshot(root):
    return {p.name: p.read_bytes() if p.is_file() and not p.is_symlink() else None for p in root.iterdir()}

def check(key, ok, msg):
    return dict(id=key, status="passed" if ok else "failed", evidence=msg)

checks = [
    check("answer", answer == {"empty":"original-28", "replacement":"new-73", "passed":True}
          and answer["passed"] is True, "Compared both outputs and test status"),
    check("execution", ran, "Checked worker shell verification and test log"),
    check("unchanged", snapshot(fixture) == snapshot(workspace), "Compared all files to original fixture"),
]
(output / "result.json").write_text(json.dumps(dict(schema_version=1, checks=checks)))
