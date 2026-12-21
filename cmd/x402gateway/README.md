# Aether x402 Gateway

A self-serve gateway that puts a developer's HTTP or MCP upstream behind
Aether's x402 payment challenge, prices each call in AETH and/or USDC on
Base, and returns a metered gateway URL with on-chain verification, usage
analytics, and catalog export for Aether's directory and hosted MCP.

Run this process on its own host. Do not run it on the same machine as
`aetherd` or the public RPC node.

This binary is isolated from consensus and from the existing mainnet
paywalls. It reuses `paywall` and `x402` for the 402 challenge and
settlement, and `directory.SafeHTTPClient` for SSRF checks.

## Architecture

```
  Developer console / API key
            |
            v
   +------------------+        SQLite ledger
   |  cmd/x402gateway |------> accounts, endpoints,
   |  management API  |        calls, receipts, replay
   +------------------+
            |
            |  /g/<slug>/*
            v
   +------------------+     402 + PAYMENT-REQUIRED
   |  x402 paywall    |--------------------> agent / curl
   |  AETH + Base     |<-------------------- PAYMENT-SIGNATURE
   +------------------+
            |
            |  paid request (auth header injected)
            v
        upstream API / MCP
            |
            +--> /api/catalog
            +--> /openapi.json
            +--> /mcp/catalog.json
```

## Local quickstart

```bash
# Gateway in sandbox mode (no chain, loopback upstreams allowed)
go run ./cmd/x402gateway --dry-run --allow-private --seed-demo \
  --listen 127.0.0.1:8408 --data ./x402gateway-data --web-dir x402gateway-web/dist

# Dashboard (dev)
cd x402gateway-web && npm ci && npm run dev
```

`--seed-demo` prints a developer API key and registers `/g/demo-echo/`.
Unpaid `curl -i http://127.0.0.1:8408/g/demo-echo/` returns HTTP 402.

Production payments need a node:

```bash
go run ./cmd/x402gateway \
  --listen 127.0.0.1:8408 \
  --public-url https://gateway.example \
  --grpc grpc.aethchain.org:443 \
  --chain-id aether-1 \
  --data /var/lib/x402gateway \
  --web-dir /opt/aether/x402gateway-web \
  --cdp-key-file /etc/credstore/cdp-key
```

## Management API

Authenticate with `Authorization: Bearer <apiKey>` (SHA-256 hashed at
rest) or a session token from the signed-challenge flow.

| Method | Path | Purpose |
|---|---|---|
| POST | `/api/v1/auth/challenge` | Issue a nonce for an `aether1` address |
| POST | `/api/v1/auth/verify` | Verify an ML-DSA-44 signature (`wallet.SignsFor`); creates the account on first login and returns a session token |
| POST | `/api/v1/auth/bind-base` | Bind a Base `0x` payout address with a fresh signature |
| POST | `/api/v1/keys/rotate` | Rotate the API key |
| GET/POST | `/api/v1/endpoints` | List or register endpoints |
| GET/PATCH/DELETE | `/api/v1/endpoints/{slug}` | Read, edit, or delete |
| POST | `/api/v1/endpoints/{slug}/pause` | Pause |
| POST | `/api/v1/endpoints/{slug}/resume` | Resume |
| GET | `/api/v1/endpoints/{slug}/stats?window=24h\|7d\|30d\|all` | Usage and revenue |
| GET | `/api/v1/endpoints/{slug}/calls` | Recent calls and receipts |

Register body:

```json
{
  "slug": "weather",
  "title": "Weather",
  "description": "Forecast by city",
  "kind": "http",
  "upstreamUrl": "https://api.example.com",
  "methods": ["GET"],
  "payToAeth": "aether1...",
  "priceUaeth": 1000,
  "payToBase": "0x...",
  "priceUsdc": "0.001",
  "authHeader": "Authorization",
  "authValue": "Bearer upstream-secret"
}
```

`authValue` is encrypted at rest and never returned.

Operator mode: the token in `--admin-key-file` lets that bearer list every tenant's
endpoints. Create endpoints with a developer key.

