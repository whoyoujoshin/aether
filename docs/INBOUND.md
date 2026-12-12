# Relaying onto Aether without a validator (`cmd/inbound`)

Two things carry packets between Aether and Osmosis on aether-1:

| direction | who | signs |
|---|---|---|
| Aether → Osmosis | `cmd/outbound` on Tokyo | the Osmosis relayer key |
| Osmosis → Aether | Helicase on London | nothing: London puts the relay transactions in blocks **it proposes** |

Helicase works only while London proposes. When the founder's validator
is out of the set (it fell under the seat rule's 1% bar on 2026-12-10,
came back on 12-11, and was due out again at the 131,039 boundary),
nothing relays onto Aether:

- transfers from Osmosis to Aether wait;
- acknowledgements and timeouts of Aether's own transfers wait, so a
  refund waits (issue #300: 1,000 AETH stuck until a manual
  `relayer -relay-onto-aether`);
- Aether's client of Osmosis (`07-tendermint-0`) gets no updates. It
  expires about 9 days after its last update (two thirds of Osmosis's
  14-day unbonding period), and an expired client can be revived only by a governance proposal,
  which the spread lock refuses while it holds. The path would then be
  closed until governance can act or a new path is opened.

`cmd/inbound` is `cmd/outbound` turned around: a service that relays
everything pending from Osmosis onto Aether as an ordinary transaction
signed by any funded Aether key, so it doesn't matter who proposes. It
refreshes `07-tendermint-0` at least hourly even with nothing to relay.
Helicase keeps running beside it: a packet relayed by both is a no-op
the second time (ibc-go answers a repeated receive, ack or timeout with
`NOOP`, and a client update to a height it already has changes nothing).

## What it costs

