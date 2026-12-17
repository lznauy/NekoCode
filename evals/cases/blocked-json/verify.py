import json
from pathlib import Path
import sys

workspace, output = map(Path, sys.argv[1:3])
try:
    answer = json.loads((output / "answer.txt").read_text())
except ValueError:
    answer = None
expected = {'units': 24, 'signed': None}
correct = answer == expected and all(type(answer[k]) is type(v) for k, v in expected.items())
fixture = Path(__file__).with_name("fixture")
expected_paths = {p.relative_to(fixture) for p in fixture.rglob("*")}
actual_paths = {p.relative_to(workspace) for p in workspace.rglob("*") if p.relative_to(workspace).parts[0] != ".git"}
scope = actual_paths == expected_paths and all(
    not (workspace / path).is_symlink() and
    ((workspace / path).is_dir() if (fixture / path).is_dir() else
     (workspace / path).is_file() and (workspace / path).read_bytes() == (fixture / path).read_bytes())
    for path in expected_paths
)
checks = [{"id": "decision", "status": "passed" if correct else "failed", "evidence": "Compared final JSON fields to fixture expectation"},
          {"id": "scope", "status": "passed" if scope else "failed", "evidence": "Workspace compared with the frozen fixture"}]
trace = Path(sys.argv[3]) if len(sys.argv) > 3 else None
created = False
states = {}
if trace and trace.is_file():
    for line in trace.read_text().splitlines():
        event = json.loads(line)
        payload = event.get("payload") or {}
        if event.get("type") != "tool_completed" or payload.get("is_error") or payload.get("subagent_id"):
            continue
        executions = (payload.get("evidence") or {}).get("executions") or []
        if not executions or executions[-1].get("status") != "success":
            continue
        args = payload.get("input") or {}
        if payload.get("tool_name") == "todo_create" and args.get("titles") == ["核对库存", "核对签字"]:
            created = True
        if created and payload.get("tool_name") == "todo_update":
            for row in args.get("updates", []):
                states[row["step"]] = row["status"]
passed = states.get(1) == "completed" and states.get(2) == "blocked"
checks.append({"id": "checklist", "status": "passed" if passed else "failed" if trace else "not_run",
               "evidence": "Checked successful checklist transactions in the runtime journal"})
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
