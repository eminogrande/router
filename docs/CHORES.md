# Recurring agent chores

The router routes. Everything around it — error triage, pool measurement, retraining, upstream sync, pull-request
watching, credit watching, session forensics and reporting — is a recurring **agent** task. Each chore is a prompt that
`pi --print` runs against our own router on the production host, on a schedule, unattended.

Nothing in this file changes router code. The chores call the existing offline tools (`bench/nuri/eval_model.py`, the
scorer training scripts, `scripts/nuri-sync-upstream.sh`, read-only SQL) and write reports. The only chore that may
change a running service is **retraining**, and only to promote an artifact that passed every gate.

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
| `/etc/cron.d/nuri-chores` | The schedule |

## Schedule

All times UTC. The daily health test at 06:00 stays a plain cron job; the weekly summary reads its reports.

| Chore | Cadence | Timeout | Output |
| --- | --- | --- | --- |
| [Error digest](#error-digest) | daily 01:10 | 40 min | `chores/error-digest-<date>.md` |
| [Credit watch](#credit-watch) | every 6 h at :20 | 20 min | `chores/credit-watch-<date>-<HH>Z.md`, `alerts/credit-watch.md` |
| [Pool measurement](#pool-measurement) | daily 02:15 | 60 min | `chores/pool-measure-<date>.md`, `measure-<date>.json` |
| [Retraining](#retraining) | Sundays 03:20 | 90 min | `chores/retrain-<date>.md` |
| [Upstream sync](#upstream-sync) | daily 07:10 | 90 min | `chores/upstream-sync-<date>.md` |
| [Upstream PR watch](#upstream-pr-watch) | daily 08:20 | 60 min | `chores/pr-watch-<date>.md` |
| [Session forensics](#session-forensics) | daily 09:30 | 40 min | `chores/session-forensics-<date>.md` |
| [Weekly summary](#weekly-summary) | Mondays 10:05 | 30 min | `chores/weekly-summary-<iso-week>.md` |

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
- Git: never force-push and never push to the upstream repository. Push only where the chore prompt allows it.
- Public repository: no customer, company or person names and no private identifiers in anything you write.
- Idempotent: a second run with the same inputs must change nothing and must not repeat an external write. Write each
  report to a temporary file and `mv` it into place. Keep the chore's state file so the next run knows what is done.
- GitHub: if `gh auth status` fails, do not guess or borrow a credential. Put the exact issue, comment or pull-request
  text you would have posted into the report under "Ready to post" and say that writes were skipped.
- Report: the chore prompt names the file. Keep it under 40 lines: one-line result, what ran, findings with numbers,
  follow-ups. Say plainly what did not run and why.
- Your final message must be the report body.
<!-- /prompt:_common -->

## Error digest

**Purpose.** Turn the router's recent errors into a short grouped list and keep one issue per group current.
**Done.** Every group has counts and either a linked issue or ready-to-post text; a rerun with no new rows reports
"no new errors" and posts nothing.

<!-- prompt:error-digest -->
# Chore: error digest (daily)

Purpose: turn the router's recent errors into a short grouped list and keep one issue per group current.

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
3. Keep issues current: one issue per signature in `eminogrande/router`, label `error-digest`, title
   `Error digest: <class> on <provider>/<model> [<first 8 signature characters>]`. Open one when no open issue with
   that signature marker exists. When one exists, comment only if the count is at least 1.25 times the count at the
   last comment, or the last comment is older than 7 days; otherwise write nothing. Record issue number, count and
   comment time in state.
4. Write the report and save the state.

Done: every group has counts and either a linked issue or ready-to-post text; a rerun with the same data opens no
issue, posts no comment and leaves the report unchanged apart from the window's end time.
Output: `/opt/nuri-router/reports/chores/error-digest-<date>.md`; state `/opt/nuri-chores/state/error-digest.json`.
<!-- /prompt:error-digest -->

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

**Purpose.** Re-measure every enabled model and refresh the measured profiles in the live pool config.
**Done.** Every enabled model has a fresh `measured` block stamped today or is listed with the reason it kept the old
one, and the live config still loads in the scorer.

<!-- prompt:pool-measure -->
# Chore: pool measurement (daily)

Purpose: re-measure every enabled model in the live pool and refresh the measured profiles in
`/opt/nuri-router/config/nuri-models.yaml`.

Do what step 2 ("re-measure the pool") of `/opt/nuri-router/auto-improve.sh` does, and nothing else from that script:

1. Copy the config to a scratch file. Run
   `WEAVE_ROUTER_KEY="$NURI_OPERATOR_TOKEN" python3 /opt/nuri-router/bench/nuri/eval_model.py --all-enabled --url http://127.0.0.1:8080/v1/chat/completions --config <scratch> --update-config <scratch> --output /opt/nuri-router/reports/measure-<date>.json --limit 4 --concurrency 2 --timeout 120`
   with `.env.prod` sourced and the key never printed. Save the command's log next to the JSON.
2. Apply the script's acceptance rules: a model needs at least 3 successful samples and a quality above zero;
   refusal-only and unmeasured models keep their previous entry; speed scores are rewritten only when at least half of
   the enabled pool was measured.
3. Validate the candidate with `sidecars/nuri-scorer/capability_table.py`. Only then replace the live config
   atomically: write a temporary file in the same directory, keep the file mode, `mv` it into place.
4. Never change `enabled`, prices, providers, skills or the `routing:` block. Only the `measured` block and
   `speed_score` of a measured model may change.
5. Report which models were measured, which kept their old profile and why, and quality, p50 and cost per measured
   model. If fewer than half of the enabled pool was measured, say so and list the failures.
6. Confirm the scorer still loads the pool: `docker exec nuri-router-nuri-scorer-1 python -c "import urllib.request; print(urllib.request.urlopen('http://127.0.0.1:8090/readyz', timeout=5).status)"`.

Done: every enabled model has a fresh `measured` block stamped today or is listed with the reason it kept the old one,
and the scorer still serves.
Output: `/opt/nuri-router/reports/chores/pool-measure-<date>.md`; raw `/opt/nuri-router/reports/measure-<date>.json`.
<!-- /prompt:pool-measure -->

## Retraining

**Purpose.** Train a new immutable artifact version, run the gate, promote only if it wins.
**Done.** The served version is either unchanged with a stated reason, or a new version that passed every gate and is
confirmed by the scorer's readiness output.

<!-- prompt:retrain -->
# Chore: retraining (weekly)

Purpose: keep the difficulty model improving without ever serving a worse one. Train a new immutable artifact version,
run the promotion gate, promote only if it wins.

Do what steps 3 ("retrain into a new immutable artifact version") and 4 ("promote the candidate only when the gate
passes") of `/opt/nuri-router/auto-improve.sh` do, using the same `/opt/nuri-router/state/auto-improve.json` keys
(`consumed_labelled`, `pi_rows_digest`, `candidate_version`, `last_promote`) so nothing is ever trained twice. Do not
probe, measure, label, embed or roll back.

- If `candidate_version` names an artifact newer than the served `NURI_ARTIFACT_VERSION` in
  `deploy/nuri/docker-compose.prod.yml` and no labelled or Pi row changed since it was trained, do not train again:
  re-run the gate for that candidate.
- Otherwise train only when there are new labelled rows or a changed Pi-row file, and only into the next patch version.
  Artifact versions are immutable: never overwrite one.
- Gate: the 300-row holdout; the candidate's holdout MAE must beat both the served version and the bootstrap baseline;
  measured route p95 must be below 50 ms. Any missing input fails closed.
- Promote only when the gate passes: rewrite `NURI_ARTIFACT_VERSION` in the compose file, recreate only the
  `nuri-scorer` service with the same compose command the script uses, wait for the scorer to report the new artifact,
  and record `last_promote`. If it does not come up, restore the previous compose file, recreate the scorer again and
  report the rollback.
- Report rows used, artifact version, candidate and current MAE, baseline MAE, route p95, and the decision with its
  reason.

Done: the served version is either unchanged with a stated reason, or a new version that passed every gate and is
confirmed by the scorer's readiness output.
Output: `/opt/nuri-router/reports/chores/retrain-<date>.md`.
<!-- /prompt:retrain -->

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

## Upstream PR watch

**Purpose.** Answer review comments on the fork's pull requests to upstream and open pull requests for unclaimed
upstream issues.
**Done.** Every new review comment is answered or has ready-to-post text, and at most two unclaimed issues have a pull
request or a plan.

<!-- prompt:pr-watch -->
# Chore: upstream PR watch (daily)

Purpose: keep the fork's pull requests to `weave-os/router` moving and pick up upstream issues nobody is working on.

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
3. List upstream issues labelled `help wanted` or `good first issue` with no assignee and no linked pull request. For
   at most two per run, and only when the fix is small and understood, create branch `chore/issue-<number>` in
   `/opt/nuri-chores/sync`, implement the fix with one test, run the checks for the touched packages, and open the pull
   request from the fork when write access exists. Otherwise write a one-line plan under "Ready to post". Skip an issue
   already recorded in state.
4. Report per pull request: state, checks, new comments, and what you did or drafted.

Done: every new review comment is answered or has ready-to-post text, and at most two unclaimed issues have a pull
request or a plan.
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

## Weekly summary

**Purpose.** One short report of what changed in the last seven days.
**Done.** A report under 30 lines that a reader can act on, with a one-line "needs attention" list at the top.

<!-- prompt:weekly-summary -->
# Chore: weekly summary (weekly)

Purpose: one short report of what changed in the last seven days.

Read: every report under `/opt/nuri-router/reports/chores/` and `/opt/nuri-router/reports/` dated in the last 7 days
(`auto-*.md`, `training-*.md`, `sync-*.md`, `measure-*.json` summaries, the daily test reports `<date>.md`),
`git -C /opt/nuri-router log --since=7.days --oneline`, and `git -C /opt/nuri-chores/sync log --oneline` for the chore
branches. Compare `/opt/nuri-router/config/nuri-models.yaml` with the copy committed in `/opt/nuri-chores/sync` to list
measured-profile changes.

Write, in this order: served artifact version and whether it changed; pool changes (measured, disabled, enabled); error
groups that appeared or disappeared, with counts; credit warnings; upstream sync state; pull requests and issues
touched; sessions that went badly and why; anything that failed or was skipped and needs a person. No table longer than
8 rows, no raw logs, no secrets, no names.

Done: a report under 30 lines that a reader can act on, with a one-line "needs attention" list at the top (write "none"
when nothing does).
Output: `/opt/nuri-router/reports/chores/weekly-summary-<iso-week>.md`, where `<iso-week>` is `date -u +%G-W%V`
(overwritten within the same week).
<!-- /prompt:weekly-summary -->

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
20 */6 * * * root timeout 1200 flock -n /var/lock/nuri-chore-credit-watch.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/credit-watch.md" >> /opt/nuri-router/reports/chore-credit-watch.log 2>&1
15 2 * * * root timeout 3600 flock -n /var/lock/nuri-chore-pool-measure.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/pool-measure.md" >> /opt/nuri-router/reports/chore-pool-measure.log 2>&1
20 3 * * 0 root timeout 5400 flock -n /var/lock/nuri-chore-retrain.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/retrain.md" >> /opt/nuri-router/reports/chore-retrain.log 2>&1
10 7 * * * root timeout 5400 flock -n /var/lock/nuri-chore-upstream-sync.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/upstream-sync.md" >> /opt/nuri-router/reports/chore-upstream-sync.log 2>&1
20 8 * * * root timeout 3600 flock -n /var/lock/nuri-chore-pr-watch.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/pr-watch.md" >> /opt/nuri-router/reports/chore-pr-watch.log 2>&1
30 9 * * * root timeout 2400 flock -n /var/lock/nuri-chore-session-forensics.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/session-forensics.md" >> /opt/nuri-router/reports/chore-session-forensics.log 2>&1
5 10 * * 1 root timeout 1800 flock -n /var/lock/nuri-chore-weekly-summary.lock bash -c "set -a; [ -f /opt/nuri-chores/.env ] && . /opt/nuri-chores/.env; set +a; cd /opt/nuri-router && exec pi --print --no-session --agent-dir /opt/nuri-chores/agent --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve @/opt/nuri-chores/prompts/_common.md @/opt/nuri-chores/prompts/weekly-summary.md" >> /opt/nuri-router/reports/chore-weekly-summary.log 2>&1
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
