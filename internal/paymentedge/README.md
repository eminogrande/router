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

## Paid requests

Only the requested inference is authorized. Build fresh headers and isolate
the response, including string writes and flushes. Stop inference on cancellation
or authorization expiry. Require usable output before settlement. A compact
routing decision may contain just the model. Store the route token and original
response bytes together in the sealed result, separated by NUL.

The journal binds proof, request bytes and any idempotency key even after
settlement. A verified payer can reserve a key. A new request ID fences
abandoned generation. No database connection stays open during generation or
facilitator calls. Persisting the result and taking the single right to settle
are atomic. Never reclaim settlement. Finish recording the outcome independently
of a client disconnect. If final recording fails after confirmation, deliver
the receipt and durable result when possible and flag reconciliation.

HTTP requests use the journal. Standalone verifier clients can use the verifier
directly. The verified authorization binds the payer even when the response omits it.
