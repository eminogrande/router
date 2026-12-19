# Worker brief — router issue #85

You are a worker. One issue, one branch, one worker. You do the steps and report.
You do not deploy, you do not merge, you do not push.

## Your issue

https://github.com/eminogrande/router/issues/85

Read it with:

```sh
gh issue view 85 -R eminogrande/router
```

## Where you work

Worktree: `/home/em/Development/git/router-wt/issue85`
Branch: `fix/85-add-minimax-models`
Do all work there. Do not touch `/home/em/Development/git/router` or any other worktree.

## Rules

1. Run the Test before you start. It must fail. Show the output.
2. Do the steps.
3. Run the Test after. It must pass. Show the output.
4. Never touch a file listed in Boundaries.
5. If the Test cannot be run, stop and report that.
6. Do not deploy. Do not merge. Do not push.
7. Do not start any work that is not in this brief.

## The problem

MiniMax serves nine models on the deployed key, but only four exist in the router
catalog. The CodeFast unlimited package has lapsed, so minimax is the only working
provider and the pool has almost nothing to fail over to.

## Verified against api.minimax.io/v1 with the deployed key

Working, 16-token request:

- `MiniMax-M4` HTTP 200
- `MiniMax-M3.1-Flash` HTTP 200
- `MiniMax-M3` HTTP 200
- `MiniMax-M2.7` HTTP 200
- `MiniMax-M2.7-highspeed` HTTP 200
- `MiniMax-M2.5` HTTP 200
- `MiniMax-M2.5-highspeed` HTTP 200
- `DeepSeek-Flash` HTTP 200

Retired, HTTP 404 "no longer available": `MiniMax-M2.1`, `MiniMax-M2`.

## The steps

a) Read the four existing minimax entries in `internal/router/catalog/`.
b) Add catalog entries with `providers.ProviderMiniMax` bindings and `UpstreamID` set to the exact upstream name for these four: `DeepSeek-Flash`, `MiniMax-M2.5`, `MiniMax-M2.5-highspeed`, `MiniMax-M2.7-highspeed`.
c) Follow the existing minimax entries for tier, context window, max output and price shape; do not invent a pricing source, use the same shape as the neighbouring entries and say so in your report.
d) Add the four to `config/nuri-models.yaml` with `enabled: true` and `provider: minimax`.
e) Add the test below.

## The test

A test in the router's own suite that asserts every one of the four new catalog
IDs resolves a `providers.ProviderMiniMax` binding with the exact upstream ID
above. Name it so `-run` can select it.

Run with:

```sh
cd /home/em/Development/git/router-wt/issue85
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" go build ./...
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" go test ./internal/router/catalog/ -count=1
```

`make fmt vet build` must also pass:

```sh
cd /home/em/Development/git/router-wt/issue85
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" make fmt vet build
```

## Boundaries

Do not change:
- the four existing minimax catalog entries
- `internal/translate/` — owned by issue #63
- `internal/proxy/pre_route_request.go` — owned by issue #63
- `internal/proxy/context_overflow.go` — owned by issue #65
- anything under `sidecars/`, `bench/`, `clients/`, `deploy/`

Do not add the two retired models.

## Report back

Reply with exactly this, nothing else:

1. Test output before the change.
2. Test output after the change.
3. The list of files you changed.
4. The `make fmt vet build` result.
5. Anything you could not do, and why.
