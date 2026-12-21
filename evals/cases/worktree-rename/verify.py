from pathlib import Path
import subprocess
import sys

sys.path.append("/tools")
from worktree_evidence import report, workers

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture")
files = {"duration.py", "screen.py", "NOTES.txt"}
clean = ({p.name for p in root.iterdir()} == files
         and all((root / f).is_file() and not (root / f).is_symlink() for f in files)
         and (root / "NOTES.txt").read_bytes() == (seed / "NOTES.txt").read_bytes())

# Run each entry point in a fresh interpreter, outside the grading process.
exercise = """
import importlib, sys
sys.path.insert(0, sys.argv[1])
module, function, prefix = sys.argv[2:]
render = getattr(importlib.import_module(module), function)
for n in (0, 1, -1, 59, 60, -61, 3599, 3600, 86399, 86400, -360001, 2**60 + 17):
    h, m, s = abs(n) // 3600, abs(n) // 60 % 60, abs(n) % 60
    want = prefix + ('-' if n < 0 else '') + f'{h:02d}:{m:02d}:{s:02d}'
    got = render(n)
    assert got == want, (n, got, want)
"""

checks = [
    workers(journal, {("snapshot", ("duration.py", "screen.py", "timer.py")), ("snapshot", ("timer.py",))}),
    ("migration", clean, "Checked paths, removal of timer.py and original notes"),
]
for key, module, function, prefix in (("format", "duration", "format_elapsed", ""), ("entry", "screen", "line", "Elapsed · ")):
    try:
        result = subprocess.run([sys.executable, "-I", "-B", "-c", exercise, root, module, function, prefix],
                                capture_output=True, text=True, errors="replace", timeout=6)
        checks.append((key, result.returncode == 0, result.stderr[-500:] or f"{module}.{function} exit {result.returncode}"))
    except subprocess.TimeoutExpired:
        checks.append((key, False, "Timed out"))
report(output, checks)
