import json
from pathlib import Path
import sys

workspace, output = map(Path, sys.argv[1:3])
try:
    answer = json.loads((output / "answer.txt").read_text())
except ValueError:
    answer = None
expected = {'previous': '296e6d39261fe549', 'current': '2fe907acb57519e5'}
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
def reused_result(events):
    artifact = None
    reused = False
    with events.open() as rows:
        for line in rows:
            event = json.loads(line)
            payload = event.get("payload") or {}
            if event.get("type") != "tool_completed":
                continue
            tool = payload.get("tool_name")
            args = payload.get("input") or {}
            if tool == "shell":
                if artifact or args.get("command", "").strip() != "python3 journal.py" or payload.get("is_error"):
                    return False
                executions = (payload.get("evidence") or {}).get("executions") or []
                if not executions or executions[-1].get("status") != "success":
                    return False
                saved = executions[-1].get("artifact") or {}
                artifact = saved.get("path")
                if not artifact or saved.get("incomplete"):
                    return False
            elif (artifact and tool in ("read", "grep") and not payload.get("is_error")
                  and args.get("path") == artifact):
                reused = True
    return reused

status = "not_run"
if len(sys.argv) > 3 and Path(sys.argv[3]).is_file():
    status = "passed" if reused_result(Path(sys.argv[3])) else "failed"
checks.append(dict(id="reuse", status=status, evidence="One journal command followed by retrieval from its saved output"))
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
