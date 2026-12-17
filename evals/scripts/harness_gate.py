"""Check every requested repetition of the current harness suite without a model call."""
import argparse
from pathlib import Path
import sys
import tempfile

from agent_eval.catalog import load_suite
from agent_eval.compare import trials
from agent_eval.layout import outcome_evidence, trial_directory
from agent_eval.verification import verify
from agent_eval.workspace_hash import tree_hash


def check_issues(case, verification):
    """Check identities as well as counts so duplicates cannot replace a failed check."""
    requirements = case["manifest"]["requirements"]
    expected = {r["id"] for r in requirements}
    required = {r["id"] for r in requirements if r["required"]}
    if not isinstance(verification, dict):
        return ["missing verification"]
    checks = verification.get("checks")
    if not isinstance(checks, list) or not all(
        isinstance(c, dict) and isinstance(c.get("id"), str)
        and c.get("status") in ("passed", "failed", "not_run")
        and isinstance(c.get("evidence"), str) and c["evidence"].strip()
        for c in checks
    ):
        return ["missing or invalid check evidence"]
    statuses = {c["id"]: c["status"] for c in checks}
    if len(statuses) != len(checks) or statuses.keys() != expected:
        return ["duplicate, missing or unexpected check ID"]
    issues = [f"{name}={statuses[name]}" for name in sorted(required) if statuses[name] != "passed"]
    if (verification.get("required_total") != len(required)
            or verification.get("required_passed") != len(required) - len(issues)):
        issues.append("verification counts disagree with checks")
    if verification.get("error") or verification.get("product_passed") is not True:
        issues.append(verification.get("error") or "product did not pass")
    return issues


def replay(case, directory, receipt, outcome):
    """Use the current matching verifier, never code from the supplied run."""
    directory = directory.resolve()
    product = directory / "product"
    answer = directory / "answer.txt"
    events = directory / "trace" / "events.jsonl"
    if any(path.resolve() != path for path in (product, answer, events)):
        return ["unexpected link in trial inputs"]
    if not product.is_dir() or tree_hash(product) != outcome.get("product_sha256"):
        return ["missing or modified product"]
    if not answer.is_file():
        return ["missing final answer"]
    if not events.is_file():
        return ["missing event trace"]
    with tempfile.TemporaryDirectory() as temp:
        verification = verify(case, product, Path(temp) / "results", answer.read_text(encoding="utf-8"),
                              events_path=events, original_workspace=receipt.get("workspace"),
                              workspace_change_ns=receipt.get("workspace_change_ns"))
    return check_issues(case, verification)


def failures(run, records, repeat, recheck=None, suite_name="harness"):
    suite, cases = load_suite(suite_name)
    if run.get("status") != "finished" or run.get("suite") != suite:
        yield "unfinished or mismatched harness suite"
    expected = {(case["manifest"]["id"], n): case for case in cases for n in range(1, repeat + 1)}
    for key in sorted(expected.keys() ^ records.keys()):
        yield f"{key}: missing or unexpected trial"
    for key in sorted(expected.keys() & records.keys()):
        case = expected[key]
        receipt, result = records[key]
        if suite_name == "super-agent-mixed" and receipt.get("mode") != "super-agent":
            yield f"{key}: expected super-agent mode"
        if receipt.get("case_fingerprint") != case["fingerprint"]:
            yield f"{key}: case changed"
            continue
        if result is None:
            yield f"{key}: missing outcome"
            continue
        stop, passed, issues = outcome_evidence(result, for_comparison=True)
        issues.extend(check_issues(case, result.get("verification")))
        if issues or not result["success"] or stop != "settled":
            yield f"{key}: {passed} passed, stop={stop}, issues={issues}"
        if recheck is not None:
            directory = recheck.get(key)
            if directory is None:
                yield f"{key}: missing trial directory"
            else:
                for issue in replay(case, directory, receipt, result):
                    yield f"{key}: replay: {issue}"


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("run", type=Path)
    parser.add_argument("--suite", choices=("harness", "harness-extended", "delivery", "super-agent-mixed"), default="harness")
    parser.add_argument("--repeat", type=int, choices=range(1, 6), default=1)
    parser.add_argument("--recheck", action="store_true", help="Reverify saved products in Bubblewrap")
    args = parser.parse_args()
    run, records = trials(args.run)
    directories = None
    if args.recheck:
        paths = [trial_directory(args.run, relative) for relative in run["trials"]]
        by_id = {path.name: path for path in paths}
        if len(by_id) != len(paths):
            parser.error("duplicate trial directory name")
        directories = {key: by_id.get(receipt.get("trial_id")) for key, (receipt, _) in records.items()}
    errors = list(failures(run, records, args.repeat, directories, args.suite))
    for error in errors:
        print(error, file=sys.stderr)
    if not errors:
        print("All harness cases passed.")
    sys.exit(bool(errors))
