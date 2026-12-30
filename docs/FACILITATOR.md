# Running a public x402 facilitator

`cmd/facilitator` verifies and settles standard x402 v2 `exact` payments
on `cosmos:aether-1`. It holds no key: the payer signs the transaction
and, by default, pays the fee, and the facilitator only checks and
broadcasts it. With `--fee-granter` it also accepts a payment whose
`fee.granter` is that address, so a buyer with the price but no AETH for
gas can still pay; the granter's `x/feegrant` allowances are granted
separately, and the process still holds no key.

aether-1 has **no public facilitator today**. Paid services on aether-1
settle `exact` in the paywall itself. `https://explorer.aethchain.org/facilitator`
is the explorer's HTML app (HTTP 200 `text/html`), not a facilitator.
Sellers who need a facilitator run their own ([X402.md](X402.md),
[SELL.md](SELL.md)).

This page is for an operator who wants to run one on HTTPS. Nothing
here is deployed by merging the examples.

## What it serves

| | |
|---|---|
| `GET /supported` | kinds for `exact` on `cosmos:<chain-id>` |
| `POST /verify` | check a payment without broadcasting |
| `POST /settle` | claim, broadcast, wait for the block |
| `GET /healthz` | 200 when the node answers and the claims directory is writable. The probe and the node query run at most once per 5 seconds; later callers in that window get the cached answer |

Anyone may call it. There is no API key.

## Fail-closed behaviour

A public instance is started with `--require-claims` and `--claims-dir`.
It refuses to start when:

- `--claims-dir` is empty
- the directory cannot be created
- the directory exists but is not writable (the process writes, syncs
  and removes a probe file)

Without `--require-claims`, an empty `--claims-dir` keeps claims in
memory. That is only for a local process that accepts losing claims on
restart. A restart then forgets which payments already settled, and a
retry can look like a new settlement.

Once running:

- `/healthz` returns 503 if the node is unreachable **or** the claims
  directory is no longer writable. Settlement itself already refuses
  with `unexpected_settle_error` when a claim cannot be stored: it does
  not broadcast without a durable claim.
- A caller over `--rate-per-min` gets 429 and `Retry-After: 10`.
- More than `--max-concurrent` `/verify` and `/settle` at once get 503
  and `Retry-After: 1`.
- A body over 64 KiB is refused 400.

`--require-claims` does not change settlement semantics. The claim
protocol is the one in [x402/scheme_exact_cosmos.md](x402/scheme_exact_cosmos.md).

## Defaults for a public instance

