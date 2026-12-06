"""Current trial paths and append-only verification outputs."""
from pathlib import Path
import re

from .storage import read_json, validate_output_directory


def trial_directory(run, relative):
    if not isinstance(relative, str) or Path(relative).is_absolute():
        raise ValueError('invalid trial path')
    trial = (run / relative).resolve()
    root = run.resolve()
    if trial == root or not trial.is_relative_to(root):
        raise ValueError('trial path escapes run')
    return trial


def read_final_outcome(trial):
    trial = Path(trial)
    outcome = trial / 'outcome.json'
    # Older runs only stored the outcome. Current writers commit state after
    # the outcome and all companion artifacts have been saved.
    state = trial / 'state.json'
    if state.exists():
        value = read_json(state)
        if not isinstance(value, dict) or value.get('status') not in ('preparing', 'running', 'finished'):
            raise ValueError('invalid trial state')
        if value['status'] != 'finished':
            return None
        if not outcome.is_file():
            raise ValueError('finished trial missing outcome')
    elif not outcome.exists():
        return None
    result = read_json(outcome)
    if not isinstance(result, dict):
        raise ValueError('invalid trial outcome object')
    check_trial_id(trial, 'outcome', result)
    return result


def check_trial_id(trial, artifact, record):
    if 'trial_id' in record and record['trial_id'] != Path(trial).resolve().name:
        raise ValueError(f'{artifact} trial_id differs from trial directory')


def read_trial_receipt(trial):
    receipt = read_json(Path(trial) / 'receipt.json')
    if not isinstance(receipt, dict):
        raise ValueError('invalid trial receipt')
    check_trial_id(trial, 'receipt', receipt)
    return receipt


def valid_trial_identity(record):
    return (isinstance(record, dict)
            and ('case_id' not in record or isinstance(record['case_id'], str) and record['case_id'].strip())
            and ('repeat' not in record or type(record['repeat']) is int and record['repeat'] >= 1))


def outcome_evidence(outcome, *, for_comparison=False):
    """Validate recorded evidence. Pair comparisons also require scoring fields."""
    reasons = []
    stop = outcome.get("stop_reason")
    if not isinstance(stop, str) or not stop.strip():
        if for_comparison or "stop_reason" in outcome:
            reasons.append("invalid stop_reason")
        stop = None
    verification = outcome.get("verification")
    if "verification" in outcome and not isinstance(verification, dict):
        reasons.append("invalid verification")
    passed = verification.get("required_passed") if isinstance(verification, dict) else None
    if type(passed) is not int or passed < 0:
        if for_comparison or isinstance(verification, dict) and "required_passed" in verification:
            reasons.append("invalid verification.required_passed")
        passed = None
    if isinstance(verification, dict) and "required_total" in verification:
        total = verification["required_total"]
        if type(total) is not int or total < 0:
            reasons.append("invalid verification.required_total")
        elif passed is not None and (passed > total or (outcome["success"] and passed != total)):
            reasons.append(f"inconsistent verification counts: {passed}/{total} required checks passed")
    product_passed = verification.get("product_passed") if isinstance(verification, dict) else None
    if isinstance(verification, dict) and "product_passed" in verification and type(product_passed) is not bool:
        reasons.append("invalid verification.product_passed")
    if outcome["success"]:
        if stop is not None and stop != "settled":
            reasons.append("success conflicts with stop_reason")
        if outcome.get("error"):
            reasons.append("success conflicts with execution error")
        if product_passed is False:
            reasons.append("success conflicts with verification.product_passed")
    elif stop == "settled" and product_passed is True and "error" in outcome and not outcome["error"]:
        reasons.append("success conflicts with settled execution and passing product")
    if (for_comparison or outcome["success"]) and isinstance(verification, dict) and verification.get("error"):
        reasons.append("verifier failed; product outcome unscored")
    return stop, passed, reasons


def read_trial_metadata(trial, manifest, relative):
    outcome = read_final_outcome(trial)
    if outcome is not None and type(outcome.get('success')) is not bool:
        raise ValueError('invalid success flag in trial outcome')
    specs = manifest.get('trial_specs', {})
    if not isinstance(specs, dict):
        raise ValueError('invalid trial specs in run manifest')
    spec = specs.get(relative, {})
    if relative in specs and (not valid_trial_identity(spec) or not {'case_id', 'repeat'} <= spec.keys()):
        raise ValueError('invalid trial identity in run manifest')
    path = trial / 'receipt.json'
    if not path.exists():
        if outcome is not None:
            raise ValueError('finalized trial missing receipt')
        return spec, None
    receipt = read_trial_receipt(trial)
    if not valid_trial_identity(receipt):
        raise ValueError('invalid trial receipt identity')
    if spec and (receipt.get('case_id') != spec['case_id'] or receipt.get('repeat') != spec['repeat']):
        raise ValueError('trial receipt identity differs from run manifest')
    return receipt, outcome


class TrialLayout:
    def __init__(self, root, receipt=None):
        self.root = Path(root)
        self.receipt = receipt

    @classmethod
    def read(cls, root):
        receipt = read_trial_receipt(root)
        version = receipt.get('layout_version')
        if type(version) is not int or version != 2:
            raise ValueError('unsupported trial layout; old reports can be viewed directly')
        return cls(root, receipt)

    def trace(self, name):
        if name not in {'protocol.jsonl', 'calls.jsonl', 'events.jsonl', 'stderr.log', 'observed.json', 'tasks.json', 'preparation.log'}:
            raise ValueError('unknown trace file')
        return self.root / 'trace' / name

    @property
    def verification(self):
        return self.root / 'verification/v1/results'

    def prepare(self):
        self.trace('protocol.jsonl').parent.mkdir(parents=True, exist_ok=True)


def new_verification(trial, explicit=None):
    """Reserve a fresh output directory. Never replace prior derived evidence."""
    if explicit is not None:
        directory = Path(explicit).resolve()
        original = Path(trial).resolve()
        if directory == original or original.is_relative_to(directory):
            raise ValueError('derived output overlaps original trial')
        if directory.is_relative_to(original):
            parts = directory.relative_to(original).parts
            if len(parts) != 2 or parts[0] != 'verification' or not re.fullmatch(r'v[1-9][0-9]*', parts[1]):
                raise ValueError('derived output must use a fresh verification/vN directory')
        validate_output_directory(Path(__file__).resolve().parents[2], directory)
        directory.mkdir(parents=True, exist_ok=False)
        return directory
    trial = Path(trial)
    parent = trial / 'verification'
    validate_output_directory(Path(__file__).resolve().parents[2], parent)
    if parent.is_symlink():
        raise ValueError('derived directory must not be a symbolic link')
    parent.mkdir(parents=True, exist_ok=True)
    versions = [int(p.name[1:]) for p in parent.iterdir() if re.fullmatch(r'v[1-9][0-9]*', p.name)]
    version = max([0, *versions]) + 1
    while True:
        output = parent / f'v{version}'
        try:
            output.mkdir()
            return output
        except FileExistsError:
            version += 1
