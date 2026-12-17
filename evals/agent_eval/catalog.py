from pathlib import Path
import re

from .repository import validate_repository
from .storage import read_json, tree_hash, digest, json_hash

ROOT = Path(__file__).resolve().parents[1]


def inside(root, relative):
    if not isinstance(relative, str) or not relative.strip():
        raise ValueError("case input path must be a nonempty string")
    path = (root / relative).resolve()
    if not path.is_relative_to(root.resolve()):
        raise ValueError(f"path escapes case: {relative}")
    return path


EXECUTION_LIMITS = ("wall_seconds", "model_calls", "total_tokens")


def valid_budgets(budgets, *, allow_unlimited=False):
    if not isinstance(budgets, dict) or set(budgets) != {*EXECUTION_LIMITS, "verifier_seconds"}:
        return False
    if type(budgets["verifier_seconds"]) is not int or budgets["verifier_seconds"] < 1:
        return False
    limits = [budgets[name] for name in EXECUTION_LIMITS]
    return (all(type(limit) is int and limit > 0 for limit in limits)
            or (allow_unlimited and all(limit is None for limit in limits)))


def load_case(name, root=ROOT, case_dir=None, *, include_directories=True):
    if not isinstance(name, str) or not re.fullmatch(r"[a-z0-9][a-z0-9-]*", name):
        raise ValueError("invalid case ID")
    directory = Path(case_dir) if case_dir else Path(root) / "cases" / name
    data = read_json(directory / "case.json")
    allowed = {"schema_version", "id", "version", "title", "tags", "prompt", "fixture", "verifier", "requirements", "budgets", "source", "kind"}
    if (not isinstance(data, dict) or set(data) - {'repository', 'git_layers'} != allowed
            or type(data["schema_version"]) is not int or data["schema_version"] != 1 or data["id"] != name):
        raise ValueError(f"invalid case manifest: {name}")
    if type(data["version"]) is not int or data["version"] < 1:
        raise ValueError("case version must be a positive integer")
    for key in ["title", "kind", "source"]:
        if not isinstance(data[key], str) or not data[key].strip():
            raise ValueError(f"invalid {key}")
    if data["kind"] not in ["product", "review"]:
        raise ValueError("invalid case kind")
    if not isinstance(data["tags"], list) or not data["tags"] or not all(isinstance(t, str) for t in data["tags"]):
        raise ValueError("tags required")
    requirements = data["requirements"]
    if not isinstance(requirements, list) or not requirements:
        raise ValueError("requirements required")
    if any(not isinstance(r, dict) or set(r) != {"id", "description", "required"} or not isinstance(r["required"], bool) or not isinstance(r.get("description"), str) or not r["description"].strip() for r in requirements):
        raise ValueError("invalid requirement")
    ids = [r["id"] for r in requirements]
    if any(not isinstance(i, str) or not i for i in ids) or len(set(ids)) != len(ids):
        raise ValueError("requirement IDs must be unique")
    budgets = data["budgets"]
    if not valid_budgets(budgets):
        raise ValueError("budgets must be positive integers")
    paths = {key: inside(directory, data[key]) for key in ['prompt', 'verifier']}
    repository = data.get('repository')
    if 'git_layers' in data and (data['git_layers'] is not True or repository is not None):
        raise ValueError('git_layers requires a local fixture and true')
    if repository is not None:
        validate_repository(repository)
        if data['fixture'] is not None or data['kind'] != 'review':
            raise ValueError('repository cases must be reviews with fixture=null')
        paths['fixture'] = None
    else:
        if not isinstance(data['fixture'], str):
            raise ValueError('fixture must name a local directory')
        paths['fixture'] = inside(directory, data['fixture'])
        if not paths['fixture'].is_dir():
            raise ValueError('case input missing')
        if data.get('git_layers') and not all((paths['fixture'] / name).is_dir() for name in ('head', 'index', 'worktree')):
            raise ValueError('git_layers requires head, index and worktree directories')
        for p in paths['fixture'].rglob('*'):
            if p.is_symlink():
                raise ValueError('seed fixtures cannot contain symlinks')
    if not all(paths[k].is_file() for k in ['prompt', 'verifier']):
        raise ValueError('case input missing')
    receipt = {'manifest': json_hash(data), 'prompt': digest(paths['prompt'].read_bytes()),
               'fixture': tree_hash(paths['fixture'], include_directories=include_directories) if paths['fixture'] is not None else None,
               'verifier': digest(paths['verifier'].read_bytes()),
               'all_case_resources': tree_hash(directory, include_directories=include_directories)}
    return {"manifest": data, "paths": paths, "directory": directory, "receipt": receipt,
            "fingerprint": json_hash(receipt)}


def load_suite(name, root=ROOT):
    if not re.fullmatch(r"[a-z0-9][a-z0-9-]*", name):
        raise ValueError("invalid suite ID")
    data = read_json(Path(root) / "suites" / (name + ".json"))
    if (not isinstance(data, dict) or set(data) != {"schema_version", "id", "version", "cases"}
            or type(data["schema_version"]) is not int or data["schema_version"] != 1 or data["id"] != name):
        raise ValueError("invalid suite")
    if type(data["version"]) is not int or data["version"] < 1:
        raise ValueError("invalid suite version")
    cases = data["cases"]
    if not isinstance(cases, list) or not all(isinstance(case, str) for case in cases):
        raise ValueError("suite cases must be an array of case IDs")
    if not cases or len(set(cases)) != len(cases):
        raise ValueError("suite cases must be nonempty and unique")
    return data, [load_case(case, root) for case in cases]
