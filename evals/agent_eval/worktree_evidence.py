"""Read-only helpers shared by the isolated worktree case verifiers."""
from collections import defaultdict
from datetime import datetime
import json
from pathlib import Path
import re


def reviewed_patches(args, text):
    """Keep batch evidence scoped to the task that produced each patch."""
    if text.startswith("next_cursor="):
        return {}
    if args.get("task_id"):
        return {args["task_id"]: text}
    if not text.startswith("patch_id=") or not args.get("task_ids"):
        return {}
    body = text.partition("\n")[2].encode()
    patches = {}
    offset = 0
    for task in args["task_ids"]:
        header = body[offset:body.find(b"\n", offset)]
        prefix = f"task_id={task} bytes=".encode()
        if not header.startswith(prefix) or not header[len(prefix):].isdigit():
            return {}
        start = offset + len(header) + 1
        offset = start + int(header[len(prefix):])
        patches[task] = body[start:offset].decode(errors="replace")
    return patches if offset == len(body) else {}


def patch_has_change(patch, path, marker):
    block = patch.partition(f"diff --git a/{path} b/{path}\n")[2].split("\ndiff --git ", 1)[0]
    lines = block.splitlines()
    return marker in lines if marker.startswith("+") else any(line.startswith(marker) for line in lines)


def batch_integration(journal, shared, jobs, *, partial, partial_index=1):
    """Require one ordered batch with exactly the expected per-task results."""
    if not journal.is_file():
        return "integration", None, "No task journal"
    reviews = set()
    applied = False
    with journal.open() as rows:
        for event in map(json.loads, rows):
            data = event.get("payload") or {}
            if event["type"] != "tool_completed" or data.get("subagent_id"):
                continue
            tool, args = data.get("tool_name"), data.get("input") or {}
            text, evidence = data.get("output", ""), data.get("evidence") or {}
            if tool in ("edit", "write") and evidence.get("file_changed"):
                return "integration", False, f"Parent rewrote {args.get('path')}"
            ids = args.get("task_ids")
            writing = tool == "worktree_apply" and evidence.get("file_changed")
            if (not isinstance(ids, list) or len(ids) != len(jobs)
                    or not all(isinstance(i, str) and i for i in ids) or len(set(ids)) != len(ids)):
                if writing:
                    return "integration", False, "Applied files outside the requested batch"
                continue
            if tool == "worktree_diff" and not data.get("is_error") and text.startswith("patch_id="):
                patches = reviewed_patches(args, text)
                for task, (name, marker) in zip(ids, jobs):
                    patch = patches.get(task, "")
                    required = {shared: marker} if isinstance(marker, str) else marker
                    if f"+++ b/{name}" not in patch.splitlines() or not all(
                            patch_has_change(patch, path, value) for path, value in required.items()):
                        break
                else:
                    reviews.add((tuple(ids), text.splitlines()[0].removeprefix("patch_id=")))
            if writing:
                digest = args.get("patch_id")
                if applied or not isinstance(digest, str) or not digest or (tuple(ids), digest) not in reviews:
                    return "integration", False, "Extra or unreviewed application"
                lines = text.splitlines()
                if len(lines) < len(ids) or (not partial and data.get("is_error")):
                    return "integration", False, "Incomplete application"
                for index, task in enumerate(ids):
                    line = lines[index]
                    if partial and index == partial_index:
                        ok = line.startswith(f"{task} partially applied:") and line.endswith(f'["{shared}"]')
                    else:
                        ok = line == f"{task} applied"
                    if not ok:
                        return "integration", False, f"Unexpected application result for {task}"
                applied = True
    expected = partial_index if partial else None
    return "integration", applied, f"Matching batch reviews: {len(reviews)}, partial task index: {expected}"


