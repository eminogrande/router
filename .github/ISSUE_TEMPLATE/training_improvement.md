---
name: Training improvement
about: Change the training data, the difficulty model or the promotion gate
title: "[training] "
labels: enhancement
---

## What should improve

One or two sentences: the routing behaviour or metric this targets.

## Data source

- [ ] MIT benchmark rows
- [ ] Rows authored in this repository
- [ ] Operator sessions or open-model judged turns
- [ ] Other:

Upstream router outputs are never allowed as rows or judge labels.

## Plan

- Current artifact version:
- Candidate version:
- Holdout rows (at least 300):
- Route p95 budget: 50 ms
- Labels must not leak into the scorer input: yes

## Evidence

Offline metrics from the training report, with row counts and split. Do not quote a previous version's metric as the new
version's result.

See [training data, retraining, and promotion](../../docs/ONBOARDING.md#training-data-retraining-and-promotion) and the
[standing rules](../../docs/ONBOARDING.md#standing-rules).
