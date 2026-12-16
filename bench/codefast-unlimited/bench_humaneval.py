#!/usr/bin/env python3
"""HumanEval+ pass@1 (164 official EvalPlus-augmented problems) x 8 combos, thinking=low.
ABORTED in the 2026-12-15 session after ~130 runs: frontier models saturated it
(operator required a benchmark where every model fails >=1 -> use bench_livecodebench.py).
Kept for reproducibility. Grader validated: 164/164 canonical solutions pass.
Dataset: https://huggingface.co/datasets/evalplus/humanevalplus/resolve/main/test.jsonl
Requires numpy in the grading interpreter (CF_BENCH_PY). Tests are passed via file
(they exceed single-argv limits)."""
import json, os, pathlib, re, subprocess, sys, tempfile, threading, time
from concurrent.futures import ThreadPoolExecutor, as_completed

BASE = pathlib.Path(os.environ.get('CF_BENCH_DIR', pathlib.Path(__file__).resolve().parent))
OUT = BASE / 'out_he'; OUT.mkdir(exist_ok=True)
PY = os.environ.get('CF_BENCH_PY', sys.executable)
DATA = pathlib.Path(os.environ.get('HE_DATA', BASE / 'humanevalplus.jsonl'))
PROBLEMS = [json.loads(l) for l in open(DATA)]
MODELS = ['kimi-k3.1-pro', 'deepseek-v4.1-flash-1017', 'glm-5.4', 'qwen4-max']
PROVIDERS = ['codefast-unlimited-anthropic', 'codefast-unlimited-openai']
WORKERS = int(os.environ.get('CF_BENCH_WORKERS', '5'))

PROMPT = ("Complete this Python function exactly as specified by its docstring. "
          "Output ONLY one ```python code block containing the complete function "
          "(signature, imports, body). No tests, no explanation.\n\n")

HARNESS = 'import sys\nns = {}\nexec(sys.stdin.read(), ns)\nexec(open(sys.argv[1]).read(), ns)\n'

def extract_code(text):
    m = re.search(r'```(?:python)?\s*\n(.*?)```', text, re.S)
    return m.group(1) if m else text

def grade(prob, code):
    with tempfile.NamedTemporaryFile('w', suffix='.py', delete=False) as tf:
        tf.write(prob['test']); tfn = tf.name
    try:
        r = subprocess.run([PY, '-c', HARNESS, tfn], input=code,
                           capture_output=True, text=True, timeout=30)
        if r.returncode == 0:
            return {'pass': True}
        return {'pass': False, 'err': (r.stderr.strip().splitlines() or ['?'])[-1][:200]}
    except subprocess.TimeoutExpired:
        return {'pass': False, 'err': 'test timeout 30s'}
    except Exception as e:
        return {'pass': False, 'err': str(e)[:200]}
    finally:
        os.unlink(tfn)

def run_job(prov, model, prob):
    tag = f"{prov}__{model}__{prob['task_id'].replace('/', '_')}"
    cmd = ['pi', '--no-session', '--no-tools', '--no-extensions', '--no-skills',
           '--no-context-files', '--model', f'{prov}/{model}', '--thinking', 'low',
           '--print', PROMPT + prob['prompt']]
    env = dict(os.environ); env.pop('PI_REASONING_LEVEL', None)
    t0 = time.monotonic()
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, env=env, cwd='/tmp', timeout=180)
        wall = round(time.monotonic() - t0, 1)
        if r.returncode != 0:
            return {'tag': tag, 'provider': prov, 'model': model, 'task_id': prob['task_id'],
                    'pass': False, 'wall_s': wall, 'err': f'exit {r.returncode}: {r.stderr[-150:]}'}
        (OUT / f'{tag}.txt').write_text(r.stdout)
        g = grade(prob, extract_code(r.stdout))
        return {'tag': tag, 'provider': prov, 'model': model, 'task_id': prob['task_id'],
                'pass': g['pass'], 'wall_s': wall, 'err': g.get('err')}
    except subprocess.TimeoutExpired:
        return {'tag': tag, 'provider': prov, 'model': model, 'task_id': prob['task_id'],
                'pass': False, 'wall_s': 180, 'err': 'api timeout 180s'}

def main():
    rf = BASE / 'results_he.json'
    results = json.load(open(rf)) if rf.exists() else []
    done = {r['tag'] for r in results}
    jobs = [(p, m, prob) for p in PROVIDERS for m in MODELS for prob in PROBLEMS
            if f"{p}__{m}__{prob['task_id'].replace('/', '_')}" not in done]
    print(f'{len(jobs)} jobs ({len(done)} cached)', flush=True)
    lock = threading.Lock(); n = 0
    with ThreadPoolExecutor(WORKERS) as ex:
        futs = [ex.submit(run_job, p, m, prob) for p, m, prob in jobs]
        for f in as_completed(futs):
            rec = f.result()
            with lock:
                results.append(rec); n += 1
                if n % 25 == 0 or not rec['pass']:
                    print(f"[{n}/{len(jobs)}] {rec['model']} {rec['provider'].split('-')[-1]} "
                          f"{rec['task_id']} pass={rec['pass']} {rec['wall_s']}s {rec.get('err','')}", flush=True)
                rf.write_text(json.dumps(results))
    print('\n=== SUMMARY (HumanEval+ pass@1, thinking=low) ===', flush=True)
    for p in PROVIDERS:
        for m in MODELS:
            rs = [r for r in results if r['provider'] == p and r['model'] == m]
            ok = sum(r['pass'] for r in rs)
            walls = sorted(r['wall_s'] for r in rs)
            med = walls[len(walls)//2] if walls else 0
            print(f"{p.split('-')[-1]:9} {m:26} {ok:3}/{len(rs)}  median_wall={med}s", flush=True)
    print('HE_DONE', flush=True)

if __name__ == '__main__':
    main()
