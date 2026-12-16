#!/usr/bin/env python3
"""Round 1: two small coding tasks, thinking=low, 4 models x 2 unlimited endpoints.
Measures TTFT/duration/tokens-per-s via Pi JSON events; grades by executing code."""
import json, os, re, subprocess, sys, time, pathlib

BASE = pathlib.Path(os.environ.get('CF_BENCH_DIR', pathlib.Path(__file__).resolve().parent))
OUT = BASE / 'out_easy'; OUT.mkdir(parents=True, exist_ok=True)

MODELS = ['kimi-k3.1-pro', 'deepseek-v4.1-flash-1017', 'glm-5.4', 'qwen4-max']
PROVIDERS = ['codefast-unlimited-anthropic', 'codefast-unlimited-openai']

TASK_A = """Write a Python function `top_k_frequent(words, k)` that returns the k most frequent words from the list `words`, ordered by frequency descending; ties are broken alphabetically (ascending). If k exceeds the number of distinct words, return all of them in that order. k=0 or empty input returns []. Words are lowercase strings. Output ONLY a single ```python code block with the function, no explanation."""

TASK_B = """Write a Python function `eval_expr(s)` that evaluates an arithmetic expression string containing non-negative integers, + - * /, parentheses, unary + and -, and arbitrary whitespace. Rules: standard precedence; left-associative; integer division truncates toward zero (e.g. -7/2 == -3, 7/-2 == -3); all results are ints. Any malformed input (e.g. '1+', '2**3', 'abc', empty) or division by zero must raise ValueError. Do NOT use eval/exec. Output ONLY a single ```python code block with the function (helpers allowed inside the block), no explanation."""

TESTS_A = [
    ((["a","b","a","c","b","a"], 2), ["a","b"]),
    ((["b","a","c","a","b","c"], 2), ["a","b"]),
    ((["x"], 5), ["x"]),
    (([], 3), []),
    ((["a","a"], 0), []),
    ((["z","m","m","z","a"], 3), ["m","z","a"]),
    ((["solo","dup","dup","dup","solo"], 1), ["dup"]),
]
TESTS_B = [
    (("2+3*4",), 14), (("(2+3)*4",), 20), (("-7/2",), -3), (("7/-2",), -3),
    (("10-2-3",), 5), (("100/10/2",), 5), (("--5",), 5), (("2*-3",), -6),
    ((" 42 ",), 42), (("3+4*2/(1-5)",), 1), (("-(2+3)*-2",), 10), (("0/5",), 0),
]
ERRORS_B = ["1+", "2**3", "abc", "", "8/0", "(1+2", "1 2"]

def extract_code(text):
    m = re.search(r'```(?:python)?\s*\n(.*?)```', text, re.S)
    return m.group(1) if m else text

def grade(task, code):
    if task == 'A':
        harness = '''
import json, sys
ns = {}
try:
    exec(sys.stdin.read(), ns); f = ns['top_k_frequent']
except Exception as e:
    print(json.dumps({"passed": 0, "total": 7, "err": f"load: {e}"})); sys.exit()
tests = json.loads(@@TESTS@@)
p = 0; fails = []
for args, want in tests:
    try:
        got = f(*args); ok = got == want
    except Exception as e:
        ok = False; got = repr(e)
    p += ok
    if not ok: fails.append({"args": args, "want": want, "got": got})
print(json.dumps({"passed": p, "total": len(tests), "fails": fails}))
'''.replace('@@TESTS@@', json.dumps(json.dumps([[list(a), w] for a, w in TESTS_A])))
    else:
        harness = '''
import json, sys
ns = {}
try:
    exec(sys.stdin.read(), ns); f = ns['eval_expr']
except Exception as e:
    print(json.dumps({"passed": 0, "total": 19, "err": f"load: {e}"})); sys.exit()
tests = json.loads(@@TESTS@@); errs = json.loads(@@ERRS@@)
p = 0; fails = []
for args, want in tests:
    try:
        got = f(*args); ok = got == want and isinstance(got, int)
    except Exception as e:
        ok = False; got = repr(e)
    p += ok
    if not ok: fails.append({"args": args, "want": want, "got": got})
for s in errs:
    try:
        f(s); ok = False; got = "no exception"
    except ValueError:
        ok = True
    except Exception as e:
        ok = False; got = repr(e)
    p += ok
    if not ok: fails.append({"args": [s], "want": "ValueError", "got": got})
print(json.dumps({"passed": p, "total": len(tests) + len(errs), "fails": fails}))
'''.replace('@@TESTS@@', json.dumps(json.dumps([[list(a), w] for a, w in TESTS_B])))
        harness = harness.replace('@@ERRS@@', json.dumps(json.dumps(ERRORS_B)))
    try:
        r = subprocess.run([sys.executable, '-c', harness], input=code,
                           capture_output=True, text=True, timeout=15)
        return json.loads(r.stdout.strip().splitlines()[-1])
    except Exception as e:
        return {"passed": 0, "total": 7 if task == 'A' else 19, "err": str(e)}

