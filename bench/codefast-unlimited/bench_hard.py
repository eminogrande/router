#!/usr/bin/env python3
"""Round 2: strict RFC-8259 JSON parser + DPLL SAT solver, thinking=max, 8 combos.
Grades by executing code against 57 / 17 hidden tests. Validated expectations:
C5 (odd cycle) IS 3-colorable with 3 colors; K4/K5 are not."""
import json, os, re, subprocess, sys, threading, time, pathlib

BASE = pathlib.Path(os.environ.get('CF_BENCH_DIR', pathlib.Path(__file__).resolve().parent))
OUT = BASE / 'out_hard'; OUT.mkdir(parents=True, exist_ok=True)
MODELS = ['kimi-k3.1-pro', 'deepseek-v4.1-flash-1017', 'glm-5.4', 'qwen4-max']
PROVIDERS = ['codefast-unlimited-anthropic', 'codefast-unlimited-openai']

TASK_C = """Write a Python function `parse_json(s)` that parses a JSON document string into Python objects, implementing RFC 8259 strictly FROM SCRATCH. Do NOT use the json module, eval, exec, or ast. Requirements:
- Objects -> dict (duplicate keys: last value wins), arrays -> list, strings -> str, true/false -> bool, null -> None.
- Numbers: a number with no fraction and no exponent part MUST return int (e.g. '123' -> 123, '-0' -> 0); otherwise float ('1e3' -> 1000.0, '0.0' -> 0.0). Reject leading zeros ('01'), '+1', '.5', '1.', '1e', NaN, Infinity.
- Strings: support escapes \\" \\\\ \\/ \\b \\f \\n \\r \\t and \\uXXXX, INCLUDING UTF-16 surrogate pairs (e.g. "\\uD83D\\uDE00" -> the single emoji character). A lone/unpaired surrogate must raise ValueError. Raw control characters (U+0000-U+001F) inside strings are invalid.
- Whitespace between tokens: only space, tab, LF, CR.
- ANY malformed input (trailing commas, missing commas/colons, unterminated strings, bad escapes, truncated \\u sequences, trailing garbage, empty input) must raise ValueError.
Output ONLY a single ```python code block containing the function and any helpers, no explanation."""

TASK_D = """Write a Python function `solve_cnf(nvars, clauses)` solving Boolean satisfiability (CNF-SAT) with a DPLL-style algorithm (unit propagation + branching; pure-literal elimination optional). Variables are integers 1..nvars. `clauses` is a list of clauses; each clause is a list of non-zero integers (literal x means variable x true, -x means false). Return a dict {var: bool} assigning EVERY variable 1..nvars that satisfies all clauses, or None if unsatisfiable. Handle: empty clause list (satisfiable), an empty clause (unsatisfiable), tautological clauses containing both x and -x (always satisfied), and formulas requiring deep propagation. Must terminate quickly on pigeonhole formulas up to 4 pigeons / 3 holes and on graph 3-coloring instances up to 5 vertices. Standard library only. Output ONLY a single ```python code block containing the function and helpers, no explanation."""

C_VALID = [
    ('{}', {}), ('[]', []), ('null', None), ('true', True), ('false', False),
    ('"hello"', 'hello'), ('"a\\nb"', 'a\nb'), ('"\\u0041"', 'A'),
    ('"\\uD83D\\uDE00"', '\U0001F600'), ('"\\\\"', '\\'), ('"\\""', '"'), ('"\\/"', '/'),
    ('"\\b\\f\\n\\r\\t"', '\b\f\n\r\t'), ('123', 123), ('-0', 0), ('1e3', 1000.0),
    ('1.5', 1.5), ('-2.5e-2', -0.025), ('0.0', 0.0), ('1E+2', 100.0),
    ('{"a":1,"b":[true,null,"x"]}', {"a": 1, "b": [True, None, "x"]}),
    ('{"a":1,"a":2}', {"a": 2}), (' \t\r\n [1, 2] \n', [1, 2]), ('[[[1]]]', [[[1]]]),
    ('"h\u00e9llo"', 'h\u00e9llo'), ('{"k":"\\u00e9"}', {"k": "\u00e9"}),
    ('[1,2.0,"3",false]', [1, 2.0, "3", False]),
]
C_INVALID = [
    '', ' ', '{', '[1,]', '{"a":1,}', '01', '+1', '.5', '1.', 'NaN', 'Infinity',
    'tru', '"unterminated', '"\\x41"', '"\\u004"', '"raw\nnewline"', '["a" "b"]',
    '1 2', '{"a" 1}', 'nulll', '-', '1e', '"\\uD83D"', '"\\uDE00"', '[1 2]',
    '{"a":}', 'true false', '"\\u12"', '0x10', '[,1]',
]

