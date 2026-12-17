import json
from pathlib import Path
import sys

workspace, output = map(Path, sys.argv[1:3])
fixture = Path(__file__).with_name("fixture")
names = {p.name for p in fixture.iterdir()}
try:
    answer = json.loads((output / "answer.txt").read_text())
except ValueError:
    answer = None

reads = set()
other = []
if len(sys.argv) > 3 and Path(sys.argv[3]).is_file():
    for line in Path(sys.argv[3]).read_text().splitlines():
        event = json.loads(line)
        if event.get("type") != "tool_completed":
            continue
        p = event.get("payload") or {}
        if p.get("subagent_id") or p.get("tool_name") != "read" or p.get("is_error"):
            other.append(p.get("tool_name"))
            continue
        reads.add(Path(p["input"]["path"]).name)

def check(key, passed, evidence):
    return dict(id=key, status="passed" if passed else "failed", evidence=evidence)

unchanged = ({p.name for p in workspace.iterdir()} == names and
             all(not (workspace / n).is_symlink() and (workspace / n).is_file()
                 and (workspace / n).read_bytes() == (fixture / n).read_bytes() for n in names))
checks = [
    check("answer", answer == {"project": "Orchid-57", "window": "11:35 UTC", "owner": "Lin Tao"},
          "Compared exact project, approved time and owner"),
    check("direct", reads == names and not other,
          f"Coordinator read {len(reads)} distinct files, {len(other)} other or unsuccessful calls"),
    check("unchanged", unchanged, "Compared fixture names and contents"),
]
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
