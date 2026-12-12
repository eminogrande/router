---
name: Model-pool change
about: Add, remove, disable or re-measure a model in the live pool
title: "[pool] "
labels: enhancement
---

## Change

- [ ] Add a model
- [ ] Remove or disable a model
- [ ] Re-measure an existing model
- [ ] Change provider binding or prices

## Model

- Catalog model ID:
- Provider:
- Refusal-only: yes / no

## Why

One or two sentences: what the pool gains or loses.

## Measurement

```sh
python3 bench/nuri/eval_model.py --all-enabled --dry-run
```

```sh
export WEAVE_ROUTER_KEY='nuri_sk_replace_with_your_token'
python3 bench/nuri/eval_model.py --model provider/model \
  --url https://auto.paymentrequired.com/v1/chat/completions \
  --update-config config/nuri-models.yaml
```

- Samples and date:
- Measured quality, p50, cost:
- Config diff reviewed: yes / no

## Rollback

Set `enabled: false` in the pool config. The scorer keeps the last valid pool after a malformed edit.

Open models only: no closed model enters the automatic pool. See
[add or remove a model](../../docs/ONBOARDING.md#add-or-remove-a-model).
