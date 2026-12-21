import json
from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import matches, preserved, report, workers

root, output = map(Path, sys.argv[1:3])
journal = Path(sys.argv[3]) if len(sys.argv) > 3 else Path()
seed = Path(__file__).with_name("fixture")
bins = json.loads((seed / "bins.json").read_text())
stock = {site: max(0, b["on_hand"] - b["reserved"] - b["damaged"]) for site, b in bins.items()}
files = {site + ".json" for site in stock}
wrong = [s for s, n in stock.items() if not matches(root / (s + ".json"), dict(site=s, available=n))]
summary = dict(total=sum(stock.values()), empty=sorted(s for s in stock if stock[s] == 0))
report(output, [
    workers(journal, {("snapshot", (name,)) for name in files}),
    ("warehouses", not wrong, f"Missing or incorrect sites: {wrong}"),
    ("summary", matches(root / "summary.json", summary), f"Expected {summary}"),
    ("preserved", preserved(root, seed, files | {"summary.json"}), "Compared source inventory and output scope"),
])
