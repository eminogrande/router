Created: 2026-12-30
Last edited: 2027-01-01

# Reply guidance (Auto requests)

Operator-opt-in, off-by-default reply instructions appended to the outbound system text of **Auto** coding requests on the OpenAI Chat, OpenAI Responses and Anthropic Messages surfaces. Routing, retries, billing, tools, token limits and returned bytes are untouched: guidance is added only to the prepared upstream request body, after every other field is derived.

## Fragments (exact text)

`reply_guidance_action_first` (`ROUTER_REPLY_GUIDANCE_ACTION_FIRST`, `flags.KeyReplyGuidanceActionFirst`), `translate.ReplyGuidanceActionFirst`:

```
Lead with the answer or the next action, before any preamble. For prose, use at most five short numbered steps and keep progress visible. When blocked, state the current state and one next step. Skip filler and restatement. Keep the requested language, complete answers, every explicit task requirement, every needed tool call and every safety check.
```

`reply_guidance_terse` (`ROUTER_REPLY_GUIDANCE_TERSE`, `flags.KeyReplyGuidanceTerse`), `translate.ReplyGuidanceTerse`:

```
Use terse language that keeps every detail: short sentences, no filler, no restatement. Keep code, identifiers, commands, error text and exact values verbatim. Keep the requested language, complete answers, every explicit task requirement, every needed tool call and every safety check.
```

`reply_guidance_minimal_changes` (`ROUTER_REPLY_GUIDANCE_MINIMAL_CHANGES`, `flags.KeyReplyGuidanceMinimalChanges`), `translate.ReplyGuidanceMinimalChanges`:

```
Change as little code as possible: prefer deleting or simplifying to adding, keep edits reversible and scoped to the request. Include the smallest check that would fail if the change breaks, and keep existing tests, style and checks intact. Keep the requested language, complete answers, every explicit task requirement, every needed tool call and every safety check.
```

Fragments are joined with a blank line in the order action-first, terse, minimal changes. Each flag is independent; any subset works.

Every fragment ends with the same preservation sentence (`translate.replyGuidancePreserve`): requested language, complete answers, explicit task requirements, needed tool calls and safety. It is repeated inside each fragment because any subset can be the only guidance a request receives, so the combined text carries it once per enabled fragment. No fragment asks for a second generation or a rewrite of the answer.

## Where guidance is applied

| Surface | Hook | Outbound field |
| --- | --- | --- |
| Anthropic Messages (and chat/Responses requests served by an Anthropic-family provider) | `translate.PrepareAnthropic` → `translate.AppendReplyGuidance(FormatAnthropic)` | appended to the last `system` text block (keeps its `cache_control`), or a new string when `system` is empty |
| OpenAI Chat outbound | `translate.PrepareOpenAI` → `FormatOpenAI` | merged into a first `system`/`developer` message, else a system message is prepended |
| Responses outbound (translated) | `translate.PrepareOpenAIResponses` → `FormatOpenAIResponses` | `instructions` extended or created |
| Responses outbound (Codex native passthrough) | `proxy.chatTurnDispatch.dispatchAttempts` in `chat_turn_dispatch.go` → `translate.WithReplyGuidance(FormatOpenAIResponses)` on `chatAttemptDeps.responsesBody` | `instructions` extended or created |
| Gemini inbound (Auto requested on the Gemini `generateContent` surface) and Gemini outbound | `translate.PrepareGemini` → `FormatGemini` | new `systemInstruction.parts` text part |

Decision point: `proxy.replyGuidance(ctx, formats, env, requestedModel, turnType)` in `internal/proxy/reply_guidance.go`, where `formats` is the service's `ingress.Formats` (deployment defaults behind `ReplyGuidance*Enabled`), set once per turn into `translate.EmitOptions.ReplyGuidance` in `messages_emit_options.go` and `openai_chat_entrypoint.go` (`chatEmitOptions`). The native Responses passthrough reads the same fragments in `chat_turn_dispatch.go`. Every attempt (including retries and model switches) rebuilds the body from the original envelope with the same fragments.

