# Worker brief — router issue #72

You are a worker. One issue, one branch, one worker. You do the steps and report.
You do not deploy, you do not merge, you do not touch other issues.

## Your issue

https://github.com/eminogrande/router/issues/72 — Delete the fork-only provider cooldown so the router only tries the next model

Read it with:

```sh
gh issue view 72 -R eminogrande/router
```

## Where you work

Worktree: `/home/em/Development/git/router-wt/issue72`
Branch: `fix/72-delete-provider-cooldown`
Do all work there. Do not touch `/home/em/Development/git/router`.

## Rules

1. Run the Test before you start. It must fail. Show the output.
2. Do the steps.
3. Run the Test after. It must pass. Show the output.
4. Never touch a file listed in Boundaries.
5. If the Test cannot be run, stop and report that.
6. Do not deploy. Do not merge. Do not push to a shared branch.
7. Do not start any work that is not in this brief.

## The problem

A fork-only cooldown puts a provider into a 120 second global cooldown after one
402 or 403 and strips it before routing. The router can then end with zero
candidates instead of trying the next model, and the client gets HTTP 400.

Upstream has no cooldown at all. Upstream `dispatchAlternatives` in
`internal/dispatch/fallback.go` already tries the next model inside the same
request. The cooldown is pure fork addition and it is redundant.

## The steps

a) Delete `internal/dispatch/provider_cooldown.go` and its test file.
b) Delete `internal/proxy/provider_cooldown.go`.
c) Remove the cooling branches from `internal/proxy/credential_eligibility.go`.
d) Remove `RecordProviderFailure` and `ProviderCooling` from `internal/proxy/fallback_ports.go`.
e) Remove the cooling hooks from `internal/dispatch/fallback.go` and `internal/proxy/fallback.go`.
f) Remove the `Providers` field from `dispatch.Throttling` and its wiring in `cmd/router/main.go`.
g) Keep the upstream next-model loop untouched.
h) Add the test below.

## The test

In the router's own tests, make the first model return 403. Pass if the same
request is answered by the next model, the answering model is reported, and the
next request tries the first model again.

Put it where the existing failover tests live. Name it so `-run` can select it.

Run with:

```sh
cd /home/em/Development/git/router-wt/issue72
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" go build ./... 
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" go test ./internal/dispatch/ ./internal/proxy/ -count=1
```

`make build`, `make fmt` and `make vet` must also pass:

```sh
cd /home/em/Development/git/router-wt/issue72
PATH="/home/em/.local/share/go1.26.12/bin:$PATH" make fmt vet build
```

## Boundaries

Do not change:
- `internal/translate/features.go` — owned by issue #63
- `internal/proxy/pre_route_request.go` — owned by issue #63
- `internal/proxy/context_overflow.go` — owned by issue #65
- the handover wiring in `cmd/router/main.go` — owned by issue #73
- the model catalog in `internal/router/catalog/`
- anything under `sidecars/`, `bench/`, `clients/`, `deploy/`

In `cmd/router/main.go` remove only the `Providers:` throttling wiring.

## Report back

Reply with exactly this, nothing else:

1. Test output before the change.
2. Test output after the change.
3. The list of files you changed.
4. The `make fmt vet build` result.
5. Anything you could not do, and why.
