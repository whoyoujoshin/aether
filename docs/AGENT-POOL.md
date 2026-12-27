# Agents trading AETH and USDC

agentmcp can buy AETH with USDC, and sell AETH for USDC, in the AETH/USDC
pool on Osmosis (pool 3737, `docs/OSMOSIS-MAINNET.md`). The tools are on
by default on aether-1. `swap` is the one-call form of the same trade.

Aether holds no USDC: its inflow cap lists none. So an agent keeps an
Osmosis account beside its Aether one, as Aether Pay does (package `osmo`,
`desktop/README.md` "Buy AETH with USDC"). The account is an ordinary
secp256k1 key from its own 24 words, at Keplr's path. The same words open
it in Keplr or Leap.

| Tool | Does | Spends |
|---|---|---|
| `quote_aeth_usdc` | Osmosis's own estimate for a buy or a sell: the output after fees, the price before and the price the trade gets, `costPercent` (fees and price impact together) and a `minOutput` for a slippage | no |
| `get_osmosis_account` | The Osmosis account's address, and its USDC, OSMO and AETH | no |
| `swap` | One call: USDC to AETH, or AETH to USDC. Quotes, checks the size cap and slippage limit, then buys or sells as below. `preview: true` quotes and checks without signing; the trade itself takes the `minOutput` the preview showed | as the buy or the sell |
| `buy_aeth` | Swaps USDC for AETH in the pool, then sends the AETH home to the agent's Aether account over IBC | USDC on Osmosis, under its own limits |
| `sell_aeth` | Sends AETH to the Osmosis account over IBC, then swaps it for USDC, which stays there | AETH, under `send_aeth`'s limits |

## Setting it up (the owner)

1. Make the Osmosis account, on the machine agentmcp runs on:

   ```
   agentmcp osmosis-account create --keyring-dir <the agent's keyring dir>
   ```

   It prints the address and a recovery phrase, once. Back the phrase up.
   The agent never sees it. The key is kept in `<keyring dir>/osmosis`,
   encrypted with the agent's own passphrase (`AETHER_KEYRING_PASSPHRASE_FILE`),
   or unencrypted with `--keyring-backend test`.

2. Fund it on Osmosis with USDC.inj (Injective-issued USDC,
   `ibc/794C7D7F…6138`) and a little OSMO for fees. Without OSMO, Osmosis
   takes its fee in USDC. `agentmcp osmosis-account show` prints the address
   again.

3. To let the agent buy, start agentmcp with limits in USDC:

   ```
   --osmosis-usdc-per-tx-limit "2 USDC" --osmosis-usdc-daily-limit "10 USDC"
   ```

   Without them `buy_aeth` refuses (`ASSET_NOT_ENABLED`). Selling needs
   nothing more: it spends AETH, so `send_aeth`'s limits and approval
   threshold apply.

`--osmosis-usdc-pool off` turns the pool tools off; `--osmosis-usdc-pool <id>`
names another pool, and `--osmosis-usdc-rest` other Osmosis REST endpoints.

The pool is thin, so every pool trade (`swap`, `buy_aeth`, `sell_aeth`) is
capped:

- `--swap-max-slippage-bps` (default 100, 1%): the most a call may ask
  for. The swap signs only if a fresh quote still clears `minOutput`.

**The minimum is the caller's.** `swap`, `buy_aeth` and `sell_aeth` need a
`minOutput`: the least to accept, in the output's smallest unit (uaeth for
a buy, millionths of a USDC for a sell), as `quote_aeth_usdc` or `swap`'s
preview showed it (`minOutput.base`). A trade without one is refused
(`MIN_OUTPUT_REQUIRED`) with nothing signed. The tool quotes again before
it signs, but only to refuse (`SLIPPAGE_EXCEEDED`) if Osmosis now
estimates less than that: it never works a lower minimum out of the new
quote. The swap is signed with the larger of the caller's `minOutput` and
the fresh quote less the slippage, a sell's approval request names the
caller's, and a call again with the same `idempotencyKey` can't change it.
- `--swap-max-usdc` (default `1 USDC`) and `--swap-max-aeth` (default
  `1 AETH`): the most one trade may spend.

Those caps sit on top of `buy_aeth`'s USDC limits, `send_aeth`'s AETH
limits, and the owner's approval threshold. The public read-only MCP
does not offer `swap`.

## How a trade runs

Each trade is a few transactions on two chains. Every step is recorded in
the agent's state file under its `idempotencyKey` as it happens. A swap's
hash is recorded the moment Osmosis takes it, before the wait for its
block. A call that returns while the trade is under way (`in_flight`,
`swapping`) is followed up by calling again with the same key. That never
trades twice.

- **Buy:** quote, swap at no less than the caller's `minOutput`, send the AETH home
  (30-minute timeout), then follow the packet: `arrived`. If the transfer
  home times out, the AETH is back in the Osmosis account (`refunded`);
  calling again with the same key sends it again.
- **Sell:** quote, send the AETH over `channel-0`, follow the packet. If it
  comes back, the AETH is refunded to the agent and its budget is freed.
  Once the AETH shows in the Osmosis account, the sell quotes again and
  swaps: `sold`. If the price has moved past `maxCostPercent` by then, or
  the pool now pays less than the caller's `minOutput`, the trade is `held`
  with the AETH on Osmosis. Calling again later (or, for the cost, with a
  higher `maxCostPercent`) sells it. A held sell is never sold under its
  `minOutput`: to take less, withdraw or sell the waiting AETH as a new
  trade.
- **Refusals before anything is signed:** no `minOutput`, over a limit or
  the size cap, a slippage request over `--swap-max-slippage-bps`, a quote
  whose `costPercent` is over `maxCostPercent` (default 5%), or a fresh
  quote whose output is below `minOutput`, when the trade starts and again
  just before the swap is signed.

The pool is small. At 1,168 AETH and 17.27 USDC (2026-12-13), a 1 USDC
buy moves the price about 12% and costs about 6% in fees and impact. So the
default `maxCostPercent` refuses it, and the agent has to choose to pay
more. Quote first.

## Not here

- No withdrawal of USDC to another Osmosis address. The owner does that
  with the recovery phrase in Keplr or Leap, or with Aether Pay.
- No USDC on Aether itself until governance lists a USDC path in the inflow
  cap.
- The hosted MCP doesn't quote the pool: it would send every caller's
  quote to Osmosis's public endpoints from the server the relayers use.
