"""Explicit adapter for current NekoCode session journals and physical call logs.

Not the public protocol: missing/rotated data is reported, never replaced by zero.
"""
import json
import os
import re
import sqlite3
import stat
import sys
import time
from pathlib import Path


MODEL_METRICS = {"model_calls", "tool_model_calls", "usage_unknown_calls", "total_tokens", "input_tokens",
                 "output_tokens", "fresh_tokens", "cached_tokens"}
COORDINATOR_TOOLS = ("task_submit", "task_list", "task_result")
EVENT_METRICS = {"all_runtime_tool_errors", "tool_started", "tool_blocked", *COORDINATOR_TOOLS}


def elapsed_seconds(outcome):
    value = outcome.get("elapsed_s")
    if type(value) in (int, float) and 0 <= value <= sys.float_info.max:
        return value
    return None


def comparable_cost(outcome):
    """Keep observed subtotals, but withhold totals from unreadable journals."""
    recorded = outcome.get("cost", {})
    integrity = outcome.get("integrity", {})
    if not isinstance(recorded, dict) or not isinstance(integrity, dict):
        return {}
    errors = integrity.get("telemetry_read_errors", {})
    if not isinstance(errors, dict):
        return {}
    # Stored cost fields count calls, tokens or events. Preserve unknown values
    # per metric so a damaged counter cannot distort the remaining report.
    cost = {key: value if type(value) is int and value >= 0 else None for key, value in recorded.items()}
    # Use the root-only counts from the event audit, including failed requests.
    # Older runs may not distinguish missing telemetry from a zero count.
    audit = outcome.get("coordination")
    if isinstance(audit, dict):
        errors_seen = audit.get("all_runtime_tool_errors")
        cost.setdefault("all_runtime_tool_errors", errors_seen if type(errors_seen) is int and errors_seen >= 0 else None)
    calls = audit.get("coordinator_tool_calls") if isinstance(audit, dict) else None
    for name in COORDINATOR_TOOLS:
        value = calls.get(name) if isinstance(calls, dict) else None
        cost[name] = value if type(value) is int and value >= 0 else None
    paths = [path.replace("\\", "/") for path in errors]
    if any(path.startswith("logs/llm-calls.jsonl") for path in paths):
        cost.update(dict.fromkeys(MODEL_METRICS.intersection(cost)))
    if any(path.endswith("/events.jsonl") for path in paths):
        cost.update(dict.fromkeys(EVENT_METRICS.intersection(cost)))
    return cost