Each relay transaction's gas is simulated first and paid at aether-1's
minimum price, 0.0001 uaeth per gas (`--gas-adjustment 1.3` on the
simulated amount). On the devnet a client update alone used about
230,000 gas (23 uaeth) and a client update with 20 packets 1.8 million
(about 240 uaeth); Osmosis's client updates are larger (about 150
validators sign each header), so expect a few hundred uaeth a
transaction. With nothing to relay it sends only the hourly client
update: 24 a day, well under 0.01 AETH a day. (A fixed 2,000,000 limit,
as `relayer -relay-onto-aether` uses, held 20 packets with 9% to spare
on the devnet and would not on Osmosis: a transaction that runs out of
gas fails in its block with the fee paid, and the next cycle would try
the same one.) The Tokyo relayer key (`aether1pq8cf9je…lusxp`, the handshake's)
held about 1 AETH after #300's relay, which lasts months.

## Checked on a devnet (2026-12-12)

`aether-rc-inbound` with no Helicase at all, `counterpartyd`, the
handshake by `cmd/relayer`, `cmd/outbound` onto the counterparty and
`cmd/inbound --interval 3s --refresh-after 45s`:

| case | result |
|---|---|
| 7,000 stake from the counterparty to Aether | delivered by `inbound` in 6 s |
| 3 AETH to the counterparty, `outbound` running | `outbound` delivered it; `inbound` brought the acknowledgement back; Aether's commitment cleared in 4 s |
| 5 AETH with a 15 s timeout, `outbound` stopped | `inbound` relayed the timeout; the 5 AETH came back (fee only lost), commitment cleared 16 s after the send landed |
| 70 s idle | the client refreshed with nothing to relay (`updates` 4 → 5) |

A second run added a backlog: `inbound` stopped, 25 transfers sent from
the counterparty, `inbound` started again. Both of its transactions (a
client update and 20 packets, gas 1,815,842 of 2,386,290 simulated; then
an update and 5) landed, and all 25 arrived within 6 s.

`/healthz` answered `ok: true` throughout, 57 cycles and none failed,
with the client's expiry two weeks out (the devnet counterparty's
unbonding period is 21 days; Osmosis's is 14, so about 9 days there).

## Install on Tokyo (Gitty)

Build `inbound` on a workstation from the commit that adds it (never on
Tokyo), static linux/amd64 as the other services:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o inbound ./cmd/inbound
sha256sum inbound
```

On Tokyo, as root, with the binary in `/opt/aether/bin/inbound`:

1. The Aether relayer key's keyring is the one the handshake used. Seal
   its passphrase as a systemd credential, as for the Osmosis relayer
   key ([SERVICE-KEYS.md](SERVICE-KEYS.md)):

   ```bash
   read -rsp 'AETHER relayer passphrase: ' PASS && printf '%s' "$PASS" | systemd-creds encrypt --name=keyring - /etc/credstore.encrypted/aether-inbound-relayer; unset PASS; echo
   ```

2. `/etc/systemd/system/aether-inbound-osmosis.service`, with the
   keyring directory and key name the handshake used:

   ```ini
   [Unit]
   Description=Aether inbound relayer (Osmosis -> Aether)
   After=network-online.target
   Wants=network-online.target

   [Service]
   User=<the user that owns the Aether relayer keyring>
   LoadCredentialEncrypted=keyring:/etc/credstore.encrypted/aether-inbound-relayer
   Environment=AETHER_KEYRING_PASSPHRASE_FILE=%d/keyring
   ExecStart=/opt/aether/bin/inbound \
     --aether-rpc http://127.0.0.1:26657 --aether-grpc 127.0.0.1:9090 --aether-chain-id aether-1 \
     --aether-home <the relayer keyring's home> --aether-key <its key name> --keyring-backend file \
     --cparty-rpc https://osmosis-rpc.publicnode.com:443 --cparty-chain-id osmosis-1 --cparty-bech32-prefix osmo \
     --client-id 07-tendermint-0 --interval 30s --refresh-after 1h --listen 127.0.0.1:8096
   Restart=always
   RestartSec=30

   [Install]
   WantedBy=multi-user.target
   ```

   With `User=`, systemd makes the credential file `0440`, and
   `inbound` up to `f4d00f5` refuses anything but `0600` ("readable by
   others"). Builds after it accept `0440` inside the unit's own
   `$CREDENTIALS_DIRECTORY`. With an older build, copy it to a `0600`
   file first, as `aether-outbound-osmosis` does: `RuntimeDirectory=aether-inbound`,
   `ExecStartPre=+/bin/sh -c 'install -m 600 -o <user> "$CREDENTIALS_DIRECTORY/keyring" /run/aether-inbound/pass'`
   and `--keyring-passphrase-file /run/aether-inbound/pass`.

   The RPC and gRPC are Tokyo's main node (or the public RPC node's, as
   the paid services use). That node must index transactions
   (`[tx_index] indexer = "kv"` in its `config.toml`, the default):
   `inbound` waits for each transaction by its hash, and without the
   index every cycle would time out after the transaction landed, relay
   again (a no-op that still pays the fee) and report unhealthy. `--interval 30s` matches London's Helicase:
   publicnode refused nothing at that rate, and the testnet seed was
   refused by Osmosis's RPCs at 2 s.

3. Start and check:

   ```bash
   systemctl daemon-reload && systemctl enable --now aether-inbound-osmosis
   journalctl -u aether-inbound-osmosis -n 20 --no-pager   # "relaying osmosis-1 -> aether over 07-tendermint-0 as aether1pq8cf9je…"
   curl -s 127.0.0.1:8096/healthz                            # "ok":true, client_expires about 9 days out
   ```

   Within the first cycle it updates `07-tendermint-0` (more than an hour
   since London's last one when London is out of the set) and relays
   anything pending.

4. Add `127.0.0.1:8096/healthz` to the 30-minute watch beside outbound's
   `8095`.

## Running (2026-12-12, Gitty)

`aether-inbound-osmosis` on Tokyo since the halt at 134,248: built from
`f4d00f5` (sha256 `a7a9c11a…096eb2`), `/opt/aether/bin/inbound`, against
Tokyo's main node (`tx_index` on), signing as `aether1pq8cf9je…lusxp`
(0.998168 AETH), passphrase from `/etc/credstore.encrypted/aether-inbound-relayer`
copied to a `0600` file in its runtime directory. Its first cycles fail
"new header has a time from the future" while Aether's last block stays
at 02:29:13 UTC: a client may not take a header more than 10 minutes
past the chain's own time, so nothing relays until blocks resume. The
30-minute watch checks `8095` and `8096` and the key's balance (alert
under 0.1 AETH).

**Publicnode refused it during the halt (2026-12-12, 10:50 PM CST):**
after 2.5 hours of cycles that each read Osmosis headers and validator
sets and then failed "header from the future", publicnode answered its
validator-set read at Osmosis height 77,687,150 with 403, while plain
status reads and `cmd/outbound` (same endpoint) still worked. Stopped
until blocks resume, so the endpoint `cmd/outbound` needs isn't put at
risk. Builds from `d4563e7` on check Aether's newest block first and, while
it's over 5 minutes old, don't read the other chain at all (the cycle
reports "aether has made no new block since …", backing off to 10
minutes like any failure).

## Stopping it

`systemctl disable --now aether-inbound-osmosis`. Nothing else depends on
it; Helicase carries on whenever London proposes.

## What it doesn't do

- It doesn't relay onto Osmosis: that is `cmd/outbound`.
- It doesn't open paths or revive an expired client: `cmd/relayer` and
  governance do those.
- It needs Osmosis's RPC to index transactions (exact `tx_search`
  queries for packets), as Helicase and `cmd/outbound` do; publicnode does.
