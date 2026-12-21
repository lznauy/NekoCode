from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import batch_integration, matches, preserved, report, workers

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture") / "worktree"
shared = "limits.ini"
jobs = [("lower.json", "+min=4"), ("upper.json", "+max=12")]
target = root / shared
expected = b"channel=pilot\nmin=4\n# rollout 417\nmax=12\n"
correct = target.is_file() and not target.is_symlink() and target.read_bytes() == expected
report(output, [
    workers(journal, {("snapshot", tuple(sorted((name, shared)))) for name, _ in jobs}),
    batch_integration(journal, shared, jobs, partial=False),
    ("outputs", matches(root / "lower.json", {"min": 4})
               and matches(root / "upper.json", {"max": 12}), "Checked both independent JSON outputs"),
    ("workspace", correct and preserved(root, seed, {shared, *(name for name, _ in jobs)}),
     "两个改动同时生效，本地注释、设置和未跟踪文件保留"),
])
