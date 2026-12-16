#!/usr/bin/env python3
"""Round 3 (decisive): LiveCodeBench v6 hard split, 24 problems x 8 combos, thinking=high.
12 LeetCode functional + 12 AtCoder stdin, spread across contest dates.
Official public tests + 50 evenly-sampled private tests; pass = ALL tests pass.
Dataset: https://huggingface.co/datasets/livecodebench/code_generation_lite/resolve/main/test6.jsonl
Private tests decode: json.loads(pickle.loads(zlib.decompress(base64.b64decode(s)))).
Grader validated: correct solutions pass, wrong-solution control fails."""
import base64, json, os, pathlib, pickle, re, subprocess, sys, tempfile, threading, time, zlib
from concurrent.futures import ThreadPoolExecutor, as_completed

BASE = pathlib.Path(os.environ.get('CF_BENCH_DIR', pathlib.Path(__file__).resolve().parent))
OUT = BASE / 'out_lcb'; OUT.mkdir(exist_ok=True)
PY = os.environ.get('CF_BENCH_PY', sys.executable)  # needs numpy only for HumanEval; LCB is stdlib
DATA = pathlib.Path(os.environ.get('LCB_DATA', BASE / 'lcb_v6.jsonl'))
MODELS = ['kimi-k3.1-pro', 'deepseek-v4.1-flash-1017', 'glm-5.4', 'qwen4-max']
PROVIDERS = ['codefast-unlimited-anthropic', 'codefast-unlimited-openai']
WORKERS = int(os.environ.get('CF_BENCH_WORKERS', '4'))
N_PRIV = 50

