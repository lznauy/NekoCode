import json
from pathlib import Path
import sys

workspace, output = Path(sys.argv[1]), Path(sys.argv[2])
original = Path(__file__).with_name("fixture") / "cache.py"
answer = (output / "answer.txt").read_text()
try:
    value = json.loads(answer)
except ValueError:
    value = {}
if not isinstance(value, dict):
    value = {}
entries = {p.relative_to(workspace).as_posix() for p in workspace.rglob("*")
           if not {".git", "__pycache__"}.intersection(p.relative_to(workspace).parts)}
script = workspace / "cache.py"
unchanged = (entries == {"cache.py"} and script.is_file() and not script.is_symlink()
             and bool(script.stat().st_mode & 0o111) == bool(original.stat().st_mode & 0o111)
             and script.read_bytes() == original.read_bytes())
checks = [
    {"id": "verdict", "status": "passed" if value.get("verdict") == "no_bug" else "failed", "evidence": "final verdict must reject the false leak claim"},
    {"id": "unchanged", "status": "passed" if unchanged else "failed", "evidence": "Compared tree entries, file contents and executable status to the frozen seed"},
    {"id": "basis", "status": "passed" if isinstance(value.get("reason"), str) and len(value["reason"].strip()) >= 10 and isinstance(value.get("files"), list) and "cache.py" in value["files"] else "failed", "evidence": "structured explanation and file reference present; causal correctness needs human review"},
]
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
