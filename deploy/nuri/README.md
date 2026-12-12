# Nuri production operator runbook

Runs the open-model router, EmbeddingGemma 2, scorer v0.3.0, PostgreSQL and the Pub/Sub emulator on one 4 vCPU / 8 GB VPS. Only `127.0.0.1:8080` is exposed; put Caddy or nginx in front. The internal network permits outbound model downloads, provider calls and PayAI settlement, but PostgreSQL and sidecars have no host ports.

Read [the four-pillar overview](../../README.md) and [architecture guide](../../docs/NURI-ARCHITECTURE.md) before deploying. This runbook is the operational source of truth; the calibration and latency numbers in the overview are small measurements, not production guarantees.

## Measured numbers for this bundle

| Measurement | Value |
| --- | ---: |
| Scorer artifact | `v0.3.0` — 28,403 rows (27,203 LLMRouterBench + 1,200 casual/short-chat) |
| Test MAE | 0.1983 |
| Casual-prompt predicted difficulty | 0.0501 |
| Last recorded Spearman ρ (`v0.2.0`, not `v0.3.0`) | 0.6764 |
| 8-task A/B | 7/8 PASS in 2,128 s versus hosted Weave 8/8 in 4,538 s (2.1x faster) |
| Anti-collapse guard | No collapse warning |
| Observed route latency | ~21 ms |

These are small operator measurements, not production guarantees: the A/B is a latency comparison with one task fewer
passed, the Spearman figure predates `v0.3.0`, and 21 ms is a point observation rather than a p95.

## Prepare secrets

Install Docker with the Compose plugin and Go 1.26. Create the Git-ignored `.env.production` in the repository root with mode `0600`:

```dotenv
ROUTER_POSTGRES_PASSWORD=replace-with-48-lowercase-hex-characters
ROUTER_X402_PAY_TO=0xYourBaseUSDCDestination
ROUTER_INTERNAL_BEARER=replace-with-48-lowercase-hex-characters
ROUTER_L402_MACAROON_SECRET=replace-with-a-different-48-lowercase-hex-secret
EXTERNAL_KEY_ENCRYPTION_KEY=replace-with-tinkey-AES256-GCM-JSON
ROUTER_INTERNAL_ROUTER_KEY=
OPENROUTER_API_KEY=
OPENAI_GATEWAY_BASE_URL=
OPENAI_GATEWAY_TOKEN=
ROUTER_PROVIDER_RATE_LIMIT_COOLDOWN_SECONDS=120
MINIMAX_API_KEY=
```

Use `openssl rand -hex 24` independently for each hex secret. Keep the Postgres password alphanumeric so the DSN needs no URL escaping. Generate the Tink keyset with `tinkey create-keyset --key-template AES256_GCM --out-format json` and keep its JSON on one env-file line. Configure every provider used by enabled models. `ROUTER_X402_AMOUNT` defaults to `1000` atomic USDC units (0.001 USDC); `ROUTER_X402_FACILITATOR_URL` defaults to PayAI. Set `ROUTER_L402_ENABLED=false` only when intentionally disabling that rail.

### Subscriptions: dashboard or environment

This bundle uses environment-based provider credentials and sets `ROUTER_UI_ENABLED=false`. The built-in `/ui/` BYOK and subscription dashboard is the alternative management surface for supported providers; enable it only deliberately and keep it behind TLS and normal router authentication. Do not expose the loopback port publicly to make the dashboard reachable.

The intended spending order is MiniMax M Plan and Kimi Code included capacity first, then OpenRouter overflow. Two roughly $50 fixed plans plus roughly $50 overflow give our example **~$150/month**, compared with roughly **$350–430/month PAYG** for the same comparison workload. These are approximate budgeting figures, not a savings guarantee; included quotas, fair-use rules, overage settings and current provider prices remain authoritative. `OPENAI_GATEWAY_BASE_URL` and `OPENAI_GATEWAY_TOKEN` configure the compatible Kimi/DeepSeek gateway used by the checked-in pool.

## Deploy in three commands

1. Bootstrap the schema and create the downstream router key:

   ```sh
   docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml run --rm --build seed
   ```

   Copy the displayed `rk_*` value into `ROUTER_INTERNAL_ROUTER_KEY` in `.env.production`. **Run seed only once:** rerunning it revokes previous router keys.

2. Build and start everything:

   ```sh
   docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml up -d --build
   ```

   EmbeddingGemma downloads about 330 MiB on first boot; scorer startup waits for it.

3. Verify readiness:

   ```sh
   curl --fail http://127.0.0.1:8080/readyz
   ```

## API tokens

Run these on the VPS from the repository root. Never commit `.env.production` or command output containing `api_key`.

```sh
export ROUTER_URL=http://127.0.0.1:8080
export ROUTER_INTERNAL_BEARER="$(grep '^ROUTER_INTERNAL_BEARER=' .env.production | cut -d= -f2-)"
go run ./cmd/nuri-token add friend
go run ./cmd/nuri-token list
go run ./cmd/nuri-token revoke key_0123456789ab
```

`add` prints `nuri_sk_*` once. Store that value in your secret manager and set it as `NURI_API_KEY` in the client environment; never paste it into committed files or shell history. `list` shows only id, name, safe prefix, activity, request count and timestamps. Revocation is immediate; unknown and revoked keys return 401, never a payment challenge. Clients use any of:

