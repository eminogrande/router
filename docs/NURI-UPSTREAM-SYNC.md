# Nuri upstream sync

This procedure merges `weave-os/router` upstream `main` into the fork's
`paymentrequired` branch without losing Nuri behavior. It runs every day at
05:00 UTC through `.github/workflows/nuri-daily-upstream-sync.yml`, with a
read-only server report at 05:30 UTC. Run it manually whenever an upstream
fix is needed. This is a source update, not a production deployment.

The `origin` remote is `https://github.com/weave-os/router.git`; the `fork`
remote is `https://github.com/eminogrande/router.git`. Fetch with full
history: Git's three-dot diff needs the common ancestor and cannot work in a
shallow checkout.

## Releases

Fork releases are cut from `paymentrequired`, use `402-v*` tags, and live in
[`eminogrande/router` releases](https://github.com/eminogrande/router/releases).
`NURI-CHANGELOG.md` is their single source of release notes. Upstream tags and
releases are tracked separately and are never changed by the fork release process.

Cut one from a clean `paymentrequired` checkout with `scripts/nuri-release.sh`.
It first scans the committed snapshot and tracked checkout. A finding or
scanner error stops the release before tagging. After a clean scan it reads
the newest `402-v*` section of the changelog, tags the branch tip, pushes
only that tag to the fork, and publishes the release. This does not deploy it.

## Reuse and fork-drift report (#398)

Before a routing change, and again after a sync, compare a fixed upstream
revision with a fixed fork revision:

```sh
python3 scripts/nuri_upstream_reuse.py --repo . --upstream origin/main --fork paymentrequired
```

It is offline and read-only: revisions must already exist locally, and the only
git commands it runs are `rev-parse`, `merge-base`, `diff`, `cat-file` and the
same `git merge-tree --write-tree` preview the dry run uses. That preview writes
only unreferenced tree objects (and, on conflicts, the conflict-marker blob)
into `.git/objects`: it creates no ref, touches no index and no worktree, and
makes no network call. The report never merges,
fetches, commits or pushes. `--print-checklist` prints the worker checklist
without reading a repository; `--json-out` and `--markdown-out` write the report;
`--no-index` skips the drift-index checks. Both output paths are refused when
they would overwrite an input file (the seam inventory or the drift index) or
each other. Each report is written to a temporary sibling file first and moved
onto its destination only after every report was written, so a destination
that cannot be opened or written leaves an existing report untouched and
removes the temporary files. The moves are one file at a time, not a
multi-file transaction: if the second move fails, the first destination already
holds the new report and the second keeps the old one. Any of these failures is
an input error (exit 2), never a traceback.

The report states, separately:

- the merge base, the paths **both** sides changed since that base (overlapping
  paths) and the paths the merge preview cannot merge (conflict paths);
- how each fork-differing path classifies: shared serving code, generated file,
  or fork-only addition;
- what upstream already provides, from
  `scripts/fixtures/nuri_upstream_reuse/upstream_seams.json`, for discovery,
  provider alias maps, model choices, credentials, dispatch, folding, selected
  versus served, billing and failover;
- an after-sync comparison for discovery, folding, selected versus served,
  billing and failover: which upstream seam paths the fork touched and which
  fork-only files carry the fork-specific behavior.

Exit codes: `0` no findings, `3` at least one finding, `2` input error.
Findings are `conflict`, `duplicate_seam` (a fork file re-declares a symbol
upstream provides in the same directory, e.g. a second `providers.ParseModelIDs`),
`upstream_supersedes` (upstream now declares the symbol the fork patch adds, so
the patch may be avoidable), `seam_removed`, `unindexed` (a differing path is
missing from the coverage appendix of
[NURI-CHANGES-vs-UPSTREAM.md](NURI-CHANGES-vs-UPSTREAM.md)) and
`index_count_mismatch` (that appendix no longer sums to the differing paths).

`duplicate_seam` compares the fork's new declarations only against the symbols
inventoried in `scripts/fixtures/nuri_upstream_reuse/upstream_seams.json`, not
against every symbol in the repository: a symbol upstream provides but the
inventory does not list is not reported. `upstream_supersedes` compares the
symbols both sides newly declare and, like `duplicate_seam`, only reports a name
declared in the same directory, because a name that collides across packages is
legitimate.

Known limits: a redeclaration is only reported inside one directory, because a
name that collides across packages is legitimate; declarations inside a grouped
`const (` / `var (` block and in test files are not read as drift; and the
seam inventory is a snapshot at the recorded upstream revision, so refresh it
when upstream moves a seam.

### Reuse checklist (before each routing change)

1. Name the upstream seam first: run the report and read "What upstream already
   provides". Extend that seam instead of adding a parallel one.
2. discovery: extend `providers.ModelLister` / `providers.ParseModelIDs` in
   `internal/providers` instead of adding a second lister or a second
   model-list parser.
3. folding: keep folding the same model across providers in the fork-only
   reconciliation code; upstream ships no pool lifecycle to extend.
4. selected versus served: keep the picked-model funding and notice seams in
   `internal/proxy` and record the binding that actually served the turn.
5. billing: keep exactly-once accounting in `internal/billing`; a fork addition
   must never debit, refund or record usage twice.
6. failover: keep every callable route in the rescue walk; a new rescue filter
   needs a named exception.
7. Record every differing path in the coverage appendix of
   [NURI-CHANGES-vs-UPSTREAM.md](NURI-CHANGES-vs-UPSTREAM.md) so the next
   comparison stays reproducible.
8. Keep the report read-only: the checker never merges, fetches, commits or
   pushes.

The offline regression suite builds synthetic two-branch repositories and
covers a clean fixture, a conflicting fixture, an avoidable duplicate seam, an
upstream-only feature that removes the need for a fork patch, a deleted seam and
a stale drift index:

```sh
python3 -m unittest scripts.test_nuri_upstream_reuse
```

## Automated path

Run from the repository root on `paymentrequired`:

```sh
scripts/nuri-sync-upstream.sh --dry-run
scripts/nuri-sync-upstream.sh
```

The dry run is report mode: it fetches upstream, inspects the merge with
`git merge-tree`, and reports incoming changes and conflicts. It does not
change the checkout, run tests, create commits, or push. On Git older than
2.38, which has no `git merge-tree --write-tree` preview, it merges inside a
throwaway clone instead. The normal run
merges, tests, and commits; it does not push. Review and push separately
with `git push fork paymentrequired`.

A real sync requires a clean checkout, an ancestor between upstream and the
branch, and `/tmp/nuri-embed-bench/bin/pytest`. A dry run also works with
uncommitted files but reports only committed branch content. Conflicts abort
before the merge starts and leave the original branch intact. A failed test
keeps the uncommitted merge for diagnosis and must not be pushed. Use `--help`
for all options.

## Daily automation

The GitHub workflow runs report mode first. Only a clean report continues to
a merge, tests for the changed Go packages, the scorer tests, the [offline measurement checklist](NURI-MAINTENANCE.md)
and the architecture ratchet. It pushes `paymentrequired` only
when every check passes. Conflicts or a failed check leave the branch
unpushed and open or update the issue **Upstream sync needs a human** in
`eminogrande/router` with the conflicting paths and the failing checks.

The server cron is a read-only second safety net. It clones the fork's
`paymentrequired` commit into a temporary directory, runs the same script in
report mode there, and writes `/opt/nuri-router/reports/sync-YYYY-MM-DD.md`.
It never touches serving files, tests, commits, pushes, or deploys. Install
or refresh it as root:

```sh
install -m 0755 deploy/nuri/upstream-sync-report.sh \
  /usr/local/sbin/nuri-upstream-sync-report
install -m 0644 deploy/nuri/upstream-sync.cron /etc/cron.d/nuri-upstream-sync
```

## Exact daily manual procedure

1. Confirm that `git branch --show-current` prints `paymentrequired` and
   `git status --short` is empty. Commit or shelve unrelated work first.
2. Fetch and update the remote reference without touching the checkout:

   ```sh
   git fetch --no-tags origin +refs/heads/main:refs/remotes/origin/main
   ```

   If the repository is shallow, run `git fetch --unshallow --no-tags origin
   +refs/heads/main:refs/remotes/origin/main` once.
3. Record the baseline and preview the merge:

   ```sh
   git merge-base origin/main paymentrequired
   git log --oneline paymentrequired..origin/main
   git diff --stat origin/main...paymentrequired
   git merge-tree --write-tree --name-only origin/main paymentrequired
   ```

   A nonzero `merge-tree` status means conflicts are listed after its tree
   object name. Stop and resolve them deliberately; do not force either side
   wholesale.
4. Merge upstream into the branch:

   ```sh
   git merge --no-ff --no-commit origin/main
   ```

   If Git reports conflicts, list them with `git diff --name-only
   --diff-filter=U`, resolve every file, inspect with `git diff --check`, then
   run `git add` only on the resolved files and `git commit` to finish the
   merge. To abandon the attempt, run `git merge --abort`.
5. Compare the [last working route check](../.agents/skills/model-catalog-sync/SKILL.md#reliability-check)
   before and after the merge. Hold the merge if Auto loses a working route, even when average
   benchmark results improve. Run the required checks from the repository root:

   ```sh
   go test ./...
   /tmp/nuri-embed-bench/bin/pytest -q sidecars/nuri-scorer/tests/
   /tmp/nuri-embed-bench/bin/python bench/nuri/maintenance.py
   make arch-ratchet BASE=origin/main
   ```

   All four must pass. If Go dependencies changed, also run `go mod tidy` and
   include its intentional result in the merge commit. Finish a successful
   merge with `git -c commit.gpgsign=false commit --no-edit`.
6. Review the merge and confirm Nuri-only files remain:

   ```sh
   git status --short
   git diff --check
   git diff --stat origin/main...paymentrequired
   git diff HEAD^1..HEAD --stat
   ```

   Refresh [the change list](NURI-CHANGES-vs-UPSTREAM.md) when the merge
   changes it. If the merge touched `README.md`, keep the branch version.
7. Push only the reviewed branch:

   ```sh
   git push fork paymentrequired
   ```

   Do not push to `origin` or treat this source merge as production recovery.
   If the push is rejected, fetch the fork branch and reconcile it explicitly;
   never force-push.

## Nuri-owned paths

Upstream must not replace these files or directories. They are fork additions
and have no upstream owner:

- `internal/paymentedge/**`
- `sidecars/nuri-embedder/**`
- `sidecars/nuri-scorer/**`
- `bench/nuri/**`
- `.github/workflows/nuri-measurement.yml`
- `clients/x402-pi-router/**`
- `config/nuri-models.yaml`
- `deploy/nuri/**`
- `docker-compose.nuri.yml`
- `docs/NURI-*.md`
- `docs/assets/402-router-logo.svg`
- `frontend/public/402-router-logo.svg`

Treat a deletion or unexpected edit of one of these paths during a merge as a
conflict even if Git resolved it textually. Restore the branch version and
review the result before continuing.

### The root README is ours

`README.md` on `paymentrequired` describes 402 Router, not upstream Weave
Router. It has an upstream owner, so it is not a fork-only path above, but a
merge conflict in `README.md` must be resolved by keeping ours: take the
`paymentrequired` version and reapply any upstream README change as separate
fork documentation. If a merge replaces `README.md` with upstream's version
without a conflict, restore the branch version before pushing. There is exactly
one README on this branch; do not recreate `README.nuri.md`.

## Shared files with Nuri edits

These files also receive upstream changes and therefore need manual semantic
review, not a blanket checkout from either side:

- `internal/router/catalog/catalog.go`
- `cmd/router/main.go`
- `cmd/router/policy_sidecars.go`
- `internal/policyclient/client.go`
- `internal/routingpolicy/**`

The real diff contains additional Nuri additions and edits outside that list;
the current inventory is in [NURI-CHANGES-vs-UPSTREAM.md](NURI-CHANGES-vs-UPSTREAM.md).
In particular, check the catalog provider files, policy sidecar contract,
payment token CLI and telemetry queries, provider adapters, deployment files,
and Nuri workflow files during conflict review.

### The dashboard brand files carry ours

The dashboard title and mark are fork branding. Upstream owns these paths, so
review a merge that replaces them even without a conflict, keep the 402 Router
title and the 🧭 compass from `docs/assets/402-router-logo.svg`, and reapply any
upstream layout change around them:

- `frontend/src/app/layout.tsx`
- `frontend/src/components/Logo.tsx`
- `frontend/src/app/(auth)/login/page.tsx`
- `frontend/src/shared/components/atoms/ExternalIcon/routerMarkImages.ts`
- `frontend/src/shared/components/atoms/ExternalIcon/ExternalIcon.tsx`
- `frontend/src/components/WalletAccount.tsx`
- `frontend/src/app/tabIcon.ts` and its tests
- `frontend/public/favicon.svg`, `frontend/public/favicon.ico` and `frontend/public/apple-touch-icon.png`
- `internal/api/feedback/static/weave.svg` (the existing URL serves the compass)

Keep the fallback ICO in `public/`, not in `src/app/`. An app-level icon would override
the versioned tab icon. Run the frontend icon tests after syncing.

The root `.gitignore` ignores every `assets/` directory, so the logo is tracked
only because it was force-added. Re-add it with `git add -f` if a merge or a
clean checkout drops it.

## Conflict-resolution rule

**Nuri behavior wins; upstream code style is kept.** Preserve Nuri's routing,
payments, model-pool, training, and dashboard behavior while retaining
upstream's package boundaries, naming, formatting, generated-code conventions,
and tests. Never discard an upstream security fix or credential-isolation rule
just to make the merge compile.

For each conflict:

1. Identify the Nuri behavior and the upstream behavior before editing.
2. Reapply the Nuri behavior on top of the newest upstream structure. Do not
   blindly use `--ours` or `--theirs`.
3. For Nuri-only additions, restore the `paymentrequired` version. For
   `README.md`, keep ours. For other shared files, combine both changes and
   keep upstream style.
4. Regenerate generated artifacts with their owning tool instead of editing
   conflict markers by hand where possible.
5. Add or update a regression test when the conflict changes behavior, then
   rerun all three required checks. Leave unrelated upstream changes intact.
