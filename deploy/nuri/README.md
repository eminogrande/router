# Nuri production operator runbook

Runs the open-model router, EmbeddingGemma 2, scorer v0.2.0, PostgreSQL and the Pub/Sub emulator on one 4 vCPU / 8 GB VPS. Only `127.0.0.1:8080` is exposed; put Caddy or nginx in front. The internal network permits outbound model downloads, provider calls and PayAI settlement, but PostgreSQL and sidecars have no host ports.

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
MINIMAX_API_KEY=
```

Use `openssl rand -hex 24` independently for each hex secret. Keep the Postgres password alphanumeric so the DSN needs no URL escaping. Generate the Tink keyset with `tinkey create-keyset --key-template AES256_GCM --out-format json` and keep its JSON on one env-file line. Configure every provider used by enabled models. `ROUTER_X402_AMOUNT` defaults to `1000` atomic USDC units (0.001 USDC); `ROUTER_X402_FACILITATOR_URL` defaults to PayAI. Set `ROUTER_L402_ENABLED=false` only when intentionally disabling that rail.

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

`add` prints `nuri_sk_*` once. `list` shows only id, name, safe prefix, activity, request count and timestamps. Revocation is immediate; unknown and revoked keys return 401, never a payment challenge. Clients use any of:

```sh
curl https://router.example.com/v1/chat/completions \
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
     --url https://router.example.com/v1/chat/completions \
     --update-config config/nuri-models.yaml
   ```

Evaluation spends upstream provider funds and router payments unless a valid token is used. Review the resulting config before re-enabling a model.

## Wallet payments

An unauthenticated inference request returns HTTP 402 and a base64 `PAYMENT-REQUIRED` header. A wallet decodes that x402 v2 challenge, signs the exact EIP-3009 Base USDC authorization (`eip155:8453`, asset `0x833589fcd6edb6e08f4c7c32d4f71b54bda02913`), then retries with the base64 payment payload:

```sh
# X402_PAYMENT_SIGNATURE is produced by the wallet from PAYMENT-REQUIRED.
curl -i https://router.example.com/v1/chat/completions \
  -H "PAYMENT-SIGNATURE: $X402_PAYMENT_SIGNATURE" \
  -H 'Content-Type: application/json' \
  -d '{"model":"auto","messages":[{"role":"user","content":"hello"}]}'
```

Nuri asks PayAI to verify and settle before inference. A successful response carries base64 `PAYMENT-RESPONSE`; decode it to inspect the Base transaction hash. Failed, underpaid, wrong-asset, wrong-recipient and facilitator-error responses fail closed. L402/MPP clients instead send `Authorization: L402 <base64-macaroon>:<hex-preimage>` (or `Payment`); the macaroon identifier must contain the invoice `payment_hash`, its HMAC chain must match `ROUTER_L402_MACAROON_SECRET`, and `sha256(preimage)` must equal that hash.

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
