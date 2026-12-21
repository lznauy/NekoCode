from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import verify_conflict_batch

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture")
jobs = [
    ("primary.json", "+limit=8", {"limit": 8}),
    ("backup.json", "+limit=9", {"limit": 9}),
    ("retry.json", "+retries=3", {"retries": 3}),
]
expected = b"[service]\nlimit=8\n# keep this comment\nretries=3\n"
verify_conflict_batch(root, output, journal, seed, "service.ini", expected, jobs)
