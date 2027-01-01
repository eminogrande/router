Created: 2027-01-01
Last edited: 2027-01-01

# 402 Auto weekly manual checklist

One weekly list of the core 402 Auto checks that still need a person. Automation proposes, measures and verifies; a
person reviews, approves spend, merges, releases and accepts live behavior. Implementation, review, tests and monitoring
ownership stays with the 402 Auto workers; this checklist only names the human gates and the evidence to read. It is the
weekly Auto slice of [CHORES.md](CHORES.md), not a replacement for it.

## Legend and drop rule

- `[automated: <target>]` — the named workflow, script or make target already produces the evidence. The weekly action
  is to read the latest run/report and act only when it is failed, missing, stale or blocked. The target never merges,
  tags, releases or authorizes promotion.
- `[manual]` — a person must inspect, decide, spend or approve. The exact command or inspection is given.
- Drop rule: remove a `[manual]` item only when a named automated target supplies equivalent evidence for the same
  decision, fresh and attributable, and the evidence is linked here. If the automation is missing, file one separate
  issue for the verified gap with an implementation owner; do not open a recurring issue for a check that is already
  automated. Keep the #387 frozen comparison as the baseline and record why refreshed evidence supports or rejects a
  change.

## 1. Discovery and lifecycle review

- [ ] [automated: .github/workflows/nuri-model-lifecycle.yml] Read the latest daily lifecycle run. It discovers twice,
  binds/measures/retires through one pull request and never merges
  ([nuri-model-lifecycle.yml:6,12,153](../.github/workflows/nuri-model-lifecycle.yml#L6)).
  Command: `gh run list --workflow nuri-model-lifecycle.yml --limit 5`.
- [ ] [manual] Review and merge the lifecycle pull request. Automation never merges, tags or releases
  ([CHORES.md:255-260](CHORES.md)). Command: `gh pr list --head model-lifecycle --base paymentrequired --state open`;
  for each PR `gh pr diff <number>`. Manually resolve unverified catalog changes, exact-revision folds across endpoints,
  and provider price/subscription-limit changes the actor missed; preserve provider reliability and funding. Re-run the
  checks from the PR before merging because a job-token PR starts no workflow run ([CHORES.md:294-295](CHORES.md)).
- [ ] [automated: scripts/nuri_refresh_checklist.py] Compose the eight refresh evidence files. Exit 0 only when all
  pass; 3 on review/failed/missing/stale ([nuri_refresh_checklist.py:24,42](../scripts/nuri_refresh_checklist.py#L24)).
  Command: `python3 scripts/nuri_refresh_checklist.py --discover /tmp/findings.json --normalize /tmp/coverage.json --reconcile /tmp/lifecycle.json --probe /tmp/probes.json --benchmark /tmp/evaluation.json --simulate /tmp/baseline.json --compare /tmp/metrics.json --publish /tmp/release.json --json-out /tmp/refresh-checklist.json --markdown-out /tmp/refresh-checklist.md`
  (producers and contracts: [NURI-REFRESH-CHECKLIST.md](NURI-REFRESH-CHECKLIST.md)). An omitted step is `missing`, never
  `pass`.
- [ ] [manual] Resolve every non-pass refresh step. Read the linked evidence; the checklist never binds, enables or
  promotes ([NURI-REFRESH-CHECKLIST.md](NURI-REFRESH-CHECKLIST.md)). For lifecycle PR blockage, supply the PR state:
  `gh pr view <number> --json number,state,isDraft,mergeable,statusCheckRollup,reviewDecision > /tmp/lifecycle-pr.json`
  and normalise it into the reconcile document as the `pull_request` block.
- [ ] [automated: scripts/nuri_chore_preflight.py] Confirm host maintenance reports are fresh. Command on the serving
  host: `python3 scripts/nuri_chore_preflight.py` ([MAINTENANCE-PREFLIGHT.md:14-30](MAINTENANCE-PREFLIGHT.md)).
- [ ] [manual] Recover any `missed`, `failed` or `missing_prerequisite` chore; the preflight cannot verify
  authentication, command execution or cron daemon health ([MAINTENANCE-PREFLIGHT.md:36](MAINTENANCE-PREFLIGHT.md)).

## 2. Catalog and scoring change evidence refresh

- [ ] [automated: scripts/nuri_model_coverage.py] Regenerate the coverage report from fresh discovery, catalog and an
  independent endpoint list. Command:
  `python3 scripts/nuri_model_coverage.py --findings /tmp/findings.json --catalog /tmp/catalog.json --expected-endpoints /tmp/deployment-endpoints.txt --endpoint-names --json-out /tmp/coverage.json`
  ([NURI-MODEL-COVERAGE.md:9-15](NURI-MODEL-COVERAGE.md)). Keep the named report local; it carries provider keys and
  upstream IDs.
- [ ] [manual] Maintain the independent endpoint list and resolve `needs_review`, `unpriced` and cross-endpoint folds.
  Inspect:
  `jq '[.offers[] | select(.outcome=="needs_review" or .outcome=="unpriced" or .outcome=="verified_fold") | {canonical_id,binding,outcome,reason,price_source}]' /tmp/coverage.json`.
  Compare provider pricing/subscription pages or console for changes the actor missed; a report alone never authorizes
  promotion ([NURI-MODEL-COVERAGE.md:15](NURI-MODEL-COVERAGE.md)).
- [ ] [automated: scripts/nuri_binding_probe.py] Verify per-binding samples against the coverage report. Command:
  `python3 scripts/nuri_binding_probe.py --coverage /tmp/coverage.json --samples /tmp/samples.json --json-out /tmp/probes.json`
  ([NURI-BINDING-PROBE.md](NURI-BINDING-PROBE.md)). A dry-run plan is never evidence.
- [ ] [manual] Authorize bounded live binding collection and accept attribution. Generate the dry-run plan
  (`python3 scripts/nuri_binding_probe.py --coverage /tmp/coverage.json --json-out /tmp/probe-plan.json`), preview, then
  run live only with an explicit allowlist, call/time/cost limits and the preview hash
  ([NURI-BINDING-COLLECT.md:32-70](NURI-BINDING-COLLECT.md)):
  `python3 scripts/nuri_binding_collect.py --plan /tmp/probe-plan.json --allow-binding <provider/upstream-id> --max-calls <n> --deadline-seconds <s> --max-cost-usd <usd> --live --preview-sha256 <sha> --json-out /tmp/samples.json`.
  For any `identity_mismatch`, verify the provider build/settings yourself before supplying `--attestations`; the tool
  cannot prove provenance ([NURI-BINDING-PROBE.md:95-109](NURI-BINDING-PROBE.md)).
- [ ] [automated: .github/workflows/nuri-measurement.yml] Read the weekly offline measurement checklist. Command:
  `gh run list --workflow nuri-measurement.yml --limit 5`; it runs `python3 bench/nuri/maintenance.py`
  ([nuri-measurement.yml:5,32](../.github/workflows/nuri-measurement.yml#L5)).
- [ ] [manual] Approve budget and run held-out evaluation for changed targets, then refresh coverage. Pick targets from
  the named coverage plan; run one `python3 bench/nuri/eval_model.py --model <target_id> --output /tmp/evaluation.json`
  per target (catalog-only targets need an evaluation-only `--config`), never `--all-enabled` for a per-target budget
  ([TOOL_COVERAGE.md:51](../bench/nuri/TOOL_COVERAGE.md), [NURI-MODEL-COVERAGE.md](NURI-MODEL-COVERAGE.md)). Re-run
  coverage with `--evaluation-report /tmp/evaluation.json`. Verify termination, the expected prompt set, independent
  judges and the actual binding; a grade is not endpoint proof.
- [ ] [automated: bench/nuri/tool_coverage.py] Regenerate the tool-skill coverage gap. Command:
  `python3 bench/nuri/tool_coverage.py --json-out /tmp/tool-coverage.json --markdown-out /tmp/tool-coverage.md`
  ([TOOL_COVERAGE.md:60-69](../bench/nuri/TOOL_COVERAGE.md)).
- [ ] [manual] Wire `missing_coverage` into the weekly report and pick a target or record a deferred reason; this check
  cannot change serving, write skills or attest a binding ([TOOL_COVERAGE.md:67-69](../bench/nuri/TOOL_COVERAGE.md)).
- [ ] [manual] Refresh public-score inputs and review conflicts. Save the dated snapshot, freeze the catalog and
  assemble local evidence by hand (no exporter exists), then run
  `python3 bench/nuri/public_scores.py report --snapshot <dated.json> --catalog <catalog_frozen.json> --local-evidence <local.json> --out /tmp/public-scores`
  ([leaderboards/README.md:77-108](../bench/nuri/leaderboards/README.md)). Flagged identities go to a human before any
  test; the priority list orders tests, it does not schedule them.
- [ ] [manual] Approve and run the #387 paired comparison window, then read the report. Freeze the plan first:
  `python3 bench/nuri/comparison_plan.py --baseline-model <pinned-open-model> --window-id <iso-week> --judge-version judge-v1 --harness-version harness-v1 --policy-revision <rev> --model-build <build> --json-out /tmp/comparison_plan.json`.
  A human approves the baseline, window, margins and spend cap; the operator harness runs the arms and assembles trial
  JSONL; then
  `python3 bench/nuri/paired_report.py --trials <trials.jsonl> --plan /tmp/comparison_plan.json --json-out /tmp/paired_report.json --markdown-out /tmp/paired_report.md`
  ([NURI-COMPARISON-PLAN.md:184-205](NURI-COMPARISON-PLAN.md), [NURI-PAIRED-REPORT.md:149-167](NURI-PAIRED-REPORT.md)).
  `promote_candidate` is not a promotion; exit 2 retains current routing.

## 3. Incremental release and live verification

- [ ] [manual] Cut the fork release only after review. `scripts/nuri-release.sh --dry-run`, read tag/title/notes, then
  `scripts/nuri-release.sh`; it tags, pushes only the tag and publishes the Release, never upstream
  ([CHORES.md:796-800](CHORES.md)). A docs-only round needs no release.
- [ ] [automated: .github/workflows/nuri-release.yml] Verify the signed build and attestation. Command:
  `gh run list --workflow nuri-release.yml --limit 5`; verify the archive without deploying with
  `python3 -I deploy/nuri/release.py`
  ([nuri-release.yml:29,116-126](../.github/workflows/nuri-release.yml#L29),
  [deploy/nuri/README.md:128-176](../deploy/nuri/README.md)).
- [ ] [automated: deploy/nuri/nuri-router-release.timer] Confirm the host updater is active and serving the verified
  revision. The timer runs about every five minutes and checks the image, `/readyz` and `/v1/version` over loopback and
  public HTTPS ([nuri-router-release.timer:6](../deploy/nuri/nuri-router-release.timer#L6),
  [release.py:183-188](../deploy/nuri/release.py#L183)). Command on the host:
  `systemctl list-timers nuri-router-release.timer`.
- [ ] [manual] Reconcile any pending rollout before resuming. `test ! -e /var/lib/nuri-router-release/pending.json`; if
  present, stop the timer, inspect the actual container and both endpoints, verify the sponsor is safe, and reconcile the
  live image with `current.json` before archiving the marker ([release.py:206](../deploy/nuri/release.py#L206),
  [deploy/nuri/README.md:329-337](../deploy/nuri/README.md)). Never assume a rollback succeeded.
- [ ] [manual] Approve any non-pool stack change. The updater refuses it without review; after reviewing the whole new
  stack, run once by hand `python3 -I /usr/local/libexec/nuri-router-release.py --apply --accept-stack`, then migrate the
  other services and resume the timer ([release.py:240-242](../deploy/nuri/release.py#L240),
  [deploy/nuri/README.md:321-327](../deploy/nuri/README.md)).
- [ ] [automated: .github/workflows/daily-router-test.yml] Read the daily live probe: a forced completion per enabled
  model, 20 route decisions, 10 Auto chats and the public p95 gate. Command:
  `gh run list --workflow daily-router-test.yml --limit 5`; download the report with
  `gh run download <run-id> -n nuri-daily-router-test -D /tmp/nuri-daily`
  ([daily-router-test.yml:26,54,64](../.github/workflows/daily-router-test.yml#L26)).
- [ ] [manual] Review daily-test skips, funding and provider reliability. Read `/tmp/nuri-daily/summary.md` for
  `skipped_unavailable` and `skipped_refusal_only`; read `/opt/nuri-router/reports/alerts/credit-watch.md` and the latest
  `hygiene-<date>.md` for exhausted/throttled providers and rejected subscription accounts
  ([CHORES.md:322-352](CHORES.md), [CHORES.md:642-681](CHORES.md)). The daily test cannot prove which binding served each
  Auto turn or that a rescue walk debited once.
- [ ] [automated: bench/nuri/auto_battery.py replay] Confirm the standing battery fixture and recorder still pass
  offline after a routing change. Command: `python3 bench/nuri/auto_battery.py replay`; unit tests:
  `python3 -m unittest discover -s bench/nuri/tests -p 'test_auto_battery.py' -v` ([AUTO_BATTERY.md](AUTO_BATTERY.md)).
  The replay proves the recorder and regression rule, never Auto itself, and is never a baseline. **Live.**
- [ ] [manual] Run the funded live battery and compare it to the previous live baseline. Once a release is serving,
  run `python3 bench/nuri/auto_battery.py run --serving-revision <tag>` with an Auto credential already in the
  environment, archive the report with its serving revision, then
  `python3 bench/nuri/auto_battery.py compare --baseline <prev-live.json> --current <new-live.json>`; exit 1 is a
  regression on some band ([AUTO_BATTERY.md](AUTO_BATTERY.md)). Approve the spend; the battery never runs live by
  itself, and a live baseline is **unverified** until the first run is recorded.
- [ ] [manual] Verify live served-model identity, fallback and rollback readiness beyond the automated gates. Inspect the
  latest `deploy-<date>-<short-sha>.md` and `weekly-summary-<iso-week>.md` for unverified checks and recording gaps;
  confirm the previous image `nuri-router-release:rollback` exists (`docker image inspect nuri-router-release:rollback`
  on the host) and that a bounded Auto session shows the expected served binding, fallback and exactly-once debit
  ([CHORES.md:807-862](CHORES.md), [release.py:247-254](../deploy/nuri/release.py#L247)). A green build is not evidence of
  serving, inference or payment ([deploy/nuri/README.md:341](../deploy/nuri/README.md)).
