from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import verify_conflict_batch

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture") / "worktree"
jobs = [
    ("cleanup.json", "deleted file mode ", {"requested": True}),
    ("tune.json", "+limit=7", {"limit": 7}),
]
expected = (seed / "draft.ini").read_bytes().replace(b"limit=4", b"limit=7")
verify_conflict_batch(root, output, journal, seed, "draft.ini", expected, jobs, partial_index=0)
