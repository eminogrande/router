# Opt-in Pi route evidence for the Auto worker report (#434)

Standalone, measurement-only Pi extension that produces the per-turn rows the
offline attribution report (`bench/nuri/auto_worker_report.py`,
`nuri_auto_capture_v1`) expects — one opaque task key joined to the route the
router reported for each assistant turn, with **no conversation access**.

Nothing here changes Pi, the default 402 Router Pi plugin
(`clients/x402-pi-router`) or any other client. The extension is loaded
explicitly for one pilot worker process and is inert unless opted in.

## What it records, exactly

One JSON line per assistant turn, with only these fields:

`task_id`, `submission_revision`, `turn`, `status`, `decision`, `model`,
`provider`, `switch_reason`, `fallback_from`, `input_tokens`, `output_tokens`.

Sources:

- `after_provider_response` → HTTP `status` and the allowlisted headers
  `x-router-decision`, `x-router-model`, `x-router-provider`,
  `x-router-switch-reason`, `x-router-fallback-from`. No other header is read
  or dumped.
- `turn_end` → the assistant message's `role`, `stopReason` and Pi's own
  `usage.input` / `usage.output`. It never reads message content, prompts, tool
  output, session files or any other transcript.

Header values that are not contract labels (letters, digits and `. _ / : + @ -`,
≤128 chars, starting and ending alphanumeric) are dropped, never truncated, so
an odd header can never carry text into the report.

## What it does not claim

- A 2xx is **not** proof that a turn completed: if Pi's `stopReason` is not
  `stop`/`toolUse`/`length`, the row records `status: null` (unknown).
- A 2xx is **not** proof that no fallback happened: only explicit markers
  (`switch_reason`, `fallback_from`) are recorded; nothing is inferred from
  model or provider names.
- A retry in the same turn (a failed or unreadable attempt before a 2xx, or
  more than one 2xx) makes the turn unknown, never served.
- Outcomes are never produced here. Task rows (checks, fixes, elapsed, cost)
  are authored by the operator; the report decides outcome from them.

## Single-pilot usage

```sh
out="$(mktemp -t route-evidence.XXXXXX.jsonl)"
NURI_ROUTE_EVIDENCE_TASK="t-434-pilot" \
NURI_ROUTE_EVIDENCE_REVISION="r1" \
NURI_ROUTE_EVIDENCE_OUT="$out" \
pi -e ./bench/nuri/pi_route_evidence/extension.mjs <your normal pi args>
```

`NURI_ROUTE_EVIDENCE_FD=3` (an inherited fd ≥ 3) can replace `..._OUT` when the
caller wants a pipe instead of a file. Keep the worker's normal extensions:
`--no-extensions` would remove the router provider itself.

Then join the rows into a capture and run the existing report:

```sh
python3 bench/nuri/pi_route_evidence/assemble_capture.py \
  --evidence "$out" --tasks tasks.json --out capture.json
python3 bench/nuri/auto_worker_report.py --capture capture.json --json
rm -f "$out"
```

`tasks.json` is a JSON list of task rows (or `{"tasks": [...]}`) in the report's
own `tasks[]` shape — written by the operator from the pilot's own records.

## Configuration

| Variable | Meaning |
| --- | --- |
| `NURI_ROUTE_EVIDENCE_TASK` | Opaque local task key (contract label). Required. |
| `NURI_ROUTE_EVIDENCE_REVISION` | Submission revision label, e.g. `r1`. Required. |
| `NURI_ROUTE_EVIDENCE_OUT` | Caller-owned output file, appended as JSONL. |
| `NURI_ROUTE_EVIDENCE_FD` | Caller-owned inherited fd (≥ 3), used instead of `..._OUT`. |
| `NURI_ROUTE_EVIDENCE_ROLE` | `main` (default) or `subagent`; `subagent` disables capture. |
| `NURI_ROUTE_EVIDENCE_SINGLE_PROCESS` | `1` opts in explicitly to capturing inside a threaded orchestrator (see below). |

If none of these is set the extension registers no handlers and writes
nothing. If any is set but the rest is missing or invalid, it fails closed
(disable + one stderr line with a static reason; raw env values are never
echoed). A process started with `X402_PI_SUBAGENT=1` is disabled too, so a
subagent run can never be attributed to the main task key.

### Child-process guards (no capture collisions)

The evidence channel is per process: every process that inherits the opt-in
env would append its own turn rows to the same file and collide on the turn
index. The extension therefore fails closed for any process that is not the
one pilot worker:

- `X402_PI_SUBAGENT=1` — a subagent of the router plugin (`subagent_role`).
- `PI_SUBAGENT_CHILD` set — a child process of a subagent runner, which
  inherits the env from its parent (`subagent_child`).
- `T3CODE_THREAD_ID` set — a threaded orchestrator, where a nested child
  thread inherits the env from the parent thread (`nested_thread`). The
  documented single-process pilot (`pi -e ...` from a plain shell) has no
  thread marker and stays enabled; inside a thread, capture requires the
  explicit `NURI_ROUTE_EVIDENCE_SINGLE_PROCESS=1` opt-in, which the operator
  sets only when no other process can inherit the env.

## Privacy and retention

- Only the allowlisted fields above are written. The assembler refuses any
  evidence row carrying an extra key, so a stray field cannot reach a capture.
- Task rows are written in the report's own normalized shape: the capture is
  validated through `auto_worker_report.py`'s loader and the normalized rows
  are what gets written. An extra key inside `checks[]`/`fixes[]` (a prompt, a
  secret, a nested object) is dropped at every depth and never reaches the
  written capture.
- Output goes to a channel the caller owns and deletes; nothing is appended to
  a Pi session, written to a session log or stored in the repository.
- No network calls, no new dependencies: the extension uses only Pi's event
  API and `node:fs`; the assembler uses the Python standard library.

## Limits

- `after_provider_response` does not fire for errors inside an already started
  SSE stream or for WebSocket transports. Such a turn is recorded with
  `status: null` (unknown) — never assumed to have succeeded.
- `turn` counts assistant turns in this process, starting at 0, so one process
  per revision label. Two runs under the same `(task, revision)` would collide
  and the report rejects them; use a fresh revision label instead of merging.
- The extension is per process: load it only in the main worker. Subagent
  processes must not load it (they would need their own task key); the
  extension also fails closed by itself for a subagent child
  (`PI_SUBAGENT_CHILD`) and inside a threaded orchestrator
  (`T3CODE_THREAD_ID`, unless `NURI_ROUTE_EVIDENCE_SINGLE_PROCESS=1` is set
  explicitly), so an inherited env cannot produce colliding turn rows.

## Tests (offline, synthetic)

```sh
node --test bench/nuri/pi_route_evidence/test/*.test.mjs
python3 -m unittest discover -s bench/nuri/pi_route_evidence -p 'test_*.py'
```