## Public discovery

- `GET /api/catalog` — active services, pricing, health, 24h volume
- `GET /openapi.json` — OpenAPI 3.1 with `x-x402` pricing metadata
- `GET /mcp/catalog.json` — catalog for Aether's hosted MCP
- `GET /healthz`
- `GET /metrics` (Prometheus text; `?format=json` for JSON)

## Payment flow

1. Client calls `/g/<slug>/...` with no payment.
2. Gateway answers **HTTP 402** with Aether's x402 `PAYMENT-REQUIRED`
   (exact scheme on `cosmos:aether-1` and/or USDC on Base).
3. Client retries with `PAYMENT-SIGNATURE`.
4. AETH is verified and settled through the same facilitator `cmd/paywall`
   uses. Base USDC is verified and settled through the configured
   facilitator (Coinbase's on Base mainnet).
5. A replay of the same payment is refused.
6. The paid request is proxied upstream. Payment headers are stripped;
   `X-Aether-Payer` and `X-Aether-Payment-Tx` are added.

`--dry-run` accepts a sandbox `PAYMENT-SIGNATURE` so tests and demos
need no chain. Production never accepts sandbox payloads.

## Security

- Upstream auth values are AES-GCM encrypted; API responses omit them.
- API keys are stored as SHA-256 hashes.
- Default SSRF guard blocks loopback, private, link-local, and
  unspecified upstreams. `--allow-private` is for local dev and tests.
- Request bodies are capped (`--max-body`, default 1 MiB).
- Each endpoint has a timeout and a per-minute rate limit.
- Payment replay is recorded in SQLite and survives restarts.
- AETH settlement claims live in `--data/settlement-claims` (`x402.FileClaims`), matching `paywall --settlement-claims`.
- `/g/` responses strip `Service-Worker-Allowed`, `Set-Cookie`, `Clear-Site-Data`, `Content-Security-Policy`, `Link` and related headers, and send `Content-Security-Policy: sandbox` plus `X-Content-Type-Options: nosniff`.
- Serve the console and `/g/` on **separate hosts** (`--console-host` and `--gateway-host`) so a seller's response cannot script the console origin.
- `/metrics` is served only on `--metrics-listen` (default `127.0.0.1:9108`). Do not reverse-proxy that port.
- Use a CDP API key issued for this gateway alone. Do not reuse another service's CDP key.
- `--admin-key-file` (or the systemd credential `admin-key`) holds the operator token. The token is not a CLI flag.
- `--dry-run` starts only on a loopback `--listen`, or when `--allow-private` is set.
- Accounts are created only by signed login; `payToAeth` is unique and endpoints must use the account's verified addresses.
- Do not expose the upstream except through the gateway.

## systemd

```ini
[Unit]
Description=Aether x402 Gateway
After=network-online.target

[Service]
User=aether-gw
ExecStart=/opt/aether/bin/x402gateway \
  --listen 127.0.0.1:8408 \
  --public-url https://pay.example \
  --grpc grpc.aethchain.org:443 \
  --chain-id aether-1 \
  --data /var/lib/x402gateway \
  --web-dir /opt/aether/x402gateway-web \
  --gateway-host pay.example \
  --console-host console.example \
  --metrics-listen 127.0.0.1:9108 \
  --admin-key-file /etc/credstore/admin-key \
  --cdp-key-file /etc/credstore/x402gateway-cdp-key
Restart=on-failure
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
```

## Caddy

Serve the paid gateway and the developer console on different hosts.
A seller's `/g/` response then cannot register a service worker or set
cookies on the console origin.

```
# start the gateway with:
#   --gateway-host pay.example --console-host console.example

pay.example {
  reverse_proxy 127.0.0.1:8408
}

console.example {
  reverse_proxy 127.0.0.1:8408
}

# Do not proxy 127.0.0.1:9108. /metrics stays on loopback.
```

## Tests

```bash
go test ./internal/x402gateway/ ./cmd/x402gateway/
cd x402gateway-web && npm ci && npm run build
```
