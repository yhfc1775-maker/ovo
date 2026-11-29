#!/usr/bin/env python3
"""Check evidence-validation failure cases without changing repository files."""
import contextlib,copy,io,runpy
from pathlib import Path
root=Path(__file__).resolve().parents[2]
namespace=runpy.run_path(str(root/'audit/tools/check_validation.py'))
main=namespace['main'];globals_=main.__globals__;read=globals_['read']
with contextlib.redirect_stdout(io.StringIO()):main()
print('PASS baseline evidence validation')
validation=read('audit/evidence/current/validation.json')
cases=[]
cases.append(('incomplete full execution', 'audit/evidence/followup-20261129/commands.json',lambda r:r.update(complete=False)))
cases.append(('missing package result',validation['backend_package_results'],lambda r:r['packages'].pop()))
cases.append(('changed reviewed source hash',validation['manual_return_chain_reviews'],lambda r:next(iter(r['chains'].values()))['source_files'].update({next(iter(next(iter(r['chains'].values()))['source_files'])):'0'*64})))
cases.append(('changed review conclusion',validation['manual_return_chain_reviews'],lambda r:r['dispositions'][0].update(conclusion='unreviewed statement')))
for label,target,mutate in cases:
 def changed(path):
  value=read(path)
  if path==target:
   value=copy.deepcopy(value);mutate(value)
  return value
 globals_['read']=changed
 try:
  with contextlib.redirect_stdout(io.StringIO()):main()
 except (ValueError,KeyError,IndexError):print('PASS rejected '+label)
 else:raise RuntimeError('failed to reject '+label)
 finally:globals_['read']=read
print('SELFTEST PASS: baseline and four semantic failure cases; no repository file changed')
