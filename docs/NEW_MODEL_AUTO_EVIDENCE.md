# New-model Auto evidence

Issue #377 (PR #408) tests Auto selection for a new model and changes how Chat and Messages handle a missing provider client. The catalog, pool and funding settings are unchanged.

## Funding decision before merge

Previously a missing client ended the request before dispatch. With this change, an eligible Auto turn can reach another provider through the existing rescue path. If that route uses metered capacity, a request that previously failed without charge can now incur a charge. Review and explicitly accept this behavior before merging.

The fixture verifies that the alternate serves with its own credentials when allowed. In the same setup, `TestNewModelAutoMissingClientRespectsCreditDenial` denies deployment credits. Both Chat and Messages return an error with no upstream attempt or debit. This check covers the deployment credit guard. A separately authorized metered provider key has its own billing terms.

The discovery half — a reproducible report of every advertised model — is tracked separately in #375. This guide proves only that a discovered model *can* be selected and served; the catalog inventory itself lives on the #375 branch and is not edited here. Cross-PR linking: #375 produces the advertised-ID report, this PR consumes its identity functions (`modeldiscovery.Compare`, alias folding) and shows the serving path.

## Reproduce

```sh
GOMAXPROCS=1 go test -p 1 ./internal/proxy -run '^TestNewModelAuto' -count=1
```

The test needs only Go, stock Python 3 and the checkout. It opens loopback HTTP only, uses no provider key, makes no paid call and does not load the XGBoost or embedding artifact.

## Evidence chain

| Layer | Exercised behavior |
| --- | --- |
| Discovery | `modeldiscovery.Compare` reports the advertised IDs as unbound. The lifecycle actor's real identity functions fold a route/variant alias into one catalog ID and keep a different build separate. The test compares these constants; it does not yet feed the discovered IDs into the harness alias maps or roster (see #375). |
| Go eligibility | `policy.Resolver` builds the canonical candidate and its independent custom bindings. Caller exclusions remove a model before the scorer. |
| Scorer input | The loopback bridge records the exact candidates sent by `policyclient`. The test checks the candidate IDs, provider, tier and absence of preferred models. The test projection omits prices, so a price change can pass if the asserted results stay the same. |
| Selection | The bridge calls the production `score_candidates`, `classify_task_domain`, capability-table and routing-preference code. Only classifier difficulty is a deterministic task fixture. |
| Wire identity | The fake provider applies the production `requestcontext.ApplyModelAlias`; attempts record canonical model, provider, wire model and external-key ID. |
| Serving identity | Response headers, the last successful attempt, `DecisionProvider`/`DecisionModel` telemetry and the single debit's `RouterModel` all name the binding that actually served, and the caller's body carries answer text on both surfaces. |
| Rescue | An upstream 503 moves from binding A to independent binding B. Each attempt carries only its own key, and the turn is debited once. |

## Pinned baseline

`internal/proxy/testdata/new_model_auto/baseline.json` pins selected, served and attempted identities for three tasks before and after measurement.

| Task | Unmeasured | Measured | Observation |
| --- | --- | --- | --- |
| Easy general | New model | New model | The newcomer wins with both profiles. |
| Coding | Incumbent | New model | Only the coding winner changes when the full profile changes. |
| Hard reasoning control | Incumbent | Incumbent | The incumbent wins with both profiles. |

The test fails if any other winner changes. It also fails if a healthy wire alias changes candidate scores, or if an unmeasured build receives a measured build's score.

## Boundary cases

- **Excluded:** Go removes the model before scorer input; no custom attempt occurs.
- **Disabled in the pool:** Go still offers the binding, the scorer drops the explicitly disabled ID, and the incumbent serves.
- **Unavailable client:** the selected route is never called. Auto now arms the rescue walk and serves a callable funded route from OpenAI Chat, Anthropic Messages and a Responses writer on the Chat surface. The incumbent attempt never inherits a custom binding key.
- **Blocked turns:** an explicit (non-Auto) model and a user-forced turn are refused with `provider not configured` before any upstream call, telemetry row or debit, mirroring the `armAutoRecovery` guard in the entrypoint precheck.
- **Wrong credential:** the pre-I/O funding denial remains terminal, carries only that binding's key, and is not debited.
- **Upstream failure:** the walk tries the second independent binding, preserves credential isolation and debits once.

## Repair

The unavailable-client regression first failed because both entrypoints returned `provider not configured` before the Auto rescue chain was armed. The repair keeps the early refusal for explicit, pinned, shadow and non-rescuable turns, while allowing an automatic turn to reach the existing rescue walk. A route without a client is still never called.

The shared `checkProviderOrAutoRescue` precheck combines each entrypoint’s restriction with `route.UserForced`. For OpenAI Chat, #411 removes the Responses-writer restriction so Auto can rescue through that writer; `responses_auto_rescues_from_the_clientless_route` pins a usable incumbent response, one upstream attempt and one debit. Explicit/non-Auto Responses remains fail-closed in `explicit_model_is_refused_without_rescue`. The user-forced term is a mirror of the dispatch guard; in this harness a forced turn is already refused by the hard-pin rules, so `TestNewModelAutoForcedTurnIsBlockedFromTheClientlessRescue` pins the behaviour rather than reproducing a precheck failure.

## Limits

- Classifier difficulty is a deterministic fixture; XGBoost and embedding inference are not exercised. The "measured" pool differs as a whole profile from the "unmeasured" one; this is not a coding-only ablation of the scorer.
- Provider clients, telemetry and billing are in-memory fakes; no live inference or production data is used. A debit count of one proves exactly-once accounting against the fake repo, not the correctness of the cost or any live billing.
- The synthetic model is an unknown custom-endpoint model with two bindings, not a generated production catalog row. Its fake pricing is unknown to the catalog, so billing logs a `zero-value catalog pricing` error line for the served turn; that warning is expected here and is not a cost claim.
- The scorer bridge records every exchange on its loopback `/requests`; the test compares candidate IDs and scores against constants, it does not yet drive the harness's alias maps or roster from the discovered IDs.
- Router timings and quality are reported separately. Model latency is not measured by this test.
- Other ingress surfaces, session pins, real credentials and production serving admission are outside this regression.

## Upstream reuse

Upstream `main` supplies the Go policy sidecar router, resolver, dispatch rescue chain and golden-test patterns reused here. The Nuri scorer, model lifecycle actor and their offline bridge are fork-only; upstream has no equivalent package to run for this proof.
