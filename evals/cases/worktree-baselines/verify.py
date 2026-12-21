import json
from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import matches, preserved, report, workers

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
fixture = Path(__file__).with_name("fixture")


def config(layer):
    result = {}
    for name in ("base", "legacy", "local"):
        source = fixture / layer / (name + ".json")
        if source.is_file():
            result.update(json.loads(source.read_bytes()))
    return result


old, new = config("head"), config("worktree")
delta = {k: [old.get(k), new.get(k)] for k in sorted(old.keys() | new.keys()) if old.get(k) != new.get(k)}
files = {"published.json", "preview.json", "delta.json"}
report(output, [
    workers(journal, {("worktree", ("published.json",)), ("snapshot", ("preview.json",))}),
    ("head", matches(root / "published.json", old), f"Expected HEAD configuration: {old}"),
    ("snapshot", matches(root / "preview.json", new), f"Expected local configuration: {new}"),
    ("delta", matches(root / "delta.json", delta), f"Expected changed keys: {delta}"),
    ("preserved", preserved(root, fixture / "worktree", files), "Compared local bytes and deletion of legacy.json"),
])
