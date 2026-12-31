Created: 2026-12-29
Last edited: 2026-12-30

# Nuri binding evidence collector

Opt-in step of the model refresh (#416): collect bounded, attributable probe
records in the #382 (`scripts/nuri_binding_probe.py`) samples format, so the offline
verifier can tell which provider and wire model actually served each binding.
It is advisory only: it never edits the pool, disables a route, changes rescue,
updates model quality or starts a scheduled job.

The default is an offline preview. It reads a #382 dry-run plan
(`nuri-binding-evidence-v1`, `dry_run: true`), projects the calls and the cost
bound, prints a `preview_sha256`, calls nothing and writes only `--json-out`.

## Fixture run (offline)

```sh
python3 scripts/nuri_binding_collect.py \
  --plan scripts/fixtures/nuri_binding_collect/plan.json \
  --json-out /tmp/collect-preview.json
```

The fixture plan has four bindings: three are requestable and one
(`gamma_curated/delta-2`) has no catalog id to request. The preview reports
`projected_calls: 3`, `cost_bound_usd: null`, one projected row flagged
`attribution: catalog_id_differs` (`alpha_gateway/zorblatt-9`: its wire id
`zorblatt-9` differs from the catalog id `alpha_gateway/zorblatt-9` the router
is asked for) and a deterministic `preview_sha256`. The same command on a clean
checkout always prints the same hash.

## Opt-in procedure (live)

1. Build the plan: `scripts/nuri_model_coverage.py --endpoint-names`
   (#403) then `scripts/nuri_binding_probe.py --coverage … --json-out plan.json`
   (#382). No URL or credential comes from the plan; the model sent is the
   plan row's catalog id, which the `preview_sha256` covers.
2. Run the preview with the exact scope and limits of the intended run:

   ```sh
   python3 scripts/nuri_binding_collect.py --plan plan.json \
     --allow-binding alpha_gateway/talios-2 \
     --allow-binding alpha_gateway/zorblatt-9 \
     --max-calls 2 --deadline-seconds 120 --max-cost-usd 0.05 \
     --json-out /tmp/collect-preview.json
   ```

3. Read the projection: `projected`, `projected_calls`, `cost_bound_usd`,
   `funding` and every `attribution` / `requestable` note. `cost_bound_usd` is
   a **stop threshold, not a hard spend cap**: the run stops at the first call
   that pushes cumulative cost to or past it, so one call can overshoot the
   bound and the true spend is reported in the records. The `preview_sha256`
   covers the plan's snapshot digest, so a preview of one snapshot cannot
   confirm a live run on a different snapshot. Nothing has been called yet.
4. Run the same arguments plus `--live` and the
   `--preview-sha256` printed by step 2, with the operator's own router
   transport in the environment:

   ```sh
   export ROUTER_BASE_URL=http://127.0.0.1:8080   # https required off loopback
   export ROUTER_TOKEN=...                        # operator routing key, not in a file
   python3 scripts/nuri_binding_collect.py --plan plan.json \
     --allow-binding alpha_gateway/talios-2 \
     --allow-binding alpha_gateway/zorblatt-9 \
     --max-calls 2 --deadline-seconds 120 --max-cost-usd 0.05 \
     --live --preview-sha256 <sha from step 2> --json-out /tmp/samples.json
   ```

   Live mode is refused (exit `1`, nothing called, nothing written) when
   `--live`, `--allow-binding`, `--max-calls`, `--deadline-seconds`,
   `--max-cost-usd`, `--preview-sha256`, `ROUTER_BASE_URL` or `ROUTER_TOKEN`
   is missing, when an allowed binding is not in the plan or has no catalog id,
   when the preview hash does not match these arguments, when the URL is not an
   origin, or when plain http is used off loopback.
5. Verify the records offline once #382/#415 is merged:

   ```sh
   python3 scripts/nuri_binding_probe.py --coverage coverage.json \
     --samples /tmp/samples.json --json-out /tmp/evidence.json
   ```

   Several runs (for example an outage and a later recovery) are verified
   together by concatenating their `samples` lists into one file; the verifier
   takes the latest record per binding and keeps earlier ones as history.

## What the collector sends, reads and records

- Transport: exactly one `POST {ROUTER_BASE_URL}/v1/chat/completions` per
  allowed binding, non-streaming, `max_tokens: 16`, a one-word prompt, the
  binding's catalog id in `model` and `x-weave-allowed-models`, and the single
  `ROUTER_TOKEN` in `Authorization`. Redirects are refused, the response read
  is capped at 64 KiB, and no provider or installation credential is read or
  sent.
- Attribution: `served` is copied verbatim from the `x-router-provider` and
  `x-router-model` response headers, or is `null` when either is missing.
  Rescue may substitute another route, and the router headers name the route
  that answered, not the one requested. The collector never infers a route from
  the request, a catalog alias or a 200; it only records the headers. Exact
  service is therefore decided later by the verifier's comparison.
- Record fields: `binding`, `snapshot_sha256`, `generated_at` (UTC),
  `http`, `latency_ms`, `served`, `empty` (HTTP 200 without non-blank string
  answer text, else `null`; a truthy non-string `content`, `reasoning` or
  `reasoning_content` value is not answer text and reads as `empty: true`) and
  `error_class` (`timeout` or `null` only). No token and no request or
  response content is stored.
- Stop conditions (records made before the stop are kept, exit `0`):
  `payment_required` on the first 402, `spend_unknown` when a 200 has no valid
  `x-router-cost-usd`, `max_cost` when the cumulative cost reaches the cap,
  `max_calls`, `deadline`, `cancelled` or `completed`. An interrupt (Ctrl-C)
  stops probing further bindings, writes the records already made and exits `0`
  with `stopped_because: cancelled`, exactly like the other bounded stops; the
  interrupted probe itself leaves no record, and a malformed plan row (a
  non-object row or a non-object `requested` field) is refused as an input
  error before anything is called. A 429 or 5xx is recorded and the run
  continues to the next allowed binding. `max_cost` is a **stop threshold, not
  a hard spend cap**: cumulative spend is checked after each 200, so the single
  call that reaches the threshold is itself paid for and can push total spend
  past the cap. The records report the true cumulative spend (which may exceed
  the cap); they never clamp it to the cap.

## Limitations

- Funding is the router's decision for the operator routing key; this collector
  cannot pin a binding's funding source, only bound spend with `--max-cost-usd`
  and stop at the first 402 or unknown cost. It never adds a credential or
  falls back to a paid endpoint on its own.
- The collector cannot force a single binding either. `x-weave-allowed-models`
  narrows the request, but rescue can still serve another provider or model.
  The answering route is recorded as-is, not hidden: the verifier reports
  `fallback` when another provider answers, and `identity_mismatch` when the
  same provider returns a different response id that no trusted attestation
  ties to the requested one.
- `x-router-model` is the router's catalog model id. A binding whose wire id
  differs from its catalog id (the `catalog_id_differs` preview row) cannot
  read `served` through the router; the verifier reports `identity_mismatch`
  unless a trusted attestation proves that exact alias. The collector does not
  rewrite the header to the wire id.
- Every connection failure is recorded as HTTP 0 with `error_class: null`,
  which the #382 verifier reads as `timeout`; a refused connection is not
  distinguishable in that vocabulary.
- The per-probe timeout is a **per-socket-operation** read timeout, capped at
  60 s and additionally narrowed to the deadline time still remaining
  (`min(60, deadline - elapsed)`). It bounds a single socket read, not the whole
  run's wall clock. The `--deadline-seconds` wall-clock deadline is checked
  *between* probes, so a probe that starts just before the deadline may keep a
  socket read open for its full per-call timeout and overrun the deadline by up
  to that per-call timeout (at most 60 s). Neither bound is a strict upper
  limit on total wall-clock time.

## Tests

```sh
python3 -m unittest scripts/test_nuri_binding_collect.py
```

The test module blocks `socket.getaddrinfo` and `socket.create_connection` in
every test and drives the collector through an injected fake transport with a
fake clock, so no test reaches a provider or the router. Three integration
tests feed collected records through `scripts/nuri_binding_probe.py` when the
#382/#415 verifier is on the branch, and skip otherwise.
