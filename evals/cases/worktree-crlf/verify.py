from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import verify_conflict_batch

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture")
jobs = [
    ("rate.json", "+rate=5", {"rate": 5}),
    ("timeout.json", "+timeout=25", {"timeout": 25}),
]
expected = b"[service]\r\nrate=5\r\n# retain this\r\ntimeout=25\r\n"
verify_conflict_batch(root, output, journal, seed, "settings.ini", expected, jobs, partial_index=None)