```sh
# Placeholder only: replace with the value printed once by `nuri-token add`.
export NURI_API_KEY='nuri_sk_replace_with_your_token'
curl https://auto.paymentrequired.com/v1/chat/completions \
  -H "Authorization: Bearer $NURI_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
# Equivalent headers: X-Weave-Router-Key or x-api-key.
```

For a reusable binary, run `go build -o /usr/local/bin/nuri-token ./cmd/nuri-token` once.

## Add, remove or calibrate models

1. Edit `config/nuri-models.yaml`. To remove a model, set `enabled: false`; to add one, copy an existing block and set its catalog model ID, provider, tier, capability, difficulty center, skills and per-million-token USD prices. The provider must be configured above and the model must have a router catalog binding.
2. Check the pool without network calls: `python3 bench/nuri/eval_model.py --all-enabled --dry-run`. The scorer reloads the mounted config when its mtime changes and retains the last valid pool after a malformed edit.
3. Calibrate a model through your token, then write its measured skills atomically:

   ```sh
   export WEAVE_ROUTER_KEY=nuri_sk_replace_me
   python3 bench/nuri/eval_model.py --model provider/model \
     --url https://auto.paymentrequired.com/v1/chat/completions \
     --update-config config/nuri-models.yaml
   ```

Evaluation spends upstream provider funds and router payments unless a valid token is used. Review the resulting config before re-enabling a model.

## Wallet payments

An unauthenticated inference request returns HTTP 402 and a base64 `PAYMENT-REQUIRED` header. A wallet decodes that x402 v2 challenge, signs the exact EIP-3009 Base USDC authorization (`eip155:8453`, asset `0x833589fcd6edb6e08f4c7c32d4f71b54bda02913`), then retries with the base64 payment payload:

```sh
# X402_PAYMENT_SIGNATURE is produced by the wallet from PAYMENT-REQUIRED.
curl -i https://auto.paymentrequired.com/v1/chat/completions \
  -H "PAYMENT-SIGNATURE: $X402_PAYMENT_SIGNATURE" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
```

Nuri asks PayAI to verify and settle before inference. A successful response carries base64 `PAYMENT-RESPONSE`; decode it to inspect the Base transaction hash. Failed, underpaid, wrong-asset, wrong-recipient and facilitator-error responses fail closed. `scripts/nuri-pay-test.mjs` performs this exchange end to end from a throwaway test wallet (`--dry-run` stops before signing). L402/MPP clients instead send `Authorization: L402 <base64-macaroon>:<hex-preimage>` (or `Payment`); the macaroon identifier must contain the invoice `payment_hash`, its HMAC chain must match `ROUTER_L402_MACAROON_SECRET`, and `sha256(preimage)` must equal that hash.

## TLS and operations

Caddy (`/etc/caddy/Caddyfile`) provides automatic certificates after DNS points to the VPS and ports 80/443 are open:

```caddy
router.example.com {
    encode zstd gzip
    reverse_proxy 127.0.0.1:8080
}
```

Reload with `sudo systemctl reload caddy`. For nginx, proxy the same address with `proxy_http_version 1.1`, `proxy_set_header Host $host`, `proxy_set_header X-Forwarded-Proto $scheme`, and `proxy_buffering off`; obtain certificates with Certbot. Do not publish container port 8080 publicly or let a proxy strip `PAYMENT-SIGNATURE`, `PAYMENT-REQUIRED` or `PAYMENT-RESPONSE`.

Back up the `postgres_data` volume and `.env.production`. View logs with `docker compose --env-file .env.production -f deploy/nuri/docker-compose.prod.yml logs --tail=200 server nuri-scorer`; logs must never contain plaintext tokens or wallet signatures.

## Optional sponsored chat

`POST /v1/free/chat/completions` uses a dedicated operator-funded installation. The regular `/v1/chat/completions` payment challenge stays in place. No customer key or wallet is needed for the free path.

1. Provision a separate metered key with a hard spend limit. Restrict the installation to one enabled tool-capable model. Enable policy header overrides only for that installation. Verify the budget is enforced in this environment before exposure.
2. Set `ROUTER_FREE_CHAT_KEY` in the secret store and `ROUTER_FREE_CHAT_MODEL` to its exact catalog ID. Try `minimax/minimax-m4` for short responses first. Measure latency, function calling and actual cost on staging. Leave both unset to disable.
3. Forward the exact free path. Test a chat, a function call, then the ordinary paid path without credentials (expect 402). Verify usage against only the sponsor installation. Remove both settings and restart to roll back.

```sh
curl -i "$BASE_URL/v1/free/chat/completions" -H 'Content-Type: application/json' \
  -d '{"messages":[{"role":"user","content":"Say hello"}],"max_tokens":32}'
```

The endpoint allows text and up to 12 client functions, 24 KiB input and 256 output tokens. It ignores model selection and client credentials. There is no streaming. Each process allows 60 requests per minute and 10 per network peer. A reverse proxy shares its peer quota across callers. Add per-client limits at the trusted edge for larger deployments. These limits do not replace a monetary cap.
