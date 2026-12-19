# Provider failover round — 2026-12-17

Created: 2026-12-17
Last edited: 2026-12-17

One round, five independent tasks, one worker per task. The orchestrator runs
every Test itself before accepting a task. Rules: nothing hardcoded to one
provider, key or model; a failed provider is skipped for the current request
only; the router gives up only when nothing can answer.

## 1. Provider order and automatic fallback

Problem: router keeps retrying lanes that cannot answer.
Solution: one provider order, always move on.

a) add one priority list of providers in settings
b) send request to first provider
c) if it fails, next provider, same model
d) if none has that model, router picks another
e) keep going until one model answers
f) skip a failed provider for the rest of this request
g) every new request starts again at the top

Goal: router only fails when nothing can answer.

Test: in the router's own tests, make first provider return 403; pass if same
request is answered by another provider and next request tries the first again.

```sh
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" \
  go test ./internal/dispatch/ -run TestProviderPriorityOrderAndPerRequestSkip -count=1
```

## 2. Any failure or refusal makes the router switch

Problem: forbidden, refused and no-credit answers are not treated as failure.
Solution: extend the existing switch.

a) keep Weave's existing switch for timeouts and server errors
b) add forbidden
c) add refused requests
d) add out-of-credit
e) switch provider first, then model, within the same request

Goal: every dead or refusing provider steps aside on its own.

Test: in router tests, make a model return a refusal; pass if same request is
answered by another model.

```sh
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" \
  go test ./internal/dispatch/ ./internal/proxy/ -run TestRefusalTriggersFailover -count=1
```

## 3. Tests and training never fail for lack of access

Problem: test key locked to a few models.
Solution: any key, any model, skip what is down.

a) daily test uses any key and any model
b) training labels use any key and any model
c) pick models by availability
d) skip unavailable, continue with rest
e) run daily test once

Goal: measuring and training never stop for lack of access.

Test: on the server, run daily test with one model made unreachable; pass if
exit code 0 and reports every other model.

```sh
ssh -o BatchMode=yes root@116.203.208.144 \
  'bash /opt/nuri-chores/tmp/round1-task3/daily-test.sh; echo exit=$?'
```

## 4. A new scoring model can pass the promotion check

Problem: check measures the live router, not the new model.
Solution: measure the candidate itself.

a) check uses candidate's own speed
b) add a test where a slower candidate is refused
c) run tests

Goal: only a faster and better scoring model gets promoted.

Test: repository test suite; pass if new test fails on old code, passes on
new, all others stay green.

```sh
cd sidecars/nuri-scorer && \
  /tmp/nuri-scorer-venv/bin/python -m pytest tests/test_continuous.py -q
```

## 5. The startup file works again

Problem: it names an image deleted during cleanup.
Solution: point it at the running image.

a) replace missing image name with running one
b) check file loads without errors

Goal: manual restart from the file works.

Test: on server, load file with container tool in check mode; pass if exit 0
and every named image exists locally.

```sh
ssh -o BatchMode=yes root@116.203.208.144 '
  docker compose -p nuri-router -f /opt/nuri-router/docker-compose.nuri.yml config -q &&
  for img in $(docker compose -p nuri-router -f /opt/nuri-router/docker-compose.nuri.yml config --images); do
    docker image inspect "$img" >/dev/null || exit 1
  done; echo exit=$?'
```

## Results

Appended by the orchestrator at round close-out.

Task 1 — provider order and automatic fallback: done. The blocker was the
fork-only 120 second provider cooldown, which stripped providers before routing
and let the router resolve zero candidates. Deleted in #72; upstream's own
next-model loop applies.

Task 2 — any failure or refusal makes the router switch: done. The same cooldown
blocked it, and #63 fixed the context estimate that made eligible models look
too small for the request.

Task 3 — tests and training never fail for lack of access: not done, tracked in #87.

Task 4 — a new scoring model can pass the promotion check: not done, tracked in #88.

Task 5 — the startup file works again: done. `/opt/nuri-router/docker-compose.nuri.yml`
names only images that exist locally; the deleted names were already replaced.

This round is superseded by the current work; see #86 for the decision log.