#!/usr/bin/env python3
"""Regrade saved round-2 outputs offline (no API calls) with corrected expectations."""
import json, pathlib, bench_hard as B
BASE = pathlib.Path(__file__).resolve().parent
rs = json.load(open(BASE / 'results_hard.json'))
for r in rs:
    f = BASE / 'out_hard' / f"{r['provider']}__{r['model']}__{r['task']}.txt"
    text = f.read_text() if f.exists() else ''
    if text:
        r['grade'] = B.grade(r['task'], B.extract_code(text))
    else:
        total = len(B.C_VALID) + len(B.C_INVALID) if r['task'] == 'C' else len(B.D_TESTS)
        r['grade'] = {'passed': 0, 'total': total, 'err': f"no output (stop={r.get('stop')})"}
    g = r['grade']
    print(f"{r['model']:26} {r['provider'].split('-')[-1]:9} {r['task']} "
          f"score={g.get('passed')}/{g.get('total')} err={g.get('err')}", flush=True)
(BASE / 'results_hard.json').write_text(json.dumps(rs, indent=1))
print('REGRADE_DONE')
