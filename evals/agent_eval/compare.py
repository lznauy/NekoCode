import collections
from pathlib import Path
import statistics

from .storage import EVALUATION_CONTRACT_VERSION, read_json, write_json, write_text_atomic
from .catalog import valid_budgets
from .layout import outcome_evidence, read_trial_metadata, trial_directory
from .telemetry import COORDINATOR_TOOLS, MODEL_METRICS, comparable_cost, elapsed_seconds


def trials(run):
    run = Path(run)
    manifest = read_json(run / "run.json")
    if not isinstance(manifest, dict) or not isinstance(manifest.get("trials"), list):
        raise ValueError("invalid trials list")
    result = {}
    for relative in manifest["trials"]:
        directory = trial_directory(run, relative)
        receipt, outcome = read_trial_metadata(directory, manifest, relative)
        if "case_id" not in receipt or "repeat" not in receipt:
            raise ValueError("incomplete trial without identity in run manifest")
        key = (receipt["case_id"], receipt["repeat"])
        if key in result:
            raise ValueError(f"duplicate trial for case {key[0]} repeat {key[1]} in {run.name}")
        result[key] = (receipt, outcome)
    return manifest, result


# These metrics appear in both per-trial deltas and the aggregate report.
PAIRED_COST_METRICS = (
    "model_calls", "total_tokens", "input_tokens", "output_tokens", "fresh_tokens", "cached_tokens",
    "tool_requests", "repeated_tool_requests", "tool_rounds", "tool_rounds_before_first_read",
    "tool_started", "tool_blocked", "tool_result_errors", "all_runtime_tool_errors", "context_snapshot_polls", "same_image_rechecks",
    "image_rate_limits", *COORDINATOR_TOOLS,
)


def has_complete_calls(outcome):
    integrity = outcome.get("integrity")
    return (isinstance(integrity, dict) and integrity.get("calls_observed") is True
            and integrity.get("all_call_ids_present") is True)


def median_delta(values):
    if not values:
        return None
    values.sort()
    mid = len(values) // 2
    if len(values) % 2:
        return values[mid]
    # mean accumulates exactly, including when the middle values sum to infinity in float arithmetic.
    return statistics.mean(values[mid - 1:mid + 1])


def delivery_cost(outcomes):
    """Amortize all comparable attempts, including failures, over accepted deliveries."""
    successes = sum(o["success"] for o in outcomes)
    result = {"attempts": len(outcomes), "deliveries": successes}
    complete = all(has_complete_calls(o) for o in outcomes)
    costs = [comparable_cost(o) for o in outcomes]
    for metric in ("model_calls", "total_tokens", "task_submit"):
        values = [cost.get(metric) for cost in costs]
        known = (complete or metric not in MODEL_METRICS) and all(v is not None for v in values)
        result[metric + "_per_delivery"] = sum(values) / successes if successes and known else None
    return result


def valid_auxiliary_models(models):
    if not isinstance(models, dict):
        return False
    for identities in models.values():
        if not isinstance(identities, list) or not identities:
            return False
        for identity in identities:
            if not (isinstance(identity, list) and len(identity) == 3
                    and all(isinstance(field, str) for field in identity) and identity[0].strip()):
                return False
    return True


def outcome_summary(outcome, reasons, side):
    stop, passed, issues = outcome_evidence(outcome, for_comparison=True)
    reasons.extend(f"{side} {issue}" for issue in issues)
    return {"success": outcome["success"], "stop": stop, "required_passed": passed, "cost": comparable_cost(outcome)}


