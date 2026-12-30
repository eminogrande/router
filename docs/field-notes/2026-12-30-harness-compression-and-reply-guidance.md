Created: 2026-12-30
Last edited: 2026-12-30

# Field note: harness shape, reversible compression and reply guidance

Observations dated 2026-12-30. Scope is one clean loopback recovery check across
two coding clients, one reversible compression pass over nine synthetic tool
outputs, and one small direct reply-guidance run. Nothing was deployed by this
note, no flag default changed and no live route was observed.

## Summary

Three small checks with one shared lesson. The client decides most of what a
request looks like before any model sees it. Compression that cannot restore the
exact original bytes is not safe to switch on. Reply guidance changes token
counts in both directions on a tiny sample, so it stays opt-in and off by
default.

Current state: 402-v0.3.46 was released on 2026-12-30 and is running. Reply
guidance was merged in [#459](https://github.com/eminogrande/router/pull/459)
(`b9aab33c0`) and ships opt-in and disabled by default. The fragments, the
surfaces they apply to and the skip rules are in
[REPLY_GUIDANCE.md](../REPLY_GUIDANCE.md).

## 1. Harness shape on a clean recovery

A clean loopback setup with a missing file in the working directory, asking the
agent to recover. Each client ran two mock examples twice, with a mock model
choosing the tool steps. Every client passed both examples on both runs.

| Client | Version | Examples passed | Tools declared | Request body bytes per recovery |
| --- | --- | --- | ---: | ---: |
| Pi | 1.12.0 | both, twice each | 4 | 17,628 |
| Codex | 0.180.0 | both, twice each | 8 | 114,029 |

Bytes are summed across the three requests of one recovery. The two clients
declare different tool sets and instruction prefixes, so the byte difference
describes client shape and says nothing about models or speed. The check is not
committed as a fixture because it depends on installed client versions and a
mock model.

## 2. Reversible repeat-line compression

A compression pass replaces each run of identical consecutive lines with one
line plus a count, and restores the exact original bytes on the way back. It was
applied to the nine synthetic tool outputs in
`bench/nuri/tool_output_compress/fixtures.py`.

| Measure | Value |
| --- | ---: |
| Input bytes, nine fixtures | 112,707 |
| Output bytes after the pass | 106,705 |
| Bytes saved | 6,002 (5.3%) |
| Fixtures changed | 1 of 9 |

Only `repeated_block_with_last_warning` contains consecutive repeated lines, so
only it changed. The other eight are byte-identical after the pass. The
committed lossy benchmark on the same fixtures shows why reversibility matters.
The official RTK log filter cuts 61.3% of tokens and drops a unique marker on 3
of 9 fixtures. The error-only filter cuts 49.3% and drops markers on 4 of 9.
Headroom cuts 55.2% and drops markers on 2 of 9. The 9Router port cuts 5.9% and
drops the second pytest failure name on 1 of 9. The aggregates in
[RESULTS.md](../../bench/nuri/tool_output_compress/evidence/RESULTS.md) were
re-read and match. Those are input savings that delete content
([#458](https://github.com/eminogrande/router/pull/458), offline only).

Safe repetition, for anyone re-running this:

1. Use the committed fixtures. Never a transcript or a real tool result.
2. Count bytes before and after, and run the restore step. The restored bytes
   must equal the input. If they do not, the pass is not reversible and the
   result is discarded.
3. Report which fixtures changed. A pass that changes nothing is a no-op and is
   reported as such, never as a saving.
4. Keep tool ids, tool-call arguments and JSON byte-exact.
5. Compress once, at one layer, and keep the original for the retry path.

## 3. Reply guidance fragments

Sixty direct Chat calls went to two included models (GLM-5.4 and Qwen4 Max),
over six synthetic tasks, with five arms per task: off, action-first, terse,
minimal changes and all three combined. Order was random within task and model.
The exact fragments were sent as direct Chat system messages, with no router or
harness in the path.

| Arm | Tasks passed (of 12) | Total tokens on matched successes vs off | Matched pairs |
| --- | ---: | ---: | ---: |
| off | 9 | - | 12 |
| action-first | 9 | +1.6% | 9 |
| terse | 9 | -22.1% | 8 |
| minimal changes | 9 | +11.9% | 9 |
| combined | 9 | +24.2% | 9 |

Terse saved 444 tokens net. One handoff case alone saved 453, so the other seven
matched pairs sum to +9. One 429 response counted as a failure with no retry.

On one of the original six cases, a text-only request to name the right
read-only tool scored 0/10 pooled across both models, including the off arm. A
follow-up scored 10/10 with the right tool and arguments and no execution, but
it changed both the prompt and the structure to a tool schema. Because two
things changed, that comparison cannot isolate an effect of guidance.

## Limitations

- Twelve tasks per arm and one run per arm. The token deltas turn on a single
  handoff case.
- Only two models and only the Chat surface. The same fragments also apply on
  Responses, Messages and Gemini outbound in the code, and those surfaces are
  unmeasured.
- The client check used two mock examples and a mock model, so it shows request
  shape only.
- The compression pass saved 5.3% on fixtures built to contain repeated lines.
  Real tool output may contain far fewer consecutive identical lines.
- Nothing here measures answer quality.

## Decision

- Reply guidance is opt-in and off by default. Off produces today's bytes
  exactly. See [REPLY_GUIDANCE.md](../REPLY_GUIDANCE.md).
- Lossy tool-output compression stays an offline benchmark
  ([#458](https://github.com/eminogrande/router/pull/458)). Any future
  integration must be reversible with a byte-exact restore, default off, and
  must keep the original for retries.
- Client byte shape is recorded as an observation and changes no routing,
  translation or limit decision.

## Reproduce offline

```sh
# compression benchmark: offline unit tests, no optional dependency, no network
python3 -m unittest discover -s bench/nuri/tool_output_compress/tests

# baseline byte total and which fixture carries consecutive repeats
python3 - <<'EOF'
import sys
sys.path.insert(0, "bench/nuri/tool_output_compress")
import fixtures
total = 0
for name, fixture in fixtures.build_fixtures().items():
    data = fixture["content"].encode()
    total += len(data)
    lines = data.split(b"\n")
    repeats = sum(1 for a, b in zip(lines, lines[1:]) if a == b and a)
    print(f"{len(data):6d} bytes  consecutive repeat lines {repeats:4d}  {name}")
print("total", total)
EOF

# reply guidance on a Go toolchain (not run for this note)
go test ./internal/translate ./internal/proxy -run ReplyGuidance -count=1
```

Checked on 2026-12-30 against `origin/paymentrequired`. The compression unit
tests passed and the snippet printed a total of 112,707 bytes with repeats only
in `repeated_block_with_last_warning`. The 106,705 figure is the recorded output
of the reversible pass, whose script is not committed. The Go test command is
listed for a toolchain that has Go, and was not run for this note.