## When it is skipped

- Flags off. The published default is off; a deployment can turn a flag on at start-up with its `ROUTER_REPLY_GUIDANCE_*` environment variable, and an org override wins over the deployment default. The owner can also toggle only `reply_guidance_action_first` through the admin control below. Off produces today's bytes exactly.
- Requested model is not Auto (`auto`, `weave-auto`, `weave-auto-beta`, or the `weave-auto-efficient` profile).
- Turn type is not main loop, tool result or sub-agent dispatch (classifier, compaction, title, recap and probe turns are untouched, so the classifier scoring input is byte-identical).
- The request declares strict structured output (`env.StructuredJSONOutput()`: `response_format`/`text.format`/`output_config.format` other than text).
- A Responses request whose translation requirements report structured output (`router.TranslationRequirements.StructuredOutput`). That signal is conservative: it is set whenever `text.format` or `response_format` is present, so an explicit `text.format` of type `text` can also suppress guidance.
- A fragment's exact text is already present in that target's system text (no stacking). For Responses that is top-level `instructions` plus `system`/`developer` input messages with string content or `input_text`/`text` parts; user and tool text never counts.
- The target system/instructions field has an unexpected shape (for example non-string Responses `instructions`, non-object or non-standard Gemini `systemInstruction`, non-array Chat `messages`, or unknown Anthropic `system`): the body is returned byte-identical, never replacing caller content.
- Guidance transformation is best effort: any guidance-only failure leaves the original outbound body and never prevents an attempt.
- Provider/route selectors, credentials, funding, availability, token limits and tool definitions are never changed by this feature.

## Turning action-first on for one installation

The owner can toggle only `reply_guidance_action_first` for the authenticated admin installation on the self-hosted admin API: `GET`/`PUT /admin/v1/reply-guidance/action-first`. It is behind the admin cookie, not a routing key, takes no installation ID, and the GET reads without creating an installation. It changes no deployment default, compose env or other flag value.

1. Log in with the dashboard password and keep the cookie jar:

   ```bash
   curl -sS -c jar -X POST https://<router>/admin/v1/auth/login \
     -H 'content-type: application/json' -d '{"password":"<admin password>"}'
   ```

2. Read the current state:

   ```bash
   curl -sS -b jar https://<router>/admin/v1/reply-guidance/action-first
   # {"mode":"inherit","overrides_disabled":false}
   ```

3. Turn action-first on for this installation:

   ```bash
   curl -sS -b jar -X PUT https://<router>/admin/v1/reply-guidance/action-first \
     -H 'content-type: application/json' -d '{"mode":"on"}'
   ```

4. Revert when needed: `{"mode":"off"}` pins this installation off, or `{"mode":"inherit"}` removes this override and returns to the deployment default (off unless the deployment env var says otherwise).

`on` and `off` write a boolean override for just this key; `inherit` deletes just this key. Unrelated flag overrides are preserved, and the installation cache is invalidated so the next Auto request sees the change. When `ROUTER_FLAG_OVERRIDES_DISABLED=true`, GET reports `"overrides_disabled": true` and PUT returns `409 flag_overrides_disabled` without writing.

The GET `mode` is the stored override, not the effective serving value. While `overrides_disabled` is `true`, serving uses the deployment default: an `"on"` mode means the stored override would apply once overrides are enabled, not that this request will receive guidance.

## Interfaces

- `translate.EmitOptions.ReplyGuidance []string`
- `translate.AppendReplyGuidance(body []byte, format translate.Format, fragments []string) ([]byte, error)`
- `translate.WithReplyGuidance(body []byte, format translate.Format, fragments []string) []byte` (best effort; the original bytes on any failure)
- `proxy.replyGuidance(ctx context.Context, formats ingress.Formats, env *translate.RequestEnvelope, requestedModel string, turnType turntype.TurnType) []string`

## Limitations

