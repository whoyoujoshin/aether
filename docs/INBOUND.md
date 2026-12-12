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

Each relay transaction uses a 2,000,000 gas limit at aether-1's minimum
price, 0.0001 uaeth per gas: 200 uaeth (0.0002 AETH). With nothing to
relay it sends only the hourly client update: 24 a day, about 0.005 AETH
a day. The Tokyo relayer key (`aether1pq8cf9je…lusxp`, the handshake's)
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

   The RPC and gRPC are Tokyo's main node (or the public RPC node's, as
   the paid services use). `--interval 30s` matches London's Helicase:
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

## Stopping it

`systemctl disable --now aether-inbound-osmosis`. Nothing else depends on
it; Helicase carries on whenever London proposes.

## What it doesn't do

- It doesn't relay onto Osmosis: that is `cmd/outbound`.
- It doesn't open paths or revive an expired client: `cmd/relayer` and
  governance do those.
- It needs Osmosis's RPC to index transactions (exact `tx_search`
  queries for packets), as Helicase and `cmd/outbound` do; publicnode does.
