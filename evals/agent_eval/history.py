"""Metadata-only history navigation. Never reads agent traces or credentials."""
import json
import os
from pathlib import Path
import shutil
import tempfile
from urllib.parse import quote

from .storage import read_json
from .layout import outcome_evidence, read_trial_metadata, trial_directory
from .telemetry import comparable_cost, elapsed_seconds


def trial_record(run, manifest, relative, trial):
    receipt, outcome = read_trial_metadata(trial, manifest, relative)
    if outcome is not None:
        if not isinstance(outcome.get('cost', {}), dict):
            raise ValueError('invalid cost object')
        _, _, issues = outcome_evidence(outcome)
        if issues:
            raise ValueError('; '.join(issues))
    return {'run_id': run.name, 'trial_id': Path(relative).name,
            'label': manifest.get('label'), 'case_id': receipt.get('case_id'),
            'repeat': receipt.get('repeat'), 'model': receipt.get('model_requested'),
            'binary_sha256': receipt.get('binary_sha256'),
            'layout_version': receipt.get('layout_version', 1),
            'run_status': manifest.get('status', 'unknown'),
            'success': outcome.get('success') if outcome else None,
            'stop': outcome.get('stop_reason') if outcome else 'unfinished',
            'elapsed_s': elapsed_seconds(outcome) if outcome else None,
            'cost': comparable_cost(outcome) if outcome else {},
            'trial_path': (Path(run.name)/relative).as_posix(),
            'report': (Path(run.name)/relative/'report.md').as_posix() if (trial/'report.md').is_file() else None,
            'product': (Path(run.name)/relative/'product').as_posix()
            if (trial/'product').is_dir() and (outcome is None or outcome.get('product_retained') is not False) else None}


def collect(root):
    root = Path(root)
    records, errors = [], []
    for path in sorted(root.glob('*/run.json'), reverse=True):
        run = path.parent
        try:
            if run.is_symlink():
                raise ValueError('symlink run directory unsupported')
            manifest = read_json(path)
            if not isinstance(manifest.get('trials'), list):
                raise ValueError('invalid trials list')
        except (OSError, ValueError, KeyError, TypeError, AttributeError) as exc:
            errors.append({'run_id': run.name, 'error': str(exc)})
            continue
        seen = set()
        for relative in manifest['trials']:
            try:
                trial = trial_directory(run, relative)
                if trial in seen:
                    raise ValueError('duplicate trial directory')
                records.append(trial_record(run, manifest, relative, trial))
                seen.add(trial)
            except (OSError, ValueError, KeyError, TypeError, AttributeError, RuntimeError) as exc:
                errors.append({'run_id': run.name, 'error': f'{relative}: {exc}'})
    return {'schema_version': 1, 'records': records, 'errors': errors}


def markdown(data):
    def cell(v):
        return str(v if v is not None else 'unknown').replace('\n', ' ').replace('\r', ' ').replace('|', '\\|')
    lines = ['# Evaluation history', '', 'Generated navigation only. Original runs are unchanged.', '',
             '| Run / label | Case | Model / binary | Delivery / stop | Seconds | Model calls | Tokens / known subtotal | Files |',
             '|---|---|---|---|---:|---:|---|---|']
    for r in data['records']:
        cost = r['cost']
        tokens = cost.get('total_tokens')
        if tokens is None and cost.get('observed_total_tokens') is not None:
            tokens = f"unknown / ≥{cost['observed_total_tokens']}"
        links = [f"[{kind}]({quote(r[kind], safe='/')})" for kind in ('report', 'product') if r[kind]]
        files = ' · '.join(links) or '—'
        lines.append(f"| {cell(r['run_id'])} / {cell(r['label'])} | {cell(r['case_id'])} | {cell(r['model'])} / {cell(str(r['binary_sha256'])[:12] if r['binary_sha256'] else None)} | {cell(r['success'])} / {cell(r['stop'])} | {cell(r['elapsed_s'])} | {cell(cost.get('model_calls'))} | {cell(tokens)} | {files} |")
    if data['errors']:
        lines += ['', '## Unreadable records', '']
        lines += [f"- {cell(e['run_id'])}: {cell(e['error'])}" for e in data['errors']]
    return '\n'.join(lines)+'\n'


def publish_indexes(root, data):
    # Called under the refresh lock. Stage both complete files on the same
    # filesystem and retain the previous JSON until Markdown is committed.
    stage = Path(tempfile.mkdtemp(prefix='.history-', dir=root))
    target = root / 'index.json'
    previous = stage / 'previous.json'
    next_json, next_md = stage / 'index.json', stage / 'index.md'
    keep_stage = False
    try:
        next_json.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        next_md.write_text(markdown(data), encoding="utf-8")
        if target.exists():
            try:
                os.link(target, previous)
            except OSError:
                # Some filesystems do not support hard links.
                shutil.copy2(target, previous)
        try:
            os.replace(next_json, target)
            os.replace(next_md, root / 'index.md')
        except BaseException:
            if not next_json.exists() and next_md.exists():
                try:
                    if previous.exists():
                        os.replace(previous, target)
                    else:
                        target.unlink()
                except OSError as rollback_error:
                    keep_stage = True
                    raise RuntimeError(f'history index rollback failed; recovery files in {stage}') from rollback_error
            raise
    finally:
        if not keep_stage:
            shutil.rmtree(stage)


def refresh(root):
    root = Path(root)
    root.mkdir(parents=True, exist_ok=True)
    # Keep both indexes on the same snapshot when multiple CLI processes refresh.
    with (root/'.history.lock').open('a+b') as lock:
        if os.name == 'nt':
            import msvcrt
            lock.seek(0)
            msvcrt.locking(lock.fileno(), msvcrt.LK_LOCK, 1)
        else:
            import fcntl
            fcntl.flock(lock, fcntl.LOCK_EX)
        for name in ['index.json', 'index.md']:
            if (root/name).is_symlink():
                raise ValueError('history index must not be a symbolic link')
        data = collect(root)
        publish_indexes(root, data)
        return data
