# Moving AETH between Aether and Osmosis

> **Open since 2026-12-08.** Aether `channel-0` ↔ Osmosis
> `channel-111112` ([OSMOSIS-MAINNET.md](OSMOSIS-MAINNET.md)). AETH on
> Osmosis is `ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87`,
> and there is one pool, 3737 (AETH / USDC.inj).

AETH lives on Aether (`aether-1`). On Osmosis it is an IBC token, the
`ibc/62C9E4…BD88E87` denom of `transfer/channel-111112/uaeth`, which any
Osmosis wallet holds and trades. Moving it is an IBC transfer, signed on
the chain it leaves.

## Aether → Osmosis

Aether accounts sign with ML-DSA-44, a post-quantum scheme that Keplr,
Leap and other Cosmos wallets don't support. Send from one of Aether's
own wallets:

- **Aether Pay** (the desktop wallet: Windows, macOS 13+ and Linux):
  - **Send → *Send AETH to Osmosis*** (`v1.0.7` or later): paste your
    `osmo1…` address and the amount. It shows when the AETH has arrived.
  - **Sell AETH for USDC** (`v1.0.14` or later): it sends the AETH to the
    wallet's own Osmosis account and swaps it for USDC.inj in pool 3737.
- **The command line**:
  ```bash
  aetherd tx ibc-transfer transfer transfer channel-0 osmo1… 1000000uaeth \
    --from <key> --chain-id aether-1 --node https://rpc.aethchain.org:443 \
    --gas 400000 --fees 40uaeth
  ```
  `1000000uaeth` is 1 AETH. The fee is 400,000 gas at Aether's minimum
  price (0.0001 uaeth).

It arrives within about a minute. If it can't arrive before its timeout,
the AETH comes back to the sending account.

## Osmosis → Aether

This is an ordinary Osmosis transaction, so any Osmosis wallet can sign
it. The recipient is your `aether1…` address, the one Aether Pay shows:
**paste it yourself.**

- **Aether Pay:**
  - **Buy AETH with USDC** (`v1.0.13` or later) swaps USDC.inj for AETH in
    pool 3737 and sends it home on its own.
  - **Send waiting AETH home** brings back AETH that's sitting in the
    wallet's own Osmosis account.
- **Keplr or Leap:** use the wallet's IBC transfer ("Advanced IBC
  transfer" in Keplr) from Osmosis, over Osmosis's channel to Aether,
  `channel-111112`. Send the AETH `ibc/…` token to your `aether1…`
  address, pasted in. Aether has been in the chain registry since
  2026-12-14, so a wallet may offer to fill in "your Aether address" for
  you. **Don't let it:** that address is one the wallet made itself, which
  Aether refuses (see the last section), and the transfer comes back to
  you on Osmosis. The same goes for a withdraw button on Osmosis Zone that
  picks the address from your wallet. How each wallet offers this changes
  often; the command line below always works.
- **The command line**:
  ```bash
  osmosisd tx ibc-transfer transfer transfer channel-111112 aether1… 1000000ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87 \
    --from <key> --chain-id osmosis-1 --node https://osmosis-rpc.publicnode.com:443 \
    --gas auto --gas-adjustment 1.4 --gas-prices <Osmosis's current gas price>uosmo
  ```
  Osmosis's gas price moves with its fee market:
  `osmosisd q txfees base-fee --node https://osmosis-rpc.publicnode.com:443`.

Check the `aether1…` address before sending: an address that isn't an
Aether address, or one typed wrong, fails on arrival and the token comes
back to you on Osmosis, but an address that is valid and not yours is
someone else's.

**Only AETH comes home this way.** Aether accepts only tokens governance
has listed in its inflow cap ([IBC-INFLOW-CAP.md](IBC-INFLOW-CAP.md)), and
it hasn't listed any yet: OSMO, USDC or anything else sent to Aether is
refused, and refunded on Osmosis.

## Never do this

Don't add Aether to Keplr, Leap or any wallet that offers to "add" it,
and don't send to an `aether1…` address such a wallet shows you. Those
wallets make secp256k1 keys, and Aether accepts only ML-DSA-44
signatures. Such an address is 20 bytes (`aether1` and 38 more
characters), while an Aether account's is 32 (58 more), and since block
63,360 Aether refuses to credit it: a transfer from Osmosis to one is
refunded on Osmosis, and a send on Aether fails. Create Aether accounts in
Aether Pay, in the Aether Pay browser extension, or with `aetherd keys add`.
