---
name: Upstream sync problem
about: The daily merge of upstream main into paymentrequired needs a human
title: "[sync] "
labels: bug
---

## Run

- Date (UTC):
- Workflow run:
- Branch: `paymentrequired` (pushed / not pushed)

## Conflicts

```text
# git diff --name-only --diff-filter=U
```

## Failing checks

- [ ] report preview
- [ ] merge
- [ ] changed Go packages
- [ ] scorer tests
- [ ] architecture ratchet

## Proposed resolution

Fork behaviour wins, upstream style is kept. Name the fork behaviour and the upstream behaviour for each conflicting
file, and say which fork-only paths were restored.

## Safety

- [ ] `scripts/nuri-sync-upstream.sh --dry-run` reproduced locally
- [ ] Fork-only paths intact
- [ ] Root README is the branch version
- [ ] No upstream security fix or credential-isolation rule dropped

See [upstream sync](../../docs/ONBOARDING.md#upstream-sync-daily).
