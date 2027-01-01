# Failover, rescue and dispatch errors

How `internal/proxy` recovers a failed turn, what it remembers about the failure, and how the failure reaches the client. Terminology follows [SEMANTICS.md](SEMANTICS.md); subscription funding rules are in [SUBSCRIPTION_ROUTING.md](SUBSCRIPTION_ROUTING.md); stream-commit and cancellation invariants are in [INFERENCE_BOUNDARY.md](INFERENCE_BOUNDARY.md).

## Dispatch plans and the prelude

- The never-stop loop governs the whole walk: any upstream error asks for the next route regardless of its status, wording or type, and the walk ends only when every route refused or answer bytes already reached the caller. A plan attempt budget never stops failover (`Budget().MaxAttempts` neither truncates the target list nor bounds same-target retries), and a caller that disconnects does not end the walk: the remaining attempts fail immediately against the dead context and the turn ends with the last route's error.
- Every route with a client, credentials and a binding is tried. Context fit, the caller's model allowlist, the request subset, product eligibility and hard filters no longer hide a route: oversized requests may reach small models and models outside the caller's allowlist can be used, and the upstream's own refusal moves the loop on. A provider without a client returns no binding (`ResolveBindingsForDispatch`), so that route is skipped and the original upstream error reaches the client.
- **Named compatibility exception (images):** on an image-bearing turn a known text-only catalog model (`ImageInputUnsupported`) is not dispatched as a rescue target, even when it has a client and a binding — a text-only answer would silently drop the image rather than refuse. The sibling walk and the automatic-rescue gate enforce this; all-down then ends the walk with the upstream error instead of a false success. A model the catalog does not declare stays eligible on a bound custom endpoint as a last resort. See [IMAGE_ROUTING_RESCUE.md](IMAGE_ROUTING_RESCUE.md) for the normal-selection / rescue asymmetry and the remaining limits. No credential, funding or refusal rule is widened.
- Trying another route is not widening a credential. Each attempt re-resolves its own binding and the final funding guard still applies, so depleted credits, spend caps and a subscription-only lane still prohibit a paid dispatch; see [SUBSCRIPTION_ROUTING.md](SUBSCRIPTION_ROUTING.md) and the credential rule in [CLAUDE.md](../CLAUDE.md).
- `dispatchPlanned` runs a surface's attempt closure through the dispatch executor and keeps the surface-level contract: per-binding headers, credential re-resolution on fallback, managed-subscription leasing and account rotation, prelude discard on retry, and the entrypoint's own error rendering on exhaustion.
- A turn can retry or fail over only while its prelude is buffered (`preludeBuffer.Committed` is false). After commit the only way to report a failure is an in-stream SSE error frame; a JSON envelope appended to a live stream is unparseable to the client. Native Responses bytes pass through verbatim, so no frame is synthesized into that stream.
- Fallback attempts re-resolve credentials against an empty header set: `shouldFailover` already ruled out client-credential paths, so each fallback binding uses the customer's BYOK key for that provider or the deployment key. A BYOK key resolved for one provider is dropped before another provider resolves (`ResolveAndInjectCredentials`).
- A routed model moves onto a provider the customer funds with a usable BYOK key, even when the catalog ranks it below a deployment-keyed provider (`preferCustomerKeyProvider`). When that BYOK attempt fails, the same model fails over to the remaining bindings only while Weave credits can fund the turn; with credits denied the turn stays on customer-funded capacity. The move only picks providers the translation plan and session strikes left enabled (the context prefilter already sized the routed model against every enabled binding), and never overrides a hard pin, a user-forced model, an honoured policy pin or an overload probe. Dispatch tries the routed binding first, then every remaining customer-keyed binding before any deployment-keyed one (`OrderedBindings`).
- A managed-subscription turn never fails over to a paid binding. `dispatch.Abort` marks a terminal failure (for example, a credential lease that could not be obtained) that the surface returns as-is, with no failover and no envelope.
- The terminal eligibility gate (`CheckEligibility` against the request's model boundary) runs before the first binding is tried.
- When an upstream error is replayed to the client, hop-by-hop headers, `Content-Length` and `Content-Encoding` are dropped: the body is re-rendered. A context overflow is not replayed raw; it is rendered in the client's native prompt-too-long shape.

## The rescue chain

`dispatch.RescueChain` is one turn's walk from the routed attempt through its rescues. It owns the served decision, bindings, marker and error while the walk runs. The failed primary's decision and error are captured before any rescue runs, because failover rewrites `decision.Model`; post-turn strikes always target the primary, never the rescuer.

Order on `/v1/messages` (`messagesRescue`): baseline rescue (re-dispatch the requested model on Anthropic) or the subscription retry (suppress the OAuth token and retry the same model once on the Weave or BYOK key after a 429, timeout, 401/403, model-access 404 or third-party-client 400), then the shared sibling rescue last.

Order on Chat and Responses (`chatRescue`): Codex and Claude subscription retries, the cyber-refusal retry, then the sibling rescue.

A candidate without a provider client is refused before dispatch only for turns that cannot be rescued: an explicit or forced model, a hard pin, an authoritative per-turn pin, a usage-bypass or caller-passthrough turn (`checkProviderOrAutoRescue`). An Auto turn that can be rescued enters the walk with that route skipped and is served by the next funded sibling, or ends with `provider not configured` when every route is down. The Responses ingress adds no outer recovery of its own: it finalizes the writer — `response.failed` only once a stream has started — and returns the classified error, which the handler renders as HTTP 502 `Provider not configured.` when nothing was written. The Responses writer is deliberately narrower than Chat: `armAutoRecovery` keeps the automatic extension and the ranked sibling gate (`SiblingReady`) off for it, so it reaches only the fixed score-ordered candidate list and never the automatic walk beyond it. That exclusion dates from the automatic ranked walk itself and carries no recorded reason in this repository's code, tests or docs; the writer announces the served model on a mid-turn switch (`SetRoutedModel`), which the fixed list needs and has.

Invariants:

- The deferred upstream error reaches the client exactly once. Whichever rescue owns the deferred flush writes it when it declines to run; a failed retry keeps the same dark model and holds the error so the sibling rescue can still serve.
- A managed-pool failure is rendered by the handler from the classified sentinel pre-commit; post-commit the proxy writes an in-stream frame but still returns the sentinel so the handler classifies and logs it.
- Telemetry (`crossFormat`, response summary, request stats) reflects the binding that actually served; `baseline_failover` is true only when the baseline actually served.
- Paid recovery is suppressed when credits are depleted. When the plan credential is the only reason the walk is open, the sibling walk waits for the plan's own 5xx; a 429 or timeout on the plan does not buy a paid sibling, and the walk then writes the held error itself.

### Pre-output early-stop redo

On a streaming `/v1/messages` turn the early-stop gate (`dispatch.EarlyStopGate`) can hold a terminal reply before any byte reaches the client and re-serve it on a higher-tier sibling (`ReasonEarlyStopRedo`). It arms when the reply would end the client's tool loop without a tool call:

- the client explicitly required a tool call (`tool_choice` `any` or a named `tool`, with tools in the request) — for any client and turn type. The requirement is read from the original request, so a served model whose `CapAutoToolChoiceOnly` downgrades the wire choice to `auto` does not erase it, and the sibling is emitted with the original requirement;
- or a Claude Code tool-result turn served below the top tier of its candidates.

`ROUTER_EARLY_STOP_REDO` gates it (`off` / `shadow` / `on`, org-overridable, default `off`). It never arms on a non-streaming, shadow, hard-pinned, caller-passthrough, usage-bypass or user-forced turn. A reply that already calls a tool, and an optional or absent tool choice, are served as-is.

The hold is bounded: the gate releases (commits) on a tool call, a non-`end_turn` stop reason, a 1 MiB hold cap or a 60 s hold timeout. Once output is committed there is no replay — a tool-less reply that already reached the client is delivered as-is, and a cancelled client's turn is not re-served. The re-served turn settles exactly once against the sibling that served it.

Chat and Responses have no equivalent pre-output hold: their terminal observer releases output as soon as any exists, so a required-tool reply there is already committed before a rescue could run. Extending the guarantee to those surfaces is remaining scope.

### Model switch at the output boundaries

A model switch is the walk serving a turn on a different route than the one it picked. Whether the switch is safe depends only on what the caller can already see, so the boundary is the commit:

| Boundary | What the caller holds | The walk | The turn |
| --- | --- | --- | --- |
| before the first output byte | nothing | the next route may serve the turn | settles exactly once, against the route that served it |
| after text | part of the answer | the turn is never replayed | ends with `upstream_outcome_unknown`; nothing settles |
| during a tool call | a tool block it may have started | the turn is never replayed, so the tool is never emitted twice | ends with `upstream_outcome_unknown`; nothing settles |

- The switch itself is the ordinary failover of the rescue chain: the failed route's refusal is followed by the next candidate's dispatch, and the served route owns the turn's accounting. A failed route that reported usage is not billed; the route that serves the turn is billed once, under its own model and provider.
- A replay is refused once the prelude is committed (`preludeBuffer.Committed`), which includes a tool call: a tool block that reached the caller is output, so the turn is not offered to another route. The failed route's tool call is therefore emitted once, never twice, and the caller never sees a second tool block for one turn.
- A committed failure ends the turn with an explicit recoverable checkpoint instead of silence: the classified error frame carries `upstream_outcome_unknown` (`ingress.CapacityOutcomeUnknownCode`) and the message "An upstream stopped responding after this turn was sent, so its outcome is unknown. Check whether the work completed before sending it again." The Anthropic path frames the error twice (the proxy's committed frame and the translator's own), so a client must treat the first `event: error` as the terminal one and ignore a repeat.
- The client owns the reconciliation, because only the client knows whether its tool ran: on `upstream_outcome_unknown` the caller must check whether the work (the tool call, the side effect it triggered, the upstream's own work) completed before it sends the turn again. The router never re-sends a committed turn, so a client that retries on its own is the only source of a repeated tool.
- A client that cannot reconcile must not resend the turn: the router's answer says the outcome is unknown, not that the work failed. Waiting for capacity (`capacity_exhausted`) is the only verdict a client may retry on its own, and the `x-should-retry: false` header says the opposite for an unknown outcome.

Pinned by `internal/proxy/model_switch_handoff_test.go` (`TestModelSwitchBeforeFirstOutputServesOnTheSiblingRoute`, `TestModelSwitchAfterTextNeverReplaysTheTurn`, `TestModelSwitchDuringToolCallNeverRepeatsTheTool`, `TestModelSwitchDuringChatToolCallNeverRepeatsTheTool`) and by the golden trace `anthropic_messages_stream_native_cut_during_tool_call_never_repeats_the_tool`.

### Sibling rescue candidates

- Roster-backed routes use only their ordered eligible groups; other routes append the candidate pool and paired model and prefer other providers. The walk no longer rejects a route on context fit: an oversized request may reach a smaller-window model, whose own overflow refusal moves the loop on.
- Every in-turn rescue (sibling failover and the cyber-refusal retry) resolves candidates under the same availability, exclusion and BYOK-gateway rules (`rescueDecisions`). A model the pool already excluded is never resurrected. The walk never returns the model that just failed.
- `rescueExcludedModels`: deployment and session demotions, models leased by another probe, and models the thread's billed usage says the request overflows.
- A BYOK gateway disables cross-provider failover (a foreign provider would 401), but gateway-aliased candidates reuse the held credentials and stay eligible (`gatewayRescueDecisions`); candidates behind a different gateway binding rank first. A gateway overflow walks only the other gateways, since same-gateway peers share the window that rejected it.
- A Codex or Claude plan is a funding source, not the only credential, so sibling rescue stays allowed for plan-served turns (`subscriptionSiblingAllowed`).
- An upstream billing failure removes that route for the current turn. A later request can try it again. The optional transient rate-limit policy handles throttling independently.
- After the selected target fails, every target on another provider is tried before another binding on the failed provider. An empty completion is a retryable failure: it is retried once on the binding that produced it, inside the same-binding retry budget, and the walk continues to the next route when the retries stay empty.
- **Refused account budget (CodeFast Unlimited):** the Unlimited package has no quota, only account rate limits, and both protocol bindings of one deployment key draw on that one budget (`providers.CodeFastUnlimitedAccount`). After an upstream 429 on such a binding, a later route on the same account is deferred behind the first callable route on an account that has not refused (`refusedAccountWalk`): the walk goes `codefast_unlimited_openai` → `codefast_unlimited_openai_2` instead of asking the refused account's Anthropic binding first. The deferred route stays in the walk and is asked when every earlier route refuses, so nothing is dropped; a sole account, an alternative without a client and a route a customer or client key funds keep the binding order. Only a proven 429 on a deployment-funded CodeFast Unlimited binding triggers it; every other provider, refusal and credential keeps the order it had.
- In-place retries on one binding (`sameBindingRetryDelay`) are bounded by a 10s budget measured from the start of that position, not from the failure: a first attempt that itself consumed the budget moves straight to the next route, and a retry is never started at or after the deadline (`TestRunDoesNotStartSameBindingRetriesAtOrAfterTheDeadline`). A sole planned route may retry in place twice (`MaxSameBindingRetries`); with another route planned, only an empty completion earns one retry. Idle, output-stall and slow-throughput sentinels and a response-header timeout never retry in place. The transport can veto the retry too: a `Terminal` failure, a `DirectFailover` binding, a ready sibling (`preferSibling`) and the blank-chat sentinel `errBlankChatCompletion` move the walk on directly. That sentinel is the native non-stream OpenAI-chat blank reply, so a blank non-stream chat reply is never retried in place, while the streamed empty completion and the other empty-completion paths are.
- An optional in-place retry that cannot start ends only that retry, never the walk: a failing `Prepare` on the retry, a `Prepare` or backoff that consumes the retry budget, or a backoff that cannot finish leaves the turn on the next planned route (`walkEnds`). The walk still ends when the caller cancelled or answer bytes already reached the caller, and the failover decision is taken for the attempt that failed, not the retry that never started.
- If every eligible candidate fails before response commitment, the client receives HTTP 503 with a fixed human-readable message. Provider names, model IDs, upstream status text and upstream JSON stay in structured server logs only.
- Last resorts, in order, once every eligible candidate has failed pre-commit: arms in a rate-limit cooldown (soonest to recover first, ties by name), models whose overload circuit is open on this replica, then session-lifetime strikes. Readmission lifts only the soft exclusion, stays inside the turn's scored pool (`strikesInRescuePool`, `rosterRescueAdmits`), and never applies to the cyber-refusal retry.

### Cyber-refusal retry

OpenAI's cybersecurity classifier declines the turn itself, so the retry must leave the vendor: a target on OpenAI is rejected. The gate is armed before the first upstream byte and withholds the preamble (bounded by `cyberRefusalHoldCap`) until it knows whether the stream is a refusal; while holding, `Flush` does not reach the client. The gate forwards `ArmOutputProgress` to the wrapped writer so the output-progress watchdog stays armed.

## Strikes, demotions and cooldowns

- `maybeDemoteArmAfterCommittedStreamFailure`: one strike after a committed stream died upstream, since such a turn can neither retry nor fail over.
- `maybeDemoteArmAfterRescuedFailure`: strike the primary after a pre-commit failure the sibling rescue handled, whether or not the rescuer served. Under `transient_rate_limit`, a buffered 429 or gateway 5xx gets a time-limited cooldown (`ROUTER_RATE_LIMIT_COOLDOWN_SECONDS`, see [CONFIGURATION.md](CONFIGURATION.md)) instead of a session-lifetime strike.
- No strike when the flag is off, the pin row is unaddressable, the turn was hard-pinned (utility turns and the native web-search passthrough write no session routing state), the pin was user-forced (`ReasonUserForceModel` and its tier-clamp suffix), the failure is not upstream-owned, or the caller's per-cluster allowlists name no other model (`clusterAllowlistsPinModel`; withdrawing it would fall open to another vendor). Strikes are not gated on a sticky hit.
- Strikes are soft (`AutomaticExcludedModels`): every enforcement site keeps the unfiltered pool when the exclusion would empty it, so a strike never widens the models configuration lets automatic routing choose.
- Arm-owned failures only (`isRescuedPrimaryFailure`): a 404 is remembered per gateway endpoint, a 529 belongs to the overload breaker, and a managed-pool error belongs to `maybeExpireSubscriptionArmPin`. A bare cancellation no longer ends the walk: the loop tries every remaining route, each attempt fails immediately against the dead context, and the turn ends with the last route's error.
- Watchdog sentinels (idle, output stall, slow throughput) are checked before cancellation: the watchdogs cancel the dispatch context with the sentinel as its cause, so a bare context check would misread a stall as a client disconnect.
- Post-commit SSE error renderers return a synthetic status wrapper; `dispatchErrorBehindFrames` peels every such wrapper (the Anthropic path can frame twice) and keeps statuses read from real responses.
- `demoteArmForSession` strikes every row the next turn merges (the sticky-state role, the base pin role and its HMM history row), expiring each in one strategy-guarded write so a late failure cannot reclaim a row another strategy already replaced. Writes use a context detached from cancellation so the strike lands after the client left.
- Pin eviction: a deterministic 4xx dead arm is evicted at once; other failures take `pinEvictionStrikeThreshold` (two) consecutive strikes.

## Provider overload (529)

- `maybeDisableProviderAfterOverload` expires both the active pin and the HMM history row, because `hmmStayPin` treats each as a stay candidate.
- The per-model circuit breaker (`ROUTER_PROVIDER_OVERLOADED`, overridable per organization) uses `breaker.Defaults()`: three overloads within two minutes open the circuit. Separately, `providerOverloadStrikeThreshold` disables a provider for one session after two consecutive overload-exhausted turns. Each circuit applies to its own kind of traffic: an organization's provider-direct requests see the shared circuits it confirmed with its own failures, and its requests through its own gateway see only its gateway circuits. A half-open probe readmits the model for one request of that kind: only provider-direct traffic claims and resolves a shared circuit's probe, and only an organization's own gateway traffic claims and resolves its gateway circuit's probe, so a success or a 529 through an organization's own gateway is evidence about that endpoint only.

## Context overflow

- The router never rewrites client history. The client receives its native prompt-too-long error and compacts itself. `contextOverflowMessage` starts with "prompt is too long" because Claude Code and opencode key reactive compaction on that phrase; OpenAI clients get `context_length_exceeded`. Beside the unchanged message, every client surface (Anthropic, OpenAI chat and Responses, Gemini, and the in-stream error frames) and the `contextWindowExceededClass` log line carry a `context_overflow` object: the served `model` and `provider`, the served model's `context_window`, the router's `estimate_tokens`, the requested `max_tokens`, and the upstream's own `upstream_tokens` / `upstream_limit` when it reported them.
- Upstream overflow is detected from provider error bodies (`upstreamContextOverflowMarkers`); rate limits never qualify.
- A request served on a larger-window model past the requested model's window is answered as an overflow, because the client budgets compaction against the window it asked for.
- A compaction turn that overflows every summarizer reports `CompactionUnservableError`, which does not unwrap to the overflow: answering a compaction turn with prompt-too-long would loop.

## Codex subscription quota

- `usage_limit_reached` and `insufficient_quota` mean the caller's plan cannot serve the turn. The turn falls back to an OpenAI API key (per-request BYOK or `OPENAI_API_KEY`) and the plan is marked spent. Without a fallback key, dropping the token is strictly worse than surfacing the upstream error.
- `codexExhaustionWindow` widens the recorded window to reach the reported reset, so a weekly limit is not forgotten after the default rolling window.

## Dispatch error classification

`ClassifyDispatchError` maps sentinels to client-facing classes; callers handle mid-stream failures and format-specific sentinels first. Order matters where sentinels wrap each other:

- a billing-gated pool refusal is classified before the pool cases;
- `ErrGatewayServesNoDeployedModel` before the generic policy-unavailable case it wraps;
- `ErrAllowlistEmptiesPool` before `ErrNoEligibleProvider`, which it wraps;
- context overflow before the generic upstream-status cases, so every client sees its native shape;
- upstream statuses are preserved so a buffered 429 or 5xx is not rewritten.

`FailureOwner` attributes each failed attempt (customer, router, provider) for telemetry; a committed stream the client abandoned is attributed to the cancellation, not the synthetic 502. Terminal messages name the owner of the failing attempt (a customer gateway by host) without changing status or error type.

## Stream cuts

`streamCutObserver` tees the attempt's writer and records the wire state when a committed stream dies: frame count, last event type and the gap since the last frame. It restarts for every attempt and keeps the first observation. Anthropic-shaped streams also record whether a content block completed, since Claude Code retries a cut turn only before that. Observers forward `ArmOutputProgress`; hiding it would downgrade the stream to byte-idle guarding.

## Translation planning

`planTranslation` restricts candidates to targets the compatibility matrix proves lossless. `ErrTranslationIntrinsicallyIncompatible` means no preserving target exists; `ErrTranslationCompatibleProviderUnavailable` means one exists but is not configured or authorized. Native search tools never cross provider families regardless of the rollout mode. See [TRANSLATION_COMPATIBILITY.md](TRANSLATION_COMPATIBILITY.md).
