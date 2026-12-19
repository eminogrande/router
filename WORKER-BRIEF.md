# Worker brief — router issue #63

You are a worker. One issue, one branch, one worker. You do the steps and report.
You do not deploy, you do not merge, you do not push.

## Your issue

https://github.com/eminogrande/router/issues/63

Read it with:

```sh
gh issue view 63 -R eminogrande/router
```

## Where you work

Worktree: `/home/em/Development/git/router-wt/issue63`
Branch: `fix/63-context-estimate-and-reserve`
Do all work there. Do not touch `/home/em/Development/git/router`.

## Rules

1. Run the Test before you start. It must fail. Show the output.
2. Do the steps.
3. Run the Test after. It must pass. Show the output.
4. Never touch a file listed in Boundaries.
5. If the Test cannot be run, stop and report that.
6. Do not deploy. Do not merge. Do not push.
7. Do not start any work that is not in this brief.

## The problem

Turns that fit a model are rejected as too long, because the window check uses
two wrong numbers.

Cause 1 — the estimate counts raw JSON bytes.
`internal/translate/features.go`: `ContextOverflowTokenEstimate` is the raw body
divided by 4, while `anthropicRoutingFeatures` counts only text. Tool schemas,
`tool_use` and `tool_result` JSON are counted by one number and not the other.
Over 1312 completed turns the ratio between `context_estimate_tokens` and
`total_input_tokens` was median 2.5, max 34.5.

Cause 2 — the reserve follows the client.
`internal/proxy/pre_route_request.go`: the output reserve is
`max(8000, client max_tokens)`. A third-party coding-agent CLI sends
`max_tokens` 64000, and every pre-filter line for that session shows
`output_reserve: 64000`.

Effect: `estimate + reserve` exceeds the eligible windows, so policy resolves
zero candidates and the client gets HTTP 400.

## The steps

a) Read `internal/translate/features.go` and `internal/proxy/pre_route_request.go`.
b) Make the context estimate count content the way the served model's tokenizer does, not raw body bytes.
c) Cap the output reserve at the served model's real `MaxOutputTokens` from the catalog instead of the client's `max_tokens`.
d) Keep the client-facing error body unchanged.
e) Add the test below.

## The test

In the router's own tests, send an agentic request with many tools and large
tool results to a model with a one million token window. Pass if the request is
not rejected as too long, and the reported estimate is within 20 percent of the
upstream input token count.

Put it where the existing translate or prefilter tests live. Name it so `-run`
can select it.

Run with:

```sh
cd /home/em/Development/git/router-wt/issue63
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" go build ./...
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" go test ./internal/translate/ ./internal/router/candidates/ ./internal/proxy/ -count=1
```

`make fmt vet build` must also pass:

```sh
cd /home/em/Development/git/router-wt/issue63
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" make fmt vet build
```

## Boundaries

Do not change:
- `internal/router/catalog/` — the model catalog
- `internal/proxy/context_overflow.go` — owned by issue #65
- the handover wiring in `cmd/router/main.go` — owned by issue #73
- anything under `sidecars/`, `bench/`, `clients/`, `deploy/`

## Report back

Reply with exactly this, nothing else:

1. Test output before the change.
2. Test output after the change.
3. The list of files you changed.
4. The `make fmt vet build` result.
5. Anything you could not do, and why.
