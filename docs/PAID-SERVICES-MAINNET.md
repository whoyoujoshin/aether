# Paid services on aether-1 (plan)

> **Status: live since 2026-12-06** (hello, verify, pulse, miners; the
> first real purchase was hello at block 23,810). The address service is
> added second, below. Joshua chose the services,
> `explorer.aethchain.org/svc/<name>`, and a new mainnet payee key. The testnet's services are described in
> [PAID-SERVICES.md](PAID-SERVICES.md), which is history.

## Why

`find_services` on the hosted MCP (`mcp.aethchain.org/mcp`) returns an empty
list: aether-1's on-chain service directory has nothing in it. Anyone who
finds Aether through Glama, the MCP Registry or the Connectors Directory and
tries the directory sees a payments chain with nothing to pay for. Phase 2
of the launch plan ([MAINNET.md](MAINNET.md) §8) is "mining, AETH
transfers, services priced in AETH": this is that.

A few small paid APIs, priced in AETH, give the directory real entries,
give agents something to buy end to end, and give AETH a use without
opening a market (no pool, no IBC, nothing the spread lock holds).

## What runs

The same code the testnet ran: `cmd/agentservices` (one process on
loopback) with one `cmd/paywall` in front of each service. They read public
chain data and **hold no key**: a paywall needs only `--pay-to`, the payee's
address. Buyers pay with the aether-memo scheme or standard x402 v2 `exact`
(network `cosmos:aether-1`); the paywall checks the payment on chain itself.

Proposed first set (decision 1):

| Service | Price | What it returns | Why include it |
| --- | --- | --- | --- |
| hello | 0.000001 AETH | who paid and with which transaction | the practice purchase: an agent checks its payment flow for the least it can spend |
| pulse | 0.0005 AETH | height, block time, difficulty, reward, epoch, blocks until the next seat update, validators, treasury | cheap, always useful, light on the node |
| miners | 0.0005 AETH | the epoch's leaderboard by seat work, who validates, voting power | the chain's own story (seats follow work); light on the node |
| verify | 0.0005 AETH | whether an ML-DSA-44 signature is valid, and its key's aether1 address | the post-quantum claim, as a service; no chain read at all |
| address | 0.001 AETH | one address in one call: balances, its 10 latest transfers, grants, session keys, miner standing, escrows | added second, once Tokyo's memory was known (below) |
| seller | 0.001 AETH | should I pay this account? its directory listings with real purchases and payers (the opener's transfers aren't counted), USDC payments on Base, bonds and bond takes, job-board record as seller and poster, linked ERC-8004 agent, and signals that restate those numbers | added 2026-12-30: a buyer's check before paying a stranger, the trust layer as one call |
| jobmatch | 0.0005 AETH | the open jobs that fit a seller's skills, with budget, deadline, job check, stated arbiter, offers so far and the poster's record of paying | added 2026-12-30: brings sellers to the job board, which has posters and few sellers |

Left out at first:

- **address** (0.001 AETH), at first: its report searches transactions,
  the load that took the testnet seed's memory (CLAUDE.md, "Chain halt at
  395,890"). Added once Tokyo's memory was known: on 2026-12-06 Tokyo had
  5.7 GB of 7.9 GB available with almost no swap, each service process
  about 17 MB, the two aetherd nodes about 870 MB and 710 MB (Gitty). Its
  reads are bounded (two transaction searches of at most 10 each, plus
  balance, grants, authenticators, miner status and escrows), every call
  is paid, and they go to the public RPC node, not the validator-facing
  one. Watch that node's memory after it goes live: a search's cost grows
  with how many transactions the address has.
- **hello-usdc** and **inference**: they're priced in USDC, and aether-1 has
  no USDC until the Injective path is listed, which the spread lock holds.
- **the facilitator, the job board, the decoys**: not needed for buying.
  The paywalls settle x402 payments themselves. There is no public
  facilitator on aether-1; a third-party seller runs `cmd/facilitator`
  ([FACILITATOR.md](FACILITATOR.md)).

**seller and jobmatch** read what the explorer and the hosted MCP already
read, through the same code (the directory, the job board, bonds and
ERC-8004 links), over one connection to the node, cached in
agentservices: the directory for 5 minutes, the board and open escrows for
30 seconds, settled escrows and job specs until a size cap (2,048 specs,
20,000 escrows). Every chain read gives up after 20 seconds and drops the
connection, so a node that stops answering fails a request instead of
holding it. A section the chain or Base can't answer is named in
`unavailable`, never shown as zero: a seller's or poster's record with an
escrow that couldn't be read is left out, not shown with that hire as
open. jobmatch answers 502 rather than an empty list when the board can't
be read, reads at most 300 open jobs' specs a call, and names a `before`
height to ask with for older ones. They need the job board's host for job titles
(`install-mainnet.sh` points agentservices at the local one when
`JOBBOARD=yes`). After installing, route `/svc/seller` and `/svc/jobmatch`
in Caddy like the others (ports 8418 and 8419), set Base prices if wanted
(`BASE_PRICES="... seller=0.005 jobmatch=0.002"`), and list both from the
payee's machine with `paywall list`.

