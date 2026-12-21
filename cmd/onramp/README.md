# Aether Instant Agent Funding & On-Ramp

`onramp` is a standalone funding gateway for `aether-1`. A person or an
agent pays by card (Coinbase Onramp or Stripe Crypto Onramp) or sends
USDC on Base. The backend opens the destination `aether1...` account if
the chain has none, then delivers AETH from a dedicated hot-treasury
key.

It does not change consensus, `x/` modules, or any existing mainnet
service binary.

## Architecture

```
onramp-web  →  cmd/onramp HTTP API  →  SQLite orders
                     │
                     ├─ Osmosis pool 3737 price (static fallback)
                     ├─ Base JSON-RPC (USDC Transfer logs)
                     ├─ Coinbase / Stripe session + webhooks
                     └─ aether-1 gRPC + treasury keyring
                            └─ optional opener (cmd/faucet --opener)
```

Order states, recorded idempotently:

`quoted` → `payment_detected` → `opening_account` → `sending_aeth` → `completed`

Failures after payment become `refund_needed`. A Base transaction hash
can fulfill only one order.

A bank send to an address with no account creates that account. When
`--opener` is set, the service asks the public opener first (the same
path as `package opener` / `open_account`), then sends the quoted AETH.

## Sandbox

No merchant keys, no treasury, no Base node:

```bash
cd onramp-web && npm ci && npm run build
go run ./cmd/onramp --sandbox --listen 127.0.0.1:8418 \
  --db /tmp/onramp-sandbox.db --static onramp-web/dist \
  --public-url http://127.0.0.1:8418
```

Open `http://127.0.0.1:8418/fund?address=aether1...&usd=10&label=My+Agent`.
Card and Base rails complete through the sandbox simulator.

## Operator setup

1. Build with Go 1.26.10 from a workstation (`scripts/prebuild.sh` or
   `go build -o onramp ./cmd/onramp`). Do not build on a validator.
2. Make a dedicated treasury key in an encrypted file keyring. Fund it
   with AETH for deliveries and fees. Keep only operating float on the
   host.
3. Choose a Base `0x` address that receives USDC. Card rails deliver
   USDC there; the direct rail asks the buyer to send the unique quote
   amount to the same address.
4. Set merchant env vars when the accounts exist (see below). Until
   then, leave them empty: those rails stay inactive and `/api/status`
   reports them as such.
5. Put the process behind Caddy on loopback.

```bash
AETHER_KEYRING_PASSPHRASE_FILE=/etc/credstore/onramp-keyring \
onramp --listen 127.0.0.1:8418 \
  --db /var/lib/aether-onramp/onramp.db \
  --static /opt/aether/onramp-web \
  --public-url https://fund.example \
  --grpc grpc.aethchain.org:443 \
  --keyring-dir /var/lib/aether-onramp/keyring \
  --from onramp-treasury \
  --opener https://open.aethchain.org/request \
  --base-pay-to 0xYourBaseUsdcAddress \
  --base-network base
```

### Merchant keys

| Variable | Purpose |
|---|---|
| `COINBASE_API_KEY_NAME` | CDP API key name (JWT `kid`) |
| `COINBASE_API_KEY_SECRET` | Base64 Ed25519 seed or private key |
| `COINBASE_ONRAMP_BEARER` | Optional pre-minted Bearer token instead of the key pair |
| `COINBASE_WEBHOOK_SECRET` | HMAC secret from the CDP webhook subscription |
| `STRIPE_SECRET_KEY` | Stripe secret key |
| `STRIPE_PUBLISHABLE_KEY` | Returned on `/api/status` for the embedded widget |
| `STRIPE_WEBHOOK_SECRET` | Endpoint secret (`whsec_...`) |

Coinbase session: `POST /api/onramp/coinbase/session` calls
`POST https://api.developer.coinbase.com/onramp/v1/token` with the
treasury Base address, `assets: ["USDC"]`. Webhook:
`POST /api/onramp/coinbase/webhook` verifies `X-Webhook-Signature`.

Stripe session: `POST /api/onramp/stripe/session` calls
`POST https://api.stripe.com/v1/crypto/onramp_sessions` for USDC on
Base. Webhook: `POST /api/onramp/stripe/webhook` verifies
`Stripe-Signature`.

Point both providers at `https://<host>/api/onramp/<provider>/webhook`.

### Safety caps

| Flag | Default | Meaning |
|---|---|---|
| `--fee-bps` | 150 | Spread taken from the USD amount |
| `--min-usd` / `--max-usd` | 5 / 500 | Order size |
| `--quote-ttl` | 5m | Locked quote lifetime |
| `--per-order-aeth` | 150000 | Per-order AETH cap |
| `--address-hour-aeth` | 200000 | Per-address hourly cap |
| `--address-day-aeth` | 500000 | Per-address daily cap |
| `--global-day-aeth` | 2000000 | Global daily outflow cap |
| `--reserve-aeth` | 10000 | Pause new quotes below this treasury balance |
| `--static-price` | 0.50 | USDC per AETH if Osmosis is unreachable |
| `--price-max-age` | 10m | Staleness guard on the last Osmosis read |

`GET /api/status` is read-only: treasury health, current rate, remaining
daily capacity, active rails. It never returns keys or secrets.

## API

| Method | Path | Body / query |
|---|---|---|
| GET | `/api/status` | treasury, price, caps, rails |
| GET | `/api/account?address=` | whether the account exists |
| POST | `/api/quote` | `{address, usd, label?}` |
| POST | `/api/orders` | `{quote_id, rail}` rail = `base` \| `coinbase` \| `stripe` \| `sandbox` |
| GET | `/api/orders/{id}` | order + steps; also tries automatic Base detection |
| POST | `/api/orders/{id}/base-tx` | `{tx_hash}` |
| POST | `/api/onramp/coinbase/session` | `{order_id}` |
| POST | `/api/onramp/stripe/session` | `{order_id}` |
| POST | `/api/onramp/coinbase/webhook` | CDP webhook |
| POST | `/api/onramp/stripe/webhook` | Stripe webhook |
| GET/POST | `/api/fund-link` | `address`, `usd` or `amount`, `label` |
| POST | `/api/sandbox/pay` | `{order_id}` (`--sandbox` only) |

Shareable page: `/fund?address=aether1...&usd=10&label=My+Agent`.

## systemd

`/etc/systemd/system/aether-onramp.service`:

```
[Unit]
Description=Aether instant agent funding portal
After=network-online.target

[Service]
User=aether-onramp
Group=aether-onramp
Environment=AETHER_KEYRING_PASSPHRASE_FILE=%d/keyring
LoadCredentialEncrypted=keyring:/etc/credstore.encrypted/aether-onramp-keyring
EnvironmentFile=-/etc/aether-onramp.env
ExecStart=/opt/aether/bin/onramp \
  --listen 127.0.0.1:8418 \
  --db /var/lib/aether-onramp/onramp.db \
  --static /opt/aether/onramp-web \
  --public-url https://fund.example \
  --grpc grpc.aethchain.org:443 \
  --keyring-dir /var/lib/aether-onramp/keyring \
  --from onramp-treasury \
  --base-pay-to 0xYourBaseUsdcAddress
Restart=always
RestartSec=5
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
```

Merchant secrets belong in `/etc/aether-onramp.env` (mode 0600), not in
the unit file.

## Caddy

```
fund.example {
	reverse_proxy 127.0.0.1:8418
}
```

## Tests

```bash
go test ./internal/onramp/ ./cmd/onramp/ -count=1
cd onramp-web && npm ci && npm run build
```