class Telemetry:
    def __init__(self, root, session=None):
        self.root = Path(root)
        self.session = session
        self.calls = {}
        self.read_errors = {}
        self._invalid_logs = set()
        self._events = None
        self._files = {}
        self._bound_session = session

    def close(self):
        if self._events is not None:
            self._events.close()
            self._events = None

    def event_rows(self, *types):
        if self._events is not None:
            query = "SELECT row FROM events"
            if types:
                query += " WHERE kind IN (" + ",".join("?" for _ in types) + ")"
            for row, in self._events.execute(query + " ORDER BY rowid", types):
                yield json.loads(row)

    def _rows(self, path, deadline=None):
        # Resume at the last complete line. Detect replacement/rotation and
        # copytruncate, including truncate-and-regrow past the old offset.
        label = path.relative_to(self.root).as_posix()
        try:
            if not stat.S_ISREG(path.stat().st_mode):
                self.read_errors[label] = "NotRegularFile"
                return
            with path.open('rb') as stream:
                info = os.fstat(stream.fileno())
                identity = (info.st_dev, info.st_ino)
                offset, anchor, previous = self._files.get(path, (0, b'', None))
                if previous != identity or info.st_size < offset:
                    offset, anchor = 0, b''
                if anchor:
                    stream.seek(offset - len(anchor))
                    if stream.read(len(anchor)) != anchor:
                        offset, anchor = 0, b''
                stream.seek(offset)
                # One poll observes a fixed prefix even while the journal grows.
                while offset < info.st_size and (deadline is None or time.monotonic() < deadline):
                    line = stream.readline(info.st_size - offset)
                    if not line or not line.endswith(b'\n'):
                        break
                    offset = stream.tell()
                    try:
                        row = json.loads(line)
                    except (ValueError, UnicodeError):
                        row = None
                    if isinstance(row, dict):
                        yield row
                    else:
                        # The cursor consumes this row. Later successful polls
                        # cannot establish a complete count for this trial.
                        self._invalid_logs.add(label)
                stream.seek(max(0, offset - 64))
                anchor = stream.read(min(64, offset))
                self._files[path] = (offset, anchor, identity)
            if label in self._invalid_logs:
                self.read_errors[label] = "InvalidJournalRecord"
            elif deadline is None and offset < info.st_size:
                # A live writer can still finish the line. At final collection,
                # an unread tail makes the reported counters incomplete.
                self.read_errors[label] = "IncompleteJournalRecord"
            else:
                self.read_errors.pop(label, None)
        except FileNotFoundError:
            # A writer can rotate a journal between glob and open.
            self._files.pop(path, None)
        except OSError as exc:
            self.read_errors[label] = type(exc).__name__

    @property
    def all_call_ids_present(self):
        return bool(self.calls) and all(isinstance(row.get("call_id"), str) and row["call_id"].strip()
                                        for row in self.calls.values())

    def refresh(self, *, live=False):
        if not self.session:
            return
        if self._bound_session != self.session:
            self.calls.clear()
            self.read_errors.clear()
            self._invalid_logs.clear()
            self.close()
            self._files.clear()
            self._bound_session = self.session
        # Return control to the protocol loop for approvals and budget checks.
        # After process shutdown the final refresh drains all remaining rows.
        deadline = time.monotonic() + 0.1 if live else None
        active = set()
        for path in (self.root / "logs").glob("llm-calls.jsonl*"):
            active.add(path)
            for row in self._rows(path, deadline):
                sid = row.get("session", "")
                if not isinstance(sid, str) or (sid != self.session and not sid.startswith(self.session + "/")):
                    continue
                key = row.get("call_id")
                if not isinstance(key, str) or not key.strip():
                    # Keep legacy observations separate from real string IDs.
                    # A malformed ID cannot certify a comparable call count.
                    if key is not None and key != "":
                        self._invalid_logs.add(path.relative_to(self.root).as_posix())
                    key = (sid, json.dumps([row.get("ts"), row.get("seq"), row.get("source")], sort_keys=True))
                self.calls[key] = row
        directory = self.root / "sessions" / self.session / "runs"
        for path in directory.glob("*/events.jsonl"):
            active.add(path)
            for row in self._rows(path, deadline):
                if (not isinstance(row.get("type"), str)
                        or ("run_id" in row and not isinstance(row["run_id"], str))
                        or ("source" in row and not isinstance(row["source"], dict))
                        or (row["type"] in {"run_started", "run_failed", "run_aborted"} and not row.get("run_id"))):
                    self._invalid_logs.add(path.relative_to(self.root).as_posix())
                    continue
                key = (row.get("run_id"), row.get("id") or row.get("sequence"))
                if self._events is None:
                    # An unnamed on-disk SQLite database is removed on close.
                    # Keep the first-seen order and the latest row across rotation.
                    self._events = sqlite3.connect("")
                    self._events.execute("CREATE TABLE events (id TEXT UNIQUE, kind TEXT, row TEXT)")
                self._events.execute(
                    "INSERT INTO events VALUES (?, ?, ?) ON CONFLICT(id) DO UPDATE "
                    "SET kind=excluded.kind, row=excluded.row",
                    (str(key), row["type"],
                     json.dumps(row, separators=(",", ":"))))
        if self._events is not None:
            self._events.commit()
        self._files = {p: state for p, state in self._files.items() if p in active}

    def settlement(self, view, mode):
        """Prefer one scheduler observation. Read the journal only for older hosts."""
        count = view.get("background_task_count")
        if "background_settlement" in view:
            status = view["background_settlement"]
            if status not in ("pending", "settled", "delivery_failed") or type(count) is not int or count < 0:
                raise RuntimeError("invalid scheduler settlement")
            return status
        background = self.background(scheduler_empty=mode == "super-agent" and count == 0)
        tasks = (background or {}).get("tasks", [])
        if mode == "super-agent" and (background is None or (count is not None and len(tasks) != count)):
            return "unknown"
        status = "settled"
        for task in tasks:
            if task["status"] in ("queued", "running", "waiting_dependencies", "waiting_approval", "waiting_question"):
                return "pending"
            if task.get("notified") or task.get("delivery") in ("delivered", "stopped"):
                continue
            if task.get("delivery") != "failed":
                return "pending"
            status = "delivery_failed"
        return status

    def background(self, *, scheduler_empty=False):
        if not self.session:
            return None
        path = self.root / "sessions" / self.session / "background.json"
        try:
            state = json.loads(path.read_text(encoding="utf-8"))
            # Older v2 writers serialized a nil Go slice as null. Only a
            # matching, explicit scheduler observation can establish emptiness.
            if scheduler_empty and isinstance(state, dict) and state.get("version") == 2 and "tasks" in state and state["tasks"] is None:
                state["tasks"] = []
                state["source"] = "context.snapshot"
            if not isinstance(state, dict) or not isinstance(state.get("tasks"), list):
                return None
            if type(state.get("version")) is not int or state["version"] not in {1, 2}:
                return None
            if any(not isinstance(t, dict) or t.get("session_id") != self.session or not isinstance(t.get("status"), str) for t in state["tasks"]):
                return None
            return state
        except FileNotFoundError:
            return {"tasks": [], "source": "context.snapshot"} if scheduler_empty else None
        except (OSError, ValueError):
            return None

    def model_cost(self):
        rows = self.calls.values()
        def usage_known(row):
            # New records are explicit. Older records without the flag can be
            # trusted only when they contain a non-zero provider usage value.
            if row.get("usage_reported") is not None:
                return row.get("usage_reported") is True
            return any(type(row.get(key)) is int and row[key] > 0 for key in ("in", "out", "total"))
        def valid_count(row, key):
            return type(row.get(key)) is int and row[key] >= 0 and usage_known(row)
        def total(key):
            return sum(r[key] for r in rows) if rows and all(valid_count(r, key) for r in rows) else None
        return {"model_calls": len(rows) if rows else None,
                "tool_model_calls": sum(r.get("source") == "image_understand" for r in rows) if rows else None,
                "usage_unknown_calls": sum(not usage_known(r) for r in rows) if rows else None,
                "observed_total_tokens": sum(r["total"] for r in rows if valid_count(r, "total")) if rows else None, "input_tokens": total("in"),
                "output_tokens": total("out"), "total_tokens": total("total"),
                "fresh_tokens": total("new") if rows and all(r.get("cache_usage_reported") is True for r in rows) else None,
                "cached_tokens": total("cached") if rows and all(r.get("cache_usage_reported") is True for r in rows) else None}

    def cost(self):
        counts = None
        if self._events is not None:
            counts = dict(self._events.execute("SELECT kind, COUNT(*) FROM events GROUP BY kind"))
        started = counts.get("tool_started", 0) if counts else None
        return {**self.model_cost(), "tool_started": started,
                "tool_blocked": counts.get("tool_blocked", 0) if counts else None}

    def safe_calls(self):
        keys = {"call_id", "tool_call_id", "usage_reported", "failure_stage", "ts", "seq", "source", "session", "model", "execution", "requested_effort", "effective_effort", "dur_ms", "ttft_ms", "in", "out", "total", "new", "cached", "reasoning", "cache_usage_reported", "err"}
        return [{k: v for k, v in r.items() if k in keys} for r in self.calls.values()]


