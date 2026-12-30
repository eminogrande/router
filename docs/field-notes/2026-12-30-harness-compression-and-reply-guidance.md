Created: 2026-12-30
Last edited: 2026-12-30

# Field note: harness shape, reversible compression and reply guidance

Observations dated 2026-12-30. Scope is one clean loopback recovery check across
two coding harnesses, one reversible compression pass over nine synthetic tool
outputs, and one small direct reply-guidance run. Nothing was deployed, no
flag default changed and no live route was observed.

## Summary

Three small checks that share one lesson. The harness decides most of what a
request looks like before any model sees it. Compression that cannot restore the
exact original bytes is not safe to switch on. Reply guidance fragments change
token counts in both directions on a tiny sample, so they stay opt-in.

## 1. Harness shape on a clean recovery

A fresh loopback setup with a missing file in the working directory, asking the
agent to recover. Each harness ran once with its own default tool set against
the same local endpoint.

| Harness | Version | Recovery | Request body bytes |
| --- | --- | --- | ---: |
| Pi | 1.12.0 | passed | 17,628 |
| Codex | 0.180.0 | passed | 114,029 |

Both recovered. The two requests carry the same task and differ in the tools
and instructions each harness adds by default, so Codex sent about 6.5 times as
many bytes. The byte ratio describes harness shape and says nothing about
models or speed. The check is not committed as a fixture because it depends on
installed harness versions.

## 2. Reversible repeat-line compression

A compression pass that replaces each run of identical consecutive lines with
one line plus a count, and restores the exact original bytes on the way back,
was applied to the nine synthetic tool outputs in
`bench/nuri/tool_output_compress/fixtures.py`.

| Measure | Value |
| --- | ---: |
| Input bytes, nine fixtures | 112,707 |
| Output bytes after the pass | 106,705 |
| Bytes saved | 6,002 (5.3%) |
| Fixtures changed | 1 of 9 |

Only `repeated_block_with_last_warning` contains consecutive repeated lines, so
only it changed. The other eight are byte-identical after the pass. The
committed lossy benchmark on the same fixtures shows why reversibility matters:
the official RTK log filter cuts 61.3% of tokens but drops a unique marker on 3
of 9 fixtures, the error-only filter drops markers on 4 of 9, Headroom drops
markers on 2 of 9 and the 9Router port drops the second pytest failure name on
1 of 9. Those are input savings that delete content. See
[RESULTS.md](../../bench/nuri/tool_output_compress/evidence/RESULTS.md) and
[#458](https://github.com/eminogrande/router/pull/458), which is offline only.

Safe repetition, for anyone re-running this:

1. Use the committed fixtures. Never a transcript or a real tool result.
2. Count bytes before and after, and run the restore step. The restored bytes
   must equal the input. If they do not, the pass is not reversible and the
   result is discarded.
3. Report which fixtures changed. A pass that changes nothing is a no-op and
   is reported as such, never as a saving.
4. Keep tool ids, tool-call arguments and JSON byte-exact.
5. Compress once, at one layer, and keep the original for the retry path.

## 3. Reply guidance fragments

Sixty direct Chat calls went to two included models (GLM-5.4 and Qwen4 Max),
over six synthetic tasks, with five arms per task: off, action-first, terse,
minimal changes and all three combined. Order was random within task and model.
The exact fragment text is in the proposal's `docs/REPLY_GUIDANCE.md`
([#459](https://github.com/eminogrande/router/pull/459)). No router or harness
was in the path.

| Arm | Tasks passed (of 12) | Total tokens on matched successes vs off | Matched pairs |
| --- | ---: | ---: | ---: |
| off | 9 | 0 | 12 |
| action-first | 9 | +1.6% | 9 |
| terse | 9 | -22.1% | 8 |
| minimal changes | 9 | +11.9% | 9 |
| combined | 9 | +24.2% | 9 |

Terse saved 444 tokens net across its matched pairs, and one handoff case alone
accounted for 453 of them. The other seven matched pairs sum to +9 tokens, so
the arm's saving rests on one case. One 429 counted as a failure with no retry. A separate
text-only check asked each model to name the right read-only tool and got 0 of
10 on both models, including the off arm. A follow-up with a changed prompt and
a structured tool schema got 10 of 10 with the correct tool and arguments, with
no execution. The prompt changed between the two checks, so that difference
supports no causal claim about guidance.

## Limitations

- Twelve tasks per arm and one run each. The token deltas are within the noise
  of a single handoff case.
- Only two models and only Chat. The fragments are also applied on Responses,
  Messages and Gemini outbound in the proposal, and those surfaces are
  unmeasured.
- The harness check used one task and one run per harness.
- The compression pass saved 5.3% on fixtures built to contain repeats. Real
  tool output may have far fewer consecutive identical lines.
- Nothing here measures answer quality.

## Decision

- Reply guidance stays operator-opt-in and off by default ([#459](https://github.com/eminogrande/router/pull/459)).
  Off produces today's bytes exactly.
- Lossy tool-output compression stays an offline benchmark
  ([#458](https://github.com/eminogrande/router/pull/458)). Any future
  integration must be reversible with a byte-exact restore, default off, and
  must keep the original for retries.
- Harness byte shape is recorded as an observation. It changes no routing,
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
```

On 2026-12-30 the 35 unit tests passed and the snippet printed a total of
112,707 bytes with repeats only in `repeated_block_with_last_warning`. The
106,705 figure is the recorded output of the reversible pass, whose script is
not committed. The reply-guidance tests are on the #459 branch, which is not
merged, so they are not runnable from this checkout.
