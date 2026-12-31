# Recurring agent chores

This file is the complete, authoritative list of the recurring work around the router that is **not router code**, so
anyone can run the project without the original operator. Each chore below names its purpose, cadence, exact command or
agent prompt, definition of done and output location. A recurring task that is not listed here does not exist.

The router routes. Everything around it — error triage, pool measurement, retraining, latency, upstream sync and
contributions, comparison runs, credit and token hygiene, session forensics, release, deploy and reporting — is a
recurring **agent** task. Each chore is a prompt that `pi --print` runs against our own router on the production host,
unattended. There are two kinds:

- **Scheduled chores** run from `/etc/cron.d/nuri-chores` on the production host.
- **[Round chores](#round-chores)** run when a development round ends, by a person or a worker, in a fixed order:
  changelog, README and status board, release, deploy. They have no cron entry and no timeout.

Nothing in this file changes router code. The chores call the existing offline tools (`bench/nuri/eval_model.py`, the
scorer training scripts, `scripts/nuri-sync-upstream.sh`, `scripts/nuri-release.sh`, `docker compose`, read-only SQL)
and write reports. Only three chores may change a running service: **pool measurement** (measured profiles, and
`enabled` for a model that stopped answering), **retraining** (promote an artifact that passed every gate, or roll it
back when health drops) and **deploy** (a named commit, verified).

## Where things live on the host

| Path | Contents |
| --- | --- |
| `/opt/nuri-router` | Serving checkout, live pool config, training data, `reports/` |
| `/opt/nuri-router/reports/chores/<chore>-<date>.md` | One report per chore run |
| `/opt/nuri-router/reports/chore-<chore>.log` | Appended agent output, one file per chore |
| `/opt/nuri-router/reports/alerts/credit-watch.md` | Present only while a credit warning is open |
| `/opt/nuri-chores/prompts/` | The prompt files extracted from this document |
| `/opt/nuri-chores/state/<chore>.json` | What a chore already did, so a rerun repeats nothing |
| `/opt/nuri-chores/agent/` | Pi configuration for chores (points at the local router) |
| `/opt/nuri-chores/sync/` | Throwaway clone for upstream sync and pull-request work |
| `/opt/nuri-chores/ab/tasks/` | Comparison tasks: one prompt file per task plus the `go test` command that judges it |
| `/opt/nuri-chores/ab/scratch/` | Throwaway clones for the comparison's own arm |
| `/opt/nuri-router/reports/deploy-<date>-<sha>.md` | One deploy report per deploy, with the four health checks |
| `/opt/nuri-router/reports/releases.log` | One line per fork release: date, tag, commit, release URL |
| `/opt/nuri-router/reports/ab-<date>.json` | Raw per-task, per-arm comparison results |
| `/opt/nuri-router/training/ab-outcomes.jsonl` | Our comparison arm's outcomes only, for calibration |
| `/opt/nuri-router/history/` | Compose and pool snapshots; retraining rolls back to these |
| `/var/lock/weave-ab-box.lock` | One session at a time in the hosted Weave box |
| `/etc/cron.d/nuri-chores` | The schedule |

## The list

All times UTC. Round chores have no cron entry and no timeout; run them in the listed order at the end of a round. The
daily health test at 06:00 and the model discovery check at 04:40 stay plain cron jobs, not agents; the weekly summary
and the retraining rollback read the health test's reports.

| Chore | Cadence | Timeout | Output |
| --- | --- | --- | --- |
| [Error digest](#error-digest) | daily 01:10 | 40 min | `chores/error-digest-<date>.md` |
| [Model discovery](#model-discovery) (plain cron, not an agent) | daily 04:40 | — | `model-discovery-<date>.md` |
| [Model lifecycle actor](#model-lifecycle-actor) (GitHub Actions, not a host chore) | daily 05:30 and on demand | — | one pull request on `model-lifecycle` |
| [Credit watch](#credit-watch) | every 6 h at :20 | 20 min | `chores/credit-watch-<date>-<HH>Z.md`, `alerts/credit-watch.md` |
| [Pool measurement](#pool-measurement) | daily 02:15 | 60 min | `chores/pool-measure-<date>.md`, `measure-<date>.json` |
| [Retraining](#retraining) | Sundays 03:20 | 90 min | `chores/retrain-<date>.md` |
| [Route latency budget](#route-latency-budget) | daily 10:20 | 30 min | `chores/latency-budget-<date>.md` |
| [Upstream sync](#upstream-sync) | daily 07:10 | 90 min | `chores/upstream-sync-<date>.md` |
| [Upstream contribution](#upstream-contribution) | daily 08:20 | 60 min | `chores/pr-watch-<date>.md` |
| [Session forensics](#session-forensics) | daily 09:30 | 40 min | `chores/session-forensics-<date>.md` |
| [Comparison runs](#comparison-runs) | Saturdays 05:30 | 150 min | `chores/ab-<date>.md`, `ab-<date>.json` |
| [Account and token hygiene](#account-and-token-hygiene) | Sundays 05:30 | 30 min | `chores/hygiene-<date>.md` |
| [Weekly summary](#weekly-summary) | Mondays 10:05 | 30 min | `chores/weekly-summary-<iso-week>.md` |
| [Changelog](#changelog) | end of every round | — | `docs/NURI-CHANGELOG.md` |
| [README and status board](#readme-and-status-board) | end of every round that changed something | — | `README.md`, `docs/STATUS.md` |
| [Fork release](#fork-release) | end of every meaningful round | — | tag `402-v*`, GitHub Release, `releases.log` |
| [Deploy and verify](#deploy-and-verify) | after a release, or a round that changed serving code or config | — | `deploy-<date>-<sha>.md` |
| Daily health test (plain cron, not an agent) | daily 06:00 | — | `reports/<date>.md`, `reports/<date>.json` |

## Rules every chore follows

These rules are installed as `/opt/nuri-chores/prompts/_common.md` and prepended to every chore prompt.

<!-- prompt:_common -->
# Nuri chore agent: rules for every run

You are a recurring chore agent on the production 402 Router host. You run unattended through `pi --print`; nobody
will answer a question. Decide, act within these rules, write the report, stop.

- Date: run `date -u +%F` (and `date -u +%H` where the prompt asks for an hour) and use it for every dated file. UTC only.
- Paths: router root `/opt/nuri-router`; chore reports `/opt/nuri-router/reports/chores/`; chore state
  `/opt/nuri-chores/state/`; your scratch space `/opt/nuri-chores/tmp/`. Create missing directories.
- Secrets: never print, copy, log or commit secrets, API keys, tokens, key hashes, payment signatures or full request
  bodies. Source `/opt/nuri-router/.env.prod` into the current shell when a step needs a variable; never echo its values.
- Production data: SQL is read-only. Run every query as
  `docker exec nuri-router-postgres-1 psql -q -U router -d router -c "BEGIN READ ONLY; <sql>; COMMIT;"`.
  Never read the `user_prompt`, `embed_input` or `context_snapshot` columns. Never write to the database.
- Production services: never restart, redeploy, rebuild or recreate a container and never edit serving code, except
  the one step a chore prompt explicitly allows.
- Hosted Weave box: work sent to `weave-ab-box` follows [the delegation section](#delegating-work-to-the-hosted-weave-box):
  one session at a time behind `/var/lock/weave-ab-box.lock`, the unchanged prompt file and the same flags as our arm,
  scratch clones only, no credentials of ours. Nothing it produces becomes a training row or a judge label, and only
  our own arm's outcomes are kept for calibration.
- Git: never force-push and never push to the upstream repository. Push only where the chore prompt allows it.
- Public repository: no customer, company or person names and no private identifiers in anything you write.
- Idempotent: a second run with the same inputs must change nothing and must not repeat an external write. Write each
  report to a temporary file and `mv` it into place. Keep the chore's state file so the next run knows what is done.
- GitHub: if `gh auth status` fails, do not guess or borrow a credential. Put the exact issue, comment or pull-request
  text you would have posted into the report under "Ready to post" and say that writes were skipped.
- Report: the chore prompt names the file. Keep it under 40 lines: one-line result, what ran, findings with numbers,
  follow-ups. Say plainly what did not run and why. A round chore that names no report file reports in its final
  message only; it is done when its named output exists (a commit, a tag, a release, a passing deploy check).
- Your final message must be the report body.
<!-- /prompt:_common -->

## Error digest

**Purpose.** Turn the router's recent errors into a short grouped list, keep one issue per group current and move the
top signature towards a fix.
**Done.** Every group has counts and either a linked issue or ready-to-post text, and the top signature has a branch
with a regression test or a written fix plan; a rerun with no new rows reports "no new errors" and posts nothing.

<!-- prompt:error-digest -->
# Chore: error digest (daily)

Purpose: turn the router's recent errors into a short grouped list, keep one issue per group current and move the top
signature towards a fix.

Window: the 24 hours ending now, always. The durable error journal is authoritative: read
`router.nuri_error_events` (`occurred_at`, `request_id`, `session_key`, `ingress`, `requested_model`, `routed_model`,
`provider`, `error_class`, `failure_owner`, `upstream_status`, `client_saw`, `duration_ms`, `message`, `signature`,
`origin`) in a read-only transaction. Also run the existing journal renderer inside the server container for a
cross-check, with GitHub writes disabled: `docker exec nuri-router-server-1 /nuri-error-digest --since <start> --until
<end> --out - --github-repo ''`. Scan `docker logs --since 24h nuri-router-server-1` only for journal/render failures,
stripping anything that looks like a key or a body. Never use telemetry as the primary error source.
State: `/opt/nuri-chores/state/error-digest.json` maps each journal signature to its issue number, the count at the last
comment, and the time of that comment.

1. Group by the journal's `signature`; describe each group by class, provider, routed model and status. Drop groups with
   fewer than 3 events unless the class is `upstream_5xx`, `rate_limited`, `timeout`, or an `upstream_4xx` with status
   402. Use `origin` and the renderer output to include JSONL-fallback events without double-counting signatures.
2. Per group give: count, client-visible count, first and last seen, affected sessions, and the most likely cause from
   `failure_owner`, status and the safe journal message. Write "unknown" when the data does not support a cause.
   Add a provider-health section: one line per provider that served or failed a turn in the window, with its counts by
   `error_class`. Flag a lane as blocked when its only errors are `auth_rejected` at status 403 or an upstream billing
   block, and as unhealthy when `upstream_5xx` or `timeout` dominates. List the CodeFast lanes explicitly (unlimited
   OpenAI, unlimited Anthropic, PAYG OpenAI, PAYG Anthropic, nova, codex) so a wallet or package block is visible
   before it wastes a retry. Read-only; never probe upstream or change eligibility.
3. Keep issues current: one issue per signature in `eminogrande/router`, label `error-digest`, title
   `Error digest: <class> on <provider>/<model> [<first 8 signature characters>]`. Open one when no open issue with
   that signature marker exists. When one exists, comment only if the count is at least 1.25 times the count at the
   last comment, or the last comment is older than 7 days; otherwise write nothing. Record issue number, count and
   comment time in state.
4. Fix the top signature: the group with the most client-visible events, skipping one that already has a merged fix.
   Read its issue and the code path the journal points at (`failure_owner`, ingress, translation, dispatch). In
   `/opt/nuri-chores/sync` on branch `fix/<first 8 signature characters>`, write a failing regression test from the
   journal row's safe fields, make the smallest change that passes it, run the touched packages' tests and push the
   branch with a pull request on `eminogrande/router` that names the signature, the counts and the test. Without write
   access, put the patch and the pull-request text under "Ready to post". If the cause is unknown or the fix is not
   small, comment the diagnosis and the next experiment on the issue instead. Record the branch in state so the next
   run continues the same fix. Never change serving code on the host: the deploy chore ships a merged fix.
5. Write the report and save the state.

Done: every group has counts and either a linked issue or ready-to-post text, and the top signature has a branch with
a regression test or a written fix plan; a rerun with the same data opens no issue, posts no comment and leaves the
report unchanged apart from the window's end time.
Output: `/opt/nuri-router/reports/chores/error-digest-<date>.md`; state `/opt/nuri-chores/state/error-digest.json`.
<!-- /prompt:error-digest -->

## Model discovery

**Purpose.** Notice, without anyone watching by hand, that a provider added or dropped a model, and say so in a fork
issue.
**Done.** Every configured provider was asked for its advertised model list, the three sets are in the report, and each
non-empty set has an issue in `eminogrande/router` that a repeat run updates instead of filing again.

This one is a plain cron job, not an agent: the comparison is mechanical and read-only. It runs
`/usr/local/sbin/nuri-model-discovery`, which is `scripts/nuri-model-discovery.sh` from the serving checkout. The
wrapper runs `/model-discovery` inside the server container and writes
`/opt/nuri-router/reports/model-discovery-<date>.md`. The check never edits the catalog and never edits the pool;
adding a binding, measuring a model and admitting it to the pool are separate work.

The router owns the provider credentials, so the check asks the router instead of the providers directly: the binary
calls the router's `GET /internal/v1/model-discovery`, which lists each provider registered with a deployment credential
through the router's own provider clients and returns the advertised ids with the price the provider publishes when it
publishes one. Nothing else in the router changed. The route exists only when `ROUTER_INTERNAL_SERVICE_TOKEN` is set in
the serving environment; without it the internal routes are unregistered and the check fails with a clear message. The
route never returns a credential, a base URL or an upstream body.

Install the wrapper once per host:

```sh
install -m 0755 /opt/nuri-router/scripts/nuri-model-discovery.sh /usr/local/sbin/nuri-model-discovery
```

The report carries three sets per provider: models the catalog binds and the provider offers, models the provider
offers that no binding covers (with the nearest catalog id and the advertised price when there is one), and bindings
the provider no longer offers. At most two issues are filed:

- `[model-discovery] Models offered without a catalog binding`
- `[model-discovery] Catalog bindings the providers no longer offer`

Each issue is updated in place while it is open, closed automatically when its set is empty, and refiled only when its
content differs from the last closed issue, so a repeat run never files the same issue twice. Both bodies are a pure
function of the findings; the run time lives in the report, not in the issue.

A provider is checked when the serving environment gives it a deployment credential; the router reports only those.
The provider list is therefore the operator's only input: add a provider by configuring its credential, remove one by
unsetting it. `NURI_DISCOVERY_PROVIDERS` narrows a run to named providers and fails when one of them is not configured
on the router.

Run it on demand with the same command the cron entry uses, or with GitHub writes disabled:

```sh
/usr/local/sbin/nuri-model-discovery
docker exec nuri-router-server-1 /model-discovery --out - --router-url http://127.0.0.1:8080 --github-repo ''
```

The check exits non-zero when a provider's listing fails (for example an expired credential), so a broken check is
visible in the cron mail and the log instead of silently missing new models. A provider that does not publish a model
list is reported as unsupported, not as a failure.

Environment: `ROUTER_INTERNAL_SERVICE_TOKEN` must be set in the serving environment (the router authenticates the
check with it); `GITHUB_TOKEN` (or the root-only `NURI_GITHUB_TOKEN_FILE`, default `/root/.nuri-github-token`) enables
issue filing; `NURI_DISCOVERY_REPO` selects the repository and disables filing when empty; `NURI_DISCOVERY_PROVIDERS`
scopes the run; `NURI_REPORTS_DIR` moves the report.

### Check image capability before a catalog update

Run this offline after changing providers, folding aliases or updating a model build.
Set the count to the number of images in the task. This reads the checkout and does
not need a key, call a provider or change routing.

```sh
work=$(mktemp -d)
go run ./cmd/model-discovery --catalog-json "$work/catalog.json" --check-images 1
python3 - "$work/catalog.json" <<'PY'
import json, sys
with open(sys.argv[1]) as source:
    snapshot = json.load(source)
print(snapshot["image_check"])
for model in snapshot["models"]:
    for binding in model["bindings"]:
        print(model["id"], binding["provider"], binding["upstream_id"],
              binding["image_check"], binding.get("max_images_per_request", "no recorded limit"))
PY
```

The check covers all catalog bindings, including ones only available with an explicit
request or a particular plan. Omitting `--check-images` preserves the usual export.

- `unsupported` means the catalog explicitly marks the model as unable to read images.
- `over_limit` means the request exceeds this binding's image limit. Another binding
  for the same model can have a different limit.
- `unverified` means no recorded constraint rules the binding out. The model's
  `image_input` is `unknown`. An absent limit gives no evidence of unlimited support.

A model counts once in `blocked_models` when no binding passes these static checks.
All other models count once in `unverified_models`. Check the caller's access separately.
Before claiming support, verify a synthetic image reached the actual serving provider
and that the answer depends on its contents. Record a fallback success against the route
that answered. Never remove the image to obtain a successful status.

## Model lifecycle actor

**Purpose.** Turn what discovery found into a pull request that binds a new model, measures what the router can already
serve, offers it in the pool and retires what a provider dropped, with nobody present.
**Done.** One pull request against `paymentrequired` on the branch `model-lifecycle` carries the catalog data, the pool
rows and the regenerated price artifacts, or the run reports that there was nothing to change. The job never merges,
tags or releases.

`.github/workflows/nuri-model-lifecycle.yml` runs daily at 05:30 UTC, on demand and after a published release. It runs
`cmd/model-discovery --json` twice, two minutes apart, against `https://auto.paymentrequired.com` with the repository
secret `NURI_INTERNAL_SERVICE_TOKEN`, so the labelled discovery issues are filed or updated from GitHub as well.
After a release the workflow ends at discovery. It does not receive the operator key, run inference or open a lifecycle PR.
Only the scheduled and manually dispatched runs proceed to `scripts/nuri_model_lifecycle.py` with the operator key.
Those runs can spend money. For a capped pilot, use the [offline checklist](NURI-REFRESH-CHECKLIST.md) and review
the call and cost limits separately. The actor performs these steps:

- **Bind.** Every model a followed provider advertises without a binding gets the advertised upstream id. A model the
  catalog already knows gains a `ProviderBinding`; an unknown id becomes an untiered row
  in the generated `internal/router/catalog/catalog_discovered.go`, which is the only catalog file the actor writes.
  An untiered row is not an auto-router target, so nothing routes to it before a measurement. Same-model ids fold into
  one candidate by the rules below. The price is the provider's published price; when the provider publishes none, the
  id inherits the price of the same provider's nearest bound model for that identity and the report marks it
  `estimated`. A price is never taken from another provider, and an id with neither a published nor an inheritable
  price stays out. Every advertised model is bound in the same run, with no cap on new rows
  under the standing authorisation of #279.
- **Measure and offer.** Every model the running router already serves is measured through
  `bench/nuri/eval_model.py` under the standing authorisation of #279 (no budget, no model limit and no daily cap),
  and joins `config/nuri-models.yaml` with its measured skills, capability, a difficulty centre computed from the
  labelled holdout prompts and the catalog price; a measured discovered row also becomes an `HMMTarget`. A
  brand-new model is not measurable until its binding is released, so a later run measures it.
- **Retire.** A binding a provider dropped in both listings is removed from the catalog when another binding remains,
  and its pool row goes. The last binding of a model is left for a person; only the pool row is removed.

The followed providers are every provider in the findings whose listing is `listed`, except OpenRouter, which the
operator drops because it resells every model it can reach. `--providers` is an optional allowlist; the workflow
passes the repository variable `NURI_LIFECYCLE_PROVIDERS` through it, and an empty value follows every listed
provider. Measurement uses the
repository secret `NURI_OPERATOR_TOKEN`. The run checks its own change (gofmt, the secret scan, `go build ./...`,
`go vet`, the catalog and discovery tests, the actor's tests, the pool dry run and the scorer's pool loader) and opens
no pull request when a check fails. A pull request opened with the job's own token starts no workflow run, so re-run
the checks from the pull request before merging.

`cmd/model-discovery --catalog-json` writes the checkout's catalog (model ids, per-provider upstream ids and prices)
and the actor reads it with `--catalog`; without it the actor falls back to the findings, the generated catalog file
and the pool file.

### Same-model folding rules

The actor decides that two ids are the same model with generic rules, with no model or provider name in the code:

- a route wrapper prefix (`hf:`, `syn:`, `infinite:`, `accounts/<x>/models/`, any leading `token:`) and any vendor
  path prefix (`a/b/...`) are stripped for identity;
- variant suffixes after a colon (`:floor`, `:nitro`, `:batch`, `:tee`, `:free`, any `:x`) fold into the base id;
- a leading provider-alias token derived from the provider name (`codefast` for `codefast_*`) is stripped when at
  least 4 characters remain;
- a trailing version token (`-N`, `-N.N`, `-vN`) merges with the base only when the base id exists in the same run's
  advertised set or in the catalog;
- a trailing 4-digit build token (`-1017`, `-1214`) never merges: builds stay different models;
- two ids are one model when their compact forms (lowercase, separators removed) are equal, or when one is a suffix
  of the other and the extra leading part is a vendor token some catalog model id uses as a path prefix.

A folded id whose model the provider already binds adds no second binding; the report lists it under "Folded into an
existing binding".

Move a row out of `catalog_discovered.go` into the hand-written catalog only together with its removal there, or the
catalog's duplicate-ID test fails the next run.

## Credit watch

**Purpose.** Warn before a provider, a subscription account or the router's own balance runs out.
**Done.** Every configured provider has a status line, and every warning has an alert file.

<!-- prompt:credit-watch -->
# Chore: credit watch (every 6 hours)

Purpose: warn before a provider, a subscription account or the router's own balance runs out.

1. Router balances: read `router.organization_credit_balance`, `router.subscriber_credit_balance` and the last 24 hours
   of `router.organization_credit_ledger` debits. Report balance and 24-hour burn per organisation or subscriber,
   identified only by the first 8 characters of the SHA-256 of its id.
2. Per provider, over the last 24 hours of `router.model_router_request_telemetry`: turns, upstream 402 and 429 counts,
   `rate_limited` and `upstream_4xx` classes, and spend (`actual_input_cost_usd + actual_output_cost_usd`) grouped by
   `decision_provider`. A provider with any upstream 402 in the last 6 hours is "exhausted"; more than 5% 429 is
   "throttled".
3. Where a provider exposes a read-only balance or quota endpoint and its key is already in `.env.prod` (for example
   OpenRouter `GET https://openrouter.ai/api/v1/credits`), call it and report remaining credit. Do not call an endpoint
   you cannot identify from this repository or the provider's public documentation; write "no balance endpoint".
4. Subscription accounts: list rows of `router.model_router_subscription_accounts` whose `health_state` is not healthy
   or whose `credential_rejection_count` grew, by provider and hashed account id.
5. Warn when any of these hold: remaining credit below 5 USD; remaining credit below 3 days of the last 24-hour burn; a
   provider exhausted or throttled; a subscription account rejected. On a warning also write the same text to
   `/opt/nuri-router/reports/alerts/credit-watch.md` (overwrite) and, with GitHub write access, open or update one issue
   labelled `credit-watch`. With no warning, delete the alert file if it exists.

Done: every configured provider has a status line (balance, or "no balance endpoint" plus 24-hour error and spend
numbers), and each warning has an alert file.
Output: `/opt/nuri-router/reports/chores/credit-watch-<date>-<HH>Z.md`; alert
`/opt/nuri-router/reports/alerts/credit-watch.md`.
<!-- /prompt:credit-watch -->

## Pool measurement

**Purpose.** Probe every enabled model, disable one that has stopped answering, re-measure the pool and refresh the
measured profiles in the live pool config.
**Done.** Every enabled model was probed, has a fresh `measured` block stamped today or a stated reason, and every
model that failed three runs in a row is disabled; the live config still loads in the scorer.

<!-- prompt:pool-measure -->
# Chore: pool measurement (daily)

Purpose: probe every enabled model, disable one that has stopped answering, re-measure the pool and refresh the
measured profiles in `/opt/nuri-router/config/nuri-models.yaml`.

Do what steps 1 ("probe every enabled model") and 2 ("re-measure the pool") of
`/opt/nuri-router/auto-improve.sh` do, and nothing else from that script. Keep the same
`/opt/nuri-router/state/auto-improve.json` per-model keys (`fail_streak`, `pass_streak`, `auto_disabled`,
`disabled_at`, `reenabled_at`) so a model is never probed or disabled twice.

1. Probe: for every enabled model, plus every model this loop disabled, POST
   `http://127.0.0.1:8080/v1/chat/completions` with body
   `{"model":"<provider/model>","max_tokens":64,"messages":[{"role":"user","content":"Reply with the single word OK."}]}`,
   the operator token from `.env.prod` in the Authorization header and never printed, at most two attempts 5 seconds
   apart, timeout 120 seconds. A probe passes only on HTTP 200 with a non-empty answer. After three consecutive
   failing runs set `enabled: false` and `auto_disabled`; after three passing runs on a model this loop disabled, set
   `enabled: true` again. If the router is unreachable or every probe fails, treat it as infrastructure: change
   nothing and report it. Never disable a model that was disabled by hand.
2. Copy the config to a scratch file. Run
   `WEAVE_ROUTER_KEY="$NURI_OPERATOR_TOKEN" python3 /opt/nuri-router/bench/nuri/eval_model.py --all-enabled --url http://127.0.0.1:8080/v1/chat/completions --config <scratch> --update-config <scratch> --output /opt/nuri-router/reports/measure-<date>.json --limit 4 --concurrency 2 --timeout 120`
   with `.env.prod` sourced and the key never printed. Save the command's log next to the JSON.
3. Apply the script's acceptance rules: a model needs at least 3 successful samples and a quality above zero;
   refusal-only and unmeasured models keep their previous entry; speed scores are rewritten only when at least half of
   the enabled pool was measured.
4. Validate the candidate with `sidecars/nuri-scorer/capability_table.py`. Only then replace the live config
   atomically: write a temporary file in the same directory, keep the file mode, `mv` it into place.
5. Never change prices, providers, skills or the `routing:` block. `enabled` changes only through the probe rule of
   step 1; otherwise only the `measured` block and `speed_score` of a measured model may change.
6. Report which models were probed, which failed and which were disabled or re-enabled, then which models were
   measured, which kept their old profile and why, and quality, p50 and cost per measured model. If fewer than half of
   the enabled pool was measured, say so and list the failures.
7. Confirm the scorer still loads the pool: `docker exec nuri-router-nuri-scorer-1 python -c "import urllib.request; print(urllib.request.urlopen('http://127.0.0.1:8090/readyz', timeout=5).status)"`.

Done: every enabled model was probed and has a fresh `measured` block stamped today or is listed with the reason it
kept the old one, every model that failed three runs in a row is disabled, and the scorer still serves.
Begin the Markdown report with exactly `Result: ok` for a completed measurement with accepted samples
and a verified scorer, or `Result: failed` if blocked, unsuccessful or incomplete.
Output: `/opt/nuri-router/reports/chores/pool-measure-<date>.md`; raw `/opt/nuri-router/reports/measure-<date>.json`.
<!-- /prompt:pool-measure -->

## Retraining

**Purpose.** Train a new immutable artifact version, run the gate, promote only if it wins, roll back when health
drops.
**Done.** The served version is either unchanged with a stated reason, a new version that passed every gate and is
confirmed by the scorer's readiness output, or the previous version restored because the health rule fired.

<!-- prompt:retrain -->
# Chore: retraining (weekly)

Purpose: keep the difficulty model improving without ever serving a worse one. Train a new immutable artifact version,
run the promotion gate, promote only if it wins.

Do what steps 3 ("retrain into a new immutable artifact version") and 4 ("promote the candidate only when the gate
passes") of `/opt/nuri-router/auto-improve.sh` do, using the same `/opt/nuri-router/state/auto-improve.json` keys
(`consumed_labelled`, `pi_rows_digest`, `candidate_version`, `last_promote`) so nothing is ever trained twice. Do not
probe, measure, label or embed; the only rollback is the health rule below.

- If `candidate_version` names an artifact newer than the served `NURI_ARTIFACT_VERSION` in `.env.prod`
  and no labelled or Pi row changed since it was trained, do not train again: re-run the gate for that candidate.
- Otherwise train only when there are new labelled rows or a changed Pi-row file, and only into the next patch version.
  Artifact versions are immutable: never overwrite one.
- Gate: the 300-row holdout; the candidate's holdout MAE must beat both the served version and the bootstrap baseline;
  measured route p95 must be below 50 ms. Any missing input fails closed.
- Promote only when the gate passes: write `NURI_ARTIFACT_VERSION` into `.env.prod` (the release owns the Compose
  file; never edit it), recreate only the `nuri-scorer` service with the same compose command the script uses, which
  serves from the active release's stack, wait for the scorer to report the new artifact, and record `last_promote`.
  If it does not come up, restore the previous version into `.env.prod`, recreate the scorer again and report the
  rollback.
- After a promote, and on every run while `last_promote` is set, apply the script's health rule: when the newest daily
  health test report (`/opt/nuri-router/reports/<date>.json`) failed on or after the promote, or the scorer's
  `collapse_warning` was true on two consecutive days (`collapse_days` in the same state file, appended daily by the
  latency-budget chore), roll back to the snapshot `last_promote.snapshot` under `/opt/nuri-router/history/`: restore
  its compose file and pool config, recreate only `nuri-scorer`, wait for the previous `artifact_id`, record
  `last_rollback`. A missing snapshot is reported, not improvised around.
- Report rows used, artifact version, candidate and current MAE, baseline MAE, route p95, and the decision with its
  reason.

Done: the served version is either unchanged with a stated reason, a new version that passed every gate and is
confirmed by the scorer's readiness output, or the previous version restored because the health rule fired.
Begin the Markdown report with exactly `Result: ok` for a completed evaluation (including a candidate
rejected by a valid gate), `Result: no_new_data` if there was nothing to train or re-evaluate, or
`Result: failed` for blocked, unsuccessful or incomplete work.
Output: `/opt/nuri-router/reports/chores/retrain-<date>.md`.
<!-- /prompt:retrain -->

## Route latency budget

**Purpose.** Keep the router's own route p95 under the promotion threshold, so no retraining gate fails on latency and
every turn keeps a fast decision.
**Done.** "Within budget" with the numbers, or "over budget" with the top contributors and an open or updated issue.

<!-- prompt:latency-budget -->
# Chore: route latency budget (daily)

Purpose: keep the router's own route p95 under the promotion threshold. Budget: `NURI_PROMOTE_MAX_P95_MS`, default
50 ms, as `deploy/nuri/auto-improve.sh` defines it. The external daily test has a looser 300 ms limit; the budget here
is the stricter one.

1. Read-only SQL on `router.model_router_request_telemetry`, `span_type='router.upstream'`, `route_latency_ms` not
   null: p50, p95, max and row count over the last 24 hours and over the last 7 days; p95 per hour for the last 24
   hours; and the p95 plus the share of turns above the budget grouped by `decision_provider`, routed model and
   ingress.
2. Record the day's collapse flag: read the scorer's readiness
   (`docker exec nuri-router-nuri-scorer-1 python -c "import urllib.request; print(urllib.request.urlopen('http://127.0.0.1:8090/readyz', timeout=5).read().decode())"`)
   and append today to `collapse_days` in `/opt/nuri-router/state/auto-improve.json` when `collapse_warning` is true,
   or clear the list when it is false. Write only that key; the retraining chore reads it for its rollback rule.
3. Compare with the last report. p95 under budget, no hourly p95 above it and no rising 7-day trend: write "within
   budget" and stop. Otherwise name the three largest contributors by share of slow turns (provider, model, ingress),
   say whether the time is in scoring, embedding or the upstream call, and read today's error-digest and
   session-forensics reports for a cause. Write "unknown" when the data does not support one.
4. While the budget is exceeded, open or update one issue labelled `latency-budget` in `eminogrande/router` with the
   numbers, the contributors and the proposed fix; close it after two consecutive runs under budget. Never change
   serving code, config or containers here: a fix is a patch with a test on a branch, and the deploy chore ships it.
   State `/opt/nuri-chores/state/latency-budget.json` holds the issue number, the last p95 and the last verdict.

Done: "within budget" with the 24-hour and 7-day p50 and p95, or "over budget" with the top contributors, the cause
and an open or updated issue; `collapse_days` is current.
Output: `/opt/nuri-router/reports/chores/latency-budget-<date>.md`; state `/opt/nuri-chores/state/latency-budget.json`.
<!-- /prompt:latency-budget -->

## Upstream sync

**Purpose.** Keep `paymentrequired` current with upstream `main` without losing fork behaviour: merge, resolve
conflicts, run the checks.
**Done.** "Already in sync", or a merge commit on `chore/sync-<date>` that passed all checks, or a report naming the
conflict or the failing check.

<!-- prompt:upstream-sync -->
# Chore: upstream sync (daily)

Purpose: keep `paymentrequired` current with upstream `main` without losing fork behaviour. Merge, resolve conflicts,
run the checks.

Work only in `/opt/nuri-chores/sync`. Never touch the serving checkout at `/opt/nuri-router`. If that directory is not a
clone yet, create it: `git clone git@github.com:eminogrande/router.git /opt/nuri-chores/sync`, then
`git -C /opt/nuri-chores/sync remote add upstream https://github.com/weave-os/router.git`. Set a commit identity in
that clone only: `git -C /opt/nuri-chores/sync config user.name nuri-chore` and
`git -C /opt/nuri-chores/sync config user.email nuri-chore@localhost`.

1. Fetch the fork branch and `upstream/main`. If `upstream/main` is already an ancestor of `paymentrequired`, write
   "already in sync" and stop. If `/opt/nuri-chores/state/upstream-sync.json` records a `pending_push` entry whose
   merge commit still contains `upstream/main` and whose fork tip is an ancestor of the fetched `paymentrequired` tip,
   do not merge again: confirm the recorded branch exists and write the report from its recorded checks.
2. Run `scripts/nuri-sync-upstream.sh --dry-run --upstream-remote upstream --fork-remote origin` from the clone and
   read `docs/NURI-UPSTREAM-SYNC.md`.
3. Merge `upstream/main` into a local branch `chore/sync-<date>`. Resolve conflicts by the documented rule: fork
   behaviour wins, upstream structure and style are kept, fork-only paths and `README.md` keep the branch version, and
   no upstream security or credential-isolation rule is dropped. If a conflict cannot be resolved with confidence,
   abort the merge and report the paths.
4. Run the checks from the clone root: `go test ./...`, `/tmp/nuri-embed-bench/bin/pytest -q
   sidecars/nuri-scorer/tests/`, `make arch-ratchet BASE=upstream/main`, `git diff --check`. All must pass. A failed
   check means no commit and no push; report the failing check.
5. Commit with `git -c commit.gpgsign=false commit --no-edit` only after every check passed. Leave the commit on
   `chore/sync-<date>` and write its SHA in the report.
6. Push `chore/sync-<date>` to the fork only when the configured remote has write access. Otherwise write "tested merge
   waiting to be pushed" with the branch and SHA, and record the branch, SHA, fork tip, upstream tip and every check
   result in state under `pending_push`. Never force-push.

Done: "already in sync", or the previously recorded merge reported again, or a merge commit on `chore/sync-<date>`
that passed all checks, or a report naming the conflict or the failing check.
Output: `/opt/nuri-router/reports/chores/upstream-sync-<date>.md`.
<!-- /prompt:upstream-sync -->

## Upstream contribution

**Purpose.** Answer review comments on the fork's pull requests to upstream until they merge, and open pull requests
for upstream issues nobody has claimed yet.
**Done.** Every new review comment is answered or has ready-to-post text, every open pull request has a next step, and
at most two unclaimed issues have a pull request or a plan.

<!-- prompt:pr-watch -->
# Chore: upstream contribution (daily)

Purpose: keep the fork's pull requests to `weave-os/router` moving until they merge, and pick up upstream issues
nobody is working on. You run on our own router; the implementation work is done by you, here.

Read-only unless `gh auth status` succeeds. Upstream repository `weave-os/router`; fork `eminogrande/router`.

1. List open pull requests from the fork into upstream: `gh pr list --repo weave-os/router --author eminogrande --state open`, or the unauthenticated API
   (`GET /repos/weave-os/router/pulls?state=open`, keeping those whose head repository is `eminogrande/router`) when `gh`
   is not authenticated. That API allows 60 requests per hour without a token; if it is exhausted, say so and stop
   rather than retrying. For each pull request, list review comments and issue comments newer than the `last_seen`
   timestamp in `/opt/nuri-chores/state/pr-watch.json`.
2. For every unanswered review comment, decide whether it is a question, a requested change or a note. With write
   access: make the change on the pull-request branch in `/opt/nuri-chores/sync`, run `go build ./...` and the tests of
   the touched packages, push, and reply once. Without write access: write the exact reply text under "Ready to post".
   Never reply twice to the same comment id; record answered ids in state.
3. For each open pull request also record its merge state: failing checks get fixed the same way, a conflict gets
   rebased onto upstream `main`, an approved pull request with no review left is noted as "waiting for a maintainer"
   and never re-pinged more than once every 7 days, and a merged one is removed from state and reported as merged.
3. List upstream issues labelled `help wanted` or `good first issue` with no assignee and no linked pull request. For
   at most two per run, and only when the fix is small and understood, create branch `chore/issue-<number>` in
   `/opt/nuri-chores/sync`, implement the fix with one test, run the checks for the touched packages, and open the pull
   request from the fork when write access exists. Otherwise write a one-line plan under "Ready to post". Skip an issue
   already recorded in state. Skip anything that already has an open pull request from anyone, not only from us.
4. Report per pull request: state, checks, new comments, and what you did or drafted.

Done: every new review comment is answered or has ready-to-post text, every open pull request has a next step, and at
most two unclaimed issues have a pull request or a plan.
Output: `/opt/nuri-router/reports/chores/pr-watch-<date>.md`; state `/opt/nuri-chores/state/pr-watch.json`.
<!-- /prompt:pr-watch -->

## Session forensics

**Purpose.** Explain, in plain language, every session that went badly, so the cause is known without reading logs.
**Done.** Up to five sessions explained with cause and evidence, or "no session went badly in the window".

<!-- prompt:session-forensics -->
# Chore: session forensics (daily)

Purpose: explain, in plain language, every session that went badly in the last 24 hours, so the cause is known without
reading logs.

Select sessions from `router.model_router_request_telemetry` in the last 24 hours that show at least one of: an
`upstream_5xx`, `timeout` or `rate_limited` class; an upstream status of 402, 429 or 5xx; `failover_used`; three or more
turns with an error class; `client_canceled`; or cost per turn more than five times the 24-hour median. Rank by error
count, then cost. Explain at most five; list the rest as counts only.

For each: number of turns, models and providers served in order, pin changes (`router.session_pins.has_ever_switched`,
`turn_strikes`, `consecutive_upstream_errors`), where it went wrong (first bad turn: model, provider, class, status,
latency against the session median), what the router did next (failover, retry, pin change), and the most likely cause
with its evidence. Write "not enough data" when that is the case. Identify a session only by the first 8 characters of
the SHA-256 of its `session_key`.

State: `/opt/nuri-chores/state/session-forensics.json` maps the session hash to the last turn timestamp already
explained. Skip a session whose last turn is not newer than the recorded one.

Done: up to five sessions explained with cause and evidence, or "no session went badly in the window".
Output: `/opt/nuri-router/reports/chores/session-forensics-<date>.md`; state
`/opt/nuri-chores/state/session-forensics.json`.
<!-- /prompt:session-forensics -->

## Comparison runs

**Purpose.** Run the same tasks through our router and through the hosted Weave box on the VPS, and record who won and
why. Observational only: nothing the hosted box produces is ever trained on.
**Done.** Every task has both arms recorded, or a stated reason an arm did not run, and the report names a winner or
"tie" and why.

<!-- prompt:ab -->
# Chore: comparison runs (weekly)

Purpose: run the same tasks through our router and through the hosted Weave box on this VPS, and record who won and
why. Observational only: no hosted output becomes a training row or a judge label (see the standing rules in
`docs/ONBOARDING.md`).

Tasks: the fixed list in `/opt/nuri-chores/ab/tasks/`, one `<id>.md` per task holding the prompt and, in a fenced
block, the single `go test` command that judges it. Add a task by appending a file; never edit one that has already
run, so weeks stay comparable. Start from the eight Go engineering tasks of the last recorded A/B when the directory
is empty.

Per task, run both arms with the same prompt file, the same `pi --print` flags and tool set
(`--no-session --no-mcp --no-skills --no-extensions --no-approve --tools read,bash,edit,write,grep,find,ls`), a
600-second timeout and a fresh clone of the same commit of `paymentrequired`. The arms may run at the same time; each
arm runs one session at a time.

- Ours: `cd /opt/nuri-chores/ab/scratch/<id> && pi --print --agent-dir /opt/nuri-chores/agent --model nuri-router/auto <flags> @/opt/nuri-chores/ab/tasks/<id>.md`.
- Hosted Weave: as in [the delegation section](#delegating-work-to-the-hosted-weave-box) — `docker cp` the identical
  task file into `weave-ab-box`, then `timeout 600 flock -n /var/lock/weave-ab-box.lock docker exec weave-ab-box pi
  --print --model weave/auto <flags> @/tmp/<id>.md` inside its own fresh clone. If the lock is taken, wait up to
  600 seconds and retry once, then report "box busy".

Per task and arm record wall-clock seconds, timeout or not, the judge's `go test` result, diff lines and the models
served in order (ours from `router.model_router_request_telemetry` for the session, theirs from the box's session
event file). Write the raw rows to `/opt/nuri-router/reports/ab-<date>.json`.

Report: one row per task with both arms, totals, and the winner — passes first, wall clock second — plus "why": the
routed-model mix and the first visible difference (refusal, timeout, wrong edit, slower model). Write "too few tasks
for a quality claim" when the pass counts differ by one or fewer. Then append only our arm's outcomes to
`/opt/nuri-router/training/ab-outcomes.jsonl` for calibration; nothing of theirs leaves the report. Update fork issue
#17 with the round's result.

Done: every task has both arms recorded, or a stated reason an arm did not run, and the report names a winner or
"tie" and why.
Output: `/opt/nuri-router/reports/chores/ab-<date>.md`; raw `/opt/nuri-router/reports/ab-<date>.json`; our outcomes
`/opt/nuri-router/training/ab-outcomes.jsonl`.
<!-- /prompt:ab -->

## Account and token hygiene

**Purpose.** Review every account and credential that can spend money or serve traffic in our name, and revoke what is
leaked.
**Done.** Every active token and account has a verdict, every leak has a revocation and an issue, and nothing dormant
was revoked without the operator.

<!-- prompt:hygiene -->
# Chore: account and token hygiene (weekly)

Purpose: review every account and credential that can spend money or serve traffic in our name, and revoke what is
leaked. Read-only except the revocations in step 5.

1. Access tokens: `router.nuri_api_keys` (`id`, `name`, `key_prefix`, `request_count`, `created_at`, `revoked_at`),
   and `go run ./cmd/nuri-token list` from `/opt/nuri-router` with `ROUTER_URL=http://127.0.0.1:8080` and
   `ROUTER_INTERNAL_BEARER` sourced from `.env.prod`. Flag a token that is older than 30 days and never used, unused
   for 90 days, or named after no person or service known in state.
2. Router keys and issuers: active rows of `router.model_router_api_keys` (including scope `session_issuer`) and
   `router.upstream_gateway_issuers`, same flags. Report `key_prefix` only, never `key_hash`, `key_suffix` or a JWK
   private part.
3. Provider and subscription accounts: `router.model_router_subscription_accounts` by provider with `health_state` and
   `credential_rejection_count`, and the credential variable names present in `.env.prod` (names only, for example
   `grep -o '^[A-Z_]*KEY=' /opt/nuri-router/.env.prod`). Flag a rejected or unhealthy account, and a credential name
   no enabled model uses.
4. Leak scan: counts only, never the matched text — `docker logs --since 7d nuri-router-server-1
   nuri-router-nuri-scorer-1 2>&1 | grep -cE 'nuri_sk_[A-Za-z0-9]{8}|rk_[A-Za-z0-9]{8}|sk-[A-Za-z0-9]{20}'`, and the
   same patterns over the fork's issues, comments and pull-request bodies and over the last 100 commits of
   `paymentrequired` in `/opt/nuri-chores/sync`.
5. Act: a credential whose plaintext appears in a log, an issue or a commit is leaked. Revoke it now —
   `go run ./cmd/nuri-token revoke <id>` for an access token, the issuer `DELETE` of
   `docs/DELEGATED_SESSION_TOKENS.md` for a session issuer — then open one issue labelled `hygiene` saying which id
   was revoked and where it leaked, without the value. For a leaked provider key, write the rotation steps in the same
   issue; rotating a provider key is the operator's action. A merely dormant token is listed as "revoke?" for the
   operator: never revoke a credential someone may still use on your own.
6. State `/opt/nuri-chores/state/hygiene.json` holds the known token names, the flagged ids and the issues opened, so
   a rerun repeats nothing.

Done: every active token and account has a verdict (keep, flagged, revoked), every leak has a revocation and an issue,
and nothing dormant was revoked without the operator.
Output: `/opt/nuri-router/reports/chores/hygiene-<date>.md`; state `/opt/nuri-chores/state/hygiene.json`.
<!-- /prompt:hygiene -->

## Weekly summary

**Purpose.** One short report of what changed in the last seven days.
**Done.** A report under 30 lines that a reader can act on, with a one-line "needs attention" list at the top.

<!-- prompt:weekly-summary -->
# Chore: weekly summary (weekly)

Purpose: one short report of what changed in the last seven days.

Read: every report under `/opt/nuri-router/reports/chores/` and `/opt/nuri-router/reports/` dated in the last 7 days
(`auto-*.md`, `training-*.md`, `sync-*.md`, `measure-*.json` summaries, the daily test reports `<date>.md`,
`latency-budget-*.md`, `ab-*.md`, `ab-*.json`, `hygiene-*.md`, `deploy-*.md`, `releases.log`),
`git -C /opt/nuri-router log --since=7.days --oneline`, and `git -C /opt/nuri-chores/sync log --oneline` for the chore
branches. Compare `/opt/nuri-router/config/nuri-models.yaml` with the copy committed in `/opt/nuri-chores/sync` to list
measured-profile changes.

Write, in this order: served artifact version and whether it changed; pool changes (measured, disabled, enabled); route
p95 against the budget; error groups that appeared or disappeared, with counts, and the fix branches opened; credit
warnings; upstream sync state; pull requests and issues touched; the comparison result and why; sessions that went
badly and why; what was deployed and released; token and account actions; anything that failed or was skipped and
needs a person. No table longer than 8 rows, no raw logs, no secrets, no names.

Done: a report under 30 lines that a reader can act on, with a one-line "needs attention" list at the top (write "none"
when nothing does).
Output: `/opt/nuri-router/reports/chores/weekly-summary-<iso-week>.md`, where `<iso-week>` is `date -u +%G-W%V`
(overwritten within the same week).
<!-- /prompt:weekly-summary -->

## Round chores

No cron entry: a person or a worker runs these when a development round ends, in this order, with the same `pi --print`
command shape as the scheduled chores (or by hand, following the prompt). Each one is done when its named output
exists. Run 1 and 2 in the checkout that holds the round's commits on `paymentrequired`; run 3 there too; run 4 on the
production host.

### Changelog

**Purpose.** Make `docs/NURI-CHANGELOG.md` the true record of the round, written before the round is pushed.
**Done.** One new entry with the date, what changed, why, and a measurement or "Not measured", committed on
`paymentrequired`.

<!-- prompt:changelog -->
# Chore: changelog (after every round)

Purpose: make `docs/NURI-CHANGELOG.md` the true record of the round, before the round is pushed.

1. Collect what changed: `git log --oneline <previous round tag or commit>..HEAD`, the round's reports under
   `/opt/nuri-router/reports/` (including `releases.log` and the latest `deploy-*.md`) and the chore reports since the
   last entry. Read the file's "How to add an entry" section first; it is the format contract.
2. Append one `## Round N — YYYY-MM-DD: Short title` entry after the latest round and before "How to add an entry",
   with **What changed and why** and **Measured effect**. Plain English, the real dates, the exact measurement and
   sample size or "Not measured" with the reason, and unmerged or unfinished work marked as such. Never rewrite an old
   measurement; add a dated correction instead. No customer, company or person names, no secrets.
3. When the round gets a release, also add the `## 402-vX.Y.Z — YYYY-MM-DD: Title` section above "Development
   rounds" with the user-facing changes: `scripts/nuri-release.sh` reads that heading for the tag and notes, so it
   must be the newest `402-v*` section and must not be empty.
4. Commit only that file: `git add docs/NURI-CHANGELOG.md && git -c commit.gpgsign=false commit -m "docs: changelog round N"`.

Done: the round has an entry with date, what changed, why, and a measurement or "Not measured", committed on
`paymentrequired`; a release round also has its `402-v*` section.
Output: `docs/NURI-CHANGELOG.md`; no report file.
<!-- /prompt:changelog -->

### README and status board

**Purpose.** Keep the two entry points true: `README.md` (what the fork is, what works, how to run it) and
`docs/STATUS.md` (live, in progress, blocked, next).
**Done.** Every line of `STATUS.md` is true today and has an issue, and `README.md` has no stale user-facing fact.

<!-- prompt:readme-status -->
# Chore: README and status board (after every round that changed something)

Purpose: keep `README.md` and `docs/STATUS.md` true after the round. Run this whenever anything changed, not only for
releases.

1. Diff the round against what the two files claim: the "Live now", "In progress", "Blocked" and "Next" sections of
   `STATUS.md`, and the "What we changed", "What we added", "Measured results", "Run it" and "What is verified
   today, and what is not" sections of `README.md`.
2. Update `STATUS.md`: set the "Updated" date, move finished work to "Live now" with the measurement that proves it,
   add new work with its fork issue, drop closed items, and rewrite "Next" as the ordered list of what a person should
   do now. Open or close issues in `eminogrande/router` so every listed item has exactly one; without write access,
   list the issue texts under "Ready to post".
3. Update `README.md` only where a user-facing fact changed: an endpoint, token type, payment rail, pool member,
   deployment or verification step, or a measured result. Replace a number only with a newer measurement and record
   that measurement in the changelog; keep the caveat that these are small operator runs.
4. Commit only those files: `git add README.md docs/STATUS.md && git -c commit.gpgsign=false commit -m "docs: status board and readme after round N"`.

Done: every line of `STATUS.md` is true today, every item has an issue, and `README.md` has no stale fact.
Output: `README.md`, `docs/STATUS.md`; no report file.
<!-- /prompt:readme-status -->

### Fork release

**Purpose.** Tag every meaningful round as `402-vX.Y.Z` and publish its notes as a GitHub Release on the fork, so every
deployed build has a name. Upstream tags and releases are never touched.
**Done.** The tag is on the fork, the Release is published with the changelog section as notes, and `releases.log`
records it.

<!-- prompt:release -->
# Chore: fork release (after every meaningful round)

Purpose: cut `402-vX.Y.Z` from `paymentrequired` so every deployed build has a tag and release notes on the fork.

Meaningful round: one that changed serving code, the pool config, the payment edge, the scorer artifact, the
installer or the operator runbook. A docs-only or chore-only round needs no release: write "no release, docs only".

1. The changelog chore has run and the newest `402-v*` section is above "Development rounds". Version bump: patch for
   fixes and measurements, minor for a new capability; never reuse a number, never rewrite an old section.
2. Preconditions in the `paymentrequired` checkout: `git status --porcelain` is empty and
   `git ls-remote fork refs/heads/paymentrequired` equals `git rev-parse HEAD`. Push the branch first if it is ahead;
   never pass `--allow-dirty`. The remote named `fork` must point at `eminogrande/router`.
3. `scripts/nuri-release.sh --dry-run` and read the tag, title and notes. Then `scripts/nuri-release.sh`: it creates
   the annotated tag on the branch tip, pushes only that tag to the fork and publishes the GitHub Release, refusing an
   existing tag. If `gh auth status` fails, stop after the dry run and put the exact tag and notes in the final
   message under "Ready to post".
4. Append one line to `/opt/nuri-router/reports/releases.log`: `<date> <tag> <sha> <release-url>`.

Done: the tag exists on the fork, the Release is published with the changelog section as notes, and `releases.log`
records date, tag, commit and URL.
Output: tag `402-vX.Y.Z` and Release on `eminogrande/router`; one line in `/opt/nuri-router/reports/releases.log`.
<!-- /prompt:release -->

### Deploy and verify

**Purpose.** Put one named commit on the production host and prove it, in this order: health, 402, token call, model
list. This is the only chore besides pool measurement and retraining that touches running containers.
**Done.** All checks pass on the new commit, or the host is back on the previous commit with the failing check named.

<!-- prompt:deploy -->
# Chore: deploy to production (after a release, or a round that changed serving code or config)

Purpose: put one named commit on the production host and prove it works: health, 402, token call, model list, in that
order. Run on the production host as root from `/opt/nuri-router`. Source `.env.prod` where a variable is needed and
never print it. Never run `docker compose` without `--env-file .env.prod`: a recreate without it silently drops the
provider and subscription credentials (fork issue #9). Never run the `seed` service again (it revokes the existing
router keys) and never `down` the stack.

Compose command, used everywhere below:
`docker compose -p nuri-router -f deploy/nuri/docker-compose.prod.yml --env-file .env.prod`

1. Record the starting point: `git rev-parse HEAD`, `<compose> ps`, the scorer's `artifact_id` from its readiness
   output, and copies of `deploy/nuri/docker-compose.prod.yml` and `config/nuri-models.yaml` under
   `/opt/nuri-router/history/deploy-<date>/`. This is the rollback target.
2. Check out the target: the release tag when the round has one, else the branch tip that passed the checks.
   `git fetch <remote that points at eminogrande/router> --tags && git checkout --detach <tag-or-sha>`. Confirm
   `git describe --tags --exact-match` when a tag was named. The checked-out pool config must match what the pool
   measurement chore last wrote, and `.env.prod`'s `NURI_ARTIFACT_VERSION` what retraining last promoted; if the
   commit would revert the pool config, stop and write that instead of deploying.
3. Before building, stop if tracked files differ from the intended release, or if either
   `python3 scripts/scan_secrets.py --head` or `python3 scripts/scan_secrets.py --worktree` fails.
   Stamp the build: `ROUTER_SHA="$(git rev-parse HEAD)" <compose> up -d --build --no-deps server nuri-scorer nuri-embedder`.
   Do not recreate `postgres`, `pubsub`, `migrate` or `seed`.
4. Verify in this order and stop at the first failure:
   - Health: `curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8080/readyz` returns 200, and
     `docker exec nuri-router-nuri-scorer-1 python -c "import urllib.request; print(urllib.request.urlopen('http://127.0.0.1:8090/readyz', timeout=5).read().decode())"`
     reports `status: ok` with the expected `artifact_id`.
   - Build identity: check `/v1/version` on every replica against the intended commit and record each image ID.
     An unknown commit is not a match. If sponsored chat is configured, check eligibility with
     `<compose> exec -T server /sponsor-preflight` on releases that include it. Never reset reservations.
   - 402: `curl -s -o /dev/null -D - -X POST http://127.0.0.1:8080/v1/chat/completions -H 'content-type: application/json' -d '{"model":"auto","messages":[{"role":"user","content":"hi"}]}'`
     without a key returns HTTP 402 with a `PAYMENT-REQUIRED` header.
   - Token call: only with an approved inference budget, repeat the request with the operator token.
     Expect 200 and a non-empty completion. Verify the public path only within that budget. Otherwise report
     this check as unverified.
   - Model list: `curl -s http://127.0.0.1:8080/v1/models -H "Authorization: Bearer $NURI_OPERATOR_TOKEN"` returns
     200 and lists every `enabled: true` model of the live pool config and none that is disabled.
   - Environment survived: privately check that required service variables are set without dumping the
     environment. Report only missing variable names. Do not pass unrelated secrets into the service.
5. On any failure: check out the previous commit, restore the saved compose and pool files, run step 3 again, repeat
   step 4, and write "rolled back" with the failing check. Never leave the host on a half-recreated stack; if the
   rollback also fails, say so in the first line and open an issue labelled `deploy`.
6. Report: previous and new commit, tag, images rebuilt, and each check with its status code and the scorer's
   `artifact_id`.

Done: all checks pass on the new commit, or the host is back on the previous commit with the failing check named.
Output: `/opt/nuri-router/reports/deploy-<date>-<short-sha>.md`.
<!-- /prompt:deploy -->

## Delegating work to the hosted Weave box

The hosted Weave box is the container `weave-ab-box` on the VPS (`ssh code.emin.de`), built from `/root/weave-ab` with
the same agent harness inside, pointed at the hosted Weave router (model `weave/auto`). It exists so a task can run
through hosted Weave exactly as it runs through us. Four rules:

- **One session at a time.** Every session holds `flock -n /var/lock/weave-ab-box.lock` on the VPS. A busy lock means
  the call exits at once: wait and retry, or report "box busy". Never start a second session, never run two arms of
  two different chores in it.
- **Same prompts as our arm.** The identical task file, the same `pi --print` flags, tool set and timeout; only the
  model differs. Judge both arms the same way and record the difference in the result, not in the setup.
- **Scratch only.** The box works on throwaway clones under its own `/tmp`; nothing is pushed from it, and it receives
  no credential of ours.
- **Never train on their outputs.** Nothing the box produces is written under `/opt/nuri-router/training/`, used as a
  judge label or mixed into our calibration rows. Only our own arm's outcomes are kept.

The call, from a developer machine (on the production host itself, drop `ssh code.emin.de`):

```sh
# Copy the prompt file in; the box has no shared volume with the host.
scp /opt/nuri-chores/ab/tasks/<id>.md code.emin.de:/tmp/<id>.md
ssh code.emin.de docker cp /tmp/<id>.md weave-ab-box:/tmp/<id>.md
# One bounded session behind the lock; the output is the report.
ssh code.emin.de "timeout 600 flock -n /var/lock/weave-ab-box.lock \
  docker exec weave-ab-box pi --print --no-session --model weave/auto \
  --tools read,bash,edit,write,grep,find,ls @/tmp/<id>.md" \
  > /opt/nuri-router/reports/weave-<chore>-<date>.md
```

A session that overruns its timeout is stopped with `ssh code.emin.de docker restart weave-ab-box`; nothing else runs
in the box, so the restart is safe. Read results with `docker exec weave-ab-box cat <path>` and copy them out with
`docker cp` on the VPS, never by mounting a host directory. 502s and connect timeouts from the box are a finding, not
an excuse: record them as the arm's result (fork issue #17 tracks them).

## The cron file

`/etc/cron.d/nuri-chores`, generated from the block below. Every entry runs the same command shape: `timeout` bounds the
run, `flock -n` makes an overlapping run a no-op, the optional `/opt/nuri-chores/.env` (mode 0600) supplies `GH_TOKEN`
when GitHub writes are wanted, and the agent output is appended to the chore's log.

<!-- cron:nuri-chores -->
# Nuri recurring agent chores. Generated from docs/CHORES.md; edit that file and reinstall.
SHELL=/bin/bash
PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
CRON_TZ=UTC
10 1 * * * root timeout 2400 flock -n /var/lock/nuri-chore-error-digest.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/error-digest.md" >> /opt/nuri-router/reports/chore-error-digest.log 2>&1
40 4 * * * root timeout 900 flock -n /var/lock/nuri-model-discovery.lock /usr/local/sbin/nuri-model-discovery >> /opt/nuri-router/reports/model-discovery.log 2>&1
20 */6 * * * root timeout 1200 flock -n /var/lock/nuri-chore-credit-watch.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/credit-watch.md" >> /opt/nuri-router/reports/chore-credit-watch.log 2>&1
15 2 * * * root timeout 3600 flock -n /var/lock/nuri-chore-pool-measure.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/pool-measure.md" >> /opt/nuri-router/reports/chore-pool-measure.log 2>&1
20 3 * * 0 root timeout 5400 flock -n /var/lock/nuri-chore-retrain.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/retrain.md" >> /opt/nuri-router/reports/chore-retrain.log 2>&1
20 10 * * * root timeout 1800 flock -n /var/lock/nuri-chore-latency-budget.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/latency-budget.md" >> /opt/nuri-router/reports/chore-latency-budget.log 2>&1
10 7 * * * root timeout 5400 flock -n /var/lock/nuri-chore-upstream-sync.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/upstream-sync.md" >> /opt/nuri-router/reports/chore-upstream-sync.log 2>&1
20 8 * * * root timeout 3600 flock -n /var/lock/nuri-chore-pr-watch.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/pr-watch.md" >> /opt/nuri-router/reports/chore-pr-watch.log 2>&1
30 9 * * * root timeout 2400 flock -n /var/lock/nuri-chore-session-forensics.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/session-forensics.md" >> /opt/nuri-router/reports/chore-session-forensics.log 2>&1
5 10 * * 1 root timeout 1800 flock -n /var/lock/nuri-chore-weekly-summary.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/weekly-summary.md" >> /opt/nuri-router/reports/chore-weekly-summary.log 2>&1
30 5 * * 6 root timeout 9000 flock -n /var/lock/nuri-chore-ab.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/ab.md" >> /opt/nuri-router/reports/chore-ab.log 2>&1
30 5 * * 0 root timeout 1800 flock -n /var/lock/nuri-chore-hygiene.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/hygiene.md" >> /opt/nuri-router/reports/chore-hygiene.log 2>&1
<!-- /cron:nuri-chores -->

Run one chore by hand with the same command, for example:

```sh
cd /opt/nuri-router && pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto \
  --no-mcp --no-skills --no-extensions --no-approve \
  @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/error-digest.md
```

## Install and refresh

Run as root on the production host, from a checkout that contains this file:

```sh
install -d -m 0755 /opt/nuri-chores/prompts /opt/nuri-chores/state /opt/nuri-chores/tmp \
  /opt/nuri-router/reports/chores /opt/nuri-router/reports/alerts
awk '
  /^<!-- prompt:[a-z0-9_-]+ -->$/  { n=$2; sub(/^prompt:/,"",n); out="/opt/nuri-chores/prompts/" n ".md"; next }
  /^<!-- \/prompt:[a-z0-9_-]+ -->$/ { if (out != "") close(out); out=""; next }
  /^<!-- cron:nuri-chores -->$/  { cron=1; next }
  /^<!-- \/cron:nuri-chores -->$/ { cron=0; next }
  out != "" { print > out }
  cron && !/^```/ { print }
' docs/CHORES.md > /tmp/nuri-chores.cron
install -m 0644 /tmp/nuri-chores.cron /etc/cron.d/nuri-chores
```

The awk program writes each prompt block to its file and the cron block to standard output. Re-running it overwrites
the prompts and the cron file with the same content, so a refresh is safe to repeat.

### Pi configuration for chores

`/opt/nuri-chores/agent/models.json` points Pi at the local router and reads the operator token from a script, so the
token never enters an environment variable or a log:

```json
{
  "$schema": "https://pi.dev/schemas/models.schema.json",
  "providers": {
    "nuri-router": {
      "name": "Nuri Router (local)",
      "baseUrl": "http://127.0.0.1:8080/v1",
      "api": "openai-completions",
      "apiKey": "!/opt/nuri-chores/agent/router-key.sh",
      "compat": { "supportsDeveloperRole": false },
      "models": [
        {
          "id": "auto",
          "name": "Nuri Router Auto",
          "reasoning": true,
          "input": ["text"],
          "cost": { "input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0 },
          "contextWindow": 1000000,
          "maxTokens": 32768
        }
      ]
    }
  }
}
```

`/opt/nuri-chores/agent/router-key.sh`, mode 0700:

```sh
#!/bin/sh
# Prints the operator token for the local router. Never log the output.
exec grep -m1 "^NURI_OPERATOR_TOKEN=" /opt/nuri-router/.env.prod | cut -d= -f2-
```

`/opt/nuri-chores/agent/settings.json`:

```json
{
  "enabledModels": ["nuri-router/*"],
  "defaultProvider": "nuri-router",
  "defaultModel": "auto",
  "defaultThinkingLevel": "medium"
}
```

### Tooling the chores need

Install once; every step skips itself when the tool is already present.

```sh
NODE_VER=$(curl -fsSL https://nodejs.org/dist/index.json | python3 -c "import json,sys; print(next(r[\"version\"] for r in json.load(sys.stdin) if r[\"version\"].startswith(\"v22.\")))")
mkdir -p "/opt/node-$NODE_VER"
curl -fsSL "https://nodejs.org/dist/$NODE_VER/node-$NODE_VER-linux-x64.tar.xz" | tar -xJ -C "/opt/node-$NODE_VER" --strip-components=1
ln -sfn "/opt/node-$NODE_VER/bin/node" /usr/local/bin/node
ln -sfn "/opt/node-$NODE_VER/bin/npm" /usr/local/bin/npm
npm install -g --prefix /opt/pi-npm --ignore-scripts @earendil-works/pi-coding-agent@1.10.0
ln -sfn /opt/pi-npm/bin/pi /usr/local/bin/pi
curl -fsSL https://go.dev/dl/go1.26.10.linux-amd64.tar.gz | tar -xz -C /opt
ln -sfn /opt/go/bin/go /usr/local/bin/go
apt-get install -y gh jq
docker run --rm --user root -e TMPDIR=/pydeps/.tmp -v /opt/nuri-chores/pydeps:/pydeps --entrypoint pip \
  nuri-scorer:v0.2.0 install --no-cache-dir --target /pydeps "pytest>=8,<10"
ln -sfn /opt/nuri-chores/embed-bench /tmp/nuri-embed-bench
```

`/opt/nuri-chores/embed-bench/bin/pytest` is a wrapper that runs pytest inside the scorer image with the repository
mounted at `/work`, so the host keeps no Python 3.12 environment:

```sh
#!/usr/bin/env bash
# Runs pytest inside the scorer image with the repo mounted at /work.
exec docker run --rm -e PYTHONPATH=/pydeps:/work/sidecars/nuri-scorer \
  -v /opt/nuri-chores/pydeps:/pydeps:ro -v "$PWD":/work -w /work \
  --entrypoint python nuri-scorer:v0.2.0 -m pytest "$@"
```

## What was replaced

The shell loops these chores replace were moved to `/etc/cron.d.disabled/` and are no longer scheduled:

- `nuri-auto-improve` — probing, measuring, labelling, retraining, promoting and rolling back in one script. Pool
  measurement and retraining are now separate agent chores with their own gates and reports.
- `nuri-upstream-sync` — the read-only merge preview. The upstream sync chore reports the same preview and also
  resolves, tests and commits the merge.
- `nuri-error-digest` — a shell wrapper that runs the container's digest binary directly. The error digest chore reads
  the same journal, so a scheduled shell digest would only duplicate it.

`nuri-daily-test` stays scheduled: it is the external health test whose reports the weekly summary reads. The hourly
Pi-corpus backfill also stays: it is data preparation for the next retraining, not routing. The retraining chore reads
the growing row file through a whole-line snapshot and trains only when its digest changed.
