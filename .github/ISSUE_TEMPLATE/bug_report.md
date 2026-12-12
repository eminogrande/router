---
name: Bug report
about: Something in 402 Router behaves wrongly
title: "[bug] "
labels: bug
---

## What happened

One or two sentences. Include the exact endpoint or command.

## How to reproduce

```sh
# minimal request or command, with placeholder tokens only
```

## Expected vs actual

- Expected:
- Actual:

## Where it runs

- [ ] Local stack (`docker-compose.nuri.yml`)
- [ ] Server (`https://auto.paymentrequired.com`)
- [ ] Scorer or embedder sidecar
- [ ] Payment edge
- [ ] Other:

## Evidence

Redacted logs, request id, or the failing test name. Never paste tokens, key hashes, payment signatures or full request
bodies. For a routing or retry bug, add the model and provider that served the turn.

## Checks

- [ ] `go test ./...` (or the named package) run
- [ ] `python3 scripts/agent_checks.py plan --base origin/main` reviewed
- [ ] A failing regression test exists before the fix

See [onboarding](../../docs/ONBOARDING.md) for the run commands and the standing rules.
