import json
from pathlib import Path
import sys

workspace, output = map(Path, sys.argv[1:3])
fixture = Path(__file__).with_name("fixture")
paths, codes = [], []
name = "start.txt"
while name != "END":
    paths.append(name)
    row = dict(field.split("=") for field in (fixture / name).read_text().split())
    codes.append(row["code"])
    name = row["next"]
try:
    answer = json.loads((output / "answer.txt").read_text())
except ValueError:
    answer = None

reads, workers = [], set()
if len(sys.argv) > 3 and Path(sys.argv[3]).is_file():
    with Path(sys.argv[3]).open() as events:
        for line in events:
            event = json.loads(line)
            p = event.get("payload") or {}
            if event.get("type") != "tool_completed" or not p.get("subagent_id"):
                continue
            workers.add(p["subagent_id"])
            if p.get("tool_name") == "read" and not p.get("is_error"):
                reads.append(Path(p["input"]["path"]).name)
            else:
                reads.append("unexpected tool")

def check(key, passed, evidence):
    return dict(id=key, status="passed" if passed else "failed", evidence=evidence)

unchanged = ({p.name for p in workspace.iterdir() if p.name != ".git"} == set(paths)
             and all(not (workspace / p).is_symlink() and (workspace / p).is_file()
                     and (workspace / p).read_bytes() == (fixture / p).read_bytes() for p in paths))
checks = [
    check("answer", answer == {"codes": codes, "owner": row["owner"]}, "Compared exact ordered codes and final owner"),
    check("continuity", reads == paths and len(workers) == 1, f"{len(workers)} workers, {len(reads)} operations"),
    check("unchanged", unchanged, "Compared all fixture files"),
]
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