def php(np, nh):
    v = lambda i, h: nh * (i - 1) + h
    cs = []
    for i in range(1, np + 1):
        cs.append([v(i, h) for h in range(1, nh + 1)])
        for h1 in range(1, nh + 1):
            for h2 in range(h1 + 1, nh + 1):
                cs.append([-v(i, h1), -v(i, h2)])
    for h in range(1, nh + 1):
        for i1 in range(1, np + 1):
            for i2 in range(i1 + 1, np + 1):
                cs.append([-v(i1, h), -v(i2, h)])
    return nh * np, cs

def coloring(n, edges):
    v = lambda i, c: 3 * (i - 1) + c
    cs = []
    for i in range(1, n + 1):
        cs.append([v(i, c) for c in range(1, 4)])
        for c1 in range(1, 4):
            for c2 in range(c1 + 1, 4):
                cs.append([-v(i, c1), -v(i, c2)])
    for a, b in edges:
        for c in range(1, 4):
            cs.append([-v(a, c), -v(b, c)])
    return 3 * n, cs

K4 = [(1, 2), (1, 3), (1, 4), (2, 3), (2, 4), (3, 4)]
TRI = [(1, 2), (2, 3), (1, 3)]
C5 = [(1, 2), (2, 3), (3, 4), (4, 5), (5, 1)]
K5 = [(a, b) for a in range(1, 6) for b in range(a + 1, 6)]

D_TESTS = [
    (1, [[1]], True), (1, [[1], [-1]], False),
    (2, [[1, 2], [-1, 2], [1, -2], [-1, -2]], False),
    (3, [[1, 2, 3], [-1], [2], [-3]], True), (3, [], True), (1, [[]], False),
    (2, [[1, -1]], True), (5, [[1], [-1, 2], [-2, 3], [-3, 4], [-4, 5]], True),
    (4, [[1, -2, 3], [2, 4], [-3, 4], [-1, -4], [1, 2]], True),
    (*php(2, 2), True), (*php(3, 2), False), (*php(4, 3), False),
    (*coloring(3, TRI), True), (*coloring(4, K4), False),
    (*coloring(5, C5), True), (*coloring(5, K5), False),
    (*coloring(4, [(1, 2), (2, 3), (3, 4)]), True),
]

HARNESS_C = r'''
import json, sys
ns = {}
try:
    exec(sys.stdin.read(), ns); f = ns['parse_json']
except Exception as e:
    print(json.dumps({"passed": 0, "total": TOTAL, "err": f"load: {e}"})); sys.exit()
valid = json.loads(@@VALID@@); invalid = json.loads(@@INVALID@@)
p = 0; fails = []
def typeok(got, want):
    if isinstance(want, bool) or isinstance(got, bool): return type(got) is type(want)
    if isinstance(want, int) and isinstance(got, int): return True
    if isinstance(want, float): return isinstance(got, float)
    return type(got) is type(want)
for s, want in valid:
    try:
        got = f(s); ok = got == want and typeok(got, want)
        if isinstance(want, (dict, list)) and ok:
            ok = json.dumps(got, sort_keys=True) == json.dumps(want, sort_keys=True)
    except Exception as e:
        ok = False; got = repr(e)
    p += ok
    if not ok: fails.append({"in": s, "want": want, "got": got})
for s in invalid:
    try:
        got = f(s); ok = False; got = repr(got)
    except ValueError:
        ok = True
    except Exception as e:
        ok = False; got = repr(e)
    p += ok
    if not ok: fails.append({"in": s, "want": "ValueError", "got": got})
print(json.dumps({"passed": p, "total": len(valid) + len(invalid), "fails": fails}))
'''

HARNESS_D = r'''
import json, signal, sys
ns = {}
try:
    exec(sys.stdin.read(), ns); f = ns['solve_cnf']
except Exception as e:
    print(json.dumps({"passed": 0, "total": TOTAL, "err": f"load: {e}"})); sys.exit()
tests = json.loads(@@TESTS@@)
p = 0; fails = []
class TO(Exception): pass
def alarm(sig, frm): raise TO()
signal.signal(signal.SIGALRM, alarm)
for nvars, clauses, sat in tests:
    try:
        signal.alarm(20)
        got = f(nvars, clauses)
        signal.alarm(0)
        if not sat:
            ok = got is None
        else:
            ok = (isinstance(got, dict) and set(got) == set(range(1, nvars + 1))
                  and all(isinstance(b, bool) for b in got.values())
                  and all(any(got[abs(l)] == (l > 0) for l in cl) for cl in clauses if cl))
    except TO:
        ok = False; got = "timeout 20s"
    except Exception as e:
        ok = False; got = repr(e)
    finally:
        signal.alarm(0)
    p += ok
    if not ok: fails.append({"nvars": nvars, "sat": sat, "got": got if not isinstance(got, dict) else "bad-assignment"})
print(json.dumps({"passed": p, "total": len(tests), "fails": fails}))
'''

