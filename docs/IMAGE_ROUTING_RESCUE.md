# Image routing and rescue

An image-bearing turn must reach a model and provider binding that can read the image. The router keeps the original image parts, never treats a text-only answer as image success, and continues the rescue walk until a capable route answers or every callable capable route refuses.

## Capability sources

The router reuses the typed catalog facts already used by routing and dispatch:

- `catalog.ImageInputUnsupported` marks a model that cannot read images.
- `ProviderBinding.MaxImagesPerRequest` caps image parts for one binding; zero means no known cap.
- `catalog.AcceptsImageCount` combines the model flag with the enabled bindings.
- The policy resolver, session-pin guards, binding ordering and sibling rescue walk already consume these facts.

No model or provider name is hardcoded in serving code.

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
- Issue #347 remains open: refusal fallback is environment-controlled and general refusal re-dispatch is not implemented. This change does not redirect refusals.
- Unknown catalog models default to image-capable, so a custom endpoint's actual capability is still decided by its upstream.
  Eligibility is not proof of image support: the route is attempted, and only its upstream answer shows whether the image was read.
- The catalog has no binary per-binding vision flag; per-binding differences are represented only by `MaxImagesPerRequest`.
- Capability and refusal detection still depend on catalog facts and the existing upstream error phrases.
- These checks establish synthetic behavior only. They do not identify a production-served model.
