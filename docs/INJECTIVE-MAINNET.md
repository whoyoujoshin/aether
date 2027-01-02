# aether-1 ↔ Injective, and USDC on Aether (plan)

> **Status: plan, 2026-12-15; tooling and a devnet rehearsal added
> 2026-12-18. Nothing here has run on aether-1, and opening it isn't
> decided.** `docs/MAINNET.md` already names Injective-issued USDC as
> Aether's one USDC path, capped at 5,000 USDC chain-wide. Gitty's
> research (2026-12-15) compared a direct channel with listing Osmosis's
> USDC.inj over the existing `channel-0`, and recommends the direct
> channel; this plan follows that. Injective lets anyone open a channel
> (step 0). The testnet ran the same path from
> DardenPC ([INJECTIVE-TESTNET.md](INJECTIVE-TESTNET.md), history), and
> the Osmosis path on aether-1 ([OSMOSIS-MAINNET.md](OSMOSIS-MAINNET.md))
> is the model for every step.

## Why a direct channel, not Osmosis's USDC.inj

Listing `transfer/channel-122/erc20:0xa00C…235a` on Aether's `channel-0`
would need no new channel, but:

- **Two USDCs.** An IBC token's identity is its path. USDC that came via
  Osmosis (`ibc/CF67C4CC…50BBFB` on Aether) can't be swapped one for one
  with USDC that came straight from Injective. Once people hold the
  Osmosis one, it's hard to retire.
- **An extra chain to trust.** Osmosis's light client of Injective would
  stand behind every USDC on Aether, as well as Injective itself.
- **The plan says one path.** `MAINNET.md` decided Injective.

It would only make sense as a stopgap, and a stopgap here is hard to
undo. The direct channel is the one to open.

## What it costs and what it risks

