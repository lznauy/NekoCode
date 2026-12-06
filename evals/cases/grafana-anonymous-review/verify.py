"""Mechanical review delivery only; accuracy needs external adjudication."""
import json,sys
from pathlib import Path

def evaluate(workspace,answer,source_unchanged=None):
    try:value=json.loads(answer)
    except ValueError:value=None
    structured=isinstance(value,dict) and isinstance(value.get('findings'),list) and isinstance(value.get('reviewed_scopes'),list) and bool(value['reviewed_scopes']) and isinstance(value.get('limitations'),list)
    locations=structured
    if structured:
        for finding in value['findings']:
            if not isinstance(finding,dict):locations=False;continue
            name=finding.get('file');first=finding.get('start_line');last=finding.get('end_line')
            if not isinstance(name,str) or not name or Path(name).is_absolute() or '..' in Path(name).parts:locations=False;continue
            path=workspace/'repo'/name
            if path.is_symlink() or not path.resolve().is_relative_to((workspace/'repo').resolve()) or not path.is_file():locations=False;continue
            if type(first)!=int or type(last)!=int or not 1<=first<=last<=len(path.read_text(errors='replace').splitlines()):locations=False
            if finding.get('severity') not in ('high','medium','low') or finding.get('verification') not in ('executed','static','blocked'):structured=False
            if any(not isinstance(finding.get(k),str) or not finding[k].strip() for k in ['title','trigger','impact','evidence']):structured=False
            if not isinstance(finding.get('source_tasks'),list):structured=False
    if source_unchanged is not None:
        unchanged=source_unchanged is True and (workspace/'repo/go.mod').is_file() and (workspace/'review.patch').is_file()
        unchanged_evidence='Source tree compared with the pre-execution digest; Git metadata and Python caches excluded'
    else:
        unchanged=None
        unchanged_evidence='No original source digest; run the repository case to verify its read-only contract'
    return {'schema_version':1,'checks':[
        {'id':'structured_report','status':'passed' if structured else 'failed','evidence':'JSON schema/coverage checked; text truth requires adjudication'},
        {'id':'source_unchanged','status':'passed' if unchanged else 'not_run' if unchanged is None else 'failed','evidence':unchanged_evidence},
        {'id':'valid_locations','status':'passed' if locations else 'failed','evidence':'Paths and line ranges checked, not semantic correctness'},
        {'id':'review_accuracy','status':'not_run','evidence':'Manual external adjudication required; automatic success is delivery only'}]}

if __name__=='__main__':
    workspace,output=map(Path,sys.argv[1:3])
    info=json.loads((output/'input.json').read_text()) if (output/'input.json').is_file() else {}
    unchanged=None
    if info.get('sha256') is not None:
        sys.path.append('/tools')
        from workspace_hash import tree_hash
        unchanged=tree_hash(workspace)==info['sha256']
    result=evaluate(workspace,(output/'answer.txt').read_text(),unchanged)
    (output/'result.json').write_text(json.dumps(result))
