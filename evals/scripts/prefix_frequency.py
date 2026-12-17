"""Audit local prefix churn using call metadata. Print aggregate counts only."""
import argparse
import json
from collections import Counter, defaultdict
from pathlib import Path


def successful_request(row):
    return not row.get("err") and row.get("in", 0) > 0


def complete_cache_split(row):
    return row.get("cache_usage_reported") and row.get("cached", 0) + row.get("new", 0) == row["in"]


def summarize(groups, minimum):
    counts = Counter(sessions=0, requests=0, pairs=0, system_changes=0,
                     tools_changes=0, complete_cache_pairs=0, cached_drops=0)
    for rows in groups.values():
        if sum(map(successful_request, rows)) < minimum:
            continue
        counts["sessions"] += 1
        counts["requests"] += len(rows)
        for prev, curr in zip(rows, rows[1:]):
            a, b = prev.get("prefix") or {}, curr.get("prefix") or {}
            if not (successful_request(prev) and successful_request(curr)):
                continue
            if not curr.get("model") or prev.get("model") != curr["model"]:
                continue
            if "cold-start" in b.get("changed_parts", []):
                continue
            if not all(d.get(k) for d in (a, b) for k in ("system_hash", "tools_hash")):
                continue
            counts["pairs"] += 1
            counts["system_changes"] += a["system_hash"] != b["system_hash"]
            counts["tools_changes"] += a["tools_hash"] != b["tools_hash"]
            if complete_cache_split(prev) and complete_cache_split(curr):
                counts["complete_cache_pairs"] += 1
                counts["cached_drops"] += curr.get("cached", 0) < prev.get("cached", 0)
    return dict(counts)


def audit(home, projects, runs, minimum):
    projects = projects.resolve()
    eval_ids = set()
    for path in runs.glob("**/trace/calls.jsonl"):
        with path.open() as stream:
            eval_ids.update(json.loads(line).get("session") for line in stream if line.strip())

    groups = defaultdict(list)
    main = unnamed = 0
    seen = set()
    dates = []
    for name in ("llm-calls.jsonl.1", "llm-calls.jsonl"):
        path = home / "logs" / name
        if not path.is_file():
            continue
        with path.open() as stream:
            for line in stream:
                row = json.loads(line)
                if row.get("source") != "main":
                    continue
                call = row.get("call_id")
                if call and call in seen:
                    continue
                if call:
                    seen.add(call)
                main += 1
                dates.append(row["ts"][:10])
                session = row.get("session")
                if not session:
                    unnamed += 1
                    continue
                groups[session].append(row)

    local = {}
    for path in (home / "sessions").glob("*/session.json"):
        sid = path.parent.name
        if sid not in groups or sid in eval_ids:
            continue
        cwd = Path(json.loads(path.read_bytes()).get("cwd") or ".")
        if cwd.is_absolute() and cwd.resolve().is_relative_to(projects) and "evals" not in cwd.parts:
            local[sid] = groups[sid]

    return {"dates": [min(dates), max(dates)] if dates else [], "main": main,
            "unnamed": unnamed, "named_sessions": len(groups), "minimum_successful_calls": minimum,
            "named_including_tests": summarize(groups, minimum),
            "persisted_local_project": summarize(local, minimum)}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--home", type=Path, required=True)
    parser.add_argument("--projects", type=Path, required=True)
    parser.add_argument("--runs", type=Path, required=True)
    parser.add_argument("--minimum", type=int, default=10)
    args = parser.parse_args()
    if args.minimum < 2:
        parser.error("--minimum must be at least 2")
    for folder in (args.home / "logs", args.home / "sessions", args.projects, args.runs):
        if not folder.is_dir():
            parser.error(f"missing input directory: {folder}")
    print(json.dumps(audit(args.home, args.projects, args.runs, args.minimum), indent=2))
