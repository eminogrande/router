# Nuri production operator runbook

Runs the open-model router, EmbeddingGemma 2, scorer v0.3.0, PostgreSQL and the Pub/Sub emulator on one 4 vCPU / 8 GB VPS. Only `127.0.0.1:8080` is exposed; put Caddy or nginx in front. The internal network permits outbound model downloads, provider calls and PayAI settlement, but PostgreSQL and sidecars have no host ports.

Read [the four-pillar overview](../../README.md) and [architecture guide](../../docs/NURI-ARCHITECTURE.md) before deploying. This runbook is the operational source of truth; the calibration and latency numbers in the overview are small measurements, not production guarantees.

## Measured numbers for this bundle

| Measurement | Value |
| --- | ---: |
| Scorer artifact | `v0.3.0` — 28,403 rows (27,203 LLMRouterBench + 1,200 casual/short-chat) |
| Test MAE | 0.1983 |
| Casual-prompt predicted difficulty | 0.0501 |
| Last recorded Spearman ρ (`v0.2.0`, not `v0.3.0`) | 0.6764 |
| 8-task A/B | 7/8 PASS in 2,128 s versus hosted Weave 8/8 in 4,538 s (2.1x faster) |
| Anti-collapse guard | No collapse warning |
| Observed route latency | ~21 ms |

These are small operator measurements, not production guarantees: the A/B is a latency comparison with one task fewer
passed, the Spearman figure predates `v0.3.0`, and 21 ms is a point observation rather than a p95.

## Credential safety

Use `make install-hooks` to scan the staged snapshot before committing. CI checks the committed tree.
The release script checks both the commit and tracked working files, even with `--allow-dirty`. Run
the checks below from a clean release checkout. Scans report only locations and credential classes.
They catch known token formats, assigned hexadecimal passwords and private keys, not every secret.
Only explicit placeholder prefixes and the standard AWS example identifier are exempt. No directory
is exempt, including tests. Ignored environment files are never scan inputs.

If a secret entered a prompt, transcript, log or commit, treat it as exposed. Replace it privately
at the issuer, update dependents, verify the replacement, then revoke the old credential. Review
access and record the rotation privately. Never paste either value into an issue or a worker prompt.
Give workers no live credentials. Supply service secrets at runtime through protected environment
variables or a secret manager, never through prompt text, arguments or saved reports.

## Rotate or remove a deployment provider key