| Flag | Default | Public unit |
|---|---|---|
| `--listen` | `:8403` | `127.0.0.1:8403` (Caddy is the public listener) |
| `--grpc` | `localhost:9090` | a **non-validating** full node's gRPC, never a validator |
| `--chain-id` | `aether-1` | `aether-1` |
| `--claims-dir` | empty (memory) | `/var/lib/aether-facilitator/claims` |
| `--require-claims` | off | on |
| `--rate-per-min` | 120 | 120 (0 turns the limit off) |
| `--burst` | 40 | 40 |
| `--max-concurrent` | 32 | 32 |
| `--trusted-proxies` | `127.0.0.1,::1` | the reverse proxy on the same host |
| `--verify-timeout` | 20s | 20s |
| `--settle-timeout` | 80s | 80s |
| `--fee-granter` | empty (payer pays) | empty, unless this operator sponsors fees |
| `--fee-sponsor-max-fee` | 1000 uaeth when sponsoring | 1000 |
| `--fee-sponsor-max-gas` | 400000 when sponsoring | 400000 |
| `--fee-sponsor-per-payer` | 10 a minute when sponsoring | 10 |
| `--require-timeout` | off | on once your buyers sign a timeout height (Aether's clients have since v1.0.24) |

With `--require-timeout` an exact payment needs a `timeout_height`, at
most latest + clamp(`maxTimeoutSeconds`, 60, 600) + 40: the buyers' own
rule plus 20 blocks for a buyer whose node is ahead. A payment with none,
or one further ahead, could be held and broadcast long after the request;
it's refused `invalid_exact_cosmos_payload_timeout`. The paywall's
in-process facilitator takes the same as `--exact-require-timeout`.

`X-Forwarded-For` is believed only when the connection comes from a
`--trusted-proxies` address. A caller who reaches the port directly
cannot pick a fresh rate-limit bucket by sending the header.

The limit is per calling IP (IPv6 callers share a bucket per /64). A
facilitator's callers are sellers' servers, so one seller's IP shares
the limit across all of that seller's buyers. The process tracks at
most 100,000 callers; a new caller is answered 429 once that table is
full.

Logs name a settled payment by amount, asset, payer and transaction
hash, which are already on chain. The signed transaction is never
logged. A refused settle logs the spec's reason, not the request body.

## systemd

Example unit: [`scripts/facilitator/aether-facilitator.service`](../scripts/facilitator/aether-facilitator.service).

```bash
sudo useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin aether-facilitator
sudo install -m 644 scripts/facilitator/aether-facilitator.service /etc/systemd/system/
# Edit ExecStart paths and --grpc first.
sudo systemctl daemon-reload
sudo systemctl enable --now aether-facilitator
```

The unit runs as its own user, with `ProtectSystem=strict`, a 256M
memory cap, and writes only under `/var/lib/aether-facilitator`. Build
the binary on a workstation (`scripts/prebuild.sh`); do not compile on
the host that will serve it.

`--grpc` should be a full node with no voting power, on localhost or a
private address. On aether-1 that is a query node or the public RPC
node's gRPC, not the validator. A facilitator that simulates and
broadcasts through a validator adds load to consensus.

Port 443 on `--grpc` is taken as TLS (`grpc.aethchain.org:443`); any
other port is plaintext, which is what localhost uses.

## HTTPS (Caddy)

Example: [`scripts/facilitator/Caddyfile`](../scripts/facilitator/Caddyfile).

Give the facilitator its own hostname. Do not hang it off a path on a
site whose unmatched routes serve an HTML app: that is why
`explorer.aethchain.org/facilitator` currently answers 200 with the
explorer page.

Caddy's `request_body max_size 64KB` matches the process body cap.
`/settle` waits up to the larger of `--settle-timeout` and the
payment's `maxTimeoutSeconds`, capped at the exact scheme's 600s
window. The HTTP write deadline is that wait plus 30s (630s with the
default flags). The example Caddyfile uses 660s so the proxy does not
cut the answer off first. A wait that hits the cap reports
`invalid_transaction_state` with the hash; the claim stays pending and
a retry of the same settlement reconciles it.

The process stays on loopback. Open 80 and 443 for Caddy; do not open
8403.

## Monitoring

```bash
curl -fsS https://facilitator.example/healthz
# {"claims":"durable","network":"cosmos:aether-1","ok":true}
```

Alert when `/healthz` is not 200. The JSON `error` is `node unreachable`
or `claims unwritable`. `GET /healthz` is not rate-limited. Its result
is cached for 5 seconds, so a flood of checks cannot hammer the claims
directory or the node.

Also watch:

- systemd `Restart` loops (`journalctl -u aether-facilitator`)
- disk free on the claims directory (one file per settled payment)
- 429 and 503 rates, if Caddy access logs are kept

`GET /supported` should name `exact` on `cosmos:aether-1` and an empty
`signers` object: this facilitator holds no key. With `--fee-granter`,
the kind's `extra` also names `feeGranter`, `maxFee` and `maxGas`.

## What to decide before putting one on the public internet

- Which node it talks to (non-validator, caught up, gRPC reachable from
  the facilitator host).
- Whether 120 requests a minute per caller is enough for the sellers
  who will use it. Each paid request is typically one `/verify` and one
  `/settle`.
- The hostname, DNS, and who operates the host.
- How long claim files are kept. The process never deletes them.
