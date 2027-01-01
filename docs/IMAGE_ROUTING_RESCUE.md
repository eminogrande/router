# Image routing and rescue

An image-bearing turn must reach a model and provider binding that can read the image. The router keeps the original image parts, never treats a text-only answer as image success, and continues the rescue walk until a capable route answers or every callable capable route refuses.

## Capability sources

The router reuses the typed catalog facts already used by routing and dispatch:

- `catalog.ImageInputUnsupported` marks a model that cannot read images.
- `ProviderBinding.MaxImagesPerRequest` caps image parts for one binding; zero means no known cap.
- `catalog.AcceptsImageCount` combines the model flag with the enabled bindings.
- The policy resolver, session-pin guards, binding ordering and sibling rescue walk already consume these facts.

No model or provider name is hardcoded in serving code.

## The client must send the image first

Every rule below only runs on an image the router actually receives. A client that
advertises Auto as text-only replaces the image with a placeholder before the
request leaves the machine, so `has_images` is false and no media routing happens.
Pi does this per model entry: it keeps image blocks only when the entry's `input`
lists `"image"`, and otherwise emits `(image omitted: model does not support images)`.

Auto therefore advertises `["text", "image"]` in every place this repository
writes or documents a client model entry:

- `clients/x402-pi-router/src/config.ts` (`X402_MODELS`) and
  `install/pi-router/src/config.ts` (`WEAVE_MODELS`) — the entries the extensions
  register per process.
- `install/install.sh` (`write_pi_models_config`) and `install/npm/windows.js`
  (`installPi`) — the generated `models.json`.
- The OpenCode and Copilot entries carry the same capability as
  `attachment: true` / `modalities.input`.
- `docs/CHORES.md` — the chores agent's own `models.json`.

`/v1/models` lists model IDs only and carries no modality field, so it cannot
contradict these entries. Each declaration above has a regression test; a
hand-written provider entry in a live `models.json` is outside this repository and
has to be corrected on that machine. Explicitly pinned text-only models keep their
placeholder: only Auto promises to route an image.

## Normal selection vs. the rescue walk

Two different paths make image decisions on a turn:

- **Normal (Auto) selection.** The prefilter already excludes models the catalog marks text-only and bindings over the image cap. After #500 (commits `934b9a0d2` / `b34003bc8`, merged on `paymentrequired`), a model the catalog does not declare is also excluded from Auto selection on an image-bearing turn — it carries no catalog image fact. So an installed custom endpoint model ID never appears as a candidate on an image turn in Auto.
- **Explicit passthrough.** A request that names an installed custom endpoint model by exact ID resolves straight through the endpoint binding with no image check. The upstream endpoint is the only thing that decides whether the image was read.
- **Rescue walk.** The sibling and auto-rescue walks rebuild their own exclusion sets and do not inherit every prefilter exclusion. An unfamiliar model on a bound, callable custom endpoint stays eligible as a last resort, so its own upstream decides. A known text-only catalog model is excluded before the binding is checked; an unbound route stays excluded. That is the named compatibility exception to the never-stop invariant in [FAILOVER.md](FAILOVER.md).

## Verified behavior

The offline regressions in `internal/proxy` use distinguishable local providers and assert the served model, binding and image bytes at the provider boundary:

- a text-only session pin is dropped for an image turn, while a text-only control still serves;
- two bindings of one model differ by image cap, and the capable binding receives every original image;
- a failed preferred vision route skips text-only and capped candidates and reaches the last capable route;
- automatic recovery reaches a capable route outside a short initial ranking;
- all-down never dispatches a known text-only route;
- an unfamiliar model on a bound, callable custom endpoint stays eligible as a last resort, while an unbound route and a known text-only model stay excluded (`TestRescueTargetAllowed` in `image_rescue_target_internal_test.go`);
- cancellation stops the walk, committed output is never replayed, a customer key stays on its provider, and the served turn debits once.

`internal/dispatch/image_input_signal_classification_test.go` keeps unsupported image input, provider refusal, outage and an incomplete partial stream in separate signal classes. It uses benign synthetic upstream errors and changes no content policy or refusal redirection.

## Reproduce

Run focused checks from the repository root:

```sh
GOMAXPROCS=1 go test -p 1 ./internal/proxy \
  -run 'TestProxyMessages_(Image|TextOnlyControl)|TestRescueTargetAllowed' -count=1

GOMAXPROCS=1 go test -p 1 ./internal/dispatch \
  -run 'TestImageInputSignalsStayDistinct|TestStreamCutReplayRetryable' -count=1

GOMAXPROCS=1 go test -p 1 ./internal/providers \
  -run 'TestIsUpstreamCapabilityRejection|TestContainsCyberPolicyRefusal|TestIsUpstreamCyberPolicyRefusal' -count=1
```

The tests make no live inference calls and use no secrets.

## Upstream reuse

Upstream `main` at `e63206276` has the same model-level `ImageInput` flag, per-binding `MaxImagesPerRequest`, policy image filters and image-aware pin guards. This change keeps those paths and closes two fork-specific rescue gaps:

- ranked membership fallback no longer selects a model or enabled binding set that cannot accept the request's images;
- the final automatic-rescue gate rejects a known text-only model before checking its binding.

## Known limits

- Issue #328 remains open: a media request can still receive a context-window diagnosis when the only window-excluded model cannot accept images.
- **Undeclared custom IDs (normal vs. rescue).** After #500, normal (Auto) selection on an image turn excludes a model the catalog does not
  declare; the rescue walk still attempts a bound, callable undeclared custom model as a last resort. That asymmetry is intentional: an image
  turn must not silently land on an unknown endpoint when a known-capable route exists, but the walk must not stop before every callable route
  refused. Eligibility is not proof of image support: the route is attempted, and only its upstream answer shows whether the image was read.
- **Known text-only custom alias.** A model whose catalog ID is `ImageInputUnsupported` is excluded on an image turn even when it is also bound to a custom endpoint that aliases that ID to a vision-capable model. The catalog flag is treated as a model fact, not an endpoint fact; such an alias is not discoverable by the router.
- **Catalog-capped route with custom override.** A catalog model whose every enabled catalog binding is over its `MaxImagesPerRequest` cap is excluded even when a custom binding for the same ID could accept more images; the per-binding override is not consulted for that exclusion.
- **Image scope.** The new guards key on `HasImages`, so audio-only and file-only turns are unaffected and existing text-only behavior is
  unchanged; media beyond images is out of this change's scope.
- Issue #347 remains open: refusal fallback is environment-controlled and general refusal re-dispatch is not implemented. This change does not redirect refusals.
- The catalog has no binary per-binding vision flag; per-binding differences are represented only by `MaxImagesPerRequest`.
- Capability and refusal detection still depend on catalog facts and the existing upstream error phrases.
- These checks establish synthetic behavior only. They do not identify a production-served model.