def verify_conflict_batch(root, output, journal, seed, shared, expected, jobs, *, partial_index=1, extra=None):
    """Check shared files, all independent outputs and untouched inputs."""
    changes = [(name, change) for name, change, _ in jobs]
    targets = {shared: expected, **(extra or {})}
    correct = all(exact_file(root / name, value) for name, value in targets.items())
    report(output, [
        workers(journal, {("snapshot", tuple(sorted((name, *targets)))) for name, _ in changes}),
        batch_integration(journal, shared, changes, partial=partial_index is not None, partial_index=partial_index),
        ("outputs", all(matches(root / name, value) for name, _, value in jobs),
         f"Checked {len(jobs)} independent JSON outputs"),
        ("workspace", correct and preserved(root, seed, {*targets, *(name for name, _ in changes)}),
         f"Checked {sorted(targets)} and all other workspace paths"),
    ])


def workers(journal, expected):
    """Match distinct tasks by isolation and changed paths, allowing queued batches."""
    if not journal.is_file():
        return "workers", None, "No task journal"
    modes, patches, writes = {}, {}, defaultdict(set)
    intervals = []
    with journal.open() as rows:
        for event in map(json.loads, rows):
            p = event.get("payload") or {}
            kind = event["type"]
            if kind in ("subagent_started", "subagent_ended"):
                intervals.append((datetime.fromisoformat(event["time"]), kind, p["id"]))
            if kind != "tool_completed" or p.get("is_error"):
                continue
            tool, child = p.get("tool_name"), p.get("subagent_id")
            args, text = p.get("input") or {}, p.get("output", "")
            if child:
                if tool in ("write", "edit") and args.get("path"):
                    path = Path(args["path"])
                    if path.is_absolute() and path.parts[-3:-1] == (child, "tree"):
                        path = Path(path.name)
                    if len(path.parts) == 1:
                        writes[child].add(path.name)
            elif tool == "task_submit" and args.get("isolation"):
                match = re.search(r"\[Subagent ID: ([^\]]+)\]", text)
                if match:
                    modes[match[1]] = args["isolation"]
            elif tool == "worktree_diff":
                # These cases use short ASCII paths. Include both sides of a rename.
                for task, patch in reviewed_patches(args, text).items():
                    pairs = re.findall(r"^diff --git a/(\S+) b/(\S+)$", patch, re.M)
                    patches[task] = {name for pair in pairs for name in pair}

    owners = {k: (mode, tuple(sorted(patches.get(k, writes[k])))) for k, mode in modes.items()}
    active, finished, peak = set(), set(), 0
    for _, kind, task in sorted(intervals):
        if owners.get(task) not in expected:
            continue
        if kind == "subagent_started":
            active.add(task)
            peak = max(peak, len({owners[t] for t in active}))
        elif task in active:
            active.remove(task)
            finished.add(owners[task])
    missing = expected - finished
    return "workers", not missing and peak >= 2, f"Distinct assignments: {len(finished)}, peak: {peak}, missing: {sorted(missing)}"


def matches(path, expected):
    def unique(pairs):
        if len(dict(pairs)) != len(pairs):
            raise ValueError("duplicate JSON key")
        return dict(pairs)

    if path.is_symlink() or not path.is_file():
        return False
    try:
        actual = json.loads(path.read_bytes(), object_pairs_hook=unique)
    except ValueError:
        return False
    # Preserve exact JSON types, including integer versus boolean.
    return json.dumps(actual, sort_keys=True) == json.dumps(expected, sort_keys=True)


def exact_file(path, expected):
    return not path.is_symlink() and path.is_file() and path.read_bytes() == expected


def preserved(root, seed, outputs):
    inputs = {p.name for p in seed.iterdir()} - outputs
    return ({p.name for p in root.iterdir()} - outputs == inputs
            and all(exact_file(root / name, (seed / name).read_bytes()) for name in inputs))


def report(output, checks):
    rows = [dict(id=key, status="not_run" if ok is None else "passed" if ok else "failed", evidence=detail)
            for key, ok, detail in checks]
    (output / "result.json").write_text(json.dumps(dict(schema_version=1, checks=rows)))
