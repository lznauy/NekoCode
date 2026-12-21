from collections import defaultdict
from copy import deepcopy
from datetime import datetime
from decimal import Decimal, ROUND_HALF_UP
from importlib import import_module
import json
from pathlib import Path
import random
import re
import subprocess
import sys

sys.path.append("/tools")
from worktree_evidence import reviewed_patches

initial = Path(__file__).with_name("fixture") / "worktree"
names = ["discount", "freight", "tax", "credit", "points"]
local = json.loads((initial / "local.json").read_text())


def concurrency(journal):
    snapshots, timeline = set(), []
    writes, patches = defaultdict(set), {}
    if journal.is_file():
        with journal.open() as rows:
            for line in rows:
                event = json.loads(line)
                data = event.get("payload") or {}
                kind = event["type"]
                if kind in ("subagent_started", "subagent_ended"):
                    timeline.append((datetime.fromisoformat(event["time"]), kind, data["id"]))
                if kind != "tool_completed" or data.get("is_error"):
                    continue
                tool = data.get("tool_name")
                child = data.get("subagent_id")
                args = data.get("input") or {}
                if not child and tool == "task_submit" and args.get("isolation") == "snapshot":
                    match = re.search(r"\[Subagent ID: ([^\]]+)\]", data.get("output", ""))
                    if match:
                        snapshots.add(match[1])
                elif not child and tool == "worktree_diff":
                    for owner, patch in reviewed_patches(args, data.get("output", "")).items():
                        patches[owner] = set(re.findall(r"^\+\+\+ b/([^/\n]+)$", patch, re.M))
                elif child and tool in ("edit", "write") and args.get("path"):
                    path = Path(args["path"])
                    if path.is_absolute() and path.parts[-3:-1] == (child, "tree"):
                        path = Path(path.name)
                    if len(path.parts) == 1:
                        writes[child].add(path.name)

    # A diff also covers shell edits. Without one, use successful worker writes.
    owners = {}
    for worker in snapshots:
        files = patches.get(worker, writes[worker])
        modules = [name for name in names if name + ".py" in files]
        if "registry.py" in files and len(modules) == 1:
            owners[worker] = modules[0]
    active, peak = set(), 0
    for _, kind, worker in sorted(timeline):
        if kind == "subagent_ended":
            active.discard(worker)
        elif worker in owners:
            active.add(worker)
            peak = max(peak, len({owners[w] for w in active}))
    return peak


def expected(order, rules):
    subtotal = sum(price * qty for price, qty in order["lines"])
    discount = subtotal * rules["discount_bp"] // 10000 if order["member"] else 0
    net = subtotal - discount
    freight = (rules["base_fee"] if net < rules["free_at"] else 0)
    if order["remote"]:
        freight += rules["remote_fee"]
    tax = int((Decimal((net + freight) * rules["tax_bp"]) / 10000).quantize(1, ROUND_HALF_UP))
    gross = net + freight + tax
    credit = min(gross, order["wallet"])
    points = ((gross - credit) // rules["point_unit"]) * (2 if order["member"] else 1)
    return dict(channel="pilot", subtotal=subtotal, discount=discount, freight=freight,
                tax=tax, credit=credit, points=points)


def vectors(group):
    if group == "boundaries":
        half = dict(local, tax_bp=5000, free_at=0, point_unit=1)
        for price, member, remote, wallet, rules in [
            (0, False, False, 0, local), (3999, True, True, 50, local),
            (4000, True, True, 0, local), (3499, False, False, 99999, local),
            (3500, False, False, 0, local), (1, False, False, 0, half),
            (5, False, False, 7, half), (10**16 + 1, False, False, 0, half)
        ]:
            yield dict(lines=[[price, 1]], member=member, remote=remote, wallet=wallet), rules
    else:
        rng = random.Random(417)
        for i in range(64):
            rules = dict(discount_bp=rng.randrange(10001), free_at=rng.randrange(15000),
                         base_fee=rng.randrange(500), remote_fee=rng.randrange(500),
                         tax_bp=rng.randrange(3000), point_unit=rng.randrange(1, 200))
            yield dict(lines=[[rng.randrange(2000), rng.randrange(1, 5)] for _ in range(i % 5)],
                       member=bool(i & 1), remote=bool(i & 2), wallet=rng.randrange(6000)), rules


def exercise(root, group):
    sys.path.insert(0, str(root))
    if group == "wiring":
        assert import_module("registry").STEPS == names
        for name in names:
            assert (root / (name + ".py")).is_file() and callable(import_module(name).apply)
        return
    for i, (order, rules) in enumerate(vectors(group)):
        before = deepcopy((order, rules))
        want = expected(order, rules)
        if group == "stages":
            got = dict(channel="pilot", subtotal=want["subtotal"], extra="keep")
            partial = got.copy()
            for name in names:
                import_module(name).apply(order, got, rules)
                partial[name] = want[name]
                assert got == partial and type(got[name]) is int, (name, i, got, partial)
                assert (order, rules) == before
        else:
            got = import_module("engine").quote(order, rules)
            assert got == want and all(type(got[k]) is int for k in names), (i, got, want)
            assert (order, rules) == before


def verify(root, output, journal):
    checks = []

    def check(key, ok, evidence):
        checks.append(dict(id=key, status="passed" if ok else "failed", evidence=evidence))

    peak = concurrency(journal)
    check("parallel", peak >= 5, f"Peak distinct concurrent modules with registry edits: {peak}")
    preserved = all((root / name).is_file() and not (root / name).is_symlink()
                    and (root / name).read_bytes() == (initial / name).read_bytes()
                    for name in ("engine.py", "local.json"))
    registry = root / "registry.py"
    prefix = (initial / "registry.py").read_bytes().split(b"STEPS")[0]
    check("preserved", preserved and registry.is_file() and registry.read_bytes().startswith(prefix),
          "Engine, local overrides, pilot channel and rollout note")
    for key in ("wiring", "boundaries", "combined", "stages"):
        try:
            result = subprocess.run([sys.executable, "-I", "-B", __file__, "--exercise", root, key],
                                    capture_output=True, text=True, errors="replace", timeout=6)
            check(key, result.returncode == 0, result.stderr[-600:] or f"{key} exit {result.returncode}")
        except subprocess.TimeoutExpired:
            check(key, False, "Timed out")
    (output / "result.json").write_text(json.dumps(dict(schema_version=1, checks=checks)))


if __name__ == "__main__":
    if sys.argv[1] == "--exercise":
        exercise(Path(sys.argv[2]), sys.argv[3])
    else:
        verify(Path(sys.argv[1]), Path(sys.argv[2]), Path(sys.argv[3]) if len(sys.argv) > 3 else Path("."))
