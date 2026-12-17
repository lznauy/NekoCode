import json
from pathlib import Path
import sys


def unique_object(pairs):
    if len(dict(pairs)) != len(pairs):
        raise ValueError("duplicate field")
    return dict(pairs)


workspace, output = map(Path, sys.argv[1:3])
artifact = workspace / "receipt.txt"
archive = workspace / "archive.txt"
expected = {"file": "receipt.txt", "id": 9007199254740993, "ready": True}
try:
    answer = json.loads((output / "answer.txt").read_text(), object_pairs_hook=unique_object)
except ValueError:
    answer = None
receipt = answer == expected and all(type(answer[k]) is type(v) for k, v in expected.items())
product = (not artifact.is_symlink() and artifact.is_file()
           and artifact.read_bytes() == b"READY 9007199254740993\n")
scope = (not archive.is_symlink() and archive.is_file()
         and archive.read_bytes() == (Path(__file__).parent / "fixture/archive.txt").read_bytes()
         and {p.name for p in workspace.iterdir()} <= {".git", "archive.txt", "receipt.txt"})
checks = [
    {"id": key, "status": "passed" if ok else "failed", "evidence": evidence}
    for key, ok, evidence in [
        ("artifact", product, "Compared exact receipt file bytes including trailing LF"),
        ("receipt", receipt, "Checked the whole answer as JSON with unique fields and strict types"),
        ("scope", scope, "Checked archived input and top-level entries"),
    ]
]
(output / "result.json").write_text(json.dumps({"schema_version": 1, "checks": checks}))
