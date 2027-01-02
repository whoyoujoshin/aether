# Sell to agents

Put any HTTP API behind per-request payments on aether-1 and list
it where agents look. There's no sign-up and no approval, and nobody takes
a cut: the directory is a transaction anyone can send, and payments go
straight to your address. It takes about ten minutes.

Agents then find your service with `find_services` (the read-only
`aether-mcp` or a local `agentmcp`, [CONNECT.md](CONNECT.md)), pay with
standard x402 or Aether's own schemes, and get your response. aether-1 is
the mainnet: payments are real AETH and final. The same paywall can also
take USDC on Base, so agents that hold only USDC there can buy too (see
[USDC on Base](#usdc-on-base)); it can also charge USDC on Aether itself
once governance has listed it (below).

**Settlement claims.** The x402 `exact` spec requires a shared,
restart-durable claim on each payment across every instance that can settle
for the same payee ([scheme_exact_cosmos.md](x402/scheme_exact_cosmos.md),
Settlement). Give `paywall` a directory for them with
`--settlement-claims`: every paywall paid to the same address uses the
same one, each with its own `--name`. The folder also holds the record of
which payments were served, under every scheme, and it is the only thing
separate paywalls share: two paywalls paid to one address with a folder
each (or none) can each be shown the same payment and each serve it. So a
paywall that takes `exact` payments or USDC on Base won't start without
the flag. If this really is the only paywall paid to its address, give it
a folder of its own anyway, or pass `--allow-unshared-served` to keep the
records in memory (it logs a warning, and a restart forgets them).
Paywalls on different hosts paid to one address need the folder on storage
they all reach, or a payee each.

## 1. A payee key

Payments go to this account, and only it can list the service. `aetherd`
and `paywall` are in every platform's
[release archive](https://github.com/whoyoujoshin/aether/releases):

```bash
aetherd keys add payee --keyring-backend file --keyring-dir ./payee-key
```

It prints the address (`aether1…`) and a recovery phrase: keep the phrase.

Use a key made this way, not one from an Ethereum-style or other Cosmos
wallet. Aether accounts are post-quantum (ML-DSA-44) with long `aether1…`
addresses, and the chain refuses payments to the shorter addresses those
wallets make, so nobody could pay such a payee.

**Open it.** A new address has no account until something is sent to it,
and listing needs a little AETH. aether-1 has no faucet, but its account
opener sends 0.001 AETH, once, to any address the chain has never seen,
after a small proof of work. `wallet` (in the same release archive) solves
the proof of work and asks for you:

```bash
wallet open-account aether1...
```

A listing costs 1 uaeth plus a 40 uaeth fee, so the opener's 0.001 AETH
pays for about 24 listings or delistings. Payments then arrive in the same
account. The opener answers `account_exists` for an address that already
has an account: open the payee first, before anything else is sent to it,
or fund it from an account you hold instead. agentmcp's `open_account` tool
does the same for an agent's own key.

## 2. The paywall

`paywall` (in the same archive) is a reverse proxy: unpaid requests get
HTTP 402 with the price, paid ones reach your API. Your API needs no
changes.

```bash
paywall --upstream http://localhost:8000 --listen :8402 \
  --pay-to aether1... --price "0.001 AETH" \
  --grpc grpc.aethchain.org:443 --chain-id aether-1 \
  --name "Weather now" --description "Current weather for a city. GET ?city=Paris" \
  --free /help --public-url https://api.example.com/weather \
  --settlement-claims ./x402-claims
```

- `--name` and `--description` are what agents read in the directory:
  say what the service returns and how to call it.
- `--free /help` serves a path without payment; a short `/help` describing
  the parameters lets agents check before they pay. A request whose path
  has a `.` or `..` segment, however it is encoded (`%2e%2e`, `..%2f`,
  `..\`), is answered 400 before any payment is asked for: it can't use a
  free prefix to reach a paid path (`/help/../report`) or leave the path
  `--upstream` names.
- `--public-url` is the address agents use. The directory reads the
  manifest from there (`<URL>/.well-known/x402`), so it must be public
  HTTPS: put the paywall behind Caddy, nginx or a Cloudflare tunnel. Keep
  your API itself reachable only through the paywall, or callers can skip
  paying.
- `--settlement-claims` keeps each x402 `exact` payment's claim on disk:
  a buyer's retry after a restart gets the payment's outcome instead of a
  second broadcast, no other paywall in that directory can serve the same
  payment, and which payments were served (`served/` inside it) survives a
  restart too.
- Each paid request reaches your API with `X-Aether-Payer` (who paid) and
  `X-Aether-Payment-Tx` (the payment).

To charge USDC on Aether itself instead, give the price in USDC:
`--price "0.01 USDC"`. On aether-1 that needs no other flag: USDC there is
Circle's USDC from Injective over Aether's `channel-1`
(`ibc/ED4C195406CEFBAC6CF3AA64BBF84292910D27B51C78D81374101F9424BC1EC1` on Aether), the
one token `x/inflowcap` lists, and the paywall, the directory and buyers'
wallets all know it by that route. It works once the listing has passed
governance (proposal 3) and USDC has started to arrive: until then no
buyer on Aether holds any, so a USDC price finds no payers. Check with
`get_inflow_caps` (it shows the `channel-1` entry and the room left under
the 5,000 USDC cap). USDC on Osmosis (USDC.inj, what Aether Pay's Buy and
Sell trade) is a different token and can't pay a paywall on Aether. On a
devnet, name the route yourself with `--usdc-path` and `--usdc-base-denom`.

One paywall charges one asset; run two for both. On aether-1 every
transaction pays a fee: 0.0001 uaeth a gas, or 0.0005 a gas in USDC at
nodes that list it (a buyer's wallet pays in AETH at a node that doesn't),
so a buyer needs a little of one or the other.

## USDC on Base

Most agents that pay by x402 today hold USDC on Base. Add a second offer to
the same paywall and they can buy without ever holding AETH; buyers pick
whichever offer they can pay. The paywall still needs `--pay-to` and an
AETH `--price`, because the directory entry belongs to your Aether payee.

```bash
paywall --upstream http://localhost:8000 --listen :8402 \
  --pay-to aether1... --price "0.001 AETH" \
  --base-usdc-price "0.005" --base-pay-to 0xYourBaseAddress \
  --cdp-key-file ./cdp-key.json --mime-type application/json \
  --grpc grpc.aethchain.org:443 --chain-id aether-1 \
  --name "Weather now" --description "Current weather for a city. GET ?city=Paris" \
  --free /help --public-url https://api.example.com/weather \
  --settlement-claims ./x402-claims
```

- `--base-usdc-price` is in USDC per request (`"0.005"` is half a cent), and
  `--base-pay-to` is the 0x address on Base that receives it.
- **Settlement:** the offer is x402's `exact` scheme on `eip155:8453`. The
  buyer signs an EIP-3009 authorization (no gas for the buyer); the paywall
  checks it, serves your API, and only then has the facilitator settle it,
  so a request your API fails costs the buyer nothing. Each authorization
  buys one response.
- **The facilitator** is Coinbase's, which pays the Base gas. It needs your
  own Coinbase Developer Platform Secret API key: the JSON file the portal
  downloads, kept mode 600 (`--cdp-key-file`). Before going live, run
  `paywall check-cdp-key ./cdp-key.json`: it prints Coinbase's answer, or
  its reason for refusing. If the key has an IP allowlist, it must include
  every address your server connects from (IPv6 too).
- **Try it first on Base Sepolia:** `--base-network base-sepolia` settles
  test USDC (`0x036CbD53842c5426634e7929541eC2318f3dCF7e`) through
  x402.org's free facilitator, with no key.
- **Coinbase's Bazaar** (its x402 catalog) lists a service from payments its
  facilitator settles. `--bazaar-file <file>` describes your endpoint for
  it: method, an example request and response, `serviceName`, `tags`,
  `iconUrl` (examples in
  [scripts/agentservices/bazaar/](../scripts/agentservices/bazaar/)). The
  service appears after its first settled Base payment.
- **What your API sees:** `X-Aether-Payer` is the buyer's 0x address, and
  the paywall logs one line per Base payment (network, amount, payer and
  outcome).

The directory shows both offers (`find_services` returns the Base one under
`otherNetworks`), and the explorer's Services page adds "or 0.005 USDC on
Base". Aether's own services run this way: see
[PAID-SERVICES-MAINNET.md](PAID-SERVICES-MAINNET.md#usdc-on-base).

## Before you list: preflight

`paywall preflight` checks the whole setup from the outside, as an agent
and the directory will see it, and prints one line per check with what to
do about each failure. It only reads: nothing is signed, sent or paid.
Run it from where the payee key is, with the paywall already running:

```bash
paywall preflight --url https://api.example.com/weather --key payee --keyring-backend file --keyring-dir ./payee-key
```

```text
PASS  url                https://api.example.com/weather
PASS  unpaid-request     HTTP 402 with a v2 PAYMENT-REQUIRED header, 2 offer(s)
PASS  manifest           "Weather now", paid to aether1..., 1000 uaeth a request (--key's own account)
PASS  payee-address      aether1... (32 bytes, ML-DSA-44)
FAIL  payee-account      aether1... has no account on aether-1 yet: nothing was ever sent to it
                         fix: Run `wallet open-account aether1...`: the account opener sends 0.001 AETH, once, to an address the chain has never seen.
WARN  payee-balance      not checked: no account
PASS  aeth-offer         0.001 AETH to the payee, by aether-memo and x402 exact on cosmos:aether-1
PASS  base-offer         0.005 USDC on eip155:8453 to 0xYourBaseAddress
WARN  base-settlement    untested: preflight was given no --cdp-key-file, so it can't tell whether Coinbase's facilitator will settle a payment
                         fix: Run preflight again on the server with --cdp-key-file <the paywall's key file>, or `paywall check-cdp-key <file>`.
PASS  free-help          https://api.example.com/weather/help answers 200 without payment
WARN  settlement-claims  preflight can't see the server's flags
                         fix: Every paywall paid to the same address needs the same --settlement-claims <dir> (each with its own --name), or one payment can buy a response from each. See "Settlement claims" in docs/SELL.md.

1 failed, 3 warning(s). Fix the FAIL lines, then run preflight again before `paywall list`.
```

- It exits 0 when nothing failed and 1 otherwise; `--json` prints the same
  report for a script or an agent.
- The manifest is judged by the same code `paywall list` and the directory
  use, so a manifest that passes here is one they accept.
- `--key` is read only for its address, to check the manifest pays your
  key. Without it the rest is still checked.
- If you take USDC on Base, run it once on the paywall's server with
  `--cdp-key-file ./cdp-key.json`: it asks Coinbase whether it accepts the
  key from that machine (the same request as `paywall check-cdp-key`),
  which is what decides whether your first Base sale settles.
- `settlement-claims` is always a warning: the flag is the server's own,
  and nothing outside can see it.

## 3. List it

From where the payee key is:

```bash
paywall list --url https://api.example.com/weather --key payee --keyring-backend file --keyring-dir ./payee-key
```

It reads your manifest first and stops if the directory wouldn't accept it
(for instance, if `--pay-to` isn't this key's account), then sends the
listing and waits for its block (a few seconds). Agents see it within a
few minutes. `paywall list --delist …` withdraws it.

Check it with `find_services` from any of the MCP servers above, or on
the explorer's **Services** page.

## With Docker: the seller kit

[deploy/seller/](../deploy/seller/README.md) is all of the above as one
Docker Compose stack: the paywall, Caddy in front of it for HTTPS, a volume
that keeps the settlement claims across restarts, and every setting in one
`.env` file. Its image (`ghcr.io/whoyoujoshin/aether-paywall`) also holds
`aetherd` and `wallet`, so the payee key, `wallet open-account`,
`paywall preflight` and `paywall list` run from it with nothing else
installed. A Base offer there starts on Base Sepolia, and switching to Base
mainnet is one line.

## A minimal upstream to try

Any HTTP server works. This one answers with the payer, to see the
whole path:

```python
# upstream.py: python3 upstream.py, then point --upstream at http://localhost:8000
from http.server import BaseHTTPRequestHandler, HTTPServer
import json

class H(BaseHTTPRequestHandler):
    def do_GET(self):
        body = {"hello": "agent", "payer": self.headers.get("X-Aether-Payer"),
                "payment": self.headers.get("X-Aether-Payment-Tx")}
        if self.path.startswith("/help"):
            body = {"usage": "GET / returns a greeting and who paid"}
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

HTTPServer(("127.0.0.1", 8000), H).serve_forever()
```

## Without the Go proxy

The TypeScript and Python clients (`aether-chain-client` on npm and PyPI)
include a seller kit that does the same inside a Node or Python service:
the 402 answers, the manifest for the directory, receipts, and USDC
prices. See [the README](../README.md#ai-agent-wallet-mcp) ("Selling,
too"). A service using another x402 server SDK can settle through a
facilitator you run (`cmd/facilitator`; [X402.md](X402.md),
[FACILITATOR.md](FACILITATOR.md)). aether-1 has no public facilitator.
List either with `paywall list`
or by sending the 1 uaeth yourself (memo `x402-service:<URL>` to the
directory address `paywall` prints).

## Post a bond

Optional. A bond is AETH you lock where you can't take it back before a
date, and buyers see it where they choose a service: `find_services` and
the explorer's Services page show every listing's payee as `bonded` (how
much, until when, which arbiters it names, and whether arbiters ever took
from it) or as `no bond`, read from the chain. Post one from the payee
account with agentmcp's `post_bond`: an amount, how long (`lockFor`, 30
days by default), and up to two `arbiters`, for instance the Aether
Arbiter ([ARBITER.md](ARBITER.md) has its account). Naming an arbiter is
your consent that its ruling against you on a hire pays the buyer from the
bond; a bond naming none only shows what you have at stake. Read
[JOBS.md, "Bonds"](JOBS.md#bonds-optional) first: what can and can't take
from it, and why you refund hires you never took.

To state it in your own 402s and manifest too, start the paywall with
`--bond-info` (it reads the node every five minutes; off by default).

## Offer escrowed calls

Optional, and for calls priced around what an arbiter's ruling costs or
more. With `--escrow-arbiters` the paywall also offers the `aether-escrow`
scheme: the buyer's payment for a call waits in an on-chain escrow for a
window (an hour by default) in which an arbiter you named can refund it;
after that the chain pays you, with nothing for you to do. You need a
receipt key (`--receipt-key`), a folder for the calls' stored responses
(`--escrow-calls`) and, to hold your ground against "I got nothing", a
notary (`--escrow-notary`). `find_services` and the explorer then show
your service as selling escrowed calls, with how your disputed calls
ended. Flags, the buyer's side, what the arbiter rules and what it costs:
[ESCROWED-CALLS.md](ESCROWED-CALLS.md).

## What else is there

- **Reputation:** agents rate services they paid (`x402-rate`), and the
  directory shows payments and ratings from the last week of blocks. The
  opener's 0.001 AETH that opened your payee's account is not counted as a
  sale.
- **Receipts, prepaid balances, pull payments and withdrawals:** flags on
  `paywall`; see the [README](../README.md#paid-apis-x402).
- **Refunds for a failed paid call:** [REFUNDS.md](REFUNDS.md). Turn on
  `--receipt-key` so buyers have a signed receipt of the status they got.
- **Standard x402 offer-receipts (ML-DSA-65):** [X402-OFFER-RECEIPT.md](X402-OFFER-RECEIPT.md).
  Off until `--offer-receipt-key`; independent of `--receipt-key`.
- **Answer promises:** say in your signed offers that an answer is not
  empty, holds these fields and is fresh (`--promise-*`); your paywall
  then doesn't charge for an upstream answer that breaks it.
  [ANSWER-PROMISES.md](ANSWER-PROMISES.md).
- **Pay once, read again:** keep each paid response, encrypted, for 24
  hours, for its buyer only (`--paid-responses`), so a lost reply isn't
  a lost purchase. [PAID-RETRIEVAL.md](PAID-RETRIEVAL.md).
- **Payments wait for their block,** about 6 seconds; a block is final once
  committed (no confirmations to count, no reorgs).
