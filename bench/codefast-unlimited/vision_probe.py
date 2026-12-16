#!/usr/bin/env python3
"""Vision probe: render '42' as a PNG, ask each unlimited model/endpoint to read it.
Direct HTTP (tests endpoint capability independent of Pi model metadata)."""
import base64, json, os, pathlib, struct, time, zlib
import requests

CFG = json.load(open(pathlib.Path.home() / '.pi/agent/models.json'))
MODELS = ['kimi-k3.1-pro', 'deepseek-v4.1-flash-1017', 'glm-5.4', 'qwen4-max']
BASE = pathlib.Path(os.environ.get('CF_BENCH_DIR', pathlib.Path(__file__).resolve().parent))

FONT = {'4': ["00010", "00110", "01010", "10010", "11111", "00010", "00010"],
        '2': ["01110", "10001", "00001", "00010", "00100", "01000", "11111"]}

def make_png():
    S = 10; pad = 2; cols = 11
    w = cols * S + 2 * pad * S; h = 7 * S + 2 * pad * S
    px = [[(255, 255, 255)] * w for _ in range(h)]
    for di, ch in enumerate('42'):
        for ry, row in enumerate(FONT[ch]):
            for rx, c in enumerate(row):
                if c == '1':
                    for dy in range(S):
                        for dx in range(S):
                            px[pad * S + ry * S + dy][pad * S + di * 6 * S + rx * S + dx] = (0, 0, 0)
    raw = b''.join(b'\x00' + b''.join(bytes(p) for p in row) for row in px)
    def chunk(t, d):
        return struct.pack('>I', len(d)) + t + d + struct.pack('>I', zlib.crc32(t + d))
    return (b'\x89PNG\r\n\x1a\n'
            + chunk(b'IHDR', struct.pack('>IIBBBBB', w, h, 8, 2, 0, 0, 0))
            + chunk(b'IDAT', zlib.compress(raw)) + chunk(b'IEND', b''))

PNG = make_png()
(BASE / 'vision42.png').write_bytes(PNG)
B64 = base64.b64encode(PNG).decode()
Q = 'What number is shown in this image? Reply with only the digits, nothing else.'

def probe(prov_id, model):
    prov = CFG['providers'][prov_id]
    key = prov['apiKey']; base = prov['baseUrl']
    t0 = time.monotonic()
    try:
        if prov['api'] == 'anthropic-messages':
            r = requests.post(base + '/v1/messages',
                headers={'x-api-key': key, 'anthropic-version': '2023-06-01',
                         'content-type': 'application/json'},
                json={'model': model, 'max_tokens': 2048,
                      'messages': [{'role': 'user', 'content': [
                          {'type': 'image', 'source': {'type': 'base64',
                           'media_type': 'image/png', 'data': B64}},
                          {'type': 'text', 'text': Q}]}]}, timeout=90)
            dt = time.monotonic() - t0
            if r.status_code != 200:
                return {'ok': False, 'status': r.status_code, 'err': r.text[:200], 's': round(dt, 1)}
            txt = ''.join(b.get('text', '') for b in r.json().get('content', []) if b.get('type') == 'text')
        else:
            r = requests.post(base + '/chat/completions',
                headers={'Authorization': 'Bearer ' + key, 'content-type': 'application/json'},
                json={'model': model, 'max_tokens': 2048,
                      'messages': [{'role': 'user', 'content': [
                          {'type': 'image_url', 'image_url': {'url': 'data:image/png;base64,' + B64}},
                          {'type': 'text', 'text': Q}]}]}, timeout=90)
            dt = time.monotonic() - t0
            if r.status_code != 200:
                return {'ok': False, 'status': r.status_code, 'err': r.text[:200], 's': round(dt, 1)}
            txt = r.json()['choices'][0]['message'].get('content') or ''
        return {'ok': True, 'answer': txt.strip()[:80], 'correct': '42' in txt, 's': round(dt, 1)}
    except Exception as e:
        return {'ok': False, 'err': str(e)[:200], 's': round(time.monotonic() - t0, 1)}

def main():
    out = []
    for prov in ('codefast-unlimited-anthropic', 'codefast-unlimited-openai'):
        for m in MODELS:
            r = probe(prov, m); r.update(provider=prov, model=m); out.append(r)
            print(prov.split('-')[-1], m, '->', json.dumps(r), flush=True)
    (BASE / 'results_vision.json').write_text(json.dumps(out, indent=1))
    print('VISION_DONE', flush=True)

if __name__ == '__main__':
    main()