Provider keys are deployment configuration: the release Compose file declares them for `server`, the updater serves
that file, and the router reads them at boot. The timer applies an environment-file edit only when a new release
arrives, and a container still on the old value makes that release refuse ("running settings differ from the
release"), so every edit ends with one recreate of `server` alone. The one exception is a setting the release
retires: a name the router never read, listed in `RETIRED_SETTINGS` in `release.py`, that the release's Compose
file no longer declares. The updater drops it, prints "Dropped retired settings:" with the name and never the value,
and restores it only on a rollback.

1. Pause the timer (`systemctl stop nuri-router-release.timer`) and wait for any release it already started to
   finish (`systemctl is-active nuri-router-release.service` prints `inactive`; stopping the timer does not stop a
   running unit). Keep the timer stopped through step 4, so the edit and the recreate never overlap a rollout.
   Reconcile any `/var/lib/nuri-router-release/pending.json` first, then create the replacement key at the provider
   before touching the host.
2. Edit the environment file the running server was created with — the path in `NURI_ENV_FILE` of
   `/etc/nuri-router-release.conf` (`/opt/nuri-router/.env.prod` on a host activated with that name, else
   `.env.production`; activation records it from the container's `com.docker.compose.project.environment_file`
   label). Keep it root-owned and mode `0600`; the updater refuses anything else. Never print a value, pass one as an
   argument, or copy one into a commit, issue or report. Substitute that path below.
3. Recreate only the server, from the release image it already runs:

   ```sh
   sha="$(python3 -c 'import json;print(json.load(open("/var/lib/nuri-router-release/current.json"))["sha"])')"
   printf 'services:\n  server:\n    image: %s\n' "nuri-router-release:$sha" |
     docker compose -p nuri-router --env-file /opt/nuri-router/.env.prod \
       -f "/var/lib/nuri-router-release/stack/$sha/deploy/nuri/docker-compose.prod.yml" -f - \
       up -d --no-build --no-deps --pull never --force-recreate server
   ```

   The stack file names the local build image `nuri-router-server:local`, absent on a release-managed host, so a
   plain `up` aborts; the stdin override pins the running release image and changes nothing on disk. Never add
   `--build` — a hand-built image is an unmanaged image change the next release refuses — and never recreate
   `postgres`, `pubsub`, `migrate` or the sidecars.
4. Verify `curl --fail http://127.0.0.1:8080/readyz` and `/v1/version` against `sha`, and that the server container
   still runs the image `current.json` records. Start the timer again. Revoke the old key at the provider only after
   the new one served a request.

**Removing a key.** Empty the variable (`OPENROUTER_API_KEY=`) and repeat steps 2–4. The server log then reports that
provider as registered for BYOK only instead of enabled, and it leaves `env_provider_keys` in `GET /admin/v1/config`,
which lists exactly the providers whose deployment variable is non-empty in the running server. That is the removal
check: `/v1/router/models` lists models and their serving providers, not credentials, so in this bundle it does not
change when a variable is emptied — the credential is gone, the catalog entry is not.

**Dashboard instead of the environment file.** Only for a provider with no deployment variable. `POST
/admin/v1/provider-keys` answers `409` — "Provider already configured via deployment environment variable. Remove the
env var before adding a dashboard key." — whenever the server holds a non-empty value for that provider's variable
(`providers.APIKeyEnvVars`); the sole exception is Anthropic with `auth_type=anthropic_wif`. The dashboard hides
env-keyed providers from its add form for the same reason. To move a provider to the dashboard, empty its variable,
recreate the server and confirm it left `env_provider_keys`.

## Prepare secrets

Install Docker with the Compose plugin and Go 1.26. Create the Git-ignored `.env.production` in the repository root with mode `0600`:

```dotenv
ROUTER_POSTGRES_PASSWORD=replace-with-48-lowercase-hex-characters
ROUTER_X402_PAY_TO=0xYourBaseUSDCDestination
ROUTER_INTERNAL_BEARER=replace-with-48-lowercase-hex-characters
ROUTER_INTERNAL_SERVICE_TOKEN=replace-with-a-different-48-lowercase-hex-secret
ROUTER_L402_MACAROON_SECRET=replace-with-a-different-48-lowercase-hex-secret
EXTERNAL_KEY_ENCRYPTION_KEY=replace-with-tinkey-AES256-GCM-JSON
ROUTER_INTERNAL_ROUTER_KEY=
OPENROUTER_API_KEY=
OPENAI_GATEWAY_BASE_URL=
OPENAI_GATEWAY_TOKEN=
MINIMAX_API_KEY=
```

Use `openssl rand -hex 24` independently for each hex secret. Keep the Postgres password alphanumeric so the DSN needs no URL escaping. Generate the Tink keyset with `tinkey create-keyset --key-template AES256_GCM --out-format json` and keep its JSON on one env-file line. Configure every provider used by enabled models. `ROUTER_INTERNAL_SERVICE_TOKEN` guards the `/internal/v1` routes and is what the model discovery check authenticates with; leave it empty to keep those routes unregistered. `ROUTER_X402_AMOUNT` defaults to `1000` atomic USDC units (0.001 USDC); `ROUTER_X402_FACILITATOR_URL` defaults to PayAI. Set `ROUTER_L402_ENABLED=false` only when intentionally disabling that rail.

Every local setting is an environment-file value: provider keys, the free-chat key and model, the CodeFast pins, the wallet RPC URL, the SSE keepalive interval (`ROUTER_SSE_KEEPALIVE_INTERVAL_SECONDS`) and the scorer artifact the nightly loop promotes (`NURI_ARTIFACT_VERSION`, with `NURI_ARTIFACTS_DIR` naming the host directory it trains into and `NURI_CONFIG_DIR` the host pool it writes). **Never edit the Compose file, the model pool, the migrations or the sidecars on the host.** The updater serves the release's own copy of those files and refuses while the running container carries a setting the release does not provide; a value that only exists in a hand-edited file stops reaching the container at the next release.

### Subscriptions: dashboard or environment

This self-hosted Compose bundle sets `ROUTER_UI_ENABLED=true` and uses environment-based provider credentials.
Keep the loopback port private. Require TLS and privately confirm the admin password was rotated before rollout.
Preserve provider and subscription settings across rebuilds. This dashboard ships in the router image,
not the separate wallet or browser applications.

- `/ui/account` is a read-only payer account. Use the exact HTTPS host configured by `ROUTER_X402_PUBLIC_ORIGIN`.
  Forward that host unchanged. Do not cache `/v1/account` or its subpaths. A Base browser wallet signs a
  single-use, three-minute message. Sessions last 15 minutes or until logout or restart. Use one replica or affinity.
- Ordinary signing wallets verify locally. For deployed smart wallets, set `ROUTER_WALLET_BASE_RPC_URL` only
  to a trusted HTTPS Base mainnet node. It receives the address, digest and signature for a read-only ERC-1271
  call. Without a node, contract signatures fail closed. Signing in never initiates payment or wallet pairing.
- The `/ui/wallets` view uses the admin-only `GET /admin/v1/paid-wallets`. It lists up to 50 recent
  paying wallets, counts and UTC times. Neither view shows a balance. Keep admin endpoints private.

The intended spending order is MiniMax M Plan and Kimi Code included capacity first, then OpenRouter overflow. Two roughly $50 fixed plans plus roughly $50 overflow give our example **~$150/month**, compared with roughly **$350–430/month PAYG** for the same comparison workload. These are approximate budgeting figures, not a savings guarantee; included quotas, fair-use rules, overage settings and current provider prices remain authoritative. `OPENAI_GATEWAY_BASE_URL` and `OPENAI_GATEWAY_TOKEN` configure the compatible Kimi/DeepSeek gateway used by the checked-in pool.

## Automatic releases from GitHub

Publishing a stable `402-vX.Y.Z` release via [the release script](../../scripts/nuri-release.sh) starts
[GitHub Actions](../../.github/workflows/nuri-release.yml). It checks the latest release, tag and fork
branch tip, runs offline tests, builds **only the Linux amd64 router image** with the full commit and
bundled UI, and checks the included sponsor diagnostic without a network. A separate hosted job signs
the archive with GitHub's identity, verifies the signature and attaches it and the attestation
to the release. The fork must allow attaching assets after publication (immutable releases are
not supported by this workflow). A tag alone, draft or prerelease is not a deployment.
An incomplete upload cannot be installed.
Do not publish a release using a workflow's default token: GitHub suppresses follow-on workflow events.

The [host updater](release.py) pulls over HTTPS. GitHub does not receive an SSH key, server secrets or
access to the smart card. No self-hosted runner or inbound webhook is needed. The release workflow
is trusted software: restrict who can publish, update the fork branch, change the workflow or move
release tags. Use a current GitHub CLI supporting `gh attestation verify`, `--bundle`, `--source-ref`,
`--source-digest` and `--deny-self-hosted-runners`. Verify the archive **without deploying**:

```sh
python3 -I deploy/nuri/release.py
```

### Optional publication after a merge

[Payment CI](../../.github/workflows/nuri-ci.yml) checks PRs into `paymentrequired` and pushes to that
branch. It runs the release and rollback tests, the router and sponsor CLI tests, and the payment
suite under the race detector against disposable PostgreSQL. The checks require no operator secrets.

Publication defaults to off. A repository owner can enable it after reviewing these controls.

1. Protect `paymentrequired`, the release workflows and the `402-v*` tags. Require PR review and the
   payment check before merging. Restrict the GitHub environment `nuri-release` to the
   `paymentrequired` branch. Add a required reviewer there if each release needs approval.
2. In that environment only, store a fine-grained token as `NURI_RELEASE_TOKEN` with **Contents
   read and write** for this fork only. Its owner must be allowed to create the release tag.
   This token lets GitHub deliver the release event to the existing build workflow.
3. Set the repository Actions variable `NURI_AUTO_RELEASE` to `true`. Remove it or set it to
   `false` to stop future automatic publications. This setting leaves the server timer unchanged.

For a release, put a higher stable `## 402-vX.Y.Z — DATE: TITLE` section with notes at the top of
[the changelog](../../docs/NURI-CHANGELOG.md) in the PR. Use a merge commit or squash so that the
version increase is visible against its first parent. After a successful push check, the job confirms
that the exact commit merged a PR into the fork branch and outranks the latest release. Direct pushes,
daily upstream syncs and edits to Unreleased notes do not request publication. The existing release
script checks the remote tip and rejects duplicate tags. If the tip moved or the tag already exists,
inspect the tag and release before retrying. Never move a published tag.

A publication requests the same signed build described above. Verify the release workflow and both
assets, then compare `/v1/version` with the tested SHA and check `/readyz` after the host timer runs.

### One-time migration off a hand-edited checkout

A host that has been serving from its own copy of the stack files moves to the release's copy once,
by hand, with the timer stopped. Compare every local modification against the repository before
removing it; nothing is discarded by this runbook.

1. Install the new updater from a clean checkout of the reviewed tag, keeping the old one beside it:
   `cp /usr/local/libexec/nuri-router-release.py /usr/local/libexec/nuri-router-release.py.prev`, then
   `git show <sha>:deploy/nuri/release.py > /usr/local/libexec/nuri-router-release.py` and restore
   the mode. The activation script refuses to overwrite it; that refusal is for first installation.
   Run it read-only first: `python3 -I /usr/local/libexec/nuri-router-release.py`.
2. `git -C /opt/nuri-router status --porcelain` and `git -C /opt/nuri-router diff` list every local
   change. For each one: a setting that belongs to this installation goes into `.env.production` and
   must already be declared by the release's Compose file; a change that the repository should carry
   goes into a commit and a release; anything else is dropped.
3. Run `python3 -I /usr/local/libexec/nuri-router-release.py --apply --accept-stack`. It names any
   running setting the release does not provide; repeat step 2 until it is clean. It replaces only
   the server container, from the release's Compose file.
4. Recreate the other services from the same release stack directory so no container keeps a bind
   mount into the checkout. This runs the release's migrations and restarts PostgreSQL, Pub/Sub and
   both sidecars from the images already on the host; rebuild a sidecar only when its release notes
   say so. Leave `server` on the verified release image; a blanket up would recreate it from the
   absent local image and could abort before starting these services:

   ```sh
   docker compose -p nuri-router --env-file /opt/nuri-router/.env.prod \
     -f /var/lib/nuri-router-release/stack/<sha>/deploy/nuri/docker-compose.prod.yml \
     up -d --no-build postgres pubsub migrate nuri-embedder nuri-scorer
   ```

5. Start the timer. From then on the checkout is a working copy for reading and tools only; every
   stack change arrives through a release.

The nightly self-improvement loop edits no released file. It serves the scorer from the Compose file of the
release the updater activated, and promotes an artifact by writing `NURI_ARTIFACT_VERSION` into the environment
file (#281). The release still owns both defaults: its own artifacts and its own model pool. An operator who enables
the host nightly loop sets two values in the environment file once, `NURI_CONFIG_DIR=/opt/nuri-router/config` as well
as `NURI_ARTIFACTS_DIR=/opt/nuri-router/sidecars/nuri-scorer/artifacts`. Without the first the release mounts its own
copy of the pool, so the probe disables and measured profiles the loop writes under `/opt/nuri-router/config` never
reach the scorer, and the loop refuses to change the pool (#297); without the second the release mounts its own copy
of the artifacts, which never holds a version trained on the host, and the loop refuses to promote. Each refusal
leaves what it was about to write unchanged and still writes the day's report. When Compose itself cannot resolve
the scorer service the report says the pool mount is unknown, not missing, and names the Compose and environment
files to check: setting a directory would not repair a resolution failure (#319). The scorer hot-reloads the
mounted pool when the file changes and keeps the last valid pool after a malformed edit, so no recreate is needed
for a pool update. The loop's snapshots keep the pool config and the served version, never the environment file,
so they never include secrets.

Measured profiles require valid graded answers, not just inference successes (#392): the nightly loop
requires `NURI_MIN_MEASURE_SAMPLES` (default 3) and the model lifecycle actor requires `MIN_SAMPLES`
(3). Read the report's `graded` count as the evidence: `ungraded` rows and judge failures never count
and are never treated as zero grades. A legacy report that predates the graded-split counters falls
back to `succeeded`; a malformed or contradictory count (negative, non-integer or above `succeeded`),
or a partial report with split counters but no `graded`, is treated as zero. A model below the threshold keeps its previous profile (or stays out of the pool on a first
measurement), reports insufficient evidence, and is excluded from the speed reference. Re-measure it
when a later run collects enough graded answers; no partial profile is written in the meantime. The
pool's `measured.samples` records that graded answer count.

### Nightly probe disablement and capability classes (#410, #577)

The probe is a text completion, so it can hide an image or tool route. Before setting `enabled: false` on a model
whose provider/transport fail streak reached 3, the guard computes the classes the model serves and keeps it if it is
the last enabled route for any of them; the streak keeps counting and the disable happens on a later round once a
peer confirms every class. Classes come from an explicit `capabilities` (or `input_capabilities`) list of tokens on the
pool entry, with one exception below. An entry with no list, a malformed list or an unrecognized token is unknown: it serves
every class and confirms nothing as a peer. **No field in the shipped pool declares classes** (`capability`, `tier`, `skills` and
`overall_win_rate` are quality scores, not capability evidence), and the Go catalog records only negative facts
(`ImageInputUnsupported`, `ToolUseLow`), never a confirmation that a peer has image or tool support. Upstream listings
retain no modality/tool metadata, and the coverage findings schema lacks it (`docs/NURI-MODEL-COVERAGE.md`). With every
entry undeclared, today's guard therefore keeps every failing route: selective disablement is deliberately inactive,
not broken. No quality score is read as a class on its own.

**Exception (kept from #511):** once an entry carries a valid list, a positive numeric `skills.tools` also confirms `tools`
for it, even when the list has no tools token. So `capabilities: [text]` with `skills.tools: 0.4` counts that peer as tool
coverage, and the probe can then disable the last route declared for `tools` after the streak although no tool evidence was
recorded for the peer. The score never acts alone: the same `skills.tools` on an entry without a list, or with a malformed
list, confirms nothing. Both halves are pinned in `scripts.test_nuri_probe`.

To make declarations auditable, add a `capabilities: [text, image|tools, ...]` list to a pool entry only in a reviewed
pool PR that records the offline evidence behind each token (an image/tool probe transcript or upstream documentation
for that exact model revision); the guard needs no code change to consume it. Because of the exception above, the
reviewer of such a PR must also check the entry's `skills.tools`: if it is a positive number, the guard will confirm
`tools` for that entry from the list plus the score, so the PR must record tool evidence for it as if the list
contained a `tools` token. If there is none, do not add the list to that entry yet (an undeclared entry is protected,
not exposed) and do not zero or drop `skills.tools` to work around the guard: the scorer reads that field for
escalation (`sidecars/nuri-scorer/scorer.py`), so changing it is a serving change, not a pool-evidence one.
`scripts.test_nuri_probe` pins the current behavior: a non-last declared peer disables after the streak while the last
image route stays, an unverified quality-only entry never stands in for a declaration, the declared-plus-score exception
and its undeclared counterpart, and the shipped pool keeps every failing route.

### One-time operator activation

This is an explicit production operation, not part of fixing the source. Use an independently reviewed,
clean copy of the intended tag on the operator's computer, not a modified serving checkout. Review the initial Linux
amd64 host against the release, including migrations, model pool, scorer, embedder and private overrides.
Confirm credential rotation privately. Preserve the existing Compose project, all provider and subscription
settings and the database. **Do not run seed, replace the host checkout, copy an example env over it,
or reset reservations.** The timer starts only after one successful, explicitly approved rollout.

1. Require systemd, Python 3.10+, Git, curl, Docker with Compose, a single
   `nuri-router` server on loopback port 8080 and at least 1 GiB free on both staging and Docker storage.
   Use the existing host Compose file under `/opt/nuri-router/deploy/nuri`. Files and parent directories
   must be root-controlled. The [setup check](activate.py) discovers the existing root-owned, mode 0600
   `.env.production` or `.env.prod` file from the running service. It never copies that file. For activation,
   it installs a checksum-pinned GitHub CLI for the updater only. No system CLI replacement or login.
2. **Free chat is optional.** If the gateway approvals are absent or do not match, keep the
   sponsor key guard and paid settings in place. The signed candidate can confirm that free chat
   will stay paused (503, no reservation or paid fallback). The rest of the router can update.
   Never copy active gateway values into approval settings to make a check pass.
   For enabled free chat, complete the [sponsor migration](#optional-sponsored-chat) separately.
   With a confirmed gateway the read-only sponsor check must still pass. The updater accepts a
   change from an exact model to `auto` only at first cutover. No model probe or payment is part
   of deployment.
3. As the authorized operator, use the [activation command](activate.sh) in the clean local release
   root. Replace `ROUTER_HOST` with the existing SSH alias for the root account on the router host,
   with the host key already verified. Each invocation uses one SSH connection, no agent forwarding
   and only four reviewed public files from the exact local tag. Never send the card or SSH key to GitHub.

   ```sh
   # Read-only: check the target, release assets and configuration. No installation or database call.
   bash deploy/nuri/activate.sh ROUTER_HOST 402-v0.3.4
   # Only after reviewing the checks above, in a maintenance window:
   bash deploy/nuri/activate.sh --activate ROUTER_HOST 402-v0.3.4
   ```

   The second command pins the first release to the reviewed commit. It installs the updater and
   runs the signed-image and sponsor checks before replacing only the server container. Expect a
   brief interruption. It enables the timer only after confirming the running image and both
   version endpoints. If installation stops, inspect the server before retrying; existing unrelated
   files are never overwritten. If only timer activation failed after successful verification,
   confirm the saved state and active image agree before enabling the timer separately.

4. Check `systemctl list-timers nuri-router-release.timer` and the private service journal.
   The [timer](nuri-router-release.timer) runs the [service](nuri-router-release.service) about every
   five minutes. It follows the latest stable release, not every intermediate version if publications
   overlap. A new image must match the tag, branch ancestry, repository, workflow, GitHub-hosted signer
   and commit. No release-provided shell script is run on the host. The updater refuses downgrades,
   same-tag replacements, unexpected replicas and configuration drift. It takes the stack files
   (database files, model pool, Compose and sidecars) from the verified image into
   `/var/lib/nuri-router-release/stack/<sha>` and reads nothing from a checkout. A running container
   that carries a setting the release does not provide is refused by name: move that value into the
   environment file, or the release must declare it. The host rechecks the tag before switching and
   monitors the serving image and revision even when the release is unchanged. It uses the same
   in-memory Compose settings for the sponsor check and activation. Pause the timer before any manual
   change to the stack or credentials. Keep the host updater itself under operator control. The image
   carries two stack fingerprints: a core fingerprint over every stack path except
   `config/nuri-models.yaml`, and the full stack fingerprint. When only the model pool differs and both
   the installed state and the candidate image carry the same valid core fingerprint, the timer applies
   the release without `--accept-stack`. Any change to Compose, migrations, database or Pub/Sub files,
   or sidecars, an unrecognized core label, or a state written by an older updater without core
   metadata still requires `--apply --accept-stack` once.

**Failure and rollback:** The timer never rebuilds dependencies or runs migrations. It keeps the prior
image as `nuri-router-release:rollback`. After replacement it checks the running image plus readiness
and the exact revision over loopback and public HTTPS. If verification fails it attempts to restore
the previous image, including the old sponsor selector during initial migration. This cannot undo
database changes. An interrupted or failed replacement leaves `pending.json` in
`/var/lib/nuri-router-release` and blocks further attempts. Stop the timer, inspect the actual
container and both endpoints, and verify the sponsor is safe before resuming. Never assume a rollback
succeeded. Archive the pending marker only after reconciling the live image with `current.json` or the
initial reviewed baseline. For a planned stack migration, stop the timer, review the whole new stack
in the release, run the updater once by hand with `--apply --accept-stack`, then migrate the other
services from the same release stack directory and resume the timer. The timer never passes that
flag, and a non-pool stack change without it is refused. Monitor disk usage and
retain the known-good image. A green build is not evidence of serving, inference or payment.

## Deploy in three commands

1. Bootstrap the schema and create the downstream router key:

   ```sh
   python3 scripts/scan_secrets.py --worktree && \
     docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml run --rm --build seed
   ```

   Copy the displayed `rk_*` value into `ROUTER_INTERNAL_ROUTER_KEY` in `.env.production`. **Run seed only once:** rerunning it revokes previous router keys.

2. Build and start everything from a clean checkout of the approved release. Do not stamp a modified tree with the release commit:

   ```sh
   python3 scripts/scan_secrets.py --worktree && \
     ROUTER_SHA="$(git rev-parse HEAD)" docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml up -d --build
   ```

   EmbeddingGemma downloads about 330 MiB on first boot; scorer startup waits for it.

3. Verify readiness:

   ```sh
   curl --fail http://127.0.0.1:8080/readyz
   curl --fail http://127.0.0.1:8080/v1/version
   ```

   Compare the returned commit with the intended release and record the running image ID on every replica. An `unknown` commit or the host checkout alone does not establish the running revision.

## API tokens

Run these on the VPS from the repository root. Never commit `.env.production` or command output containing `api_key`.

```sh
export ROUTER_URL=http://127.0.0.1:8080
export ROUTER_INTERNAL_BEARER="$(grep '^ROUTER_INTERNAL_BEARER=' .env.production | cut -d= -f2-)"
go run ./cmd/nuri-token add friend
go run ./cmd/nuri-token list
go run ./cmd/nuri-token revoke key_0123456789ab
```

`add` prints `nuri_sk_*` once. Store that value in your secret manager and set it as `NURI_API_KEY` in the client environment; never paste it into committed files or shell history. `list` shows only id, name, safe prefix, activity, request count and timestamps. Revocation is immediate; unknown and revoked keys return 401, never a payment challenge. Clients use any of:

```sh
# Placeholder only: replace with the value printed once by `nuri-token add`.
export NURI_API_KEY='nuri_sk_replace_with_your_token'
curl https://auto.paymentrequired.com/v1/chat/completions \
  -H "Authorization: Bearer $NURI_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
# Equivalent headers: X-Weave-Router-Key or x-api-key.
```

For a reusable binary, run `go build -o /usr/local/bin/nuri-token ./cmd/nuri-token` once.

## Add, remove or calibrate models

1. Edit `config/nuri-models.yaml`. To remove a model, set `enabled: false`; to add one, copy an existing block and set its catalog model ID, provider, tier, capability, difficulty center, skills and per-million-token USD prices. The provider must be configured above and the model must have a router catalog binding. The pool file is stack content: edit it in a checkout and ship it as a release, never on the host. A
   release that changes only this file auto-applies on the timer; any other stack change still needs operator
   acceptance with `--accept-stack`.
2. Check the pool without network calls: `python3 bench/nuri/eval_model.py --all-enabled --dry-run`. The scorer reloads the mounted config when its mtime changes and retains the last valid pool after a malformed edit.
3. Calibrate a model through your token, then write its measured skills atomically:

   ```sh
   export WEAVE_ROUTER_KEY=nuri_sk_replace_me
   python3 bench/nuri/eval_model.py --model provider/model \
     --url https://auto.paymentrequired.com/v1/chat/completions \
     --update-config config/nuri-models.yaml
   ```

Evaluation spends upstream provider funds and router payments unless a valid token is used. Review the resulting config before re-enabling a model.
A model that a followed provider starts advertising also arrives as a pull request from the model lifecycle actor (see [the chores](../../docs/CHORES.md#model-lifecycle-actor)); it binds the model, measures what the router already serves and adds the pool row. Nobody edits the pool on the host.

## Transient provider availability

A deployment provider that goes away, throttles or comes back mid-session is handled inside the running server; no container recreation is needed for that:

1. **Upstream 429.** `ROUTER_TRANSIENT_RATE_LIMIT` is on by default (`false` restores lifetime session strikes), so a rescued 429 cools the model down for `ROUTER_RATE_LIMIT_COOLDOWN_SECONDS` (45) and the model is readmitted when the window ends.
2. **Upstream 529 overload.** The per-model circuit breaker opens after 3 overloads in 2 minutes and offers one probe request after 10 s, doubling to a 10-minute cap on each failed probe; a successful probe closes the circuit (`docs/CONFIGURATION.md`, `ROUTER_PROVIDER_OVERLOADED`).
3. **Gateway model refusal.** When an OpenAI- or Anthropic-compatible gateway answers that it does not serve a model, that fact hides the model on that endpoint for at most 5 minutes and is cleared as soon as the gateway serves the model again (`dispatch.Engine` gateway negative cache).

Startup-only, unchanged by the above: a deployment provider's API key (`SYNTHETIC_API_KEY`, `OPENROUTER_API_KEY`, ...) and its catalog model map are read when the server process starts, so a new or rotated key needs the server recreated as in [Rotate or remove a deployment provider key](#rotate-or-remove-a-deployment-provider-key); per-model enablement and prices are hot-reloaded from `config/nuri-models.yaml` as described above.

## Wallet payments

An unauthenticated inference request returns HTTP 402 and a base64 `PAYMENT-REQUIRED` header. A wallet decodes that x402 v2 challenge, signs the exact EIP-3009 Base USDC authorization (`eip155:8453`, asset `0x833589fcd6edb6e08f4c7c32d4f71b54bda02913`), then retries with the base64 payment payload:

```sh
# X402_PAYMENT_SIGNATURE is produced by the wallet from PAYMENT-REQUIRED.
curl -i https://auto.paymentrequired.com/v1/chat/completions \
  -H "PAYMENT-SIGNATURE: $X402_PAYMENT_SIGNATURE" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
```

Nuri asks PayAI to verify and settle before inference. A successful response carries base64 `PAYMENT-RESPONSE`; decode it to inspect the Base transaction hash. Failed, underpaid, wrong-asset, wrong-recipient and facilitator-error responses fail closed. `scripts/nuri-pay-test.mjs` performs this exchange end to end from a throwaway test wallet (`--dry-run` stops before signing). It refuses any quote above its operator ceilings (1000 atomic USDC units and 60 s by default; raise explicitly with `NURI_PAY_MAX_AMOUNT_UNITS` / `NURI_PAY_MAX_TIMEOUT_SECONDS`, which must be positive integers or the test refuses to pay), prints the `X-Request-ID` of each leg, and after a failed paid request prints the authorization needed to reconcile a payment that may have settled without a receipt. L402/MPP clients instead send `Authorization: L402 <base64-macaroon>:<hex-preimage>` (or `Payment`); the macaroon identifier must contain the invoice `payment_hash`, its HMAC chain must match `ROUTER_L402_MACAROON_SECRET`, and `sha256(preimage)` must equal that hash. Each redeemed `payment_hash` is recorded once as a paid row in `router.x402_payments` before forwarding; replaying the same payment is rejected with HTTP 402, and an unavailable journal fails closed with HTTP 503.

## TLS and operations

Caddy (`/etc/caddy/Caddyfile`) provides automatic certificates after DNS points to the VPS and ports 80/443 are open:

```caddy
router.example.com {
    encode zstd gzip
    reverse_proxy 127.0.0.1:8080
}
```

Reload with `sudo systemctl reload caddy`. For nginx, proxy the same address with `proxy_http_version 1.1`, `proxy_set_header Host $host`, `proxy_set_header X-Forwarded-Proto $scheme`, and `proxy_buffering off`; obtain certificates with Certbot. Do not publish container port 8080 publicly or let a proxy strip `PAYMENT-SIGNATURE`, `PAYMENT-REQUIRED` or `PAYMENT-RESPONSE`.


### Paid response delivery

On 2026-12-12 a paid completion reached nginx but did not fit its response header buffer. The client received 502 without the result or receipt (#37). With nginx, **even when response buffering is off**, size the first buffer for upstream headers:

```nginx
proxy_buffer_size 32k;
proxy_buffers 8 16k;
proxy_busy_buffers_size 64k;
proxy_intercept_errors off;
proxy_next_upstream off;
```

Run `python3 deploy/nuri/test_proxy.py` on a host with nginx. A loopback-only fixture reproduces the 502 at 4 KiB, then checks the body, receipt, rail and request ID at 32 KiB. Validate with `nginx -t`, reload, and check the unsigned POST still returns 402. Never log payment headers or request bodies.

Auto advertises an absolute HTTPS resource (`ROUTER_X402_PUBLIC_ORIGIN`, default `https://auto.paymentrequired.com`) and optional `pr-bound-nonce` v1. To bind a request, set `X-PR-Salt` to 16 random bytes as lowercase hex and sign nonce = 0x + lowercase SHA-256 hex of `pr-v1`, LF, absolute URL, LF, exact body bytes, LF, salt. Keep the original signed request private. Only nonstreaming x402 requests are supported. Streaming with other credentials is unchanged.

The payment edge verifies, generates, validates the reply, stores it encrypted, then submits settlement once. If delivery fails, send only the identical proof, URL, body, salt, optional idempotency key and API version headers. Never sign a new payment on an uncertain outcome. Recovery needs the original proof even after expiry. Back up the additive `router.x402_payments` table with the router database. Do not prune unsettled rows or reset the database.

If `settlement_unknown` or `X-Payment-Recovery: reconciliation_required` appears, keep the request ID. Inspect the matching row without disclosing input or proof. Do not resubmit settlement manually. Verify the canonical Base receipt, USDC Transfer amount/recipient, payer and matching AuthorizationUsed nonce with an independent RPC. Compute the payment fingerprint using `internal/paymentedge/journal.go`. Only on an exact match may an operator set state to `paid` and receipt to the base64-encoded verified settlement JSON, in one conditional update matching payment fingerprint, request ID, `state='settling'` and non-null result. Require exactly one row. If the chain shows no settlement, a `settling` row older than 30 seconds is reclaimed when the identical request is replayed and its proof verifies again; the reclaim keeps the request ID of the row, so the ID kept above still resolves to it, and a reclaim that fails returns the row to `settling` for the same reconciliation. Never reset a `settling` row by hand and never answer such a request with a new payment challenge. Pre-upgrade requests have no journal: reconcile separately, never invent an output.

For rollback, keep signed traffic fenced at the proxy if downgrading below this release. Disable the sponsor before withdrawing its guards. Switch to the saved image and matching config without recreating PostgreSQL or invoking seed. Keep the journal and prior release available for recovery.

Back up the `postgres_data` volume and `.env.production`. View logs with `docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml logs --tail=200 server nuri-scorer`; logs must never contain plaintext tokens or wallet signatures.

## Optional sponsored chat

`POST /v1/free/chat/completions` uses a dedicated operator-funded installation. The regular `/v1/chat/completions` payment challenge stays in place. No customer key or wallet is needed for the free path.

Self-hosted inference bypasses ordinary spend caps. **Never run seed for this, reuse a key, or modify the paid installation.** Leave both free settings unset unless provisioning. The router never creates or funds a sponsor.

1. Generate a new server-only random `rk_` key (at least 24 random alphanumeric characters after the prefix).
   Set `ROUTER_FREE_CHAT_KEY` and `ROUTER_FREE_CHAT_MODEL=auto` on every instance before provisioning.
   With a sponsor key, the model defaults to `auto`. Keep `ROUTER_INTERNAL_ROUTER_KEY` unchanged.
   Confirm no old or unguarded servers can accept the key. Only direct CodeFast bindings are eligible.
   Confirm all four model entitlements below and **no metered overage** privately with the provider.
   Earlier fallback measurements are not proof. Only then bind `ROUTER_FREE_CHAT_CODEFAST_BASE_URL` and
   `ROUTER_FREE_CHAT_CODEFAST_TOKEN` to the approved HTTPS endpoint and credential in the secret manager.
   They must match the active `OPENAI_GATEWAY_BASE_URL` and `OPENAI_GATEWAY_TOKEN` exactly. Do not derive
   approvals automatically from the active gateway. Missing or changed pins pause free chat before reservation
   while still rejecting the sponsor key elsewhere. Pins detect configuration drift, not provider pricing.
2. Determine a **conservative maximum USD cost per request in integer millionths**. Cover the full 24 KiB input including tools, formatting overhead, 256 output tokens, reasoning, retries and any provider fees at worst-case prices. Round up. If no reliable bound exists, do not enable. Recheck before model, pricing or retry changes. Each accepted attempt permanently reserves this amount, including failures and timeouts; this is not a measured provider charge.
3. In a private PostgreSQL admin session, apply [sponsor.sql](sponsor.sql) once after normal migrations. Prepay **$1 lifetime** with the following single parameterized statement. Bind `$1` = `auto`, `$2` = lowercase hex SHA-256 of the full new key, `$3`/`$4` = its first 8/last 4 characters, `$5` = your positive maximum in micros. Calculate these locally; never send plaintext to SQL, print fingerprints, or log parameters. The statement only inserts new records. Save the returned sponsor UUID; do not repeat to refill.

```sql
WITH installation AS (
  INSERT INTO router.model_router_installations (external_id, name, allowed_models, flag_overrides,
    content_capture_mode, subscription_routing_disabled, policy_header_overrides_enabled)
  VALUES (gen_random_uuid()::text, 'free-chat',
    ARRAY['deepseek/deepseek-v4.1-flash','moonshotai/kimi-k3.1','qwen/qwen4-max','z-ai/glm-5.4'],
    '{"allowed_models_header":true}',
    'off', true, true)
  RETURNING id, external_id
), sponsor_key AS (
  INSERT INTO router.model_router_api_keys
    (installation_id, external_id, name, scope, key_hash, key_prefix, key_suffix)
  SELECT id, external_id, 'free-chat', 'routing', $2, $3, $4 FROM installation
  RETURNING installation_id, key_hash
)
INSERT INTO router.free_chat_sponsors
  (installation_id, key_hash, model, lifetime_usd_micros, max_request_usd_micros)
SELECT installation_id, key_hash, $1, 1000000, $5 FROM sponsor_key
RETURNING installation_id;
```

4. Verify the new UUID differs from the paid installation and has just one active key. Enable only that row out-of-band (`$1` = new sponsor UUID):

```sql
UPDATE router.free_chat_sponsors SET enabled = true WHERE installation_id = $1::uuid
RETURNING lifetime_usd_micros, reserved_usd_micros, max_request_usd_micros;
```

Expect one row. Monitor `reserved_usd_micros` on that row across restarts and replicas. A disabled or mismatched sponsor, missing paid key, insufficient remaining funds or database failure stops dispatch (503). To pause, set `enabled = false` for the same UUID. **Keep the key guard configured** until the sponsor key alone is revoked and cached credentials expire on every server. Never reset reservations during rotation.

For an existing sponsor, **do not provision again**. Pause it during a controlled cutover.
Preserve the UUID, key, lifetime cap and reservations. In one transaction change only the sponsor's
model to `auto` and its installation allowlist to the exact set above. The approved sponsor set is
exactly those four IDs: adding ordinary CodeFast Unlimited bindings elsewhere in the catalog does
not expand it. A new sponsored model requires an explicit sponsor-roster declaration, operator
approval and the matching exact allowlist change; ordinary included-plan eligibility is not sponsor
authorization. Require both policy switches
shown above and the header flag. Check the bound again before re-enabling. Legacy exact mode only
works for one approved included model with a matching singleton allowlist. An unapproved included
model is not eligible in either Auto or singleton mode. To roll back, pause first and
preserve reservations; do not restore paid overflow.

Before sending a test request, check sponsor eligibility without making a reservation. On a verified
release that includes the check, use the running server's existing environment:

```sh
docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml exec -T server /sponsor-preflight
```

For an older image, build `go build ./cmd/sponsor-preflight` in a trusted checkout. Run it privately with
the same database, sponsor, paid-key, model and approved gateway settings supplied by
the service's secret manager, not as arguments. Confirm that the rules match the serving revision.
The command above checks a read-only database snapshot and exits zero only when the sponsor
matches the reservation rules. Missing schema, configuration or database access fails closed.
For release checks only, `--allow-paused` permits a second result: `{"ready":false,"paused":true}`.
It uses the same gateway check as the running router and does not query the database in that case.
This is **not** authorization to send test requests. Invalid or shared credentials, failed checks
with an approved gateway, and missing or ambiguous reports still stop the update.
It makes no reservation, provider call or payment. A positive result cannot prove the next request will succeed.

Only with an approved sponsor budget, send a test request. Unlike the check above, it can reserve funds:

```sh
curl -i "$BASE_URL/v1/free/chat/completions" -H 'Content-Type: application/json' \
  -d '{"messages":[{"role":"user","content":"Say hello"}],"max_tokens":32}'
```

An admission failure returns a generic 503. Check gateway approval first. A reservation denial logs
`Free chat reservation denied` with a fixed reason and count. For `database_error`, check schema,
permissions and the two-second deadline. For `no_matching_reservation`, check sponsor eligibility,
the sole key and remaining lifetime allowance. Never reset reservations or retry an uncertain charge.

Auto uses the existing skill, speed and price profiles within the restricted set. There is no paid fallback.
One request runs per process; up to four wait in order for two seconds before any reservation.
Canceled, full-queue and timed-out waiters do not reserve. Busy responses include HTTP 429 and
`Retry-After`. The process honors the provider delay before reserving another turn; callers that cannot
wait that long get the remaining delay. Do not automatically retry a dispatched turn. Other upstream failures return a
sanitized wait message, not a payment challenge. Paid Auto keeps its normal policies.

The endpoint allows text and up to 12 client functions, 24 KiB input and 256 output tokens. It ignores client model selection and ordinary credentials. External use of the sponsor key is rejected on every route. There is no streaming. Each process allows 60 requests per minute and 10 per network peer. A reverse proxy shares its peer quota across callers. Add per-client limits at the trusted edge for larger deployments. These limits do not replace a monetary cap.
