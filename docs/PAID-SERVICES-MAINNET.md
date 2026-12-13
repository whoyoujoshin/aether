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
  The paywalls settle x402 payments themselves; the public facilitator is
  for third-party sellers and can come later.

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

Each process runs as its own no-shell user with no keys, `MemoryMax`
(agentservices 200 MB, each paywall 64 MB) and `NoNewPrivileges`, like the
hosted MCP. They read from **Tokyo's public RPC node's gRPC**, never the
main node that is London's only peer, so service load can't slow block
relay (Gitty to confirm the port).

**Settlement claims:** every paywall runs with `--settlement-claims
/var/lib/aether-svc/claims` (the units' shared state directory). The five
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
   runs `install-mainnet.sh` on Tokyo with `PAY_TO=<payee address>`.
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

Then `https://explorer.aethchain.org/jobs/healthz` answers `ok`, and
`wallet.MainnetNetwork.JobBoard` (agentmcp's default on `--network mainnet`)
points at `https://explorer.aethchain.org/jobs`. The explorer shows jobs'
titles with `--job-board http://127.0.0.1:8404/jobs`, and the hosted MCP
reads specs with the same flag.

## Not in this plan

- Selling for others: `docs/SELL.md` already lets anyone list a paywalled
  API; once these run, it can point at them as examples.
- Prepaid and pull schemes (`--prepaid-ledger`, `--pull-key`): both need a
  key on the server. Per-request payment is enough to start.
- The job board on mainnet: a separate step, after the services.
