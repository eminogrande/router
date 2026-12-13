# Payment edge invariants

## Sponsored requests

Resolve the exact catalog model ID. Dated aliases can resolve to the same entry.
Check every credential source, including the path prefix, before selecting a key.
Reserve the maximum cost with one autocommitted update across replicas. A failed
or ambiguous reservation stops dispatch. Never automatically retry or refund it.

For a free chat 503, check the serving revision and whether generation started.
If admission failed, inspect database availability, the enabled sponsor row,
its exact model, the two distinct active installations and the remaining budget.
The remaining amount must cover the maximum cost of one request. A 429 is a
separate per-process rate limit. Never log keys or reset reservations to diagnose this.

## Paid x402 requests

These guarantees apply to the deployed exact-payment path with `PayAIVerifier`,
not to arbitrary implementations of the verifier interface.

Only the requested inference is authorized. Build fresh headers and isolate
the response, including string writes and flushes. Stop inference on cancellation
or authorization expiry. Require usable output before settlement. A compact
routing decision may contain just the model. Store the route token and original
response bytes together in the sealed result, separated by NUL.

For recovery, retry with the same HTTP method, resource URL (including the
query), proof, exact request body bytes and header values for `Idempotency-Key`,
`X-PR-Salt`, `Anthropic-Version` and `Anthropic-Beta`. These inputs bind the
journal entry even after settlement. Send each header at most once. Only the
first value is bound; an absent header contributes an empty string.

A verified payer can reserve a key. If two first submissions race, the losing
request checks the exact binding again. While the winner is generating, it
returns a retryable `payment_in_progress` with the winner's request ID. A
completed payment returns its original receipt and result. A shared nonce or
idempotency key alone never grants access to a different request's result.

A new request ID fences
abandoned generation. No database connection stays open during generation or
facilitator calls. Persisting the result and taking the single right to settle
are atomic. Never reclaim settlement. Finish recording the outcome independently
of a client disconnect. If final recording fails after confirmation, deliver
the receipt and durable result when possible and flag reconciliation.

The verified x402 authorization binds the payer even when the response omits it.

## Other payment paths

x402 HTTP requests use the journal. L402 HTTP requests and standalone verifier clients use the verifier
directly. L402 verifies the credential and forwards the request without x402
settlement or journal replay.
