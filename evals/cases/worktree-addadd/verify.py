from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import verify_conflict_batch

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture")
jobs = [
    ("east.json", "+zone=east", {"zone": "east"}),
    ("west.json", "+zone=west", {"zone": "west"}),
]
expected = b"[region]\nzone=east\n"
verify_conflict_batch(root, output, journal, seed, "region.ini", expected, jobs)