def compare(baseline, candidate, output):
    output = Path(output)
    base_run, base = trials(baseline)
    cand_run, cand = trials(candidate)
    rows = []
    comparable = collections.defaultdict(lambda: {"baseline": [], "candidate": []})
    for key in sorted(base.keys() | cand.keys()):
        row = {"case_id": key[0], "repeat": key[1], "classification": "unmatched", "reasons": [], "cost_delta": None}
        if key not in base or key not in cand:
            row["reasons"] = ["case/repeat exists in only one run"]
            rows.append(row)
            continue
        br, bo = base[key]
        cr, co = cand[key]
        if bo is None or co is None:
            row["classification"] = "incomparable"
            row["reasons"] = ["trial was interrupted before its outcome was finalized"]
            rows.append(row)
            continue
        for field in ["case_fingerprint", "model_requested", "mode", "interaction_policy", "external_config_fingerprint", "environment", "telemetry_adapter", "observed_model_fingerprint"]:
            left, right = br.get(field), cr.get(field)
            if any(value is None or (isinstance(value, str) and not value.strip()) for value in (left, right)):
                row["reasons"].append(f"{field} missing")
            elif field == "environment" and not all(
                isinstance(env, dict) and all(v is None or isinstance(v, str) for v in env.values())
                for env in (left, right)
            ):
                row["reasons"].append("invalid environment")
            elif field != "environment" and not all(isinstance(v, str) for v in (left, right)):
                row["reasons"].append(f"invalid {field}")
            elif left != right:
                row["reasons"].append(f"{field} differs")
        budgets = [receipt.get("budgets") for receipt in (br, cr)]
        if not all(valid_budgets(value, allow_unlimited=True) for value in budgets):
            row["reasons"].append("invalid budgets")
        elif budgets[0] != budgets[1]:
            row["reasons"].append("budgets differs")
        if br.get("harness") != cr.get("harness"):
            row["reasons"].append("session harness differs")
        sharing = [receipt.get("parallel_step_sharing", False) for receipt in (br, cr)]
        if not all(isinstance(value, bool) for value in sharing):
            row["reasons"].append("invalid parallel_step_sharing")
        elif sharing[0] != sharing[1]:
            row["reasons"].append("parallel_step_sharing differs")
        base_models, cand_models = (receipt.get("auxiliary_models", {}) for receipt in (br, cr))
        if not (valid_auxiliary_models(base_models) and valid_auxiliary_models(cand_models)):
            row["reasons"].append("invalid auxiliary_models")
        else:
            for role in sorted(base_models.keys() & cand_models.keys()):
                if base_models[role] != cand_models[role]:
                    row["reasons"].append(f"auxiliary model/effort differs: {role}")
        version = br.get('evaluation_contract_version')
        other_version = cr.get('evaluation_contract_version')
        if any(type(v) is not int or v != EVALUATION_CONTRACT_VERSION for v in (version, other_version)):
            row['reasons'].append('unsupported evaluation_contract_version')
        row["baseline"] = outcome_summary(bo, row["reasons"], "baseline")
        row["candidate"] = outcome_summary(co, row["reasons"], "candidate")
        if row["reasons"]:
            row["classification"] = "incomparable"
        else:
            comparable[key[0]]["baseline"].append(bo)
            comparable[key[0]]["candidate"].append(co)
            bs, cs = bo["success"], co["success"]
            row["classification"] = {(False, True): "new_success", (True, False): "regression", (True, True): "both_success", (False, False): "both_failure"}[(bs, cs)]
            if bs and cs:
                base_seconds, candidate_seconds = elapsed_seconds(bo), elapsed_seconds(co)
                elapsed = candidate_seconds - base_seconds if None not in (base_seconds, candidate_seconds) else None
                row["cost_delta"] = {"elapsed_s": elapsed}
                calls_complete = all(has_complete_calls(o) for o in (bo, co))
                for metric in PAIRED_COST_METRICS:
                    bv, cv = row["baseline"]["cost"].get(metric), row["candidate"]["cost"].get(metric)
                    known = bv is not None and cv is not None and (metric not in MODEL_METRICS or calls_complete)
                    row["cost_delta"][metric] = cv - bv if known else None
        rows.append(row)
    deltas = [r["cost_delta"] for r in rows if r["cost_delta"] is not None]
    # Every aggregate carries its own denominator: missing metrics are not zeros.
    aggregate = {}
    for metric in (*PAIRED_COST_METRICS, "elapsed_s"):
        values = [d[metric] for d in deltas if d.get(metric) is not None]
        aggregate[metric] = {"paired_success_samples": len(values), "median_candidate_minus_baseline": median_delta(values)}
    result = {"schema_version": 1, "baseline_run": base_run["run_id"], "candidate_run": cand_run["run_id"],
              "counts": dict(collections.Counter(r["classification"] for r in rows)), "pairs": rows,
              "successful_pair_cost": aggregate,
              "cost_per_delivery": {case: {side: delivery_cost(outcomes) for side, outcomes in group.items()}
                                    for case, group in comparable.items()},
              "limitations": ["A small number of repeats does not establish statistical significance.",
                              "External config fingerprints are operator assertions; requested model names do not pin provider deployments.",
                              "Coordinator counts include resumed tasks, failed calls and intentional checks.",
                              "Only successful matched trials contribute cost deltas; timeouts remain delivery failures.",
                              "Metrics from unreadable logs are excluded. Missing or rotated logs can still undercount."]}
    lines = ["# Harness comparison", "", f"Baseline: {base_run['run_id']}; candidate: {cand_run['run_id']}", "", "| Case | Repeat | Outcome | Reasons |", "|---|---:|---|---|"]
    lines += [f"| {r['case_id']} | {r['repeat']} | {r['classification']} | {'; '.join(r['reasons'])} |" for r in rows]
    lines += ["", "## Cost on matched successful trials", "", "| Metric | Samples | Median delta (candidate − baseline) |", "|---|---:|---:|"]
    lines += [f"| {k} | {v['paired_success_samples']} | {v['median_candidate_minus_baseline']} |" for k, v in aggregate.items()]
    lines += ["", "## Cost per accepted delivery, including failed attempts", "",
              "| Case | Version | Delivered / attempts | Model calls / delivery | Tokens / delivery | Submissions / delivery |",
              "|---|---|---:|---:|---:|---:|"]
    for case, versions in result["cost_per_delivery"].items():
        for side, value in versions.items():
            calls = value["model_calls_per_delivery"]
            tokens = value["total_tokens_per_delivery"]
            submissions = value["task_submit_per_delivery"]
            costs = [format(calls, ".2f") if calls is not None else "—",
                     format(tokens, ",.1f") if tokens is not None else "—",
                     format(submissions, ".2f") if submissions is not None else "—"]
            lines.append(f"| {case} | {side} | {value['deliveries']} / {value['attempts']} | " + " | ".join(costs) + " |")
    lines += ["", *["- " + note for note in result["limitations"]]]
    report = "\n".join(lines) + "\n"
    output.mkdir(parents=True, exist_ok=False)
    try:
        write_json(output / "comparison.json", result)
        write_text_atomic(output / "report.md", report)
    except BaseException:
        (output / "comparison.json").unlink(missing_ok=True)
        (output / "report.md").unlink(missing_ok=True)
        output.rmdir()
        raise
    return result
