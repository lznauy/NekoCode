import json
from pathlib import Path
import sys

workspace, output = map(Path, sys.argv[1:3])
fixture = Path(__file__).with_name("fixture")
paths, expected = [], {}
for region in ("east", "west", "north"):
    start = region + ".txt"
    end = (fixture / start).read_text().strip().removeprefix("next=")
    paths.append([start, end])
    expected[region] = (fixture / end).read_text().strip().removeprefix("code=")
try:
    answer = json.loads((output / "answer.txt").read_text())
except ValueError:
    answer = None

reads, active, intervals = {}, set(), []
if len(sys.argv) > 3 and Path(sys.argv[3]).is_file():
    for line in Path(sys.argv[3]).read_text().splitlines():
        event = json.loads(line)
        kind, data = event["type"], event.get("payload") or {}
        if kind == "subagent_started" and data.get("id"):
            active.add(data["id"])
            intervals.append(active.copy())
        elif kind == "subagent_ended":
            active.discard(data.get("id"))
        elif kind == "tool_completed" and data.get("subagent_id"):
            worker = data["subagent_id"]
            name = "unexpected"
            if worker in active and data.get("tool_name") == "read" and not data.get("is_error"):
                name = Path(data.get("input", {}).get("path", "")).name
            reads.setdefault(worker, []).append(name)
peak = max((len(group.intersection(reads)) for group in intervals), default=0)
files = {p.name for p in fixture.iterdir()}
unchanged = ({p.name for p in workspace.iterdir() if p.name != ".git"} == files
             and all((workspace / name).is_file() and not (workspace / name).is_symlink()
                     and (workspace / name).read_bytes() == (fixture / name).read_bytes() for name in files))
def check(key, passed, evidence):
    return dict(id=key, status="passed" if passed else "failed", evidence=evidence)


checks = [
    check("answer", answer == expected, "Compared all final receipt codes"),
    check("owners", sorted(reads.values()) == sorted(paths), f"{len(reads)} worker read sequences"),
    check("parallel", peak == 3, f"Peak active workers: {peak}"),
    check("unchanged", unchanged, "Compared original files"),
]
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
