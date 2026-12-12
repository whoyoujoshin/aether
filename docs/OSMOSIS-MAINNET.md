# aether-1 ↔ Osmosis, and the AETH/USDC pool (plan)

> **Status: plan, 2026-12-06. Nothing here has run.** Joshua's decisions
> (2026-12-06): a 50/50 AETH/USDC pool on Osmosis, 1,000 AETH beside
> 500 USDC (opening at 0.50 USDC per AETH), paired with
> **Injective-issued USDC**, not Noble's: Circle pauses USDC on Noble
> for good on 2027-01-12. Also decided: Joshua funds Tokyo's Osmosis
> relayer key with ~5 OSMO; one London restart for Helicase is approved;
> the pool is created with `osmosisd` (step 9), not the Osmosis website,
> which may not offer an unlisted AETH and would keep the pool key in a
> browser. The testnet's path to Osmosis, which this follows, is in
> [OSMOSIS-TESTNET.md](OSMOSIS-TESTNET.md) (history).

## Before anything opens

1. **The ICA host is off** ([UPGRADE-ICA-HOST.md](UPGRADE-ICA-HOST.md)):
   every node on `v1.0.4`, block 43,200 passed, and every node agreed on
   43,190–43,210. No connection opens before that. **Done 2026-12-07**
   (Gitty: all four on `v1.0.5`, matching app hashes 43,190–43,210).
2. **Nothing is needed from governance.** Aether's transfer module is on
   both ways, and native AETH leaving Aether isn't capped. AETH coming
   home always passes the inflow cap (`ReceiverChainIsSource`). The cap
   lists nothing, so USDC or OSMO sent *to* Aether is refused and
   refunded on the sending chain. The pool doesn't need either one on
   Aether. Listing USDC onto Aether waits for the spread lock, as before.

## What it costs and what it risks

- **Aether's validators guard the pool.** Osmosis's light client of
  Aether trusts Aether's validator set. Whoever controls more than 2/3 of
  its power could prove made-up transfers to Osmosis, mint AETH there
  that doesn't exist on Aether, and sell it into the pool for its USDC.
  At launch that was London alone. Since 2026-12-07 an outside miner
  (`aether12kucq8…dsvsrn`) holds a seat, and under the seat rule its
  power rises 10 points a boundary (about 2 h) while it out-mines the
  founder and signs at least 90% of blocks: past 2/3 seven boundaries
  after entry. **Decided 2026-12-08 (Joshua): open the pool anyway**,
  sized for the risk (500 USDC).
- **Withdraw trigger (decided 2026-12-08, Joshua):** if any one party other than the
  founder reaches **50%** of Aether's power, the pool key exits the pool
  (`osmosisd tx gamm exit-pool`) before that party can reach 2/3: two
  more boundaries, about 4 hours. minerwatch's `power_concentrated`
  alert and the explorer's validator page show it; Gitty's 30-minute
  watch passes it on.
- **Issuance against the pool.** Miners earn about 6,000 AETH a day.
  With 1,000 AETH in a constant-product pool, one day's issuance sold
  into it would take about 86% of the USDC. The price is public from the
  first block, and the USDC goes to whoever sells AETH.
- **Wallets.** Keplr and Leap can't sign for Aether (ML-DSA-44 account
  keys), so buyers can hold AETH on Osmosis, but moving it home needs
  our `wallet` CLI, `aetherd` or Aether Pay. Sending *to* an `aether1…`
  address from Osmosis is an ordinary Osmosis transaction, and Keplr
  can sign it.
- **Fees on Osmosis.** The relayer onto Osmosis pays OSMO for every
  packet, acknowledgement and client update. A few OSMO lasts a long
  time at this volume.

## Who does what

