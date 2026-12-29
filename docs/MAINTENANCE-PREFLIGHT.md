# Maintenance preflight and operator recovery

Offline, read-only check for the host maintenance prerequisites and report
freshness around the router: the daily health test, daily pool measurement and
weekly retraining. A healthy serving router can keep answering while these
jobs stop producing fresh reports, so this check looks at their reports and
inputs, not at serving health.

It reads local files only: no network calls, no Docker, no database, no
writes. It never prints credential values, log contents or report bodies, only
paths, dates and a fixed status vocabulary.

## Run it

From the serving checkout on the host:

```sh
python3 scripts/nuri_chore_preflight.py
```

Defaults match the host layout: `--root /opt/nuri-router`,
`--chores-root /opt/nuri-chores`, `--cron-dir /etc/cron.d`, `--now` today UTC.
Pass `--root`, `--chores-root`, `--cron-dir` and `--now YYYY-MM-DD` to check a
copy or a fixture tree. Exit code is 0 when health, pool and retrain are `ok`
or `no_new_data`, and 1 otherwise. One line per check:

```text
mode: ok (schedule split)
health: ok (report 2026-02-23 pass)
pool: ok (chores/pool-measure-2026-02-23.md: fresh report)
retrain: no_new_data (chores/retrain-2026-02-22.md: legitimate no-new-data result)
```

Run the check after the daily reports are due. Earlier checks can report the current day as missed.
The check verifies file presence and the first exact operator token assignment used by the agent helper.
It cannot verify authentication, command execution or cron daemon health.

Refresh installed chore prompts from [CHORES.md](CHORES.md#the-cron-file) when adopting this check.
Split reports must begin with a single `Result: ok` or `Result: failed` line. Only retraining may use
`Result: no_new_data`. Empty or unrecognised reports fail the check. Daily health JSON takes
precedence over Markdown. The JSON must include the expected date and all five boolean gates.
Health and legacy Markdown headers must match the day in the filename. A legacy report
with missing gate inputs or a failed promotion check fails even if training succeeded.
Only recognised gate names can appear in diagnostics.

## What it distinguishes

- `missing_prerequisite` — an input the job needs before it can run is absent:
  `NURI_OPERATOR_TOKEN` with a non-empty value in `.env.prod`, or the chore
  agent credentials (`/opt/nuri-chores/agent/models.json` and an executable
  `router-key.sh`, see [CHORES.md](CHORES.md#pi-configuration-for-chores)),
  or no installed schedule. This is not a stale report.
- `missed` — the schedule is installed and inputs exist, but the expected
  report is absent or older than its window.
- `failed` — a report exists and records a failure (health status `fail`,
  failed gate names, or a failure result in the chore report).
- `no_new_data` — retraining ran and legitimately changed nothing because
  there were no new labelled or Pi rows. Healthy, not a failure.
- `ok` — fresh report with no reported failure. A rejected promotion gate
  that keeps the served version is also `ok`.

## Split chores vs legacy combined job

`mode` comes from the installed cron file:

- `split` — `/etc/cron.d/nuri-chores` installs the separate agent chores from
  [CHORES.md](CHORES.md). Expected reports: daily health test
  `reports/<date>.json` (or `.md`), daily `reports/chores/pool-measure-<date>.md`,
  and a `reports/chores/retrain-<date>.md` within the last 7 days.
- `legacy` — `/etc/cron.d/nuri-auto-improve` still installs the combined
  `auto-improve.sh` job. Pool and retrain are read from the last run in today's
  `reports/auto-<date>.md` (`Measure:` and `Retrain:` lines, header `ok`);
  split chore reports are not required. `Retrain: skipped, no new labelled or
  Pi rows` is `no_new_data`.
- `none` — neither schedule is installed. Pool and retrain report
  `missing_prerequisite`; health still runs as plain cron.

The check reports a schedule conflict and exits unsuccessfully when both layouts are installed. Migration to the split chores disables
`nuri-auto-improve` into `/etc/cron.d.disabled/`; see "What was replaced" in
[CHORES.md](CHORES.md).

## Operator recovery

The check is diagnostic only: it never runs a job, edits config or changes a
service, and a green check is not production recovery.

1. `missing_prerequisite` on `NURI_OPERATOR_TOKEN`: restore the variable in
   `/opt/nuri-router/.env.prod` from the secret store, keep the file private,
   and rerun the check. Never echo the value or paste logs containing it.
2. `missing_prerequisite` on agent credentials: reinstall
   `/opt/nuri-chores/agent/models.json` and `router-key.sh` (mode 0700) from
   [CHORES.md](CHORES.md#pi-configuration-for-chores), then rerun. No router
   restart or deploy is needed.
3. `missed` health report: confirm `/etc/cron.d/nuri-daily-test` is installed
   and run the server daily test by hand with the operator token sourced from
   `.env.prod`. Read its status and failed gate names, not raw logs.
4. For a missed split [pool measurement](CHORES.md#pool-measurement), use the separate
   recovery command below with `job=pool-measure`. In legacy mode, inspect why
   `auto-improve.sh` did not run before re-enabling the scheduled job.
5. For a missed split [retrain](CHORES.md#retraining), use the same command with
   `job=retrain`. Verify the served version and gate result afterward.
6. `failed`: use the failed gate names or the report's result line to pick the
   owning job from [CHORES.md](CHORES.md), follow its prompt, and check
   `state/auto-improve.json` (`last_promote`, `last_rollback`) before any
   scorer change. Fix serving code through a pull request plus deploy chore,
   never as part of the check.

### Rerun a split chore

These are live operations for an authorized host operator. They can spend quota, write the
pool or promote an artifact. First verify credentials, the actual scorer mount and the
[installed schedule](CHORES.md#the-cron-file). Choose one job and run it from a root shell.
The lock and timeout match the scheduled invocation. Check the dated result afterward.

```sh
job=pool-measure  # or retrain
case "$job" in
  pool-measure) seconds=3600 ;;
  retrain) seconds=5400 ;;
esac
timeout "$seconds" flock -n "/var/lock/nuri-chore-$job.lock" bash -c '
  set -a
  if [ -f /opt/nuri-chores/.env ]; then . /opt/nuri-chores/.env; fi
  set +a
  cd /opt/nuri-router || exit 1
  exec pi --print --no-session --agent-dir /opt/nuri-chores/agent \
    --model nuri-router/auto --no-mcp --no-skills --no-extensions --no-approve \
    @/opt/nuri-chores/prompts/_common.md "@/opt/nuri-chores/prompts/$1.md"
' bash "$job" >> "/opt/nuri-router/reports/chore-$job.log" 2>&1
```

Synthetic regression tests: `python3 -m unittest scripts.test_nuri_chore_preflight`.