- Best effort: an instruction, not enforcement. Compliance is unmeasured here; measure with the paired procedure below and the offline five-arm plan in `bench/nuri/reply_guidance_plan.py` (see `bench/nuri/REPLY_GUIDANCE_PLAN.md`).
- Context estimates and output limits are not recomputed after appending (the added text is a few dozen tokens).
- Inbound Gemini requests that name a concrete model (`gemini-*`) are not Auto and are untouched; an inbound Gemini request for `auto`/`weave-auto` is guided like the other Auto surfaces (a strict `generationConfig.responseSchema`/`responseMimeType: application/json` suppresses guidance).
- Not applied on the Anthropic usage-bypass path (`proxy.bypassToAnthropic` in `usage_bypass.go`): it builds its own emit options without `ReplyGuidance`. That path cannot serve an Auto request anyway: it engages only when `overrides.SubscriptionCoveredTarget` resolves the requested model to a catalog model with a primary Anthropic or OpenAI subscription provider, and `auto` has no catalog entry, so no Auto turn reaches it today.
- Not applied to utility turns (summary, handover summary bodies in `handover.go`).
- The appended text is part of the cached system prefix on Anthropic and of the `prompt_cache_key` computation only when the client/provider recomputes it; the router's own derived cache keys are computed before guidance is appended so they match the off state.
- Request bodies with an existing non-system developer framing beyond the first chat message keep their own ordering; guidance goes into the first system/developer message or a new leading system message.

## Measured effect (2026-12-30)

Small synthetic paired run for maintainers; it does not prove a general benefit. It used the earlier wording, before the preservation sentence was added, so it does not describe the current fragments.

Setup: 60 requests to included endpoints, 2 models x 6 synthetic cases x 5 arms (off, action-first, terse, minimal changes, combined), random order within task/model, the exact current fragments sent as direct Chat system messages, with no router or harness in the path.

- Each guided setting passed 9/12 cases.
- Total tokens summed on matched successes vs off: action-first +1.6% (9 matched), terse -22.1% (8 matched), minimal changes +11.9% (9 matched), combined +24.2% (9 matched).
- Terse saved 444 tokens net, one handoff case alone saved 453 tokens.
- One 429 response counted as a failure with no retry.
- Text-only tool naming check: 0/10 on both models, including off. A separate follow-up was 10/10 with the correct read-only tool and arguments given a structured schema, with no execution.
- The changed prompt prevents causal inference. No general benefit is proven; keep the flags opt-in and off by default.

To repeat with fresh synthetic tasks: write new cases with no private data or model identifiers, run every arm over the same tasks and models in randomized order within task/model, decode the upstream request body to confirm the exact fragment text, and report per-arm failures, instruction overhead (the input tokens the fragment adds), and total tokens on matched successes against off.

## Paired testing

For each option (off, action-first, terse, minimal changes, all combined) run the same synthetic tasks on the same models and budgets, decoding the upstream request body to confirm the fragment text. Record correction rounds, successful tool use, strict-format tasks, total tokens (including added input) and elapsed time. Compare against off on identical tasks. Strict schema and non-Auto tasks should be byte-identical.

The offline half of that procedure is committed: `bench/nuri/reply_guidance_plan.py` freezes the five-arm plan (`off`, `action_first`, `terse`, `minimal_changes`, `combined`), validates operator records fail-closed, grades with the #385 oracles, reuses the #436 paired statistics and the #405 correction/attribution fields, and reports compliance and remaining uncertainty. No live run is authorized by that plan.

## Rollback

- Per option: turn the flag off (for action-first, `PUT /admin/v1/reply-guidance/action-first` with `{"mode":"off"}` or `{"mode":"inherit"}`; otherwise an org override or deployment env var). No other behavior changes; off is byte-compatible.
- Full removal: revert this change, or delete `internal/translate/reply_guidance.go`, `internal/proxy/reply_guidance.go`, the three flag keys and registry entries, the `EmitOptions.ReplyGuidance` field and the `AppendReplyGuidance` call sites, the `cmd/router/main.go` defaults, and the tests. Bump `flags.RegistryVersion` and re-pin `TestRegistryVersionTracksRegistryMembership` when the registry keys are removed.
