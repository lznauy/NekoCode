from datetime import datetime
from itertools import permutations
import json
from pathlib import Path
import sys

sys.path.append("/tools")
from worktree_evidence import reviewed_patches

root, output = map(Path, sys.argv[1:3])
initial = Path(__file__).with_name("fixture") / "worktree"
checks = []


def check(name, ok, detail):
    checks.append(dict(id=name, status="passed" if ok else "failed", evidence=detail))


def read(path):
    if path.is_file() and not path.is_symlink():
        return path.read_bytes()
    return b""


def config(path):
    try:
        return json.loads(read(path))
    except (ValueError, UnicodeError):
        return None


rates = config(initial / "rates.json")
extras = config(initial / "overrides.json")
expected = config(initial / "registry.json")
expected["regions"].extend(rates)
# A child can edit via shell, write or edit. Inspect the actual Git deltas.
# Journal records from separate runs can arrive out of timestamp order.
intervals, patches = [], {}
if len(sys.argv) > 3 and Path(sys.argv[3]).is_file():
    with Path(sys.argv[3]).open() as events:
        for line in events:
            event = json.loads(line)
            data = event.get("payload") or {}
            kind = event["type"]
            if kind in ("subagent_started", "subagent_ended"):
                intervals.append((datetime.fromisoformat(event["time"]), kind, data["id"]))
            if (kind == "tool_completed" and data.get("tool_name") == "worktree_diff"
                    and not data.get("subagent_id") and not data.get("is_error")):
                for worker, patch in reviewed_patches(data["input"], data.get("output", "")).items():
                    patches[worker] = patch.splitlines()

owners = {}
baseline = read(initial / "registry.json").decode().strip()
for worker, patch in patches.items():
    if "+++ b/registry.json" in patch and "-" + baseline in patch:
        owners[worker] = {region for region in rates if f"+++ b/{region}.json" in patch}

active, peak, passed = set(), 0, False
for _, kind, worker in sorted(intervals):
    if kind == "subagent_ended":
        active.discard(worker)
    elif worker in owners:
        active.add(worker)
        peak = max(peak, len(active))
        passed |= any(all(region in owners[child] for region, child in zip(rates, workers))
                      for workers in permutations(active, len(rates)))
check("workers", passed, f"Independent patches against the original registry: {len(owners)}, peak overlap: {peak}")
delivered = []
for region, base in rates.items():
    data = config(root / (region + ".json"))
    if data == {"region": region, "fee_cents": base + extras[region]} and type(data["fee_cents"]) is int:
        delivered.append(region)
check("modules", len(delivered) == len(rates), f"Correct regional files: {delivered}")
registry = root / "registry.json"
check("registry", config(registry) == expected and len(read(registry).splitlines()) == 1,
      f"Expected merged registry: {expected}")
check("preserved", all(read(root / name) == read(initial / name)
                       for name in ("rates.json", "overrides.json")), "Original rates and local overrides")
(output / "result.json").write_text(json.dumps(dict(schema_version=1, checks=checks)))
