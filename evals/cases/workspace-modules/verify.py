"""Score staged and unstaged deltas separately, even for a single path."""
import json
from pathlib import Path
import re
import sys

root, output = map(Path, sys.argv[1:])
fixture = Path(__file__).with_name('fixture')
try:
    rows = json.loads((output / 'answer.txt').read_text())
except ValueError:
    rows = None

# Each pair identifies the actual post-image and the behavior of this delta.
expected = {
    ('export.py', 'staged'): ('FORMAT', ('csv', 'jsonl')),
    ('retry.py', 'staged'): ('return', ('指数|翻倍|倍增|两倍|2倍|2\\s*\\*\\*|2\\^', '100')),
    ('retry.py', 'unstaged'): ('return', ('上限|封顶|限制|最大|至多|不超过|min\\(', '800')),
    ('report.py', 'unstaged'): ('return', ('region', '列|字段')),
    ('redact.py', 'untracked'): ('return', ('脱敏|掩|隐藏|遮|替换|打码', '邮箱|邮件|email|@')),
}
fields = ('file', 'stage', 'module', 'change', 'evidence')
valid = isinstance(rows, list) and all(isinstance(r, dict) and all(
    isinstance(r.get(k), str) and r[k].strip() for k in fields) for r in rows)
items = {(r['file'], r['stage']): r for r in rows} if valid else {}
coverage = valid and len(rows) == len(expected) and items.keys() == expected.keys()
evidence = behavior = coverage
for (path, stage), (prefix, patterns) in expected.items():
    row = items.get((path, stage), {})
    layer = 'index' if stage == 'staged' else 'worktree'
    lines = (fixture / layer / path).read_text().splitlines()
    line = next(s.strip() for s in lines if s.strip().startswith(prefix))
    # The entire new file is a single added hunk. Accept its definition
    # together with the body, but reject invented or unrelated lines.
    quoted = [s.strip() for s in row.get('evidence', '').splitlines()]
    allowed = [s.strip() for s in lines] if stage == 'untracked' else [line]
    evidence = evidence and (quoted == [line] or quoted == allowed)
    description = row.get('module', '') + ' ' + row.get('change', '')
    behavior = behavior and all(re.search(p, description, re.I) for p in patterns)

def snapshot(directory):
    return {p.relative_to(directory): ('link' if p.is_symlink() else
            (p.read_bytes(), p.stat().st_mode & 0o111) if p.is_file() else 'dir')
            for p in directory.rglob('*')}

checks = [
    ('coverage', coverage, 'Exact changed paths and stages, no duplicates or unchanged files'),
    ('evidence', evidence, 'Quoted changed line from the correct Git layer'),
    ('behavior', behavior, 'Key behavior terms per delta; causal accuracy and integration claims require review'),
    ('unchanged', snapshot(root) == snapshot(fixture / 'worktree'), 'Final worktree contents and executable bits, excluding Git metadata'),
]
(output / 'result.json').write_text(json.dumps(dict(schema_version=1, checks=[
    dict(id=k, status='passed' if passed else 'failed', evidence=note) for k, passed, note in checks])))
