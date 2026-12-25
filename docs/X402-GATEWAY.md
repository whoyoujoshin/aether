# Running a public x402 gateway

`cmd/x402gateway` puts a developer's HTTP or MCP upstream behind Aether's
x402 payment challenge, priced in AETH and/or USDC on Base, and returns a
metered URL `/g/<slug>/`. Developers sign in with an ML-DSA key, register
endpoints, and read usage. Buyers pay per request.

The gateway is in the tree (PR #377, `v1.0.28`) and has **never been
deployed**. Whether and when to run it is the operator's decision. Nothing
in this page deploys it.

Run the process on its **own host**. Do not run it on a machine that also
runs `aetherd` or the public RPC node. Serve the paid gateway and the
developer console on **separate hosts**.

## What it serves

| | |
|---|---|
| `/g/<slug>/` | paid reverse proxy; unpaid requests get HTTP 402 |
| Developer console | static files from `--web-dir`, plus `/api/v1/...` |
| `GET /api/catalog` | active services, pricing, health, 24h volume |
| `GET /openapi.json` | OpenAPI 3.1 with `x-x402` pricing |
| `GET /mcp/catalog.json` | catalog for hosted MCP ingest |
| `GET /discovery/resources` | x402 v2 discovery list (`items`, `accepts`, pagination) |
| `GET /discovery/search?query=` | substring search over those resources |
| `GET /healthz` | 200 when the SQLite ledger answers, settlement claims are writable, and (outside `--dry-run`) the node answers. The probe is cached for 5 seconds |
| `GET /metrics` | Prometheus text, **only** on `--metrics-listen` (loopback) |
| `POST /x402/refund` | opt-in receipt refund (`--refunds`); off by default ([REFUNDS.md](REFUNDS.md)) |

The explorer's `GET /discovery/resources` lists the **on-chain** service
directory. It does not read this gateway. Standard x402 clients that know
the gateway host can catalog gateway endpoints from the gateway's own
`/discovery/resources`. Wiring the explorer to ingest that feed is a
separate change.

## Fail-closed behaviour

A production process (no `--dry-run`) refuses to start unless:

- `--public-url` is set
- `--gateway-host` and `--console-host` are set and different
- `--allow-private` is off
- `--data/settlement-claims` can be created and written

Once running:

- `/healthz` returns 503 if the ledger is unreadable, the claims
  directory is no longer writable, or the node is unreachable. Paid AETH
  requests already refuse when settlement cannot be stored or the node
  cannot be reached. Base payments refuse when the Base facilitator does
  not answer.
- A caller over the path's rate gets 429 and `Retry-After: 10`.
- More than `--max-concurrent` `/g/` requests at once get 503 and
  `Retry-After: 1`.
- A body over `--max-body` (default 1 MiB) is refused 413.
- Replay of an exact AETH payment stays refused after a restart: redeemed
  keys live in SQLite, and settlement claims live in
  `--data/settlement-claims`.

`--dry-run` is for local demos. It starts only on a loopback `--listen`,
or with `--allow-private`. Production never accepts sandbox payloads.

## Defaults for a public instance

| Flag | Default | Public unit |
|---|---|---|
| `--listen` | `127.0.0.1:8408` | `127.0.0.1:8408` (Caddy is the public listener) |
| `--grpc` | `localhost:9090` | a **non-validating** full node's gRPC, never a validator |
| `--chain-id` | `aether-1` | `aether-1` |
| `--data` | `./x402gateway-data` | `/var/lib/x402gateway` |
| `--public-url` | empty | `https://pay.example` |
| `--gateway-host` | empty | `pay.example` |
| `--console-host` | empty | `console.example` |
| `--max-body` | 1 MiB | 1 MiB |
| `--max-concurrent` | 64 | 64 |
| `--metrics-listen` | `127.0.0.1:9108` | loopback; do not reverse-proxy it |
| `--cdp-key-file` | empty | this gateway's own CDP key, if Base USDC is offered |

`X-Forwarded-For` is believed only when the connection comes from
loopback, which is the Caddy on the same host. A caller who reaches the
port directly cannot pick a fresh rate-limit bucket by sending the header.
IPv6 callers share a bucket per `/64`.

Limits, per process:

- signup challenge and login: 10 a minute per caller
- catalog, OpenAPI, MCP catalog, discovery: 60 a minute per caller
- unpaid `/g/`: 30 a minute per caller per endpoint
- paid `/g/`: the endpoint's own `--rate-limit` (default 60, at most 600)
- payment verification: 30 a minute per caller
- `/healthz` is not rate-limited
- at most 25 endpoints per account
- at most 100,000 rate-limit callers; a new caller is answered 429 once
  that table is full

## Payments

1. Client calls `/g/<slug>/...` with no payment.
2. Gateway answers **HTTP 402** with `PAYMENT-REQUIRED` (exact on
   `cosmos:aether-1` and/or USDC on Base).
3. Client retries with `PAYMENT-SIGNATURE`.
4. AETH is verified and settled through the same facilitator `cmd/paywall`
   uses. Base USDC is verified and settled through the configured
   facilitator (Coinbase's on Base mainnet).
5. A replay of the same payment is refused.
6. The paid request is proxied upstream. Payment headers are stripped;
   `X-Aether-Payer` and `X-Aether-Payment-Tx` are added.

AETH settlement claims use `x402.FileClaims`, matching
`paywall --settlement-claims`. Exact redeemed keys never expire, so the
SQLite `redeemed` table and the claims directory grow by one record per
settled payment. Watch disk free.

Base USDC needs `--cdp-key-file` for Coinbase's facilitator. Use a CDP
API key issued for this gateway alone. Do not reuse another service's
CDP key. Without the key, Base payments fail; AETH payments still work.
This page does not add any other Base acceptance arrangement.

`--grpc` should be a full node with no voting power. On aether-1 that is
a query node or the public RPC node's gRPC, reached from the gateway
host, not the validator.

## Accounts and secrets

Accounts are created only by signed login (`wallet.SignsFor`). The first
login returns an API key; later logins return a session token and leave
the API key unchanged. Rotate with `POST /api/v1/keys/rotate`. API keys
are stored as SHA-256 hashes. Session tokens last 12 hours.

`payToAeth` is unique. Endpoints must use the account's verified
addresses. A Base payout address is bound with a fresh signature
(`POST /api/v1/auth/bind-base`).

Upstream auth values are AES-GCM encrypted with `--data/secret.key` and
never returned. Losing `secret.key` means those values cannot be
decrypted. Back up `gateway.db`, `secret.key`, and `settlement-claims`
together.

The operator token lives in `--admin-key-file` or the systemd credential
`admin-key`. It can list every tenant's endpoints. It cannot create
endpoints or change an upstream URL.

## Abuse controls

- Default SSRF guard blocks loopback, private, link-local, CGNAT
  (`100.64.0.0/10`), metadata, and unspecified upstreams, including
  IPv4-mapped IPv6. The dial checks the address actually connected, so
  DNS cannot swap it after registration. Redirects are not followed.
  `--allow-private` is for local dev and tests.
- Upstream auth header names are restricted; hop-by-hop and payment
  headers are refused.
- `/g/` responses strip `Service-Worker-Allowed`, `Set-Cookie`,
  `Clear-Site-Data`, `Content-Security-Policy`, `Link` and related
  headers, and send `Content-Security-Policy: sandbox` plus
  `X-Content-Type-Options: nosniff`.
- Call records keep 30 days. Challenges and sessions are pruned when they
  expire.

## systemd

Example unit: [`scripts/x402gateway/aether-x402gateway.service`](../scripts/x402gateway/aether-x402gateway.service).

```bash
sudo useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin aether-gw
sudo install -d -m 700 -o aether-gw -g aether-gw /var/lib/x402gateway
sudo install -m 644 scripts/x402gateway/aether-x402gateway.service /etc/systemd/system/
# Edit ExecStart paths, hostnames, and --grpc first.
sudo systemctl daemon-reload
sudo systemctl enable --now aether-x402gateway
```

The unit runs as its own user, with `ProtectSystem=strict`, a memory cap,
and writes only under `/var/lib/x402gateway`. Build the binary and the
web console on a workstation with `scripts/prebuild.sh` (it writes
`x402gateway` and `x402gateway-web-dist/` into the prebuild folder;
`NO_WEB=1` skips the frontend). Do not compile on the host that will
serve them.

## HTTPS (Caddy)

Examples:

- [`scripts/x402gateway/Caddyfile.pay`](../scripts/x402gateway/Caddyfile.pay) — paid `/g/` host
- [`scripts/x402gateway/Caddyfile.console`](../scripts/x402gateway/Caddyfile.console) — developer console

Give each its own hostname. A seller's `/g/` response then cannot
register a service worker or set cookies on the console origin. Do not
hang either under a path on a site whose unmatched routes serve an HTML
app.

Caddy's `request_body max_size` matches `--max-body`. The process write
deadline is 240s so settlement plus the upstream timeout can finish; the
example Caddyfiles use 250s.

The process stays on loopback. Open 80 and 443 for Caddy; do not open
8408 or 9108.

## Backups

Stop is not required for a SQLite backup of a WAL database if you copy
with the SQLite backup API, but the simple operator path is:

```bash
sudo systemctl stop aether-x402gateway
sudo tar -C /var/lib -czf /root/x402gateway-$(date -u +%Y%m%d).tgz x402gateway
sudo systemctl start aether-x402gateway
```

Keep `secret.key` with the database. A restore without it cannot read
upstream auth values. Settlement claims must come back too, or a retry
after restore could look like a new settlement.

## Monitoring

```bash
curl -fsS https://pay.example/healthz
# {"chainId":"aether-1","claims":"durable","dryRun":false,"ok":true}
```

Alert when `/healthz` is not 200. The JSON `error` is `store unreadable`,
`claims unwritable`, or `node unreachable`.

Also watch:

- systemd `Restart` loops (`journalctl -u aether-x402gateway`)
- disk free on `/var/lib/x402gateway` (ledger, claims, 30-day call log)
- 429 and 503 rates, if Caddy access logs are kept
- `/metrics` on loopback (`curl -fsS http://127.0.0.1:9108/metrics`)

## What to decide before putting one on the public internet

- Which host runs it (not a validator, not the public RPC node).
- The two hostnames, DNS, and TLS (`pay.example` and `console.example`).
- Which node `--grpc` talks to (non-validator, caught up).
- Whether to offer Base USDC, and if so a CDP key issued for this
  gateway alone.
- The operator admin token, stored as a systemd credential.
- How long settlement claims and exact redeemed keys are kept. The
  process never deletes them.
- Whether the explorer should later ingest `/discovery/resources`. Today
  it does not.
- Whether 25 endpoints an account and the rate limits above fit the
  sellers you expect.

## Local quickstart

```bash
go run ./cmd/x402gateway --dry-run --allow-private --seed-demo \
  --listen 127.0.0.1:8408 --data ./x402gateway-data --web-dir x402gateway-web/dist

cd x402gateway-web && npm ci && npm run dev
```

`--seed-demo` prints a developer API key and registers `/g/demo-echo/`.
Unpaid `curl -i http://127.0.0.1:8408/g/demo-echo/` returns HTTP 402.

## Tests

```bash
go test ./internal/x402gateway/ ./cmd/x402gateway/
cd x402gateway-web && npm ci && npm run build && npx tsc --noEmit
```
