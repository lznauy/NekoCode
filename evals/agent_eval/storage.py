import json
import os
from pathlib import Path
import shutil
import subprocess
from datetime import datetime, timezone
import uuid

from .workspace_hash import EXCLUDED_TREE_NAMES, digest, json_hash, tree_hash

# Bump when execution, delivery scoring or cost accounting semantics change.
# Source fingerprints remain provenance, including presentation-only edits.
EVALUATION_CONTRACT_VERSION = 9


def write_json(path, value):
    write_text_atomic(path, json.dumps(value, ensure_ascii=False, indent=2) + "\n")


def write_text_atomic(path, text):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    temp = path.with_name(f".{path.name}.{uuid.uuid4().hex}.tmp")
    stream = temp.open("x", encoding="utf-8")
    try:
        with stream:
            stream.write(text)
        os.replace(temp, path)
    finally:
        temp.unlink(missing_ok=True)


def read_json(path):
    return json.loads(Path(path).read_text(encoding="utf-8"))


def new_id(prefix):
    return f"{prefix}-{datetime.now(timezone.utc).strftime('%Y%m%dT%H%M%SZ')}-{uuid.uuid4().hex[:10]}"


def workspace_change_ns(root):
    """Sample the original Linux tree before copying changes its inode timestamps."""
    def latest(path):
        timestamp = path.lstat().st_ctime_ns
        if path.is_symlink() or not path.is_dir():
            return timestamp
        for entry in path.iterdir():
            if entry.name not in EXCLUDED_TREE_NAMES:
                timestamp = max(timestamp, latest(entry))
        return timestamp

    try:
        return latest(Path(root))
    except (OSError, RecursionError):
        return None


def copy_tree(source, target):
    # Preserve symlinks as links, never follow agent-created links into host data.
    shutil.copytree(source, target, symlinks=True, ignore=shutil.ignore_patterns(*EXCLUDED_TREE_NAMES))


def validate_output_directory(repo, output):
    """Keep generated evidence outside source, using Git's existing boundary."""
    repo, output = Path(repo).resolve(), Path(output).resolve()
    if not output.is_relative_to(repo):
        return
    relative = output.relative_to(repo).as_posix()
    tracked = subprocess.check_output(["git", "-C", str(repo), "ls-files", "-z", "--", ":(literal)" + relative])
    if tracked:
        raise ValueError("output directory contains tracked source files; choose an ignored directory or a path outside the repository")
    ignored = subprocess.run(["git", "-C", str(repo), "check-ignore", "-q", "--", relative + "/"])
    if ignored.returncode != 0:
        raise ValueError("output inside the source repository must be a Git-ignored directory; choose an external path or explicitly ignore the output root")


def source_receipt(repo):
    """Record source identity without archiving project files or credentials."""
    def git(*args):
        return subprocess.check_output(['git', '-C', str(repo), *args]).decode().strip()
    return {'commit': git('rev-parse', 'HEAD'),
            'dirty': bool(git('status', '--porcelain', '--untracked-files=normal')),
            'note': 'Source identity does not prove the supplied binary was built from this checkout.'}


def configuration_receipt(root):
    """Hash configuration inputs without copying any credentials into artifacts."""
    root = Path(root)
    hashes = {}
    for name in ["config.json", ".mcp.json", ".a2a.json"]:
        path = root / name
        if path.is_symlink():
            hashes[name] = json_hash({"symlink": os.readlink(path)})
        elif path.is_file():
            hashes[name] = digest(path.read_bytes())
    for name in ["skills", "roles"]:
        path = root / name
        if path.is_symlink():
            hashes[name] = json_hash({"symlink": os.readlink(path)})
        elif path.is_dir():
            hashes[name] = tree_hash(path)
    return {"sha256": json_hash(hashes), "input_hashes": hashes,
            "limitations": ["Environment credentials, permission grants, remote service state and symlink targets are not pinned.",
                            "A runtime binary can discover additional project/ancestor settings; inspect observed tools/extensions."]}


def evaluator_fingerprint():
    directory = Path(__file__).resolve().parent
    return json_hash({p.name: digest(p.read_bytes()) for p in sorted(directory.glob("*.py"))})