| | Where | Key |
|---|---|---|
| Open the path (`cmd/relayer`, once) | Tokyo | Aether: a new `relayer` key with ~1 AETH, from the founder. Osmosis: a new relayer key with a few OSMO |
| Relay onto Osmosis (`cmd/outbound`) | Tokyo, as a service | the same Osmosis relayer key |
| Relay onto Aether (Helicase) | London's `aetherd` (only a block's proposer relays, so packets onto Aether wait for London's turns; while London holds nearly all the power that's every block) | none |
| Watch both clients (`cmd/ibcwatch`) | Tokyo | none |
| Send 1,000 AETH to Osmosis | London (the founder's key lives there) | founder |
| Bring 500 USDC to Osmosis, create the pool | Joshua | the pool key (below) |

**The pool key** owns the LP shares, so it's Joshua's, kept like the
mainnet payee: a new Osmosis key made on his PC and kept only there
(not Tokyo, which holds only the relayer's few OSMO). It receives the
1,000 AETH and the 500 USDC, then creates the pool. Decided 2026-12-06:
`osmosisd` in WSL on Joshua's PC, in an encrypted `file` keyring (no
Ledger; a browser wallet would hold the same value behind an
extension). It signs only twice in normal life: creating the pool and,
some day, withdrawing from it. Everything sent *to* it (the USDC, the
AETH) needs no signature from it.

## Step by step

### 0. Endpoints (Gitty, from Tokyo)

Osmosis mainnet: chain ID `osmosis-1`, bech32 `osmo`. The candidates are
`https://rpc.osmosis.zone`, `grpc.osmosis.zone:443`, `https://lcd.osmosis.zone`.
Check them from Tokyo as on the testnet, and choose another chain-registry
endpoint if one fails:

```bash
curl -s https://rpc.osmosis.zone/status | jq -r .result.node_info.network   # osmosis-1
H=$(( $(curl -s https://rpc.osmosis.zone/status | jq -r .result.sync_info.latest_block_height) - 20 ))
curl -s "https://rpc.osmosis.zone/tx_search?query=\"tx.height=$H\"&per_page=1" | jq -r .result.total_count
```

The second must print a number: Helicase and `cmd/outbound` find packets
with `tx_search`, always by exact event values (one channel, one
sequence), which the index answers quickly. A range such as
`tx.height>1` times out on every public Osmosis endpoint (Gitty,
2026-12-08), so don't use one as the check. Helicase reads Osmosis from
London too, so check the same from London.

Then read what to pay, since Osmosis charges a base fee that moves:

```bash
curl -s https://lcd.osmosis.zone/osmosis/txfees/v1beta1/cur_eip_base_fee | jq
```

Use comfortably more than it for `-cparty-gas-prices` (the testnet took
`0.05uosmo` after refusing `0.025`). On 2026-12-08 it was 0.03 uosmo per
gas (Gitty), so `0.05uosmo`.

**Done 2026-12-08 (Gitty):** the endpoints answer from Tokyo; both
relayer keys are made on Tokyo in `file` keyrings, passphrases and
recovery words in private files there, nothing printed:

- Aether relayer: `aether1pq8cf9je3fzwj6u0kc8ews2zt2j8gmktdz79h2quw642qvwwlvusmlusxp`
  (1 AETH from the founder, sent 12-08 evening from Joshua's Aether Pay);
- Osmosis relayer: `osmo1anmvzy82tmdwda5m39dpajrcf3nl5hxd5uw0lh`
  (10 OSMO from Joshua, 12-08 evening). Gitty confirmed both balances
  before the handshake: every step pays a fee, and a run that runs dry
  partway leaves stray clients behind.

`relayer`, `outbound` and `ibcwatch` are built on Gitty's workstation
from `48cc62e` and staged on Tokyo, not yet installed.

### 1. Keys (Gitty and Joshua)

- **Aether relayer key** (Tokyo): `aetherd keys add aether-relayer
  --keyring-backend file --keyring-dir /var/lib/aether/relayer-keys`
  (an ML-DSA key, as in [SELL.md](SELL.md)); the founder sends it 1 AETH
  from London.
- **Osmosis relayer key** (Tokyo): `osmosisd keys add relayer
  --keyring-backend file --home /var/lib/aether/.osmosisd-relayer`;
  Joshua funds it with ~5 OSMO (agreed 2026-12-06).
- **Pool key** (Joshua's PC, in WSL):
  1. Install WSL with Ubuntu (`wsl --install -d Ubuntu` in an
     administrator PowerShell, then restart), and open Ubuntu.
  2. Download the current `osmosisd` for linux/amd64 from Osmosis's
     GitHub releases (`osmosis-labs/osmosis`) and check its sha256
     against the release's checksums before running it:
     ```bash
     sha256sum osmosisd-*-linux-amd64   # must match the release's checksums file
     chmod +x osmosisd-*-linux-amd64 && sudo mv osmosisd-*-linux-amd64 /usr/local/bin/osmosisd
     osmosisd version
     ```
  3. Make the key in an encrypted keyring, inside WSL's own disk (not
     under `/mnt/c`, so Windows tools and sync don't see it):
     ```bash
     osmosisd keys add aeth-pool --keyring-backend file --home ~/.osmosisd-pool
     ```
     It asks for a keyring password (keep it in your password manager)
     and prints the recovery words once: write them down offline, as
     for the mainnet payee. Note the `osmo1…` address.
     **Done 2026-12-07:** Joshua made `aeth-pool` with `osmosisd`
     32.0.1 (linux-amd64, sha256 `31e32c18…ee33a95` in the release's
     `sha256sum.txt`): `osmo19kkjgt…4j538f`.

Both stay in `file` keyrings. The Aether key is used only by the
handshake in step 2, which asks for its passphrase (or reads it from
`-aether-keyring-passphrase-file`, and the Osmosis one from
`-cparty-keyring-passphrase-file`: the two keyrings have different
passphrases, so `AETHER_KEYRING_PASSPHRASE_FILE`, one file, can't serve
both; builds before these flags ignored the variable entirely). The Osmosis key is
also used by `cmd/outbound`, which runs unattended and opens it from a
passphrase file (`-keyring-passphrase-file`, as on DardenPC) or a
systemd credential ([SERVICE-KEYS.md](SERVICE-KEYS.md)).

### 2. Open the path (Gitty, Tokyo, after 43,200)

From `cmd/relayer` built at `v1.0.6` (`49590ae`) or later on a
workstation (never on Tokyo): earlier builds read the keyrings'
passphrases only from a prompt. Each keyring's passphrase goes in its own
0600 file, outside the keyring folders, shredded after the run. Against
Tokyo's main node:

```bash
aether-relayer \
  -aether-rpc http://127.0.0.1:26657 -aether-grpc 127.0.0.1:9090 \
  -aether-chain-id aether-1 \
  -aether-key aether-relayer -aether-home /var/lib/aether/relayer-keys \
  -aether-gas-prices 0.0001uaeth \
  -cparty-rpc https://rpc.osmosis.zone -cparty-grpc grpc.osmosis.zone:443 \
  -cparty-chain-id osmosis-1 -cparty-bech32-prefix osmo \
  -cparty-key relayer -cparty-home /var/lib/aether/.osmosisd-relayer \
  -cparty-gas-prices 0.05uosmo \
  -aether-keyring-passphrase-file <aether passphrase file> \
  -cparty-keyring-passphrase-file <osmosis passphrase file> \
  -keyring-backend file 2>&1 | tee ~/osmosis-mainnet-handshake.log
```

It creates a client on each chain, the connection and an `ics20-1`
channel, then sends a small transfer out and back, and ends with `round
trip complete`. Record from the log:

- **Osmosis's client of Aether** (`created client 07-tendermint-<n> on
  counterparty`): `cmd/outbound` keeps it fresh.
- **Aether's client of Osmosis** (`created client 07-tendermint-<n> on
  aether`): Helicase updates it.
- **The channel on each side**: `transfer/channel-<a>` on Aether,
  `transfer/channel-<o>` on Osmosis.

Osmosis's client of Aether gets a trusting period of two thirds of
`bond_cooldown` (43,200) times the measured block time: about 40 hours
at 5 s blocks. If the run fails partway, send Claude the log before
running it again: a second run opens a second set of clients.

**Done 2026-12-08 (Gitty, Tokyo; relayer built from `v1.0.6`):** one
run, `round trip complete`, at Aether tip 67,092 (Osmosis 77,411,979).
A first detached start at 9:16 PM CST died at load (`$HOME is not
defined`: the launcher set no `HOME`) before opening a keyring or
connecting, so it made nothing; the rerun with `HOME` set is the only
run that did.

| | Aether (`aether-1`) | Osmosis (`osmosis-1`) |
|---|---|---|
| Client of the other chain | `07-tendermint-0` (Helicase keeps it fresh) | `07-tendermint-3780` (`outbound` keeps it fresh) |
| Connection | `connection-0` | `connection-11111` |
| Transfer channel | `transfer/channel-0` | `transfer/channel-111112` |

AETH on Osmosis is
`ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87`
(the sha256 of `transfer/channel-111112/uaeth`; checked). Aether's
unbonding period came out at 64 h 27 min (bond cooldown × measured block
time), so Osmosis's client of Aether trusts for about 43 h: it would have
expired 2026-12-10 4:16 PM CST had `outbound` not refreshed it. The
relayer keys held 0.9984 AETH and 9.2 OSMO after the run.

### 3. Relay onto Osmosis (Gitty, Tokyo)

`cmd/outbound` as a service, as on the testnet
([OSMOSIS-TESTNET.md](OSMOSIS-TESTNET.md) step 5), with the mainnet
endpoints, `--client-id <Osmosis's client of Aether>`, `--refresh-after
1h` and its own user. Check `curl -s 127.0.0.1:8095/healthz`.

### 4. Relay onto Aether (Gitty, London: one restart, approved by Joshua 2026-12-06)

Helicase relays only in blocks London proposes, so while the founder's
validator is out of the set nothing reaches Aether and `07-tendermint-0`
ages towards expiry. `cmd/inbound` on Tokyo relays onto Aether whoever
proposes: [INBOUND.md](INBOUND.md).

If this comes before the recipient guard's height (63,360), the same
restart also swaps London to `v1.0.5`
([UPGRADE-RECIPIENT-GUARD.md](UPGRADE-RECIPIENT-GUARD.md), step 4), so
blocks pause once.

London's `config/app.toml` has no `[helicase]` section yet; append:

```toml
[helicase]
counterparty-rpc = "https://rpc.osmosis.zone:443"
client-id = "07-tendermint-0"
interval = "10s"
```

`interval` is how often it asks Osmosis for packets. The default, 2 s,
got the testnet seed refused by Osmosis's public RPCs in October; 10 s
relays onto Aether within about 10 s and polls a fifth as often. Until
Helicase runs nothing updates `07-tendermint-0` (it expires about 9 days
after the handshake), and acknowledgements of transfers sent from Aether
aren't relayed back, so Aether Pay's Send → Osmosis waits on them.

It takes effect at the next restart. While London holds over a third of
the power (all of it, at the time of writing), blocks pause while it
restarts (seconds). Stop it fully before starting
it again, and check it's running (`systemctl is-active`); the founder's
miner keeps running. While London holds over a third its `double_sign_check_height`
stays 0 ([SOLO-LAUNCH.md](SOLO-LAUNCH.md), "London's restarts and the
double-sign check"), or it won't start: check `config.toml` says 0
before stopping it. Afterwards the log shows
`helicase started`, with no repeated `helicase cycle failed`.

**Running 2026-12-08 (Gitty):** `outbound` on Tokyo as a service,
healthy, refreshing `07-tendermint-3780` hourly.

**Done 2026-12-08 (Gitty):** London stopped and started at 9:31:57 PM
CST with the `[helicase]` block above (backup `app.toml.pre-helicase`;
`double_sign_check_height` still 0; the founder's miner untouched). The
gap between 67,271 and 67,272 was 9.68 s, about 4.6 s longer than usual.
The log shows `helicase started`, and `helicase cycle failed` once, while
the node's RPC was still coming up. Helicase updates `07-tendermint-0`.

**Moved to publicnode (2026-12-11, Gitty, approved by Joshua; issue
#300):** from 12-10 `rpc.osmosis.zone` answered Tokyo's outbound with
403 and London's Helicase with 429, so nothing relayed either way.
Osmosis's client of Aether went unrefreshed from 7:20 PM CST 12-10 and
would have expired 2:17 PM CST 12-12; eight `channel-0` packets were
stuck (acks for 4, 5, 7, 8, 9, 10; timeouts for 6 and 11).

- `aether-outbound-osmosis` (Tokyo): `--cparty-rpc
  https://osmosis-rpc.publicnode.com:443 --cparty-grpc
  osmosis-grpc.publicnode.com:443` (unit backup `.bak-20261211`),
  restarted 7:16:39 AM CST (13:16:39 UTC). `/healthz` `ok: true`, 245
  cycles and none failed by 7:43:26 AM CST; `07-tendermint-3780` updated
  to 1-125,256, expiring 2:14:39 AM CST 12-13 (2026-12-13T08:14:39Z).
- London's `[helicase]`: `counterparty-rpc =
  "https://osmosis-rpc.publicnode.com:443"`, `interval = "30s"`, and in
  the same restart `double_sign_check_height = 10` (London held 1.34% of
  the power, so blocks continued). Stopped 7:17:40 AM CST; the check
  refused start until its own last signatures were more than 10 blocks
  back, and it started cleanly at 7:18:49 AM CST; first signature after
  it at 125,279 (7:18:50, a nil precommit, `block_id_flag` 3, which
  counts as signed since 66,240). No 429s since. Backups `.bak-20261211`;
  the founder's miner untouched.
- The stuck packets: `relayer -relay-onto-aether 07-tendermint-0`
  (below) from Tokyo with the Aether relayer key; one transaction,
  `EB6836E1…7FEC` at 125,309, delivered the six acks and two timeouts.
  `channel-0` has no commitments left (`commitments: []` at 125,562),
  the #300 sender went from 2,084.428420 to 3,084.428420 AETH, and the
  `channel-0` escrow (`aether1a53udazy8ayufvy0s434pfwjcedzqv34jm3gwx`)
  holds 1,806.2 AETH, 1,001 less than before (both timeouts refunded).

**If relaying onto Aether stops** (Helicase down, or the nodes that run
it not proposing: Helicase's transactions go only into blocks its own
node proposes), anyone with a funded Aether key can do Helicase's job by
hand, built from `69fd2d7` or later on a workstation:

```bash
relayer \
  -aether-rpc http://127.0.0.1:26657 -aether-grpc 127.0.0.1:9090 \
  -aether-chain-id aether-1 \
  -aether-key aether-relayer -aether-home /var/lib/aether/relayer-keys \
  -aether-gas-prices 0.0001uaeth \
  -aether-keyring-passphrase-file <aether passphrase file> \
  -keyring-backend file \
  -cparty-rpc https://osmosis-rpc.publicnode.com:443 \
  -cparty-chain-id osmosis-1 -cparty-bech32-prefix osmo \
  -relay-onto-aether 07-tendermint-0 -relay-dry-run
```

The dry run prints what is pending (packets, acknowledgements,
timeouts) and sends nothing; drop `-relay-dry-run` to send it. It needs
no Osmosis key and reads Osmosis over RPC only.

### 5. Watch both clients (Gitty, Tokyo)

An `ibcwatch` for both clients, posting to the existing alert channel:
Aether's client of Osmosis (read from Tokyo's node) and Osmosis's client
of Aether (read from Osmosis). It warns under 24 h left. With a 40-hour
trusting period, `cmd/outbound` stopping for a day and a half would
expire Osmosis's client of Aether. Reviving it would take Osmosis
governance, as on the testnet in October.

**Running 2026-12-08 (Gitty):** ibcwatch on Tokyo watching both clients
and posting to a new Discord webhook from Joshua (the old channel's lived
on the retired seed and sync3); the URL is in a root-only env file, never
in a unit file or a chat.

### 6. Check end to end (Gitty)

1 AETH from the Aether relayer key to an Osmosis address over the new
channel and back, relayed by the services (not `cmd/relayer`). Both legs
should land within a minute or two. The AETH denom on Osmosis is
`ibc/<hash>`, the hash of `transfer/channel-<o>/uaeth`; write it down.

**Done 2026-12-08 (Gitty), relayed only by `outbound` and Helicase:**
0.1 AETH out from the Aether relayer key in `85E88F9D…A7043E` (block
67,298, 9:34 PM CST; into channel-0's escrow `aether1a53udazy…jm3gwx`),
the voucher on Osmosis about 20 s later; back from Osmosis in
`0D55A252…858ACB31`, landing on Aether about 7 s later in Helicase's
`8CD85D2D…B680C99B` (block 67,316). Both Aether transactions code 0
(Claude re-checked them through the hosted MCP).

### 7. The USDC (Joshua)

1. **Find the Injective-issued USDC on Osmosis.** It's an `ibc/…` denom
   over Osmosis's channel to Injective. Take it from Osmosis's asset
   list (`osmosis-labs/assetlists`, entry for USDC from Injective), and
   check the trace (Gitty, 2026-12-08: `USDC.inj` is `ibc/794C7D7F…6138`;
   check the full hash): `curl -s https://lcd.osmosis.zone/ibc/apps/transfer/v1/denom_traces/<hash>`
   must name Injective's channel and Circle's USDC base denom
   (`erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a`). Not Noble's.
2. **Check it trades on Osmosis** (the app's asset page, or a quote into
   OSMO), so buyers have a way out of the USDC.
3. **Move 500 of it to the pool key's address.** Skip:Go routes it from
   wherever it is now.

### 8. The AETH (London, founder)

Pause the founder's miner (it signs from the same account), then:

```bash
aetherd tx ibc-transfer transfer transfer channel-<a> <pool key osmo1…> 1000000000uaeth \
  --from <founder key> --chain-id aether-1 --gas auto --gas-prices 0.0001uaeth \
  --packet-timeout-timestamp 3600000000000 -y
```

Restart the miner. Check the pool key received 1,000 of the AETH
`ibc/…` denom on Osmosis. If the packet times out, Helicase relays the
timeout and the AETH returns to the founder.

### 9. Create the pool (Joshua, pool key)

First read the pool-creation fee and pay it from the pool key on top of
the deposit:

```bash
curl -s https://lcd.osmosis.zone/osmosis/poolmanager/v1beta1/Params | jq .params.pool_creation_fee
```

Then a balancer pool, weights 1:1, 0.3% swap fee as on the testnet,
from a pool file:

```json
{
  "weights": "1ibc/<AETH hash>,1ibc/<USDC hash>",
  "initial-deposit": "1000000000ibc/<AETH hash>,500000000ibc/<USDC hash>",
  "swap-fee": "0.003",
  "exit-fee": "0.000"
}
```

```bash
osmosisd tx gamm create-pool --pool-file pool.json --from aeth-pool \
  --keyring-backend file --home ~/.osmosisd-pool \
  --chain-id osmosis-1 --node https://rpc.osmosis.zone:443 \
  --gas auto --gas-adjustment 1.4 --gas-prices <from step 0>
```

Leave off `-y` so it shows the transaction before asking to sign; check
the two denoms and amounts, then confirm. The pool key needs, besides
the two deposits: a little OSMO for gas, and the **pool-creation fee: 20
USDC, charged in Osmosis's alloyed USDC** (`factory/…/alloyed/allUSDC`;
Gitty read it from `poolmanager` Params on 2026-12-08). That is a
different token from the `USDC.inj` that goes into the pool
(`ibc/794C7D7F…6138`), so the pool key holds both: 20 alloyed USDC for
the fee and the pool's amount in `USDC.inj`. Read the fee again just
before creating the pool. Record the pool ID (`osmosisd q tx <hash>` shows it in the
`pool_created` event).

Osmosis also takes its taker fee on each swap, on top of the 0.3%.

**Pulling the liquidity (the 50% trigger).** When Gitty's watch reports
a party other than the founder at 50% of Aether's power, exit at once,
whole: read the pool key's shares, then exit with them all. No minimum
out is needed for a full exit by the only provider.

```bash
osmosisd q bank balances <pool key address> --node https://rpc.osmosis.zone:443 \
  | grep -A1 gamm/pool/<id>          # the share amount
osmosisd tx gamm exit-pool --pool-id <id> --share-amount-in <shares> \
  --min-amounts-out 1ibc/<AETH hash>,1ibc/<USDC hash> \
  --from aeth-pool --keyring-backend file --home ~/.osmosisd-pool \
  --chain-id osmosis-1 --node https://rpc.osmosis.zone:443 \
  --gas auto --gas-adjustment 1.4 --gas-prices <from step 0>
```

The USDC and the AETH vouchers land on the pool key. Send the AETH home
too (Aether Pay or `wallet`): a party that could forge transfers could
also mint vouchers indistinguishable from it on Osmosis, so AETH held
there is only worth what Aether's validators make it.

**Done (2026-12-10): pool 3737** (`https://app.osmosis.zone/pool/3737`),
created by Joshua from the pool key in tx
`7E2015ECCF1FEE8818CA98BE60ACB5417A531FFADCA20A55E0B04A37CE559437`,
confirmed at Osmosis height 77,518,921: a balancer pool, 1:1 weights,
0.3% swap fee, with 200 AETH (`ibc/62C9E4AC…8E87`) and 100 USDC.inj
(`ibc/794C7D7F3B857713878A3A1927251FA6AC1EEE520424C1F6FAFE9BA26D476138`),
so AETH opened at 0.50 USDC. That is smaller than the planned 1,000 AETH and
500 USDC on purpose: vencibo held 100% of Aether's power, past the 50%
trigger, so Joshua opened it as a capped bet (at most the pool's 100 USDC and
200 AETH, plus the 20 allUSDC fee). The pool key holds all the pool's
shares and, outside the pool, 600 AETH, 300 USDC.inj, 1 allUSDC and about
49.96 OSMO. The explorer on Tokyo shows it (`--osmosis-pool 3737`, the
explorer alone restarted; `/api/price` reads 0.50). The trigger stays in
force: exit with the command above when Joshua says.

**Trigger reached, pool kept (2026-12-12, Joshua).** During the halt at
134,248 (from 8:29 PM CST 12-11, vencibo's validator offline with 40.8%),
a new validator, `5EE0AB22` (miner `aether1r3ss0jxvu…jyav9q`, key
registered at 119,674), held 55.58% of the power with a 76.2% work
share: at that share it passes two-thirds at the second boundary after
blocks resume (about 3.7 hours). Joshua's call: leave the pool, since the
USDC at risk is small (the pool's 100 USDC.inj). The exit command above
stays ready.

### 10. Make it findable (Claude drafts, Joshua submits)

- The registry listings, drafted in [registry/](../registry/README.md)
  (2026-12-07): the SLIP-0173 prefix, `mldsa44` in the chain registry's
  `key_algos` (first, so no wallet makes secp256k1 keys for Aether),
  `aether/` with the chain and AETH, `_IBC/aether-osmosis.json` with
  this path's IDs, then the `osmosis-labs/assetlists` entry. The Osmosis
  app shows an unlisted token only by its `ibc/…` denom. No other asset
  on Osmosis's list is called AETH (checked 2026-12-07).
- Aether Pay's `mainnetOsmosisChannel` (`cmd/walletapi/ibc.go`) set to
  this path's channel, so Send → Osmosis appears; a release follows.
- `wallet.MainnetNetwork`: the Osmosis channel, so `quote_swap` and the
  explorer's IBC page know the path; a client release follows.
- The explorer's `--ibc-rpc` gains Osmosis's RPC (the helix's second
  strand).
- [BRING-AETH-HOME.md](BRING-AETH-HOME.md) (drafted 2026-12-07): fill in
  the channel IDs and the AETH denom on Osmosis, and drop its "not open
  yet" banner.

## After it's open

- `cmd/outbound`'s `/healthz`, `ibcwatch` and Helicase's log are the
  three things to watch.
- The pool's own numbers (depth, price, 24 h volume) on Osmosis.
- When there are four validators and the spread lock lifts, governance
  can list Injective-issued USDC onto Aether over the Injective channel
  (the plan's first USDC path, `MAINNET.md`), within the inflow cap.
