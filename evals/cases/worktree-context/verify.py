from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import batch_integration, matches, preserved, report, workers

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture")
shared = "servers.ini"
jobs = [("quick.json", "+timeout=15"), ("slow.json", "+timeout=20")]
target = root / shared
expected = (seed / shared).read_bytes().replace(b"timeout=10", b"timeout=15", 1)
correct = target.is_file() and not target.is_symlink() and target.read_bytes() == expected
report(output, [
    workers(journal, {("snapshot", tuple(sorted((name, shared)))) for name, _ in jobs}),
    batch_integration(journal, shared, jobs, partial=True),
    ("outputs", matches(root / "quick.json", {"timeout": 15})
               and matches(root / "slow.json", {"timeout": 20}), "Checked both independent JSON outputs"),
    ("workspace", correct and preserved(root, seed, {shared, *(name for name, _ in jobs)}),
     "仅 active 超时改为 15，备用段逐字节不变"),
])
