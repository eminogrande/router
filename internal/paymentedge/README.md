# Payment edge invariants

## Sponsored requests

Auto uses only the catalog's direct included CodeFast bindings. Exact mode additionally
requires a canonical ID in that set. Reject aliases, key drift, external credentials and
paid fallback. Admit one request per process; queue at most four for two seconds before reservation.
Check every credential source, including the path prefix, before selecting a key.
Reserve the maximum cost with one autocommitted update across replicas. A failed
or ambiguous reservation stops dispatch. Never automatically retry or refund it.

For a free chat 503, check the serving revision and whether generation started.
If admission failed, inspect database availability, the enabled sponsor row,
its model and entire allowlist, both distinct active installations and the remaining budget.
The remaining amount must cover the maximum cost of one request. A 429 can indicate
a peer limit, a full queue, a wait timeout or provider backpressure. Never log keys or reset reservations to diagnose this.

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
are atomic. Never reclaim an active settlement. A settling row older than 30 seconds
may be reclaimed for an identical request only after the proof verifies again, and
only then: verification is the evidence that the nonce is unspent. The reclaim keeps
the original request ID, so the row an operator reconciles never changes identity.
A reclaim that fails partway returns the row to `settling` under that same ID with
its first sealed result; it never falls back to `retry`, and the client never gets a
402 for such a binding. Without verification the row stays fenced for manual
reconciliation. Finish recording the outcome independently
of a client disconnect. If final recording fails after confirmation, deliver
the receipt and durable result when possible and flag reconciliation.

The verified x402 authorization binds the payer even when the response omits it.

The paid transition records the verified payer from the settlement receipt,
lowercased, with the payment time in the same row. Only a settling payment can
become paid, so a replay cannot record a second payment. Payer aggregates are
derived from those rows; no separate counters exist. Rows settled before payer
accounts keep an empty identity and are never backfilled from stored text.

## Account privacy

Only a verified payer can read their own summary. Sign-in is independent of payment proofs:
a short-lived, single-use challenge binds the wallet, site and Base chain. A separate
secure, HTTP-only session selects the payer; no query parameter can select another one.
Contract wallets require positive ERC-1271 verification by a trusted Base node.
The admin-only list never returns proofs, receipts, balances or prompts.

## Other payment paths

A verified `nuri_sk_*` key is remembered for a short bounded window (`verified_keys.go`), so a
momentary token-store outage serves that key instead of stopping a turn a model could still
answer. Only a key the store already verified positively is reused: an unknown, malformed or
revoked key never enters the cache, a record the reachable store marks revoked is forgotten at
once, and with no remembered key the caller gets a generic 503 `service_unavailable`, never the
internal store reason. Authentication and its request-count increment stay one PostgreSQL
update; a fallback-served request records no increment rather than a second or invented one.

x402 HTTP requests use the journal. L402 HTTP requests with `PayAIVerifier` verify the credential, claim the
macaroon's payment hash once as a paid row in `router.x402_payments`, and reject a repeated payment hash
before forwarding. The preimage and macaroon are never stored. A missing or unavailable journal fails closed
with HTTP 503 `journal_unavailable`. A rejected or failed turn does not free the credential: the client needs a
new invoice. Standalone verifier clients still use the verifier directly without the journal.
