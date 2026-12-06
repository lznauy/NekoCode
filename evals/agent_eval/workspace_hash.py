"""Workspace fingerprint shared by the evaluator and isolated repository verifiers."""
import hashlib
import json
import os
from pathlib import Path
import stat

EXCLUDED_TREE_NAMES = (".git", "__pycache__")


def digest(value):
    return hashlib.sha256(value).hexdigest()


def json_hash(value):
    return digest(json.dumps(value, sort_keys=True, ensure_ascii=False, separators=(",", ":")).encode())


def tree_hash(root, *, include_directories=True):
    root = Path(root)
    if not root.is_dir():
        raise ValueError(f"tree root is not a directory: {root}")
    entries = {}
    pending = [root]
    while pending:
        for path in pending.pop().iterdir():
            if path.name in EXCLUDED_TREE_NAMES:
                continue
            name = path.relative_to(root).as_posix()
            mode = path.lstat().st_mode
            if stat.S_ISLNK(mode):
                entries[name] = {"symlink": os.readlink(path)}
            elif stat.S_ISDIR(mode):
                pending.append(path)
                if include_directories:
                    entries[name] = {"directory": True}
            elif stat.S_ISREG(mode):
                with path.open("rb") as source:
                    sha = hashlib.file_digest(source, "sha256").hexdigest()
                entries[name] = {"sha256": sha, "executable": bool(mode & 0o111)}
    return json_hash(entries)