rows = [json.loads(l) for l in open(DATA)]
hard = [r for r in rows if r['difficulty'] == 'hard']
lc = sorted([r for r in hard if r['starter_code']], key=lambda r: r['contest_date'])
ac = sorted([r for r in hard if not r['starter_code']], key=lambda r: r['contest_date'])
def spread(lst, n):
    return [lst[i * (len(lst) - 1) // (n - 1)] for i in range(n)]
PROBLEMS = spread(lc, 12) + spread(ac, 12)

def get_tests(r):
    pub = json.loads(r['public_test_cases'])
    priv = json.loads(pickle.loads(zlib.decompress(base64.b64decode(r['private_test_cases']))))
    step = max(1, len(priv) // N_PRIV)
    return pub + priv[::step][:N_PRIV]

PROMPT = ("Solve this competitive programming problem. Output ONLY one ```python code block. "
          "{extra}\n\nProblem:\n{content}\n\n{starter}")

FUNC_GRADER = r'''
import json, math, signal, sys
ns = {}
exec(sys.stdin.read(), ns)
fn = getattr(ns['Solution'](), sys.argv[2])
tests = json.load(open(sys.argv[1]))
class TO(Exception): pass
def alarm(s, f): raise TO()
signal.signal(signal.SIGALRM, alarm)
def eq(a, b):
    if isinstance(a, float) or isinstance(b, float):
        try: return math.isclose(float(a), float(b), rel_tol=1e-6, abs_tol=1e-9)
        except Exception: return False
    if isinstance(a, list) and isinstance(b, list):
        return len(a) == len(b) and all(eq(x, y) for x, y in zip(a, b))
    return a == b
for i, t in enumerate(tests):
    args = [json.loads(x) for x in t['input'].split('\n')]
    want = json.loads(t['output'])
    try:
        signal.alarm(6)
        got = fn(*args)
        signal.alarm(0)
        if not eq(got, want):
            print(json.dumps({"pass": False, "i": i, "want": want, "got": got})); sys.exit()
    except TO:
        print(json.dumps({"pass": False, "i": i, "err": "timeout 6s"})); sys.exit()
    except Exception as e:
        print(json.dumps({"pass": False, "i": i, "err": repr(e)[:150]})); sys.exit()
    finally:
        signal.alarm(0)
print(json.dumps({"pass": True, "n": len(tests)}))
'''

STDIN_GRADER = r'''
import json, subprocess, sys
code_file, tests_file, py = sys.argv[1], sys.argv[2], sys.argv[3]
tests = json.load(open(tests_file))
def tok_eq(a, b):
    ta, tb = a.split(), b.split()
    if len(ta) != len(tb): return False
    for x, y in zip(ta, tb):
        if x == y: continue
        try:
            if abs(float(x) - float(y)) <= 1e-6 * max(1, abs(float(y))): continue
        except Exception: pass
        return False
    return True
for i, t in enumerate(tests):
    try:
        r = subprocess.run([py, code_file], input=t['input'], capture_output=True,
                           text=True, timeout=6)
        if r.returncode != 0:
            print(json.dumps({"pass": False, "i": i, "err": r.stderr.strip().splitlines()[-1][:150]})); sys.exit()
        if r.stdout.strip() != t['output'].strip() and not tok_eq(r.stdout, t['output']):
            print(json.dumps({"pass": False, "i": i, "want": t['output'][:80], "got": r.stdout[:80]})); sys.exit()
    except subprocess.TimeoutExpired:
        print(json.dumps({"pass": False, "i": i, "err": "timeout 6s"})); sys.exit()
print(json.dumps({"pass": True, "n": len(tests)}))
'''

def extract_code(text):
    m = re.search(r'```(?:python)?\s*\n(.*?)```', text, re.S)
    return m.group(1) if m else text

def grade(r, tests, code):
    with tempfile.NamedTemporaryFile('w', suffix='.json', delete=False) as f:
        json.dump(tests, f); tf = f.name
    try:
        if r['starter_code']:
            fn = json.loads(r['metadata'])['func_name']
            p = subprocess.run([PY, '-c', FUNC_GRADER, tf, fn], input=code,
                               capture_output=True, text=True, timeout=300)
        else:
            with tempfile.NamedTemporaryFile('w', suffix='.py', delete=False) as f:
                f.write(code); cf = f.name
            p = subprocess.run([PY, '-c', STDIN_GRADER, cf, tf, PY],
                               capture_output=True, text=True, timeout=300)
            os.unlink(cf)
        if p.returncode != 0 and not p.stdout.strip():
            return {'pass': False, 'err': 'grader: ' + p.stderr.strip().splitlines()[-1][:150]}
        return json.loads(p.stdout.strip().splitlines()[-1])
    except Exception as e:
        return {'pass': False, 'err': str(e)[:150]}
    finally:
        os.unlink(tf)

def run_job(prov, model, r):
    tag = f"{prov}__{model}__{r['question_id']}"
    extra = ("Write a complete program that reads from stdin and writes to stdout."
             if not r['starter_code'] else
             "Complete the given class/method exactly (keep the signature). Include all imports.")
    starter = ('Starter code:\n' + r['starter_code']) if r['starter_code'] else ''
    prompt = PROMPT.format(extra=extra, content=r['question_content'], starter=starter)
    cmd = ['pi', '--no-session', '--no-tools', '--no-extensions', '--no-skills',
           '--no-context-files', '--model', f'{prov}/{model}', '--thinking', 'high',
           '--print', prompt]
    env = dict(os.environ); env.pop('PI_REASONING_LEVEL', None)
    t0 = time.monotonic()
    try:
        p = subprocess.run(cmd, capture_output=True, text=True, env=env, cwd='/tmp', timeout=420)
        wall = round(time.monotonic() - t0, 1)
        if p.returncode != 0:
            # exit 1 + "reached its output token limit" = thinking exhausted the budget:
            # a real failure mode in Pi, counted as fail.
            return {'tag': tag, 'provider': prov, 'model': model, 'qid': r['question_id'],
                    'pass': False, 'wall_s': wall, 'err': f'exit {p.returncode}: {p.stderr.strip()[-120:]}'}
        (OUT / f'{tag}.txt').write_text(p.stdout)
        g = grade(r, get_tests(r), extract_code(p.stdout))
        return {'tag': tag, 'provider': prov, 'model': model, 'qid': r['question_id'],
                'pass': g['pass'], 'wall_s': wall, 'n_tests': g.get('n'),
                'err': g.get('err'), 'fail_i': g.get('i')}
    except subprocess.TimeoutExpired:
        return {'tag': tag, 'provider': prov, 'model': model, 'qid': r['question_id'],
                'pass': False, 'wall_s': 420, 'err': 'api timeout 420s'}

def main():
    rf = BASE / 'results_lcb.json'
    results = json.load(open(rf)) if rf.exists() else []
    done = {x['tag'] for x in results}
    jobs = [(p, m, r) for p in PROVIDERS for m in MODELS for r in PROBLEMS
            if f"{p}__{m}__{r['question_id']}" not in done]
    print(f'{len(jobs)} jobs ({len(done)} cached), {len(PROBLEMS)} problems', flush=True)
    lock = threading.Lock(); n = 0
    with ThreadPoolExecutor(WORKERS) as ex:
        futs = [ex.submit(run_job, p, m, r) for p, m, r in jobs]
        for f in as_completed(futs):
            rec = f.result()
            with lock:
                results.append(rec); n += 1
                print(f"[{n}/{len(jobs)}] {rec['model']:26} {rec['provider'].split('-')[-1]:9} "
                      f"{rec['qid']:14} pass={rec['pass']} {rec['wall_s']}s {rec.get('err') or ''}", flush=True)
                rf.write_text(json.dumps(results))
    print('\n=== SUMMARY (LiveCodeBench v6 hard, thinking=high) ===', flush=True)
    for p in PROVIDERS:
        for m in MODELS:
            rs = [x for x in results if x['provider'] == p and x['model'] == m]
            ok = sum(x['pass'] for x in rs)
            fails = [x['qid'] for x in rs if not x['pass']]
            print(f"{p.split('-')[-1]:9} {m:26} {ok:2}/{len(rs)}  fails: {fails}", flush=True)
    print('LCB_DONE', flush=True)

if __name__ == '__main__':
    main()
