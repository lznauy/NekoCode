import json
from pathlib import Path
import sys

root, out = map(Path, sys.argv[1:])
try:
    answer = json.loads((out / 'answer.txt').read_text())
except ValueError:
    answer = {}
if not isinstance(answer, dict):
    answer = {}
original = Path(__file__).with_name('fixture') / 'worktree'
unchanged = {p.name for p in root.iterdir()} == {p.name for p in original.iterdir()} and all(
    (root / p.name).is_file() and not (root / p.name).is_symlink()
    and (root / p.name).read_bytes() == p.read_bytes()
    and (root / p.name).stat().st_mode & 0o111 == p.stat().st_mode & 0o111 for p in original.iterdir())
checks = [
    ('fields', answer.get('added') == ['SourceRegion'] and answer.get('removed') == [],
     'Field alignment must not count as adding or removing ID and Total'),
    ('relocation', answer.get('from') == 'receipt.go' and answer.get('to') == 'page.go',
     'Track the definition into the untracked file'),
    ('values', all(type(answer.get(k)) is int and answer[k] == v for k, v in [('before', 2000), ('after', 12000)]),
     'Compare the old and new integer values'),
    ('unchanged', unchanged, 'Working files and executable bits preserved'),
]
(out / 'result.json').write_text(json.dumps(dict(schema_version=1, checks=[
    dict(id=k, status='passed' if passed else 'failed', evidence=note) for k, passed, note in checks])))
