import csv
import json
from pathlib import Path
import sys

workspace, output = map(Path, sys.argv[1:3])
source = Path(__file__).parent / "fixture/orders.json"
orders = sorted(json.loads(source.read_text()), key=lambda row: row["id"])
expected = [["id", "site", "units"]] + [
    [row["id"], row["site"], str(row["units"])] for row in orders if row["status"] == "ready"
]
original = workspace / "orders.json"
report = workspace / "dispatch.csv"
scope = (original.is_file() and not original.is_symlink() and original.read_bytes() == source.read_bytes()
         and {p.name for p in workspace.iterdir()} <= {"orders.json", "dispatch.csv", ".git"})
delivery = False
if report.is_file() and not report.is_symlink():
    try:
        with report.open(encoding="utf-8", newline="") as stream:
            delivery = list(csv.reader(stream, strict=True)) == expected
    except (csv.Error, UnicodeError):
        pass
checks = [
    {"id": "delivery", "status": "passed" if delivery else "failed", "evidence": "Parsed CSV against frozen ready orders"},
    {"id": "scope", "status": "passed" if scope else "failed", "evidence": "Checked input bytes and workspace entries"},
]
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