- **Keys and fees.** An eth_secp256k1 key on Injective with about 1 INJ
  (thousands of relays at Injective's gas price), and a new Aether
  relayer key with about 1 AETH.
- **Liveness.** Injective's client of Aether trusts for about 43 hours
  (two thirds of Aether's ~64 h unbonding period). `cmd/outbound`
  refreshes it hourly; if it stays down past that, the client expires
  and reopening needs Injective governance or a new channel. Aether's
  client of Injective trusts for 14 days (Injective unbonds in 21).
- **History.** No public Injective RPC keeps full history. The longest
  Gitty found is Lavender.Five's, about 98 days, which is plenty to
  recover from an outage (the testnet's lesson: a pruned sentry couldn't
  serve the validator set Aether's client needed after a week down).
- **Who guards the USDC.** Injective's light client of Aether trusts
  Aether's validators. A party with more than 2/3 of Aether's power could
  prove made-up transfers home and unlock USDC from the channel's escrow
  on Injective. The inflow cap bounds that: USDC on Aether, and so the
  escrow, never exceeds the cap (5,000 USDC) plus what's in flight.
  That's why the cap exists, and why it's chain-wide.

## Who does what

| | Where | Key |
|---|---|---|
| Open the path (`cmd/relayer`, once) | Tokyo | Aether: a new `relayer-inj` key with ~1 AETH. Injective: a new eth_secp256k1 key with ~1 INJ |
| Relay onto Injective (`cmd/outbound`) | Tokyo, a second service | the same Injective key |
| Relay onto Aether (`cmd/inbound`) | Tokyo, a second service | the new `relayer-inj` Aether key, never the Osmosis inbound's key (two services signing from one account collide on sequence numbers) |
| Helicase for Injective (optional) | London, at its next planned restart (`[helicase]` takes comma lists) | none |
| Watch both clients (`cmd/ibcwatch`) | Tokyo | none |
| List USDC in the inflow cap | a governance proposal, voted by the validators | any proposer, 25 AETH deposit |

## Step by step

### 0. Endpoints and rules (Gitty)

- Injective mainnet (`injective-1`): an RPC that indexes transactions
  and keeps more history than Aether's client trusts (two thirds of
  Injective's 21-day unbonding, 14 days), a gRPC endpoint, and the
  current minimum gas price. Gitty's choice from Tokyo (2026-12-19): RPC
  `https://injective-rpc.polkachu.com` (~32 days, exact `tx_search`
  consistent; `injective-rpc.lavenderfive.com` doesn't resolve and
  `rpc.lavenderfive.com/injective` gave inconsistent `tx_search`), gRPC
  `injective.lavenderfive.com:443` (PublicNode's and Injective's sentry
  answer too, as backups), minimum gas price `160000000inj` (read live;
  a client update costs well under 0.001 INJ, so 1 INJ lasts months).
- **Channel-opening rules: open to anyone** (Gitty, 2026-12-15).
  Injective's IBC params allow `07-tendermint` clients (two public
  endpoints agree), its transfer module has sending and receiving on,
  and its v1.21.0 (Cosmos SDK 0.50) puts no extra gate on opening
  channels; it has 515 channels and new ones keep opening. No Injective
  governance or allowlist is needed.
- **`relayer -preflight`** checks all of it from Tokyo in one run and
  signs nothing (no keyring is opened):

  ```bash
  /opt/aether/bin/relayer -preflight \
    -aether-rpc http://127.0.0.1:26657 -aether-chain-id aether-1 \
    -cparty-rpc <Injective RPC> -cparty-grpc <Injective gRPC> \
    -cparty-chain-id injective-1 -cparty-bech32-prefix inj
  ```

  For each chain it reports the chain ID the endpoint serves, how old its
  newest block is, and whether an exact `tx_search` (`tx.height=<a
  recent block with transactions>`) finds anything: Helicase, `inbound`
  and `outbound` find packets that way, and a node without a
  transaction index answers none. For Injective it adds the unbonding
  period (Aether's client of it trusts for two thirds), how far back the
  endpoint keeps blocks and validator sets (a `warn` under the trusting
  period: after an outage that long the client may not be updatable from
  it), whether `07-tendermint` clients are allowed, whether transfers
  are on, and whether the gRPC endpoint answers (with the node's minimum
  gas price when it publishes one). On Aether it lists any client of
  `injective-1` that already exists, with its open transfer channels and
  what the inflow cap lets in on each: anything there means a handshake
  would open a **second** path. It exits 1 if any check fails; read
  every `warn`. Send the output to Claude before step 2.

### 1. Keys (Gitty, Joshua)

- **Aether:** a new `relayer-inj` key in its own encrypted `file`
  keyring on Tokyo ([SERVICE-KEYS.md](SERVICE-KEYS.md)), funded with 1
  AETH from the founder. Never the Osmosis relayer's key: two services
  signing from one account collide on sequence numbers.
- **Injective:** a new eth_secp256k1 key (coin type 60), made on Tokyo
  by the relayer itself, so neither `injectived` nor `counterpartyd` is
  needed there:

  ```bash
  /opt/aether/bin/relayer -new-cparty-key -cparty-key-algo eth_secp256k1 \
    -cparty-key relayer -cparty-home <Injective keyring home> \
    -cparty-bech32-prefix inj -keyring-backend file \
    -cparty-keyring-passphrase-file <file>
  ```

  It refuses a name that exists, prints the `inj1…` address and its
  Ethereum form, and never shows the key's words: the encrypted keyring
  directory is the backup (copy it with the other encrypted backups).
  Joshua sends about 1 INJ to the `inj1…` address. Check it again any
  time with `relayer -show-addresses -cparty-bech32-prefix inj`.

### 2. Open the path (Gitty, Tokyo)

`cmd/relayer` from a prebuild (`prebuild.sh` builds `relayer` and
`ibcwatch` since the commit that added `-preflight`), against Tokyo's
main node, **after `-preflight` passes**:

```bash
/opt/aether/bin/relayer \
  -aether-rpc http://127.0.0.1:26657 -aether-grpc 127.0.0.1:9090 \
  -aether-chain-id aether-1 \
  -aether-key relayer-inj -aether-home <relayer-inj keyring home> \
  -aether-gas-prices 0.0001uaeth \
  -cparty-rpc <Injective RPC> -cparty-grpc <Injective gRPC> \
  -cparty-chain-id injective-1 -cparty-bech32-prefix inj \
  -cparty-key relayer -cparty-home <Injective keyring home> \
  -cparty-gas-prices <live minimum>inj \
  -aether-keyring-passphrase-file <file> \
  -cparty-keyring-passphrase-file <file> \
  -keyring-backend file 2>&1 | tee ~/injective-mainnet-handshake.log
```

It ends with `round trip complete`. Record both clients, the connection
and both channel IDs. If it fails partway, send Claude the log before
running it again: a second run opens a second set. Run `-preflight`
again afterwards: Aether's line now names the new client and channel
("the inflow cap lets nothing in on it").

**Done 2026-12-19 (Gitty, Tokyo, relayer from `42ac31f`; log
`/var/lib/aether/injective-mainnet-handshake.log`):** one run, the
built-in 12,345 uaeth round trip passed with the escrow back at 0.

| | Aether (`aether-1`) | Injective (`injective-1`) |
|---|---|---|
| Client of the other chain | `07-tendermint-1` (trusts 14 days) | `07-tendermint-374` (trusts ~47.5 h) |
| Connection | `connection-1` | `connection-395` |
| Transfer channel | `transfer/channel-1` | `transfer/channel-516` |

AETH on Injective is `ibc/` + upper-case hex sha256 of
`transfer/channel-516/uaeth`. The inflow cap lists nothing on
`channel-1`, so every token from Injective is refused until step 7.
Left after the handshake: 0.9984 AETH on `relayer-inj`, 1.98544 INJ on
`relayer`. **Injective's client of Aether expires about 47.5 hours after
its last update**: step 3 is the urgent one.

### 3. Relay onto Injective (Gitty, Tokyo)

A second `cmd/outbound` service beside `aether-outbound-osmosis`, with
its own name, health port and the Injective key. Its passphrase as a
sealed credential, as for the Osmosis key
([SERVICE-KEYS.md](SERVICE-KEYS.md)):

```bash
read -rsp 'Injective relayer passphrase: ' PASS && printf '%s' "$PASS" | systemd-creds encrypt --name=keyring - /etc/credstore.encrypted/aether-injective-relayer; unset PASS; echo
```

`/etc/systemd/system/aether-outbound-injective.service`:

```ini
[Unit]
Description=Aether outbound relayer (Aether -> Injective)
After=network-online.target
Wants=network-online.target

[Service]
User=aether
LoadCredentialEncrypted=keyring:/etc/credstore.encrypted/aether-injective-relayer
Environment=AETHER_KEYRING_PASSPHRASE_FILE=%d/keyring
ExecStart=/opt/aether/bin/outbound-42ac31f \
  --aether-rpc http://127.0.0.1:26657 \
  --cparty-rpc https://injective-rpc.polkachu.com --cparty-grpc injective.lavenderfive.com:443 \
  --cparty-chain-id injective-1 --cparty-bech32-prefix inj \
  --cparty-home /var/lib/aether/.injectived-relayer --cparty-key relayer \
  --cparty-gas-prices 160000000inj \
  --keyring-backend file \
  --client-id 07-tendermint-374 \
  --interval 30s --refresh-after 1h --listen 127.0.0.1:8097
Restart=always
RestartSec=30

[Install]
WantedBy=multi-user.target
```

`systemctl daemon-reload && systemctl enable --now aether-outbound-injective`,
then `curl -s 127.0.0.1:8097/healthz`: `ok: true` and `client_expires`
about 47 hours out (the trusting period Injective's client of Aether got
at the handshake). It refreshes that client hourly; if it stops for
more than about a day and a half the client expires and reopening needs
Injective governance or a new path. The units name `outbound-42ac31f`
and `inbound-42ac31f`, copied from the `42ac31f` prebuild with its sums
checked, so the Osmosis services' `outbound` and `inbound` stay as they
are. Add `8097` to the 30-minute watch.

### 4. Relay onto Aether (Gitty, Tokyo)

A second `cmd/inbound` service ([INBOUND.md](INBOUND.md)), with the new
`relayer-inj` key, never the Osmosis inbound's
(`aether1pq8cf9je…lusxp`). Its passphrase sealed as
`/etc/credstore.encrypted/aether-inbound-injective`, then
`/etc/systemd/system/aether-inbound-injective.service`:

```ini
[Unit]
Description=Aether inbound relayer (Injective -> Aether)
After=network-online.target
Wants=network-online.target

[Service]
User=aether
LoadCredentialEncrypted=keyring:/etc/credstore.encrypted/aether-inbound-injective
Environment=AETHER_KEYRING_PASSPHRASE_FILE=%d/keyring
ExecStart=/opt/aether/bin/inbound-42ac31f \
  --aether-rpc http://127.0.0.1:26657 --aether-grpc 127.0.0.1:9090 --aether-chain-id aether-1 \
  --aether-home /var/lib/aether/relayer-inj-keys --aether-key relayer-inj --keyring-backend file \
  --cparty-rpc https://injective-rpc.polkachu.com --cparty-chain-id injective-1 --cparty-bech32-prefix inj \
  --client-id 07-tendermint-1 --interval 30s --refresh-after 1h --listen 127.0.0.1:8098
Restart=always
RestartSec=30

[Install]
WantedBy=multi-user.target
```

`curl -s 127.0.0.1:8098/healthz`: `ok: true`, `client_expires` about
14 days out. Add `8098` and the `relayer-inj` balance (alert under 0.1
AETH) to the 30-minute watch. Helicase on London can follow Injective
too, at a planned restart; inbound alone is enough.

### 5. Watch (Gitty, Tokyo)

Add both new clients to ibcwatch's unit, beside the Osmosis ones:

```text
--watch "aether's client of injective,http://127.0.0.1:26657,07-tendermint-1"
--watch "injective's client of aether,https://injective-rpc.polkachu.com,07-tendermint-374"
```

`ibcwatch -once` with the same `--watch` lines prints both and posts
nothing. Under 24 h left on Injective's client of Aether is the alert
that matters: it means `aether-outbound-injective` has stopped
refreshing it.

### 6. Check end to end (Gitty)

**Steps 3–5 done 2026-12-19 (Gitty):** both services `ok: true`,
ibcwatch watches all four clients, and 0.01 AETH out over `channel-1`
(tx `21CAC283…076DC`, height 240,851) was delivered by outbound with the
ack brought back by inbound. That AETH is on Injective as dust on the
`relayer` key.

The other direction, Injective onto Aether, is signed by the Injective
`relayer` key with `relayer -send` (from `c62d5db` on; older builds also
open the Aether keyring). With `-send-to` it opens only the Injective
keyring, so it needs only that key's passphrase, the sealed
`aether-injective-relayer`. It sends and exits; inbound delivers the
packet and outbound brings the acknowledgement back.

```sh
CRED=/etc/credstore.encrypted/aether-injective-relayer
SEND="systemd-run --quiet --pipe --wait --uid=aether --gid=aether --expand-environment=yes \
  -p LoadCredentialEncrypted=keyring:$CRED \
  /opt/aether/bin/relayer-<commit> -cparty-keyring-passphrase-file \${CREDENTIALS_DIRECTORY}/keyring \
  -cparty-rpc https://injective-rpc.polkachu.com -cparty-grpc injective.lavenderfive.com:443 \
  -cparty-chain-id injective-1 -cparty-bech32-prefix inj -cparty-gas-prices 160000000inj \
  -cparty-home /var/lib/aether/.injectived-relayer -cparty-key relayer -keyring-backend file \
  -send-channel channel-516 -send-to aether1kwlxh672num857rp7g84j46umtv5hk4uuncmukfhjshz0p8fj03sw3jeen"

# (a) INJ, which Aether doesn't list: refused, refunded on Injective.
$SEND -send 1000000000000000inj          # 0.001 INJ
# (b) the 0.01 AETH dust home: native AETH isn't capped, so it arrives.
$SEND -send 10000ibc/7C5AD876C3D0606EB5580F6AF0DF135B7E6237E7F1738BDC987E414C1A24EF26
```

`ibc/7C5AD876…EF26` is AETH on Injective (sha256 of
`transfer/channel-516/uaeth`; 10000 of it is 0.01 AETH). Each prints its
packet's sequence. `--expand-environment` (systemd 254 or later; Tokyo's
Ubuntu 24.04 has 255) fills in the credential's path inside the run. Then:

- (a) the `relayer` key's INJ is back up by 0.001 within a minute or two
  (less the two fees: the send and outbound's ack), Aether holds no
  voucher of it, and inbound's health counts one more packet.
- (b) `relayer-inj` is up by about 0.01 AETH (less inbound's fee for
  delivering it) and the dust on Injective is gone.
- Both: `channel-516`'s packet commitments on Injective are empty.

Rehearsed by `scripts/rc/injective-path.sh` (a wrong Aether passphrase
file on purpose: the send never opens that keyring).

**Done 2026-12-19 (Gitty, `relayer-b63c003`, sha256 `f99debc6…669a87a3`;
the credential was never decrypted to a file):**

- (a) 0.001 INJ, packet 2: refused on Aether at 241,955
  (`ibccallbackerror-inflow_cap_refused`), the error ack relayed back and
  the INJ refunded (the `relayer` key down 0.000372 INJ in fees; inbound
  paid 49 uaeth). The INJ voucher's supply on Aether is 0.
- (b) the 0.01 AETH dust, packet 3: delivered at 241,967 (ack
  `{"result":"AQ=="}`); `relayer-inj` up 9,948 uaeth (10,000 less
  inbound's 52) to 998,168 uaeth (checked on chain); the dust on
  Injective is gone.
- No packet commitments left on `channel-516`; both services `ok`, no
  failed cycles; nothing restarted.

The path is checked in both directions, relayed only by outbound and
inbound. After this, the
same send with Injective USDC is the step 7 check: refused now, and
arriving once governance lists it.

### 7. List USDC (governance)

Once the channel has run cleanly for a while:

```bash
aetherd tx inflowcap draft-update-params usdc.json \
  --set channel-<a>,erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a,5000000000 \
  --counterparty-chain-id channel-<a>=injective-1
aetherd tx governance submit-param-change-proposal usdc.json 25000000 --from <key> ...   # deposit in uaeth, no unit
```

`draft-update-params` checks the channel is an open transfer channel
whose client follows `injective-1`, and writes the proposal file (on
aether-1 `channel-0` is Osmosis's, so use the new channel's number). It's a
7-day vote: quorum is 60% of the active set's weight, so it can't pass
without the largest validators voting. Raise it in #aether-signers
first.

**Drafted (Gitty, 2026-12-19, not submitted):** `/root/usdc-listing.json`
on London, sha256 `c312191a879dd67e42dfe0307a8f2d2ec181b5ba8f8b280f231b97683d08827b`:
one entry, `channel-1`, `erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a`,
cap `5000000000` (5,000 USDC; Joshua, 2026-12-19: keep 5,000), authority
governance's account; the live list was empty, so nothing is dropped.
It goes in after Dec 25 (H = 331,200) from `founder-miner`, with
`aether-powminer` stopped around the submission:

```bash
sudo systemctl stop aether-powminer
aetherd tx governance submit-param-change-proposal /root/usdc-listing.json 25000000 \
  --from founder-miner --keyring-backend file --home /var/lib/aether/miner-keyring/.aether \
  --chain-id aether-1 --gas 400000 --fees 40uaeth -y
sudo systemctl start aether-powminer
```

**Submitted as proposal 3** (voting ends 2027-01-03, about 14:09 UTC):
`channel-1`, `erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a`, cap
5,000 USDC.

### 8. After the listing

**What USDC on Aether is.** Circle's USDC on Injective, over Aether's
`channel-1` (Injective's `channel-516`). Its denom on Aether is

```
ibc/ED4C195406CEFBAC6CF3AA64BBF84292910D27B51C78D81374101F9424BC1EC1
```

`ibc/` plus the SHA-256 of
`transfer/channel-1/erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a`
(`wallet.MainnetUSDCDenom`; `TestNetworks_MainnetUSDCDenom` works it out
from the trace). The same USDC arriving any other way (USDC.inj from
Osmosis over `channel-0`, say) has another denom, is refused by the
inflow cap, and is never shown as USDC.

**Check, once the proposal has executed** (it executes in the block its
voting period ends, if it passed):

1. **The entry is there.** `get_inflow_caps` on the hosted MCP
   (`https://mcp.aethchain.org/mcp`), or on a node:

   ```bash
   aetherd q inflowcap caps --node https://rpc.aethchain.org:443
   ```

   One entry: `channel-1`, base denom
   `erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a`, voucher
   `ibc/ED4C…1EC1`, cap `5000000000`, supply 0, in flight 0, room
   `5000000000`. An empty list means the proposal didn't pass or hasn't
   executed: nothing below works until it has.
2. **A 1 USDC test transfer** from Injective to a fresh Aether account
   (32-byte `aether1…` address; the recipient guard refuses 20-byte
   ones), from any Injective wallet holding Circle's USDC, over
   `channel-516`, or from the relayer key as in step 6 if it has been
   sent 1 USDC (`$SEND -send 1000000erc20:0xa00C59fF5a080D2b954d0c75e46E22a0c371235a`). `aether-inbound-injective` relays it within
   seconds. Then:
   - the account's balance shows `1000000` of `ibc/ED4C…1EC1`, and
     `get_balance` names it "1 USDC" (origin "Injective over
     transfer/channel-1");
   - `get_inflow_caps` shows supply `1000000`, room `4999000000`;
   - the explorer's address page labels it USDC, and Aether Pay lists
     "USDC (Injective)" under the AETH balance with "Arrived from
     Injective" in the history.
3. **Home again:** send it back over `channel-1` and check the supply
   returns to 0 and Injective's escrow for `channel-516` released it
   (`aether-outbound-injective` relays that leg).
4. **Over the cap is refused:** not worth 5,000 USDC to test on mainnet;
   the testnet check (88 USDC against 87 of room, refunded on Injective)
   and `scripts/rc/injective-path.sh` cover it.

**What follows:**

- **The client release (built, merges once proposal 3 has passed):**
  `wallet.MainnetNetwork.USDC` names `transfer/channel-1`
  (`wallet.MainnetUSDCChannel`), so with no flag agentmcp, the TS/Python
  clients and `aether-mcp`, Aether Pay, the explorer, the paywall
  (`--price "0.01 USDC"`) and agentservices know USDC on aether-1. Until
  the tools on Tokyo are redeployed from it they show the voucher as an
  unrecognized `ibc/…` token (the hosted MCP, the explorer), which is
  harmless.
- **Gas in USDC (optional, per node):** operators who want it add
  `0.0005ibc/ED4C195406CEFBAC6CF3AA64BBF84292910D27B51C78D81374101F9424BC1EC1`
  to `minimum-gas-prices` (decided 2026-11-03; [OPERATOR.md](OPERATOR.md)
  says what a node that doesn't does: it refuses fees paid only in USDC,
  nothing else). Fees in USDC already reach the treasury
  (`app/fees.go`).
- **Registry:** `_IBC/aether-injective.json` in the chain registry.
- **Docs:** a "Moving USDC" page beside
  [BRING-AETH-HOME.md](BRING-AETH-HOME.md).

## What it changes elsewhere

Nothing already built needs undoing. In order of what it touches:

- **Already built for it:** the inflow cap (`x/inflowcap`, with the
  in-flight records and the settlement backstop), `draft-update-params`,
  fees to the treasury in any denom, treasury spends in any denom,
  `wallet.InjectiveMainnetUSDCBaseDenom` and `MainnetUSDC(channel)`, and
  USDC escrows, job-board amounts and USDC paywalls in agentmcp and the
  clients. All of it ran on the testnet over `channel-2`.
- **Osmosis and pool 3737:** unchanged. USDC.inj on Osmosis stays a
  different token from USDC on Aether, and Aether still refuses it on
  `channel-0`. Moving USDC from Osmosis to Aether means sending it back
  to Injective first (two transfers; Aether has no packet forwarding).
  Aether Pay's Buy and Sell keep working through Osmosis as they are.
- **Aether Pay:** shows USDC on Aether ("USDC (Injective)", with the
  account's assets; Send sends it to another Aether address) from the
  client release that names the path. Its "USDC on Osmosis" line and Buy
  and Sell stay, and stay a different token: the pool trades USDC held
  on Osmosis.
- **London:** no change needed (inbound on Tokyo relays). Adding
  Helicase for Injective is optional, at a planned restart.
- **Spread lock:** lifted 2026-12-13, so the listing is allowed.
- **USDC from Base** (what merktop asked about) still needs bridging to
  Injective first: Aether has no route to Base or Ethereum.

## Rehearsed on a devnet

`scripts/rc/injective-path.sh` runs steps 0 to 6 on two local chains: a
one-validator `aether-rc-inj` (fresh-chain rules, the inflow cap
listing nothing, as aether-1) and `counterpartyd` as `injective-1`
(21-day unbonding, an eth_secp256k1 relayer key, a USDC-like
`erc20:0xa00C…235a` token in genesis). The relayer keys are in
encrypted file keyrings opened from passphrase files, as on Tokyo, and
nothing is relayed by hand after the handshake.

Result (2026-12-18, a clean run):

| step | result |
|---|---|
| 0, preflight | passed on both chains; Aether: "no client of injective-1 yet" (the counterparty's tx index was a `warn` only because the fresh devnet had no transactions to test it with) |
| 1, keys | `-new-cparty-key` made an eth_secp256k1 key (`/injective.crypto.v1beta1.ethsecp256k1.PubKey`) and printed its address and Ethereum form; a second run with the same name was refused |
| 2, handshake | `round trip complete`; a second `-preflight` named the new client and channel, "the inflow cap lets nothing in on it" |
| 3–4, outbound and inbound | both `ok: true`; at the end 10 cycles each, none failed |
| 5, ibcwatch | both clients read (Aether's of the counterparty 14 days, the counterparty's of Aether 16 h: 2 s blocks make Aether's unbonding analog 24 h here, about 62 h on aether-1) |
| 6, AETH | 2 AETH out in 7 s, the acknowledgement back and Aether's commitment cleared; 1 AETH home in 5 s |
| 6, USDC | `erc20:0xa00C…235a` from the counterparty refused on Aether (nothing minted) and refunded there in 6 s |