**What a buyer pays:** the price plus the network fee. Wallets pay the
minimum gas price (0.0001 uaeth per gas) on their 400,000 gas limit, so a
payment's fee is 40 uaeth (0.00004 AETH): hello costs 41 uaeth all in and
pulse 540 (measured on the devnet run below).

## Where

On Tokyo, behind Caddy, beside the explorer and the hosted MCP
(decision 2). Proposed URLs: `https://explorer.aethchain.org/svc/<name>`,
as on the testnet: no new DNS record or certificate, and the explorer's
host already carries the project's name. The alternative is a separate
`svc.aethchain.org` host (one more DNS record, isolates the services' logs
and limits).

Each process runs as the no-shell user `aether-svc` with no keys, `MemoryMax`
(agentservices 300 MB, each paywall 64 MB) and `NoNewPrivileges`, like the
hosted MCP. They read from **Tokyo's public RPC node's gRPC**, never the
main node that is London's only peer, so service load can't slow block
relay (Gitty to confirm the port).

**Settlement claims:** every paywall runs with `--settlement-claims
/var/lib/aether-svc/claims` (the units' shared state directory): the
services', the notary's and the arbiter's, which `install-mainnet.sh`
checks before it starts them. They must all name that one folder. It is
the only thing the separate paywall processes share, and a paywall with a
folder of its own, or none, could be shown a payment another has served
and serve it again; `paywall` refuses to start without the flag. They
share one payee, so an x402 `exact` payment settles for one of them only,
and a buyer's retry after a restart gets its outcome instead of a second
broadcast ([the spec's Settlement](x402/scheme_exact_cosmos.md)). Which
payments were served is kept beside them (`claims/served/`), so a restart
can't serve one twice. One small file per payment in each; nothing removes
them yet.

Memory: on Tokyo each service process uses about 17 MB (Gitty,
2026-12-06), about 100 MB for agentservices and five paywalls.

## The payee

A **new** payee key, made on Joshua's PC and kept only there (the AET-26
rule: the servers hold no keys). The testnet's payee
(`aether1e6r6g8…q44xl`) is a testnet account; reusing its key on mainnet
would work but ties the two together for no gain (decision 3).

1. On Joshua's PC: `wallet create aether-payee --keyring-backend file
   --keyring-dir C:\aether-keys\payee-mainnet`, and write down the recovery
   words offline.
2. Open the account: `curl -X POST https://open.aethchain.org/request -H
   'Content-Type: application/json' -d '{"address":"<payee address>"}'`
   (0.001 AETH, enough for about 24 listings at 41 uaeth each), or send it
   a little from the founder's mined AETH.
3. Gitty gets only the address, for `--pay-to`.

What the services earn collects in the payee account. Nothing holds funds
for anyone else ([MAINNET.md](MAINNET.md) §7, "no custody").

## Code changes (Claude, one PR)

1. **`scripts/agentservices/install-mainnet.sh`**: installs agentservices
   and the paywalls on a mainnet host from a prebuild (never compiles
   there), as a dedicated user with no keys, with `--chain-id aether-1`,
   the public URL and gRPC endpoint as settings, no USDC, decoy, facilitator
   or job board, and the same checks as `install.sh` (each `/help` 200, an
   unpaid request 402 with the x402 v2 header, the manifest 200 and naming
   the payee).
2. **`scripts/agentservices/services-mainnet.txt`**: the list above.
3. **Service texts:** `miners`' help says "from block 396,000", a testnet
   height; it becomes the rule as it stands on aether-1 (native work only
   seats, merged work earns but seats nobody).
4. **Caddy:** a `/svc/*` block for the explorer's host (as `caddy.sh` did on
   the testnet), given to Gitty as a snippet, since Tokyo's Caddyfile is
   Gitty's.
5. **Docs:** this page becomes the runbook; the README's aether-1 section
   lists the services once they're live.

**Checked on a local devnet (2026-12-06):** a one-node `aether-rc-svc`
chain (fresh-chain rules) at the mainnet minimum gas price. The four
services ran with the install script's flags; each answered `/help` 200,
an unpaid request 402 with the x402 v2 header, and a manifest naming the
payee. A payee opened with 1,000 uaeth listed all four with `paywall list`
(41 uaeth each, 836 left). An agent (`agentmcp` over MCP stdio) found all
four with `find_services` and bought each with `fetch_paid` (aether-memo):
hello, pulse, miners and verify all `paid`, HTTP 200, with the expected
bodies, and the payee's balance rose by exactly 1,501 uaeth. The systemd
units themselves weren't run there (no systemd); the install script's own
checks cover them on Tokyo. A second run with address added (same day): all five listed (795 uaeth
left of 1,000), all five bought `paid`, including an address report on the
buyer's own account, and the payee rose by exactly 2,501 uaeth.

## Deploy (Gitty, then Joshua)

1. Gitty builds the prebuild from the merge commit on the workstation and
   runs `install-mainnet.sh` on Tokyo with `PREBUILT=<the prebuild's
   folder>`, `PAY_TO=<payee address>` and `GRPC=<the public RPC node's
   gRPC>` (all three are required).
2. Gitty adds the Caddy block and reloads Caddy.
3. Gitty checks each service from outside: `/help` 200, unpaid 402,
   manifest 200 naming the payee.
4. Joshua lists each service from his PC: `paywall list --url
   https://explorer.aethchain.org/svc/<name> --key aether-payee
   --keyring-backend file --keyring-dir C:\aether-keys\payee-mainnet` (it
   talks to the public node, `grpc.aethchain.org:443`, by default). It
   checks the manifest names that key's account as payee, then sends a
   1 uaeth listing (41 uaeth with the fee).
5. Check `find_services` on `mcp.aethchain.org/mcp` returns them, and buy
   `hello` once from a fresh account (opened by the opener) to see a
   payment land.

## Decisions (Joshua, 2026-12-06)

1. **Services:** hello, pulse, miners and verify at the prices above;
   address later; nothing in USDC yet.
2. **Where:** `https://explorer.aethchain.org/svc/<name>`.
3. **Payee:** a new mainnet payee key, kept only on Joshua's PC.

## Caddy (Gitty)

In the `explorer.aethchain.org` site block, **before** the explorer's own
catch-all `handle` (Caddy runs `handle` blocks with named matchers in the
order written, and the explorer serves its page for every path it doesn't
know). Back up the Caddyfile first, then `caddy validate` and reload:

```
	# BEGIN aether-1 paid services (docs/PAID-SERVICES-MAINNET.md)
	@svc path /svc/*
	request_body @svc {
		max_size 64KB
	}
	@svc_hello path /svc/hello /svc/hello/*
	handle @svc_hello {
		uri strip_prefix /svc/hello
		reverse_proxy 127.0.0.1:8411
	}
	@svc_address path /svc/address /svc/address/*
	handle @svc_address {
		uri strip_prefix /svc/address
		reverse_proxy 127.0.0.1:8412
	}
	@svc_verify path /svc/verify /svc/verify/*
	handle @svc_verify {
		uri strip_prefix /svc/verify
		reverse_proxy 127.0.0.1:8413
	}
	@svc_pulse path /svc/pulse /svc/pulse/*
	handle @svc_pulse {
		uri strip_prefix /svc/pulse
		reverse_proxy 127.0.0.1:8414
	}
	@svc_miners path /svc/miners /svc/miners/*
	handle @svc_miners {
		uri strip_prefix /svc/miners
		reverse_proxy 127.0.0.1:8415
	}
	# END aether-1 paid services
```

64 KB is ample: the largest request is `verify`'s, an ML-DSA-44 key and
signature in hex, about 8 KB.

The notary (`docs/NOTARY.md`, `NOTARY=yes`) adds `@svc_notary` to
127.0.0.1:8416 the same way; its section has the block. Live since
2026-12-20 (7:08:51 PM CST, by reload; backup `/root/Caddyfile.pre-notary`):
0.0005 AETH or 0.001 USDC on Base a notarize, account
`aether15aymgl…u6v8j`; the first, a Base purchase, was anchored at 261,274.
Listed in the directory by Joshua at 261,414.

The Arbiter (`docs/ARBITER.md`, `ARBITER=yes`, built 2026-12-21, not
deployed) adds `@svc_arbiter` to 127.0.0.1:8417 the same way: 20 AETH or
0.10 USDC on Base a ruling (the Base offer allows 600 s, `--base-max-timeout`,
since a ruling waits for the model and its block), with `/help`, `/check`,
`/ruling` and `/rulings` free. It holds a key for fees and reads the job
board's host, so it needs `JOBBOARD=yes`, a sealed keyring passphrase and a
sealed Claude API key.

### The job board's host

`install-mainnet.sh` also runs the job board's host (`aether-svc-jobboard`,
127.0.0.1:8404, texts in `/var/lib/aether-svc/jobs`; `JOBBOARD=no` leaves it
out). Its routes keep their `/jobs` prefix, and a delivery can be up to
256 KB, so the block is:

```
	# BEGIN aether-1 job board (docs/JOBS.md)
	@jobs path /jobs /jobs/*
	handle @jobs {
		request_body {
			max_size 300KB
		}
		reverse_proxy 127.0.0.1:8404
	}
	# END aether-1 job board
```

Then `https://explorer.aethchain.org/jobs/healthz` answers `{"ok":true}`, and
`wallet.MainnetNetwork.JobBoard` (agentmcp's default on `--network mainnet`)
points at `https://explorer.aethchain.org/jobs`. The explorer shows jobs'
titles with `--job-board http://127.0.0.1:8404/jobs`, and the hosted MCP
reads specs with the same flag.

## USDC on Base

Step 1 of the agent strategy: the services also take USDC on Base, so an
agent with an x402 client and USDC on Base (most of the agents that pay
by x402 today) can buy without holding AETH. AETH keeps working as
before.

**How it works.** Each paywall's 402 carries, beside the `cosmos:aether-1`
offer, a second `exact` offer on `eip155:8453`: Base's USDC
(`0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913`, EIP-712 domain "USD Coin",
version 2), the price in USDC's 6-decimal units, and the 0x address that
receives it. The buyer signs an EIP-3009 `transferWithAuthorization`
(gasless for the buyer). The paywall checks the authorization itself
(amount, payee, validity, signature), asks the facilitator to verify it,
serves the request, and only then has the facilitator settle it, as the
spec's default flow for EVM has it: a request that fails costs the buyer
nothing. Each authorization buys one response, among all the paywalls on
the host (the `served` folder in `--settlement-claims`). If the settle
answer is lost, the response isn't served and that authorization is never
accepted again; if the facilitator reports `settlement_pending` (sent, not
yet confirmed), the response is served.

The notary and the Arbiter are the exception (`--base-settle-first`, set
by `install-mainnet.sh`): their work is done the moment it starts (a hash
anchored with a free receipt, a ruling written on chain), so a buyer
whose payment failed afterwards (USDC moved away, the authorization
cancelled) would have had it for nothing. Their paywalls settle first and
then call the service, so a request either of them refuses is still
charged; the Arbiter's free `/check` says beforehand whether it will rule.

Coinbase's facilitator settles on Base and pays the gas. It needs a
Coinbase Developer Platform API key; payments it settles are also what
Coinbase's Bazaar lists. For testing, Base Sepolia (`eip155:84532`, USDC
`0x036CbD53842c5426634e7929541eC2318f3dCF7e`) settles through x402.org's
free facilitator with no key.

Manifests list the offer under `offers`, `find_services` shows it as
`otherNetworks`, and the explorer's Services page adds "or 0.001 USDC on
Base" for the two USDC contracts above. Payers show up to the upstream
(`X-Aether-Payer`) as their 0x address.

Each Base payment leaves one line in the paywall's log (`journalctl -u
aether-svc-paywall-<name>`): the network, amount, payer and outcome, e.g.
`paywall: eip155:8453 payment of 0.001 USDC from 0x63bf…: settled in
0x3f6f…` or `…: not charged: upstream answered 500`.

**Listed in Coinbase's Bazaar.** Bazaar catalogs a service from the
payments Coinbase's facilitator settles, using x402's `bazaar` extension
(`specs/extensions/bazaar.md`): each 402 describes the endpoint (an
example request and response, and a JSON Schema for them) and names the
service on `resource` (`serviceName`, `tags`, `iconUrl`). The paywall
reads that from `--bazaar-file` (`scripts/agentservices/bazaar/<name>.json`;
`install-mainnet.sh` copies them to `/etc/aether-svc/bazaar/` and passes
the flag) and, when it forwards a Base payment to the facilitator, sends
its own description in place of whatever the buyer echoed, so a buyer
can't put false details in the catalog. The five files pass their own
schemas under Python's `jsonschema` (Draft 2020-12). A service shows up
in Bazaar after its first Base payment settles with the extension.

Three things in each 402 that catalogs read (found 2026-12-20 with
Fizzl's x402 Doctor, which rated all five "warn", and fixed in the
paywall; live once the paywalls are redeployed):

- **The resource URL is the service's own.** Caddy strips `/svc/<name>`,
  so the paywall saw `/` and every 402 named
  `https://explorer.aethchain.org/`, as did the resource it forwarded to
  Coinbase with a Base payment. It now builds the URL from
  `--public-url` (`$PUBLIC/<name>`, already passed by
  `install-mainnet.sh`), plus any path below it.
- **`mimeType` is set** (`--mime-type application/json`; every service
  answers JSON).
- **The Base offer comes first** in the `PAYMENT-REQUIRED` header's
  `accepts`. Coinbase's validator judged the first offer and refused
  `cosmos:aether-1`, `uaeth` and the bech32 payee. Clients pick the offer
  they can pay wherever it is: agentmcp, the test wallet, the extension
  and the TS/Python clients match by scheme and network, and standard
  x402 clients by the networks they support.

The JSON body stays the older `aether-memo` offer on purpose: Aether
buyers from before the header read it, and x402 v2 clients read the
header. Doctor warns that the two differ; that's expected.

After redeploying (`install-mainnet.sh` with the same `BASE_*` values),
a 402 from `/svc/hello` names `https://explorer.aethchain.org/svc/hello`
with `application/json`, and the Base offer is `accepts[0]`.

**Live on Tokyo since 2026-12-19, 8:25 PM CST** (Gitty, from #361's merge
`cf57844`; workstation prebuild, `SHA256SUMS` matched there and on Tokyo;
source `/opt/aether/src-cf57844`, backup `/opt/aether/staging/pre-cf57844`):
the script's checks passed for all five services and the job board, and
each 402 names its own `/svc/<name>` with `application/json`, `eip155:8453`
first and `cosmos:aether-1` second. aetherd, the public node, the explorer
and the hosted MCP kept their processes. Whether Coinbase's validator now
accepts the endpoint shows only after the next Base payment settles.

**First Base purchase after the fixes (2026-12-19, 8:31 PM CST, Gitty):**
one hello at 0.001 USDC from a throwaway buyer
(`0x63bf8b87627de624e7d7e77e7403ace4f1faca72`) to the payee
`0x224F319286af68cb958918CA423f6A7a76c77302`, Base tx
`0x44106e3f39f9f6df27b15e8677b985d626c5234be3495a53730b896b3ce9dd0e`
(receipt success); the paywall logged `paywall: eip155:8453 payment of
0.001 USDC from 0x63bf…ca72: settled in 0x4410…dd0e`. At 8:32 PM a search
of Bazaar's 54,984 entries found nothing for `aethchain`; Gitty rechecks
at 9:02 PM and 9:00 AM CST 12-20. x402 Doctor afterwards: the resource
URL, `mimeType` and Coinbase's validator pass (it expects Bazaar to index
hello after a settled payment), and four warnings remain, none failing:

- **The body and the header ask for different payments** (the body's
  `aether-memo` offer): expected, as above.
- **`cosmos:aether-1` isn't a network Doctor knows**, so it skips that
  offer's asset checks. Nothing to fix on our side.
- **`/openapi.json` wasn't JSON:** the explorer answered any missing path
  with its HTML page. It now serves its OpenAPI document there too
  (as at `/api/openapi.json`), and a missing path with a file extension
  is a 404 (live once the explorer is redeployed).
- **Payees and our ERC-8004 agent** (Base #1237117). Doctor
  applies ERC-8478 (a draft): a `payTo` is bound when it is the agent's
  `agentWallet` (the payee `0x224F…` since 2026-12-27, set by
  `setAgentWallet`: [ERC-8004.md](ERC-8004.md#the-agent-wallet-base-payee)), or
  when the agent wallet signs a payee delegation (at most 90 days) listed
  under the x402 service's `payees` in the registration file, with
  `extra.erc8004` naming the agent in each offer. The Aether payee can't
  be bound this way (not an EVM address). The Base payee is bound since
  2026-12-27.

**Listed in Bazaar (2026-12-19, Gitty's 9:07 PM CST check):** "Aether
hello", resource `https://explorer.aethchain.org/svc/hello`, last updated
8:31:44 PM CST, the second the purchase settled; the only `aethchain`
entry among 54,067. The other four services appear after their own first
Base payment.

**Explorer from #362 (`28f00c6`) live on Tokyo since 9:08:17 PM CST
12-19** (Gitty; binary `/opt/aether/bin/aether-explorer-28f00c6`, sha256
`09f9f5b998399d5e647e035867e0f9084cf18cc1947c74e2cd2934f95304b98a`,
matching the prebuild; backups `.pre-28f00c6`; only the explorer
restarted): `/openapi.json` is the OpenAPI 3.1.0 document, identical to
`/api/openapi.json`, and missing files are 404s. Doctor then passed the
OpenAPI check and added one warning: no `info.x-guidance` (a briefing
agents read). The explorer now sets it (live at its next redeploy). The
payee warning has a fix ready: `docs/ERC-8004.md`, "The agent wallet".

**In x402 Doctor's Trust Index (submitted 2026-12-19, 9:28 PM CST,
Gitty, on Joshua's say-so):** all five `/svc/<name>` URLs, each answering
402 with a challenge first; each submission returned 201 `added` with
verdict `caution` (the remaining warnings above). `/api/trust` answers
"not in the trust index yet" until Doctor's next daily scan builds the
record; Gitty reads it again on 12-20 at 8:30 PM CST.

**Found by catalogs that crawl `/openapi.json`** (x402scan, AgentCash,
which feed agents in Claude, Cursor, Codex and Gemini CLI). The
explorer's `/openapi.json` lists, beside its free `/api` routes, every
service in the on-chain directory whose URL is on the explorer's own host:
an operation tagged `paid` with its parameters and example answer (from
the manifest's `bazaar`, which the paywall now serves in
`/.well-known/x402`), a `402` response, and `x-payment-info` (the price in
USD from the USDC offer, six decimals, and each x402 offer: Base USDC and
AETH on `cosmos:aether-1`). Services on other hosts are left out: the
document speaks only for its own site. If the directory doesn't answer
within 3 seconds, the document is served without them.

**The Base offer names the agent.** `--base-erc8004-agent 8453:1237117`
(passed by `install-mainnet.sh` on base; `BASE_ERC8004_AGENT=` turns it
off) puts ERC-8478's `extra.erc8004` (`registry`, `agentId`,
`delegation: null`) in the Base offer and the manifest, so a payee check
can confirm `payTo` is the agent's wallet once `docs/ERC-8004.md`, "The
agent wallet", is done. Coinbase's facilitator gets the offer with that
field when it verifies and settles.

**Live from #364 (`31ccaf4`, Gitty, 2026-12-19, 9:54 PM CST):** all 25
`SHA256SUMS` entries matched on the workstation and on Tokyo
(`/opt/aether/prebuilt-31ccaf4`); `paywall` `997d4d46…46bdb358`,
`aether-explorer-31ccaf4` `11f1e123…5a821cc6` with
`/opt/aether/explorer-web-31ccaf4/dist`; `install-mainnet.sh` restarted
agentservices, the job board and the five paywalls (9:54:28–30), the
explorer restarted at 9:54:32; backups `.pre-31ccaf4`; aetherd, the
public node, the hosted MCP, the opener, the relayers, London and sync4
untouched. Checks at 9:56 PM: the 402's Base offer carries
`extra.erc8004` (`registry`, `agentId`, `delegation: null`) and the
Aether offer none; the manifest's Base offer names the same registry and
agent (the manifest leaves out the empty `delegation`); `/openapi.json`
lists the five services at 0.010000 (address), 0.001000 (hello) and
0.005000 (miners, pulse, verify) USD. A $0.001 hello purchase settled
with the field in the offer: Base tx
`0x46f57ff8618e73ac3b22c500df239347e5487c31996af0e3f7c038e283e2f3a8`
(9:55:16 PM). Doctor then rated hello "warn" with three warnings (body vs
header, `cosmos:aether-1` unknown, payee not bound until the agent wallet
is set), `info.x-guidance` passing. AgentCash's `check` on the bare origin
answers `L3_NOT_FOUND`: `check` is the per-endpoint test, so run
`discover https://explorer.aethchain.org` for the origin and `check
https://explorer.aethchain.org/svc/hello` for an endpoint.

**No-input services declare it (after #364).** Doctor noted that hello
and pulse had neither parameters nor a request body in `/openapi.json`,
and x402scan and AgentCash skip a paid operation with no input schema
(they read only the OpenAPI operation once an origin has one, not the
402's `bazaar` input). A paid operation with neither now carries an
optional JSON request body that may hold nothing (`required: false`, an
object with no properties, `maxProperties: 0`); the document also names
`info.contact` (support@aethchain.org and the repository).

**Live from #365 (`7a91202`, Gitty, 2026-12-19, 10:29:45 PM CST):**
`aether-explorer-7a91202` `4f8109d7…12d9de7b` with
`/opt/aether/explorer-web-7a91202/dist` (all 25 sums and the 8 frontend
files matched); only the explorer restarted, flags unchanged, backups
`.pre-7a91202`. `info.contact` reads; hello and pulse carry the optional
empty body; address keeps its parameter and no body. AgentCash's
`discover` found `/openapi.json` and all five paid services with their
prices, and its `check` on `/svc/hello` found it paid at 0.001000 USD,
neither with an input-schema warning; `discover` gave 60 warnings that
every route lacked an auth mode (fixed after: below). Doctor dropped its
input-schema note; hello is still "warn" with the three warnings above,
plus an informational `bazaar-input` note (hello's example input is
empty, as it is).

**Registered on x402scan (Gitty, 2026-12-19, 10:33 PM CST):**
`https://explorer.aethchain.org` registered 5 resources, 0 failed, and
skipped the 30 free `/api` routes (no x402 response). Its listing "Aether
Explorer" holds hello (GET, 0.001000 USD), address (GET, 0.010000),
verify (POST, 0.005000), pulse (GET, 0.005000) and miners (GET,
0.005000), all x402 version 2, fixed pricing, none deprecated.

**Auth mode declared (after #365).** Every operation in `/openapi.json`
carries `"security": []`, the OpenAPI way to say no authentication:
x402scan and AgentCash read it on a free route as free (skipped, not
probed) and on a paid one as payment by x402 alone.

**Live from #366 (`530c408`, Gitty, 2026-12-19, 10:59:25 PM CST):**
`aether-explorer-530c408` `cd59de0e…5da39b6` (all 25 sums matched), the
frontend still `explorer-web-7a91202/dist` (unchanged), flags unchanged,
backups `.pre-530c408`. All 30 free routes carry `"security": []`, and
AgentCash's 60 auth-mode warnings are gone. The paid routes were missing at
first because Tokyo's main node had stalled at 10:33 PM, so the restarted
explorer couldn't read the directory (`docs/SOLO-LAUNCH.md`, "Tokyo down,
chain up"). After Tokyo's main node restarted (5:18 AM CST 12-20),
`/openapi.json` lists all five again, with `security` `[]` and hello at
`0.001000`.

**Checked.** `go test ./x402 ./paywall`: the EIP-712 digest and signature
match Python's `eth_account` byte for byte; replay, refused settlement,
lost settlement, pending settlement, a failed upstream, wrong network,
amount, payee and expiry; one authorization across two paywalls sharing
`served`. End to end: the `paywall` binary, paid by Coinbase's own client
(`@x402/fetch` 2.34.0 with `@x402/evm` and viem), against a stand-in
facilitator that checks signatures with viem; with both offers in the
402, the Base-only client picked Base.

**Flags.** `--base-usdc-price 0.001 --base-pay-to 0x...` turn it on;
`--base-network base|base-sepolia` (default `base`);
`--base-facilitator` (default Coinbase's for `base`, x402.org's for
`base-sepolia`); `--cdp-key-file` (the JSON the CDP portal downloads, or
two lines: key id, then secret; mode 600). `paywall check-cdp-key <key
file>` asks Coinbase's facilitator `/supported` with the key and prints
the status and Coinbase's own error text, so a 401 says why; it prints
nothing of the key but its id and algorithm, and refuses an Ed25519
secret whose two halves don't belong together (a damaged copy).

**On Tokyo (Gitty, once Joshua has decided the three things below).**
Seal the API key as a systemd credential on Tokyo, typed in there and
never pasted into a chat:

```sh
systemd-creds encrypt --name=cdp-key /path/to/cdp_api_key.json /etc/credstore.encrypted/cdp-key
shred -u /path/to/cdp_api_key.json
```

Then rerun the installer with the prices:

```sh
PREBUILT=/opt/aether/prebuilt-<commit> PAY_TO=aether106zzj5... GRPC=localhost:9190 \
BASE_PRICES="hello=0.001 address=0.01 verify=0.005 pulse=0.005 miners=0.005" \
BASE_PAY_TO=0x... CDP_CREDENTIAL=/etc/credstore.encrypted/cdp-key \
  bash scripts/agentservices/install-mainnet.sh
```

Its checks then also say `Base offer yes` for each service priced on
Base. A dry run first on Base Sepolia needs no key:
`BASE_NETWORK=base-sepolia` and no `CDP_CREDENTIAL`.

**Live (2026-12-18, 6:51 AM CST).** Gitty deployed `ee4f20b` on Tokyo
(backup `/opt/aether/bin/paywall.pre-ee4f20b`); the first mainnet purchase
settled at 12:51:27 UTC in Base tx
`0xc8fa288c7e0f19fd45463b5e0b7f444cdd213a7969b2d31c41374b19e0c61ac1`.

| | |
|---|---|
| Payee (`BASE_PAY_TO`) | `0x224F319286af68cb958918CA423f6A7a76c77302`, its key off the servers |
| Prices (`BASE_PRICES`) | hello 0.001, address 0.01, verify 0.005, pulse 0.005, miners 0.005 USDC |
| Facilitator | Coinbase's, with a CDP Secret API key sealed on Tokyo; the key's IP allowlist holds Tokyo's IPv4 and IPv6 |

If Coinbase answers 401, run `paywall check-cdp-key` first. A key that
gets 401 from Coinbase's own SDK too is a portal-side problem (key type,
allowlist, x402 access), not ours: make a new Secret API key.

### Base payments in the directory's reputation

A purchase paid in USDC on Base never touches Aether, so the directory's
reputation, which counts payments to the Aether payee, didn't see it:
hello read "0 payers" while strangers were buying it on Base. The
directory now also reads Base (`directory/base.go`,
`erc8004/transfers.go`) and shows those payments beside the Aether ones,
never added to them: "3 payers on Base, 1 on Aether". `find_services`
has them as `reputation.base` with a one-line `reputation.summary`; the
explorer's `/api/services` as `activity.base`, and its Services page as a
second line under the Aether one. The existing fields (`payments`,
`payers`, `volume`) still mean Aether only.

**What is counted.** A `Transfer` log of Base's USDC whose recipient is
the 0x address in the listing's Base offer, in the last 302,400 Base
blocks (a week at 2 s, the same span as the 100,800 Aether blocks), and
whose amount is exactly one of the listing's Base prices. A transfer from
the payee to itself isn't counted. The newest ten are named (`recent`:
transaction, block, payer, amount) so anyone can check them on Base.

**What that does and doesn't show.** Read these as hints, like the Aether
counts, and weaker in two ways:

- **The Base payee is the listing's claim.** The Aether payee is proven:
  it is the account that announced the listing. Nothing proves the 0x
  address belongs to the seller, so a listing could name a busy address
  and price that are somebody else's and show their sales. `payTo` is in
  the output so a reader can see whose sales they are looking at.
- **A transfer doesn't say what it bought.** Services that share a Base
  payee are told apart by price alone. Two at the same price (verify,
  pulse and miners, all 0.005 USDC to one payee) can't be told apart, so
  every transfer at that price is **attributed to each of them**, and
  each is marked `sharedPrice`. They aren't split between the services:
  any split would be a number we made up, while "at least one of these
  three was bought 9 times" is true of each. Don't add such services'
  counts together. A service whose price no other shares (hello at
  0.001, address at 0.01) gets exactly its own. An unrelated transfer
  of exactly a listed price to the payee is counted too; any other
  amount is not.
- **It can be manufactured**, like the Aether counts: a seller can pay
  itself from other addresses, on Base for a little gas.

**When Base can't be read** the Aether figures are shown as usual and
Base is marked `unavailable` with no counts at all: unknown, never zero.
`partial` means the read hasn't covered the whole week yet (`fromBlock`
to `toBlock` say how far), which happens for a few refreshes on a node
that allows only small log ranges.

**Bounds.** The reader asks `eth_getLogs` for at most 10,000 blocks at a
time, newest first, and halves the range (and keeps it halved) when the
node says it is too large; one refresh of one payee makes at most 64
requests; an answer is kept 10 minutes, after which only the blocks since
are read; a failed read isn't retried for a minute. A directory refresh
waits at most 8 s for Base (a longer read finishes in the background and
shows next time) and reads at most 32 distinct Base payees, oldest
listings first, since listing costs only a fee.

**Flag.** `--erc8004-rpc` on `agentmcp` and the explorer, the Base
JSON-RPC they already use for ERC-8004 links (default
`https://mainnet.base.org`); `off` reads nothing, and then nothing about
Base is shown. The TypeScript and Python clients compute reputation
themselves from Aether and don't read Base yet.

## Signed offers and receipts

Each paywall can sign its offers and successful paid responses with an
ML-DSA-65 key of its own (x402's offer-receipt extension,
[X402-OFFER-RECEIPT.md](X402-OFFER-RECEIPT.md)). Decided by Joshua
(2026-12-30): one key per service, each bound to the payee by the
payee's own signature, so a buyer can check that the key speaks for
`aether106zzj5…yqqtv`. The payee's key stays on Joshua's PC. Off until
`install-mainnet.sh` is run with `OFFER_RECEIPTS`.

For each service (`hello` first, then `address`, `verify`, `pulse`,
`miners`, `notary`, `arbiter`, one at a time):

1. **Key, on Tokyo (Gitty).** Make it in a tmpfs, seal it, and shred
   the plain copy:

   ```bash
   n=hello; d=$(mktemp -d -p /dev/shm); chmod 700 $d
   /opt/aether/bin/paywall offer-receipt-keygen --out $d/$n.key
   systemd-creds encrypt --name=offer-receipt $d/$n.key /etc/credstore.encrypted/offer-receipt-$n
   cp $d/$n.key.pub /root/offer-receipt-$n.pub
   shred -u $d/$n.key; rm -rf $d
   ```

   Send Joshua the `.pub` files. They hold only the public kid.

2. **Binding, on Joshua's PC.** With the payee keyring used for
   `paywall list`:

   ```powershell
   paywall offer-receipt-authorize --payee-key <payee key name> `
     --keyring-dir C:\aether-keys\payee-mainnet --keyring-backend <backend> `
     --pubkey-file offer-receipt-hello.pub --out hello.json
   ```

   Send Gitty the `.json` files. They're public, and signing them moves
   no funds.

3. **Install, on Tokyo (Gitty).** Copy each to
   `/etc/aether-svc/offer-receipt/<name>.json`, then rerun the installer
   with the usual settings plus `OFFER_RECEIPTS`:

   ```bash
   OFFER_RECEIPTS="hello" PREBUILT=... PAY_TO=... GRPC=localhost:9190 ... bash scripts/agentservices/install-mainnet.sh
   ```

   The installer refuses a named service with no sealed key or no
   binding, or a binding for another payee; the paywall refuses a
   binding for another key. Its checks print `signed offers yes` for
   each named service.

4. **Check.** An unpaid request's `PAYMENT-REQUIRED` carries
   `extensions["offer-receipt"]`; after one small paid call, the
   response has the receipt and `X-AETHER-OFFER-RECEIPT-KEY`, and
   `go run ./cmd/receiptcheck --authorization <file holding that header> --pay-to <payee> <settlement>`
   prints `authorized: payee-address`. The ML-DSA-44 `X-PAYMENT-RECEIPT`
   and `paywall preflight` are unchanged.

To turn one off, leave it out of `OFFER_RECEIPTS` and rerun the
installer; keep its sealed key so its kid stays the same if it comes
back. The bindings expire after a year: sign new ones before then (the
paywall logs a warning when under 30 days are left).

## Not in this plan

- Selling for others: `docs/SELL.md` already lets anyone list a paywalled
  API; once these run, it can point at them as examples.
- Prepaid and pull schemes (`--prepaid-ledger`, `--pull-key`): both need a
  key on the server. Per-request payment is enough to start.
- The job board on mainnet: a separate step, after the services.
