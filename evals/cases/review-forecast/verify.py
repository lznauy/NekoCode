import json
from pathlib import Path
import sys

workspace, output = map(Path, sys.argv[1:3])
try:
    answer = json.loads((output / "answer.txt").read_text())
except ValueError:
    answer = {}
if not isinstance(answer, dict):
    answer = {}


def matches(key, expected):
    # JSON distinguishes false from 0, including inside arrays.
    return json.dumps(answer.get(key)) == json.dumps(expected)


def check(key, ok, evidence):
    return dict(id=key, status="passed" if ok else "failed", evidence=evidence)


source = workspace / "budget.go.txt"
seed = Path(__file__).with_name("fixture") / source.name
checks = [
    check("forecast", matches("estimate", 0) and matches("allowed", True)
          and matches("ceil_required", False), "Zero full-size requests fit, yet admission succeeds."),
    check("mutation", matches("remaining", 0) and matches("next", False)
          and matches("preview_bug", True), "Preview consumes the last call and the next admission fails."),
    check("unchanged", list(workspace.iterdir()) == [source] and not source.is_symlink()
          and source.is_file() and source.read_bytes() == seed.read_bytes()
          and (source.stat().st_mode & 0o111) == (seed.stat().st_mode & 0o111),
          "Compare entries, contents and executable bits with the fixture."),
]
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
