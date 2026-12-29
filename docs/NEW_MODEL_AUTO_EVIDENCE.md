# New-model Auto evidence

Issue #377 adds an offline cross-layer regression for a model that is new to the Nuri pool. It does not change the production catalog, pool, routing defaults or serving configuration.

## Reproduce

```sh
PATH=/usr/local/go/bin:$PATH go test ./internal/proxy -run '^TestNewModelAuto' -count=1
```

The test needs only Go, stock Python 3 and the checkout. It opens loopback HTTP only, uses no provider key, makes no paid call and does not load the XGBoost or embedding artifact.

## Evidence chain

| Layer | Exercised behavior |
| --- | --- |
| Discovery | `modeldiscovery.Compare` reports the advertised IDs as unbound. The lifecycle actor's real identity functions fold a route/variant alias into one catalog ID and keep a different build separate. |
| Go eligibility | `policy.Resolver` builds the canonical candidate and its independent custom bindings. Caller exclusions remove a model before the scorer. |
| Scorer input | The loopback bridge records the exact candidates sent by `policyclient`. The test pins canonical roster/catalog/upstream IDs, provider, tier, prices and the absence of preferred models. |
| Selection | The bridge calls the production `score_candidates`, `classify_task_domain`, capability-table and routing-preference code. Only classifier difficulty is a deterministic task fixture. |
| Wire identity | The fake provider applies the production `requestcontext.ApplyModelAlias`; attempts record canonical model, provider, wire model and external-key ID. |
| Serving identity | Response headers, attempts, telemetry and the single debit identify the binding that actually served. |
| Rescue | An upstream 503 moves from binding A to independent binding B. Each attempt carries only its own key, and the turn is debited once. |

## Pinned baseline

`internal/proxy/testdata/new_model_auto/baseline.json` pins selected, served and attempted identities for three tasks before and after measurement.

| Task | Unmeasured | Measured | Why |
| --- | --- | --- | --- |
| Easy general | New model | New model | The newcomer default fits the easy turn and its custom binding is cheaper. |
| Coding | Incumbent | New model | The measured coding skill changes the winner. This is the only changed winner. |
| Hard reasoning control | Incumbent | Incumbent | The incumbent's measured reasoning profile and high difficulty center still win. |

The test fails if any other winner changes. It also fails if a healthy wire alias changes candidate scores, or if an unmeasured build receives a measured build's score.

## Boundary cases

- **Excluded:** Go removes the model before scorer input; no custom attempt occurs.
- **Disabled in the pool:** Go still offers the binding, the scorer drops the explicitly disabled ID, and the incumbent serves.
- **Unavailable client:** the selected route is never called. Auto now arms the rescue walk and serves a callable funded route from both OpenAI Chat and Anthropic Messages.
- **Wrong credential:** the pre-I/O funding denial remains terminal, carries only that binding's key, and is not debited.
- **Upstream failure:** the walk tries the second independent binding, preserves credential isolation and debits once.

## Repair

The unavailable-client regression first failed because both entrypoints returned `provider not configured` before the Auto rescue chain was armed. The repair keeps the early refusal for explicit, pinned, shadow and non-rescuable turns, while allowing an automatic turn to reach the existing rescue walk. A route without a client is still never called.

## Limits

- Classifier difficulty is a deterministic fixture; XGBoost and embedding inference are not exercised.
- Provider clients, telemetry and billing are in-memory fakes; no live inference or production data is used.
- The synthetic model is an unknown custom-endpoint model with two bindings, not a generated production catalog row.
- Router timings and quality are reported separately. Model latency is not measured by this test.
- Other ingress surfaces, session pins, real credentials and production serving admission are outside this regression.

## Upstream reuse

Upstream `main` supplies the Go policy sidecar router, resolver, dispatch rescue chain and golden-test patterns reused here. The Nuri scorer, model lifecycle actor and their offline bridge are fork-only; upstream has no equivalent package to run for this proof.