def run(provider, model, task, thinking):
    prompt = TASK_A if task == 'A' else TASK_B
    cmd = ['pi', '--no-session', '--no-tools', '--no-extensions', '--no-skills',
           '--no-context-files', '--mode', 'json',
           '--model', f'{provider}/{model}', '--thinking', thinking, '--print', prompt]
    env = dict(os.environ); env.pop('PI_REASONING_LEVEL', None)
    t0 = time.monotonic()
    proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                            text=True, env=env, cwd='/tmp')
    t_start = t_think = t_text = None
    text = ''; usage = {}; duration = None; stop = None; err = None
    for line in proc.stdout:
        if time.monotonic() - t0 > 300:
            proc.kill(); err = 'timeout 300s'; break
        try: ev = json.loads(line)
        except Exception: continue
        ty = ev.get('type')
        if ty == 'message_start' and ev.get('message', {}).get('role') == 'assistant':
            t_start = time.monotonic()
        elif ty == 'message_update':
            ae = ev.get('assistantMessageEvent', {}); at = ae.get('type')
            if at == 'thinking_delta' and t_think is None: t_think = time.monotonic()
            elif at == 'text_delta':
                if t_text is None: t_text = time.monotonic()
                text += ae.get('delta', '')
        elif ty == 'message_end' and ev.get('message', {}).get('role') == 'assistant':
            m = ev['message']; usage = m.get('usage', {})
            duration = m.get('durationMs'); stop = m.get('stopReason')
            if not text:
                text = ''.join(c.get('text', '') for c in m.get('content', []) if c.get('type') == 'text')
    proc.wait()
    if proc.returncode not in (0, None) and not err:
        err = f'exit {proc.returncode}: {proc.stderr.read()[-300:]}'
    ref = t_start or t0
    rec = {'provider': provider, 'model': model, 'task': task, 'thinking': thinking,
           'ttft_think_s': round(t_think - ref, 2) if t_think else None,
           'ttft_text_s': round(t_text - ref, 2) if t_text else None,
           'api_duration_s': round(duration / 1000, 2) if duration else None,
           'wall_s': round(time.monotonic() - t0, 2),
           'out_tokens': usage.get('output'), 'reasoning_tokens': usage.get('reasoning'),
           'tok_per_s': round(usage['output'] / (duration / 1000), 1) if usage.get('output') and duration else None,
           'stop': stop, 'error': err}
    (OUT / f'{provider}__{model}__{task}.txt').write_text(text)
    rec['grade'] = grade(task, extract_code(text)) if text and not err else \
        {"passed": 0, "total": 7 if task == 'A' else 19, "err": err or 'no output'}
    return rec

def main():
    results = []
    jobs = [(p, m, 'A', 'low') for p in PROVIDERS for m in MODELS] + \
           [(p, m, 'B', 'high') for p in PROVIDERS for m in MODELS]
    for i, (p, m, t, th) in enumerate(jobs, 1):
        print(f'[{i}/{len(jobs)}] {p}/{m} task={t} thinking={th}', flush=True)
        rec = run(p, m, t, th); results.append(rec); g = rec['grade']
        print(f"    dur={rec['api_duration_s']}s ttft_text={rec['ttft_text_s']}s "
              f"tok/s={rec['tok_per_s']} score={g.get('passed')}/{g.get('total')} err={rec['error']}", flush=True)
        (BASE / 'results_easy.json').write_text(json.dumps(results, indent=1))
    print('DONE', flush=True)

if __name__ == '__main__':
    main()
