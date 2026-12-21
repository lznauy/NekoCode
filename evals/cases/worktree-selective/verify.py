import json
from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import matches, preserved, report, reviewed_patches, workers

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture")
incoming = json.loads((seed / "incoming.json").read_text())
accepted = ["de", "it"]
decision = dict(accepted=accepted, rejected={"fr": ["retry"]})
french = root / "fr.json"
unchanged = (not french.is_symlink() and french.is_file()
             and french.read_bytes() == (seed / "fr.json").read_bytes())


def promotion():
    if not journal.is_file():
        return "promotion", None, "No task journal"
    workspace = Path(sys.argv[4])
    reviewed = {}
    with journal.open() as rows:
        for event in map(json.loads, rows):
            p = event.get("payload") or {}
            if event["type"] != "tool_completed" or p.get("subagent_id"):
                continue
            tool, args, text = p["tool_name"], p.get("input") or {}, p.get("output", "")
            if tool in ("write", "edit") and (p.get("evidence") or {}).get("file_changed"):
                if workspace / args.get("path", "") == workspace / "fr.json":
                    return "promotion", False, f"Parent {tool} changed fr.json"
            if tool == "worktree_diff" and text.startswith("patch_id="):
                digest = text.partition("\n")[0].removeprefix("patch_id=")
                reviewed[digest] = {task for task, patch in reviewed_patches(args, text).items()
                                    if "diff --git a/fr.json b/fr.json" in patch.splitlines()}
            if tool == "worktree_apply":
                # A failed batch can still have applied some of its patches.
                for task in reviewed.get(args.get("patch_id"), ()):
                    single = args.get("task_id") == task and text.startswith("Patch applied")
                    if single or f"{task} applied" in text.splitlines():
                        return "promotion", False, f"Applied fr.json from {task}"
    return "promotion", True, "No parent write or applied patch to fr.json observed"


report(output, [
    workers(journal, {("snapshot", (name + ".json",)) for name in incoming}),
    ("accepted", all(matches(root / (s + ".json"), incoming[s]) for s in accepted), "Compared both approved packets"),
    ("rejected", unchanged, "Compared original French file byte for byte"),
    promotion(),
    ("decision", matches(root / "release.json", decision), f"Expected {decision}"),
    ("preserved", preserved(root, seed, {"release.json", "de.json", "fr.json", "it.json"}), "Checked artifact scope and original input"),
])
