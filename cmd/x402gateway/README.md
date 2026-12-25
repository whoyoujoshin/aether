# Aether x402 Gateway

A self-serve gateway that puts a developer's HTTP or MCP upstream behind
Aether's x402 payment challenge, prices each call in AETH and/or USDC on
Base, and returns a metered gateway URL with on-chain verification, usage
analytics, and catalog export.

Run this process on its own host. Do not run it on the same machine as
`aetherd` or the public RPC node. Serve the console and `/g/` on
**separate hosts**.

This binary is isolated from consensus and from the existing mainnet
paywalls. It reuses `paywall` and `x402` for the 402 challenge and
settlement, and `directory.SafeHTTPClient` for SSRF checks.

Public deployment, fail-closed behaviour, backups, and the decisions an
operator has to make: [docs/X402-GATEWAY.md](../../docs/X402-GATEWAY.md).
Hardened systemd and Caddy examples:
[`scripts/x402gateway/`](../../scripts/x402gateway/). Nothing in those
examples is deployed by merging them.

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
            +--> /discovery/resources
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

A local chain (no `--dry-run`) may pass `--allow-private` only when
`--listen` is loopback, so a harness can proxy to a process on the same
machine. A public listen still refuses that flag. See
[docs/E2E-HARNESS.md](../../docs/E2E-HARNESS.md).

Production payments need a node, a public URL, and two hostnames:

```bash
go run ./cmd/x402gateway \
  --listen 127.0.0.1:8408 \
  --public-url https://pay.example \
  --grpc grpc.aethchain.org:443 \
  --chain-id aether-1 \
  --data /var/lib/x402gateway \
  --web-dir /opt/aether/x402gateway-web \
  --gateway-host pay.example \
  --console-host console.example \
  --cdp-key-file /etc/credstore/x402gateway-cdp-key
```

## Management API

Authenticate with `Authorization: Bearer <apiKey>` (SHA-256 hashed at
rest) or a session token from the signed-challenge flow.

| Method | Path | Purpose |
|---|---|---|
| POST | `/api/v1/auth/challenge` | Issue a nonce for an `aether1` address |
| POST | `/api/v1/auth/verify` | Verify an ML-DSA-44 signature (`wallet.SignsFor`); creates the account on first login. Returns a session token. The API key is returned only when the account is first created |
| POST | `/api/v1/auth/bind-base` | Bind a Base `0x` payout address with a fresh signature |
| POST | `/api/v1/keys/rotate` | Rotate the API key |
| GET/POST | `/api/v1/endpoints` | List or register endpoints |
| GET/PATCH/DELETE | `/api/v1/endpoints/{slug}` | Read, edit, or delete |
| POST | `/api/v1/endpoints/{slug}/pause` | Pause |
| POST | `/api/v1/endpoints/{slug}/resume` | Resume |
| GET | `/api/v1/endpoints/{slug}/stats?window=24h\|7d\|30d\|all` | Usage and revenue |
| GET | `/api/v1/endpoints/{slug}/calls` | Recent calls and receipts |

`authValue` is encrypted at rest and never returned.

Operator mode: the token in `--admin-key-file` lets that bearer list every tenant's
endpoints. Create endpoints with a developer key.

## Public discovery

- `GET /api/catalog` — active services, pricing, health, 24h volume
- `GET /openapi.json` — OpenAPI 3.1 with `x-x402` pricing metadata
- `GET /mcp/catalog.json` — catalog for Aether's hosted MCP
- `GET /discovery/resources` — x402 v2 discovery list
- `GET /discovery/search?query=` — search that list
- `GET /healthz` — 503 if the ledger, claims directory, or node is down
- `GET /metrics` (Prometheus text; `?format=json` for JSON)

The explorer's `/discovery/resources` is the on-chain directory. It does
not ingest this catalog.

## Tests

```bash
go test ./internal/x402gateway/ ./cmd/x402gateway/
cd x402gateway-web && npm ci && npm run build
```
