# Merged mining: join the pool

Point a Scrypt miner at [Aether Pool](https://pool.aethchain.org). The
pool builds the Litecoin parent, submits the AuxPoW proof, and pays you.
You do not run a Litecoin node, yiimp, or `auxpowd`.

Settings below were read from the live pool on 2026-12-23
(`GET https://pool.aethchain.org/api/connection` and `/api/stats`). If a
field on the pool page disagrees with this note, use the pool page.

## What you need

1. A Scrypt miner: Antminer L3/L7, Goldshell, Lucky Miner LG07, or
   cpuminer. Native Aether mining uses a longer header than Litecoin
   hardware hashes, so an ASIC joins through merged mining.
2. An Aether address (`aether1…`, 32-byte). A Litecoin address is a
   payout destination, never the worker login. Create an address on the
   explorer's [Mine page](https://explorer.aethchain.org/mine) or in
   Aether Pay, and save the recovery phrase. The first pool payout opens
   the account on chain if it is new. Keep the phrase: it is the only
   way to spend what arrives.
3. The pool settings in the next section.

Do not paste the pool's own reward address as your worker name. The pool
page refuses that address as a login.

## Stratum settings

| Field | Pool (PPLNS, most miners) | Solo |
|--|--|--|
| Algorithm | `scrypt` | `scrypt` |
| URL | `stratum+tcp://pool.aethchain.org:3333` | `stratum+tcp://pool.aethchain.org:3334` |
| Host / port, if the firmware splits them | `pool.aethchain.org` and `3333` | `pool.aethchain.org` and `3334` |
| Worker / username | `<your_aether_address>.<worker_name>` | same |
| Password | `x` | `x` on port 3334; `solo` on port 3333 |

Start difficulty is 1024. The pool raises or lowers it after you connect.

Lucky Miner LG07 firmware often wants host and port in separate boxes,
and some builds want the full `stratum+tcp://…` URL. Use whichever form
that miner accepts.

Example worker: `aether1youraddress….rig1`.

### Passwords

| Port | Password | What it does |
|--|--|--|
| 3333 | `x` | Pool mode. Shares earn a slice of AETH (and LTC, if the pool finds a Litecoin block). |
| 3333 | `ltc=<LTC address>` | Pool mode, and save that Litecoin address for LTC payouts. |
| 3333 | `solo` or `solo,ltc=<LTC address>` | Solo mode on the main port. |
| 3334 | `x` or `ltc=<LTC address>` | Dedicated solo port. Every worker here is solo. |

Leave the Litecoin address blank until you have one. LTC still accrues
to your Aether account and pays out after you reconnect once with
`ltc=YOUR_LTC_ADDRESS`.

cpuminer:

```bash
cpuminer -a scrypt -o stratum+tcp://pool.aethchain.org:3333 \
  -u YOUR_AETHER_ADDRESS.rig1 -p x
```

## Rewards

- AuxPoW pays a share of Aether's block reward. Native finds keep the
  rest while merged mining is active.
- Pool fee: 1%.
- AETH pays out automatically once your balance is above 1 AETH.
- PPLNS and the current solo accounting are custodial: the pool holds
  rewards until it sends them.
- Litecoin parent mode is live. LTC pays only if this pool finds a
  Litecoin block, then after 100 confirmations, with a 0.01 LTC minimum.
  A small pool finds Litecoin blocks rarely. AETH finds do not depend on
  that.
- Check a worker at `https://pool.aethchain.org` with your Aether
  address, or `GET https://pool.aethchain.org/api/miners/<address>`.

## Seats

On `aether-1`, merged work earns its reward and seats nobody
([docs/SEAT-RULE.md](SEAT-RULE.md), "Merged work on mainnet"). Validator
seats follow native mining. The public pool's reward address is unseated,
so accepted AuxPoW rewards stay liquid and can be paid to miners.

## After you connect

The miner should show hashes within a minute. The pool page lists
workers by Aether address. If the miner rejects the login, check that
the username starts with your `aether1…` address, then a dot, then a
worker name.

## Running your own pool

A pool that wants its own Litecoin node and stratum still uses
`cmd/auxpowd` (`createauxblock` / `submitauxblock`). That path is
[docs/MERGED-MINING-PLAN.md](MERGED-MINING-PLAN.md). ASIC owners use the
public pool above.
