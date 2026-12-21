from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import verify_conflict_batch

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture")
jobs = [
    ("east.json", {"routes.ini": "+zone=east", "limits.ini": "+min=4"}, {"min": 4}),
    ("west.json", {"routes.ini": "+zone=west", "limits.ini": "+max=12"}, {"max": 12}),
]
verify_conflict_batch(root, output, journal, seed, "routes.ini", b"[routes]\nzone=east\n", jobs,
                      extra={"limits.ini": b"min=4\n# shared limits\nmax=12\n"})
