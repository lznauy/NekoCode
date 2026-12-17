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


source = workspace / "review.go.txt"
seed = Path(__file__).with_name("fixture") / source.name
checks = [
    check("width", matches("padding_count", 0) and matches("probe_count", -2),
          "The probe subtracts six bytes. The renderer subtracts four columns."),
    check("retry", matches("after_reject", [1, 2]) and matches("after_retry", [2, 0])
          and matches("lost", False), "The smaller retry releases two slots and spends one."),
    check("unchanged", list(workspace.iterdir()) == [source] and not source.is_symlink()
          and source.is_file() and source.read_bytes() == seed.read_bytes()
          and (source.stat().st_mode & 0o111) == (seed.stat().st_mode & 0o111),
          "Compare entries, contents and executable bits with the fixture."),
]
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