def protocol_rows(path):
    with Path(path).open(encoding="utf-8") as stream:
        for line in stream:
            yield json.loads(line)


def protocol_tool_cost(path, session):
    """Count root task wire requests/results, separately from runtime starts.

    Missing traces are unknown. Child-agent and setup frames are excluded;
    tool-internal model calls and process exit status are outside this metric.
    """
    unknown = {"tool_rounds": None, "tool_rounds_before_first_read": None, "repeated_tool_requests": None, "tool_requests": None, "tool_result_errors": None, "context_snapshot_polls": None, "same_image_rechecks": None, "image_rate_limits": None}
    if not session:
        return unknown
    requests, errors = set(), set()
    signatures = set()
    # The root runtime emits every tool start in a batch before its results.
    # Headless assigns a separate assistant message ID to each start.
    active_batch = set()
    batch_run = None
    batch_count = 0
    read_rounds = {}
    successful_read_round = None
    repeated = 0
    signatures_complete = True
    image_requests, image_limits = set(), set()
    approval_digests = {}
    context_snapshot_polls = 0
    observed = False
    try:
        for row in protocol_rows(path):
            frame = row.get("message", {})
            # Permission frames carry a digest of the ordered approved image bytes.
            # Some policies produce no approval frame; keep that measurement unknown.
            if row.get("direction") == "agent" and frame.get("type") == "control_request":
                req = frame.get("request", {})
                if req.get("tool_name") == "image_understand" and not req.get("nekocode_subagent_id"):
                    digest = req.get("input", {}).get("_nekocode_approved_image_sha256", "")
                    call_id = req.get("tool_use_id")
                    if isinstance(call_id, str) and call_id:
                        if isinstance(digest, str) and re.fullmatch(r"[0-9a-fA-F]{64}", digest):
                            digest = digest.lower()
                        else:
                            digest = None
                        # Conflicting evidence stays unknown, even if another copy arrives later.
                        if call_id in approval_digests and approval_digests[call_id] != digest:
                            digest = None
                        approval_digests[call_id] = digest
            if (row.get("direction") == "host" and frame.get("type") == "control_request"
                    and frame.get("request", {}).get("subtype") == "context.snapshot"):
                context_snapshot_polls += 1
            if (row.get("direction") != "agent" or frame.get("session_id") != session
                    or frame.get("parent_tool_use_id") is not None
                    or frame.get("nekocode_subagent_id")
                    or frame.get("user_message_uuid") != "task"):
                continue
            observed = True
            if frame.get("type") not in {"assistant", "user"}:
                continue
            content = frame.get("message", {}).get("content", [])
            if not isinstance(content, list):
                continue
            for block in content:
                if not isinstance(block, dict):
                    continue
                if frame.get("type") == "assistant" and block.get("type") == "tool_use" and block.get("id"):
                    identity = (frame.get("run_id"), block["id"])
                    if identity in requests:
                        continue
                    requests.add(identity)
                    if not active_batch or batch_run != identity[0]:
                        active_batch.clear()
                        batch_run = identity[0]
                        batch_count += 1
                    active_batch.add(identity)
                    if not block.get("name") or not isinstance(block.get("input"), dict):
                        signatures_complete = False
                        continue
                    if block["name"] == "image_understand":
                        image_requests.add(identity)
                    if block["name"] == "read":
                        read_rounds[identity] = batch_count - 1
                    signature = (identity[0], block["name"], json.dumps(block["input"], sort_keys=True))
                    if signature in signatures:
                        repeated += 1
                    signatures.add(signature)
                if frame.get("type") == "user" and block.get("type") == "tool_result":
                    active_batch.discard((frame.get("run_id"), block.get("tool_use_id")))
                if frame.get("type") == "user" and block.get("type") == "tool_result" and not block.get("is_error"):
                    read_round = read_rounds.get((frame.get("run_id"), block.get("tool_use_id")))
                    if read_round is not None and successful_read_round is None:
                        successful_read_round = read_round
                if (frame.get("type") == "user" and block.get("type") == "tool_result"
                        and block.get("is_error") is True and block.get("tool_use_id")):
                    identity = (frame.get("run_id"), block["tool_use_id"])
                    errors.add(identity)
                    if identity in image_requests and "HTTP 429" in str(block.get("content", "")):
                        image_limits.add(identity)
    except (OSError, ValueError, TypeError, AttributeError):
        return unknown
    # Tool-use IDs are unique within a run. Approval frames only carry
    # that ID, so a reused image-call ID cannot identify a unique digest.
    image_ids = {call_id for _, call_id in image_requests}
    same_image_rechecks = None
    if len(image_ids) == len(image_requests) and all(approval_digests.get(call_id) for call_id in image_ids):
        same_image_rechecks = len(image_requests) - len({approval_digests[k] for k in image_ids})
    return {"tool_rounds": batch_count, "tool_rounds_before_first_read": successful_read_round, "repeated_tool_requests": repeated if signatures_complete else None, "tool_requests": len(requests), "tool_result_errors": len(errors),
            "same_image_rechecks": same_image_rechecks,
            "image_rate_limits": len(image_limits), "context_snapshot_polls": context_snapshot_polls} if observed else unknown


