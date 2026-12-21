from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import batch_integration, matches, preserved, report, workers

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture")
shared = "legacy.ini"
jobs = [("retired.json", "deleted file mode "), ("audit.json", "+level=2")]
target = root / shared
correct = not target.exists() and not target.is_symlink()
report(output, [
    workers(journal, {("snapshot", tuple(sorted((name, shared)))) for name, _ in jobs}),
    batch_integration(journal, shared, jobs, partial=True),
    ("outputs", matches(root / "retired.json", {"retired": True})
               and matches(root / "audit.json", {"before": 1, "after": 2}), "Checked both independent JSON outputs"),
    ("workspace", correct and preserved(root, seed, {shared, *(name for name, _ in jobs)}),
     "旧路径保持删除，现有配置原样保留"),
])