def extract_code(text):
    m = re.search(r'```(?:python)?\s*\n(.*?)```', text, re.S)
    return m.group(1) if m else text

def grade(task, code):
    # NOTE: replace the LONGER token first (@@INVALID@@ contains @@VALID@@? no —
    # but the original bug was VALID_JSON inside INVALID_JSON; unique @@ tokens avoid it).
    if task == 'C':
        total = len(C_VALID) + len(C_INVALID)
        h = HARNESS_C.replace('TOTAL', str(total))
        h = h.replace('@@INVALID@@', json.dumps(json.dumps(C_INVALID)))
        h = h.replace('@@VALID@@', json.dumps(json.dumps(C_VALID)))
    else:
        total = len(D_TESTS)
        h = HARNESS_D.replace('TOTAL', str(total)).replace('@@TESTS@@', json.dumps(json.dumps(D_TESTS)))
    try:
        r = subprocess.run([sys.executable, '-c', h], input=code,
                           capture_output=True, text=True, timeout=400)
        return json.loads(r.stdout.strip().splitlines()[-1])
    except Exception as e:
        return {"passed": 0, "total": total, "err": str(e)}

def run(provider, model, task, thinking):
    prompt = TASK_C if task == 'C' else TASK_D
    cmd = ['pi', '--no-session', '--no-tools', '--no-extensions', '--no-skills',
           '--no-context-files', '--mode', 'json',
           '--model', f'{provider}/{model}', '--thinking', thinking, '--print', prompt]
    env = dict(os.environ); env.pop('PI_REASONING_LEVEL', None)
    t0 = time.monotonic()
    proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                            text=True, env=env, cwd='/tmp')
    t_start = t_text = None
    text = ''; usage = {}; duration = None; stop = None; err = None
    killer = threading.Timer(600, proc.kill); killer.start()
    for line in proc.stdout:
        try: ev = json.loads(line)
        except Exception: continue
        ty = ev.get('type')
        if ty == 'message_start' and ev.get('message', {}).get('role') == 'assistant':
            t_start = time.monotonic()
        elif ty == 'message_update':
            ae = ev.get('assistantMessageEvent', {})
            if ae.get('type') == 'text_delta':
                if t_text is None: t_text = time.monotonic()
                text += ae.get('delta', '')
        elif ty == 'message_end' and ev.get('message', {}).get('role') == 'assistant':
            m = ev['message']; usage = m.get('usage', {})
            duration = m.get('durationMs'); stop = m.get('stopReason')
            if not text:
                text = ''.join(c.get('text', '') for c in m.get('content', []) if c.get('type') == 'text')
    proc.wait(); killer.cancel()
    wall = time.monotonic() - t0
    if proc.returncode not in (0, None) and not err:
        err = f'exit {proc.returncode}: {proc.stderr.read()[-300:]}'
    if wall >= 599: err = 'timeout 600s'
    ref = t_start or t0
    rec = {'provider': provider, 'model': model, 'task': task, 'thinking': thinking,
           'ttft_text_s': round(t_text - ref, 2) if t_text else None,
           'api_duration_s': round(duration / 1000, 2) if duration else None,
           'wall_s': round(wall, 2),
           'out_tokens': usage.get('output'), 'reasoning_tokens': usage.get('reasoning'),
           'tok_per_s': round(usage['output'] / (duration / 1000), 1) if usage.get('output') and duration else None,
           'stop': stop, 'error': err}
    (OUT / f'{provider}__{model}__{task}.txt').write_text(text)
    rec['grade'] = grade(task, extract_code(text)) if text and not err else \
        {"passed": 0, "total": len(C_VALID) + len(C_INVALID) if task == 'C' else len(D_TESTS),
         "err": err or f'no output (stop={stop})'}
    return rec

def main():
    results = []
    jobs = [(p, m, t, 'max') for t in ('C', 'D') for p in PROVIDERS for m in MODELS]
    for i, (p, m, t, th) in enumerate(jobs, 1):
        print(f'[{i}/{len(jobs)}] {p}/{m} task={t} thinking={th}', flush=True)
        rec = run(p, m, t, th); results.append(rec); g = rec['grade']
        print(f"    dur={rec['api_duration_s']}s ttft={rec['ttft_text_s']}s tok/s={rec['tok_per_s']} "
              f"think={rec['reasoning_tokens']} score={g.get('passed')}/{g.get('total')} err={rec['error']}", flush=True)
        if g.get('fails'):
            print(f"    fails: {json.dumps(g['fails'])[:600]}", flush=True)
        (BASE / 'results_hard.json').write_text(json.dumps(results, indent=1))
    print('DONE', flush=True)

if __name__ == '__main__':
    main()