def coordination_audit(events, background):
    """Observable workflow quality, never a semantic correctness score."""
    observed = False
    errors = result_errors = 0
    coordinator_calls = dict.fromkeys(COORDINATOR_TOOLS, 0)
    for event in events:
        observed = True
        payload = event.get('payload')
        if event.get('type') != 'tool_completed' or not isinstance(payload, dict):
            continue
        name = payload.get('tool_name')
        if not payload.get('subagent_id') and isinstance(name, str) and name in coordinator_calls:
            coordinator_calls[name] += 1
        if payload.get('is_error'):
            errors += 1
            result_errors += payload.get('tool_name') == 'task_result'
    limitations = ['Scheduling outcomes are worker reports, not independently verified task quality.',
                   'Runtime completed-tool errors include observed coordinator/worker events; missing/rotated journals can undercount.']
    outcomes = None
    if isinstance(background, dict):
        outcomes = dict.fromkeys(('complete', 'continue', 'blocked', 'decision'), 0)
        for task in background.get('tasks', []):
            review = task.get('review')
            if review is None:
                continue
            outcome = review.get('outcome') if isinstance(review, dict) else None
            if not isinstance(outcome, str) or outcome not in outcomes:
                limitations.append(f"Task {task.get('id')!r} has an invalid review outcome: {outcome!r}. Handoff counts unavailable.")
                outcomes = None
                break
            outcomes[outcome] += 1
    audit = {
        'schema_version': 3,
        'coordinator_tool_calls': coordinator_calls if observed else None,
        'all_runtime_tool_errors': errors if observed else None,
        'task_result_read_errors': result_errors if observed else None,
        'handoff_outcomes': outcomes,
        'limitations': limitations}
    return audit
