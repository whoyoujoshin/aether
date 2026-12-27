# AETH pool on Osmosis testnet

> **Retired testnet.** This page describes the public testnet (`aether-testnet-1`), retired on 2026-12-05, and its servers at `*.157-245-252-221.sslip.io`, which are gone: don't connect anything to them. It stays as history. For aether-1, see the [README](../README.md#aether-1-mainnet).

A real AETH pool on `osmo-test-5`, so AETH has a market price an agent
can quote and, in a later step, swap against. It uses the IBC path that
reopened on 2026-10-17 (Aether `channel-3` ↔ Osmosis `channel-11852`,
[OSMOSIS-TESTNET.md](OSMOSIS-TESTNET.md)) and needs no change to
Aether's chain code. The `dex/` desk is the reference model for the
tools; this is the real liquidity.

**Status:** live since 2026-10-17 as **pool 1370** (see below). The swap
contract `osmo14qlp…nv5hn` (code 13376) swaps AETH sent from Aether and
returns the OSMO: the first round trip took about 22 s (see "Swap
contract"). The quote tool is next.

## Pool 1370

Created by Gitty on sync3, 2026-10-17. Every step worked first time;
balancer pools were open, so the concentrated-liquidity fallback wasn't
needed.

| | |
|---|---|
| Pool | `1370`, balancer, weights 1:1, swap fee 0.3%, exit fee 0 |
| Pool address | `osmo14fltplmxyrlsj20d34kxfc55ungs0smtyw3u7d7z9w3mlevkhz2qday49j` |
| Reserves at creation | 100 AETH (`ibc/8277E155…3BE1`) : 40 OSMO, so 1 AETH = 0.4 OSMO |
| Shares | 1e20 `gamm/pool/1370`, all held by the pool key |
| Pool key | `osmo1g3a5hcpa46lkdtwpag9g5hrn7fqpn99q7dmngl`, keyring test in `/root/.osmosisd-pool` on sync3; mnemonic only in `/root/.osmosisd-pool-mnemonic.txt` (mode 600) there |
| OSMO in | 50 OSMO from the relayer, tx `5B424340…3157D5` (Osmosis 76,504,555); the relayer kept 145.14 OSMO |
| AETH in | 100 AETH from faucet-v3 over `channel-3` (packet 4), Aether tx `DCD769AB…A639CC` at 325,643, received on Osmosis ~25 s later in `FC75459F…AE2AF3` (76,504,611); faucet-v3 went from 480.0 to 380.0 AETH |
| create-pool | `BEBF31BE…C32D860` (Osmosis 76,504,677) |
| Left on the pool key | 8.97 OSMO (50 − 40 − the 1 OSMO fee − gas) |

The probe's quote for 1 AETH in was 0.394472 OSMO. That fits Osmosis
taking its 0.1% taker fee from the input before the pool's 0.3%:
40 × 0.996003 / (100 + 0.996003) = 0.394476. So a swap costs about 0.4% in
fees, before price impact; a quote tool must use Osmosis's own estimate,
not the pool's swap fee alone. The probe's log is
`/root/osmosis-probe-pool-20261017.log` on sync3.

## The pair: AETH / OSMO

| | Denom on Osmosis |
|---|---|
| AETH | `ibc/8277E1557EB379889BA54DFD0F19EDCFF907E4B3414E6B99D098F241CAED3BE1` |
| OSMO | `uosmo` |

**Not USDC:**
- **Aether's testnet USDC** comes from Injective over `channel-2`. It isn't on Osmosis, and Injective's clients of Osmosis have expired.
- **Noble's testnet USDC** is going away with Noble's testnet.

OSMO is on every Osmosis testnet account and comes from Osmosis's faucet. An AETH/USDC pool can follow once a USDC reaches Osmosis that Aether also holds.

The price is a testnet price: whatever ratio the first deposit sets.

Every step that talks to Osmosis runs on **sync3**: since 2026-10-16
Osmosis's testnet endpoints refuse the seed, and sync3 is where
`cmd/outbound` runs. sync3 has `osmosisd` v31.0.3 at `/root/osmosisd`
(not on `PATH`), and reaches Osmosis at `https://rpc.testnet.osmosis.zone:443`.
The AETH send in step 3 is an Aether transaction, so it runs on the seed,
where `faucet-v3`'s key is.

**What the probe found (sync3, 2026-10-17):**
- **Osmosis:** `v31.0.0-rc1`.
- **Pool creation fee:** 1 OSMO (`1000000uosmo`). An outside survey (Grok,
  2026-10-16) had said 10.
- **Concentrated-liquidity pools:** anyone may create one.
- **CosmWasm:** upload and instantiate are open to everybody.
- **AETH on Osmosis:** none yet (supply 0 of the new denom).
- **The relayer** (`osmo1mlv24mz4ygnfnp4x4345kpjyx2mqu99x2ag3rm`) holds
  about 195 OSMO; keep at least 100 there for `cmd/outbound`'s gas.
- **ibc-hooks is on.** Gitty sent 1000uaeth from Aether over `channel-3`
  with a wasm memo to an address with no contract (Aether tx `95798716…EC0C`,
  height 325,271). Osmosis ran the memo, acknowledged with the error "no
  such contract", and Aether refunded the transfer within about 15 s. That
  is the behaviour step 5 relies on: a failed swap refunds the AETH.

## 1. Probe (read-only, on sync3)

It needs only `curl` and `jq`, so sync3 doesn't need the repo:

```bash
curl -fsSL https://raw.githubusercontent.com/whoyoujoshin/aether/main/scripts/osmosis-pool/probe.sh -o /root/osmosis-probe.sh
bash /root/osmosis-probe.sh 2>&1 | tee /root/osmosis-probe-$(date +%Y%m%d).log
```

**Send Claude the whole output.** It shows what decides the next steps:
- **The pool creation fee:** it may be more OSMO than we hold.
- **Who may upload contracts:** this decides the swap path in step 5.
- **AETH already on Osmosis.**
- **The relayer's OSMO:** `cmd/outbound` pays its gas from this, so keep at least 100 OSMO there.

## 2. A key for the pool

Keep the pool's funds apart from the relayer's gas money:

```bash
/root/osmosisd keys add aether-pool --keyring-backend test --home /root/.osmosisd-pool 2>&1 | tee /root/.osmosisd-pool-mnemonic.txt
chmod 600 /root/.osmosisd-pool-mnemonic.txt
/root/osmosisd keys show aether-pool -a --keyring-backend test --home /root/.osmosisd-pool
```

## 3. Fund it

**AETH, 100 AETH, on the seed** from the faucet's key, over the live
channel. Check `faucet-v3` first and keep most of it for the faucet:

```bash
aetherd q bank balances $(aetherd keys show faucet-v3 -a --keyring-backend test --home /root/.aether) --node tcp://127.0.0.1:26657
aetherd tx ibc-transfer transfer transfer channel-3 <osmo1… pool address> 100000000uaeth \
  --from faucet-v3 --keyring-backend test --home /root/.aether \
  --chain-id aether-testnet-1 --fees 0uaeth --gas auto -y
```

Helicase relays it onto Osmosis within a minute or two.

**OSMO, 50 OSMO, on sync3**, from the relayer, which keeps about 145 (or
from Osmosis's testnet faucet in a browser):

```bash
/root/osmosisd tx bank send relayer <osmo1… pool address> 50000000uosmo \
  --keyring-backend test --home /root/.osmosisd-relayer \
  --chain-id osmo-test-5 --node https://rpc.testnet.osmosis.zone:443 \
  --gas auto --gas-adjustment 1.4 --gas-prices 0.05uosmo -y
```

Then check both arrived:

```bash
/root/osmosisd q bank balances <osmo1… pool address> --node https://rpc.testnet.osmosis.zone:443
```

## 4. Create the pool

A balancer pool with equal weights and a 0.3% swap fee, the same curve and
fee as the `dex/` desk. The first deposit sets the price: 100 AETH against
40 OSMO makes 1 AETH = 0.4 OSMO, and leaves the pool key about 10 OSMO
for the 1 OSMO creation fee and gas. `osmosisd` takes the amounts in base
units:

```bash
cat > /root/aether-pool.json <<'JSON'
{
  "weights": "1ibc/8277E1557EB379889BA54DFD0F19EDCFF907E4B3414E6B99D098F241CAED3BE1,1uosmo",
  "initial-deposit": "100000000ibc/8277E1557EB379889BA54DFD0F19EDCFF907E4B3414E6B99D098F241CAED3BE1,40000000uosmo",
  "swap-fee": "0.003",
  "exit-fee": "0.000",
  "future-governor": ""
}
JSON
/root/osmosisd tx gamm create-pool --pool-file /root/aether-pool.json \
  --from aether-pool --keyring-backend test --home /root/.osmosisd-pool \
  --chain-id osmo-test-5 --node https://rpc.testnet.osmosis.zone:443 \
  --gas auto --gas-adjustment 1.4 --gas-prices 0.05uosmo -y
```

Then find the pool ID and check it quotes:

```bash
/root/osmosisd q tx <txhash> --node https://rpc.testnet.osmosis.zone:443 -o json \
  | jq -r '.events[] | select(.type=="pool_created") | .attributes[] | select(.key=="pool_id") | .value'
PATH=/root:$PATH POOL_ID=<n> bash /root/osmosis-probe.sh
```

**Send Claude the pool ID and the probe's last two sections.** If
`create-pool` is refused because new balancer pools are closed, stop
there. The fallback is a concentrated-liquidity pool with one
full-range position, and Claude will write those commands.

## Swap contract

`contracts/aether-swap`, deployed 2026-10-17 by Gitty from main `a87337c`
(built on Gitty's own machine with Rust 1.81: 341,267 bytes, sha256
`e18f729e…b303`). Store `E1E44DCA…2F388E`, **code 13375**; instantiate
`64EB706E…C6ACA0`; contract
`osmo14qlp2rly8gy322slcs0tvuus5e5rc4390llet43mw23reg0vdnfs0nv5hn`, with
the pool key as both config admin and wasm admin, on pool 1370 and
`channel-11852`, timeout 600 s.

Two 1 AETH test swaps from faucet-v3, both refunded in full:

- **min_output 0.5 OSMO** (must fail): Aether tx `5EC27F51…4CCB1E` at
  326,004; error ack "calculated amount is lesser than min amount", AETH
  back in ~16 s.
- **min_output 0.38 OSMO** (should pass): Aether tx `F8CD253E…F96376A` at
  326,017. The swap ran (999,000 in after the 0.1% taker fee, 394,472 uosmo
  out) and the contract sent the return transfer, then its reply failed:
  "return transfer reply did not include a packet sequence". The execute
  rolled back and Aether refunded the AETH ~22 s after sending. Cause:
  the contract read the sequence from the `send_packet` event, and wasmd
  0.53 gives a non-wasm submessage's reply no events. The fix reads
  `MsgTransferResponse` from `msg_responses` and adds `migrate`.

**Migrated to code 13376** the same day (15:35–15:37 UTC), built by Gitty
off the validators from `9a6f198` with Rust 1.81 (347,769 bytes, sha256
`3c7e0812…bb76d7`, matching the on-chain checksum). Store `A4AA47F8…09B663`,
migrate `47FE67D7…5ACABD`; same address, config unchanged.

**First round trip**, the same 1 AETH from faucet-v3 at min_output 0.38 OSMO:

| Step | Tx | |
|---|---|---|
| Out, Aether | `5A898E4E…539ACC` at 327,019 (packet 7) | |
| Swap on Osmosis | `616A47A5…56C4C8` (76,519,178) | ~13 s later; 999,000 in, 394,472 uosmo out, success ack |
| Return in, Aether | `4992773D…EB7F` at 327,023 (Osmosis `channel-11852` packet 3) | ack `{"result":"AQ=="}`; packet 7's ack in the same block, `4D012032…955E6E` |
| Return's ack, Osmosis | `EF64DB26…94CE88` | |

About 22 s from sending to the OSMO arriving. faucet-v3 went from 380.0 AETH
and no OSMO to 379.0 AETH and 0.394472 OSMO (`ibc/47BD2091…9E23`). Owed to
faucet-v3 stayed 0, the contract holds nothing, no commitments are pending
on either channel, and the pool now holds about 101 AETH : 39.61 OSMO.

**Never build on a validator.** The first attempt compiled on sync3:
rustc took ~3 GB of its 3.9 GB (no swap), sync3 stopped signing, and with
peer-1 already out the chain halted at 325,902 from 13:23 to ~13:50 UTC.
Killing rustc ended it; nothing was restarted or lost.

## 5. Agent access

Two parts, in this order:

1. **Quote (read-only): `quote_swap`.** On the public `/mcp`, the test
   wallet and `agentmcp`. Given an AETH amount (and optionally
   `slippagePercent`, default 1), it returns:
   - the OSMO the swap would return, from Osmosis's own estimate, so its
     0.1% taker fee is counted;
   - the price before the swap and the price it gets;
   - `costPercent`, fees and price impact together;
   - a `minOutput` for that slippage;
   - the denom the OSMO arrives as on Aether (`ibc/47BD…9E23`).

   It reads `/osmosis/poolmanager/v1beta1/pools/1370` and
   `…/1370/estimate/single_pool_swap_exact_amount_in` from the
   `--osmosis-rest` endpoints, tried in order. On aether-testnet-1 the
   default is `lcd.osmotest5.osmosis.zone`, then `lcd.testnet.osmosis.zone`;
   `off` turns the tool off. `--osmosis-pool` sets the pool, default 1370.

   Each answer is kept for 10 s, and a server asks Osmosis at most 30
   times a minute, whoever is calling, so a busy public `/mcp` can't get
   itself banned the way the seed's relayer once was. Over that, it
   answers `QUOTE_UNAVAILABLE` with `retryAfterSeconds`. The tests use
   the pool and estimate responses recorded at creation (1 AETH:
   394,472 uosmo, cost 1.38%).

   Live on the seed's public `/mcp` and test wallet since 2026-10-18
   00:06 UTC (agentmcp `6093c26`, built off the validators). Both
   quoted 1 AETH at 386,750 uosmo, `minOutput` 382,882 at 1%, matching
   the pool after the test swap (about 101 AETH : 39.61 OSMO).
2. **Swap from Aether.** The agent sends AETH over `channel-3` with a memo.
   On Osmosis, a contract swaps it in the pool and sends the OSMO back to
   the agent's Aether address. If the swap fails, the transfer fails and
   the AETH is refunded on Aether. Osmosis runs such memos through its
   IBC hooks. The contract has to be one we deploy:
   - **Osmosis's own crosschain-swaps contract won't work for us.** It
     looks up channels and address prefixes in a registry that Osmosis
     maintains, and Aether isn't in it.
   - **We can deploy our own:** the probe found upload and instantiate
     open to everybody, and the ibc-hooks test above showed Osmosis runs
     the memo and Aether refunds a failed one.

   Agents spend AETH through this path, so it gets the same caps as every
   other spend (owner-set, per payment and per day). It also gets a
   minimum-to-receive in the memo, so a moved price fails the swap instead
   of filling it badly.

   **`swap_aeth`** (agentmcp, the local wallet) does this. Given an AETH
   `amount`, a `minOutput` and an `idempotencyKey`, it:
   - **takes the minimum from its caller**: `minOutput`, in uosmo, as
     `quote_swap` showed it (`minOutput.uosmo`). A swap without one is
     refused (`MIN_OUTPUT_REQUIRED`) with nothing signed; `slippagePercent`
     alone no longer makes one. The memo carries exactly that number, the
     owner's approval request names it, and the same `idempotencyKey`
     can't be used again with another;
   - **quotes first**, as `quote_swap` does, only to refuse: with
     `SWAP_COST_TOO_HIGH` if fees and price impact exceed `maxCostPercent`
     (default 3), and with `SLIPPAGE_EXCEEDED` if the estimate is already
     under `minOutput`. It never lowers the minimum to fit the new quote.
     If the quote source can't be reached the swap still goes: the
     contract holds it to `minOutput`;
   - **checks the limits and the owner's approval**, the same as
     `send_aeth`. It isn't available in grant mode: a bank-send grant
     doesn't cap an IBC transfer;
   - **signs and sends** a `MsgTransfer` of the AETH over `channel-3` to
     the contract, with the memo
     `{"wasm":{"contract":…,"msg":{"swap_and_return":{"min_output":…,"recipient":<this agent>}}}}`
     and a 10-minute timeout;
   - **follows the packet** until `waitSeconds` (default 90): its sequence
     from `send_packet`, then its commitment, then the acknowledgement or
     timeout on Aether, read from that relay transaction's events by
     `msg_index`. A success acknowledgement means Osmosis swapped it and
     sent the OSMO back. The tool then waits for this agent's OSMO
     (`ibc/47BD…9E23`) to rise.

   It ends in one of these states:
   - **`swapped`**, with `received`, the OSMO that arrived;
   - **`refunded`**, with Osmosis's error (an error acknowledgement or a
     timeout). The AETH came back, so it is taken off the daily budget;
   - **`in_flight`** or **`pending`**. Calling again with the same key
     keeps following the same swap and never sends a second one.

   **`swap_from_test_wallet`** does the same from a hosted test wallet.
   It needs the same `minOutput` and checks the same quote and `maxCostPercent`, but has no
   owner limits: the wallet's balance is its only limit. Test wallets
   have no idempotency keys, so a swap still in flight is followed up by
   passing its `txHash`, which must be one that wallet sent.

## Risks

- **Testnet resets:** if Osmosis testnet is wiped, the pool goes with it, and the channel is rebuilt first ([OSMOSIS-TESTNET.md](OSMOSIS-TESTNET.md)).
- **Liquidity is ours alone:** the price moves with every trade, so a large swap gets a poor fill. That's the reason for the minimum-to-receive.
- **The path depends on the relayers:** both directions depend on Helicase and `cmd/outbound`. A stalled relay delays a swap's return; it doesn't lose it, because the transfer times out and refunds.
