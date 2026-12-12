# Upgrade: the recipient guard (aether-1)

A consensus change after launch. From **H = 63,360**
(`RecipientGuardHeight`, `app/recipient_guard.go`; chosen by Joshua on
2026-12-07 at tip 33,130: about 4:25 PM CST on Tuesday 2026-12-08 at
5.05 s blocks) bank refuses to credit a 20-byte address that no Aether
key can sign for. **Abort line: 62,760.**

## Why

Every Aether account signs with ML-DSA-44, whose addresses are 32 bytes;
the chain refuses every other key type (`app/post_quantum.go`). A
secp256k1 key, the kind Keplr, Leap and other Cosmos wallets make, gives
a 20-byte `aether1…` address. Nothing sent to one can ever move again.

Listing Aether in the Cosmos chain registry (`registry/README.md`) is
what puts it in front of those wallets. The listing will say
`key_algos: ["mldsa44"]`, but only wallets that read that field honour
it. The guard makes the chain itself refuse, whatever a wallet shows.

## What changes

From H on aether-1, any credit to a 20-byte address is refused unless
the address is:

- a module account (fee collector, pow, treasury, governance, transfer,
  ICA, escrow);
- the ICS-20 escrow address of one of aether-1's `transfer` channels
  (where AETH sent to Osmosis waits);
- one of the keyless service addresses (the service directory, the job
  board, the agent quest), which take 1 uaeth memos by design.

It is a bank send restriction, so it covers every way coins reach an
account:

| Path | Result at a refused address |
|---|---|
| `MsgSend`, `MsgMultiSend` | the transaction fails in its block (it passed CheckTx, so the fee is paid); Aether Pay refuses such an address before signing |
| an IBC transfer arriving (AETH coming home, or a voucher) | error acknowledgement: the other chain refunds the sender |
| a treasury spend | the proposal's execution fails, as for any failing spend |
| `x/escrow` create | refused at creation if the payee is refused, so no escrow is left that can't be paid at its deadline (an unpayable expired escrow would be retried every block at the front of the expiry queue) |

Nothing is written to state, and no store is added: no halt at H.
Rehearsal chains (`aether-rc-*`) have it from block 1; the retired
testnet and other devnets never do (`gates.AfterLaunch`).

## Checked

- `app/recipient_guard_test.go` (two in-process chains, the guard on one):
  bank refuses a secp256k1 address and a multi-send output to one, and
  credits an ML-DSA-44 account, module accounts, the keyless service
  addresses and the channel's escrow (not another channel's); AETH sent
  out and back works; AETH or a voucher sent to a 20-byte address is
  refused with an error ack and refunded on the other chain; an escrow
  with a 20-byte payee is refused. Without the guard, those tests fail.
- `app/recipient_guard_services_test.go`: the keyless addresses are
  `directory.Address()`, `jobs.Address()` and `quest.Address()`.
- The whole `app` suite (fixtures that sent to made-up 20-byte addresses
  on rehearsal chains now use 32-byte ones) and `go test ./...` (only
  the three wallet tests that need a node on localhost fail, as without
  the change).
- A two-chain devnet (2026-12-07): `aether-rc-pay` and `counterpartyd`,
  the `cmd/relayer` handshake, `cmd/outbound`, Helicase. Aether Pay's
  Send → Osmosis was acked (the escrow address is allowed); 1 AETH sent
  from the counterparty to a 20-byte `aether1…` address was refused and
  back with the sender ~13 s later, nothing at the address; an
  `aetherd tx bank send` to it failed in its block (code 4); Aether
  Pay's `/api/send` refused it before signing.

## Before choosing H (Gitty, on Tokyo): done 2026-12-07

What already sits at 20-byte addresses on aether-1 keeps sitting there
(the guard refuses new credits only), but list it, so nothing legitimate
is missed:

```bash
# on a workstation
go build -o recipientguard ./scripts/recipientguard
# then, against Tokyo's main node (or grpc.aethchain.org:443)
./recipientguard --grpc localhost:9090
```

It prints every 20-byte account with its type, balances and what the
guard makes of it (a module account, a transfer channel's escrow, a
keyless service address, or REFUSED), then the totals and what x/escrow
holds; it exits 1 if any account would be refused. On the two-chain
devnet it listed the seven module accounts and `transfer/channel-0`'s
escrow, none refused.

**Result (Gitty, 2026-12-07, against Tokyo's main node, exit 0):** 24
accounts, 8 with 20-byte addresses: the seven module accounts
(transfer, treasury, interchainaccounts, pow, escrow, governance,
fee_collector) and the service directory's address (5 uaeth); none
refused; x/escrow holds nothing. The job board's and the quest's
addresses don't exist on aether-1 yet, and there are no transfer
channels, so no escrow addresses.

Anything REFUSED: stop and look at it before choosing H (whatever it
holds stays, the guard only refuses new credits). x/escrow should hold
nothing (no open escrows), or each open escrow's payee is checked with
`aetherd q escrow list <payer>`.

## Steps

As for every aether-1 consensus change ([UPGRADE-ICA-HOST.md](UPGRADE-ICA-HOST.md)).
Builds run on a workstation, never on a node.

1. **Release.** Joshua tags the merge that sets H (`v1.0.5`). The same
   tag ships the Aether Pay installer for aether-1.
2. **Build** the tag with `scripts/rc/build-aetherd.sh`, linux and
   windows; compare sha256 with the release's `aetherd`.
3. **Swap the non-validators first, one at a time:** Tokyo's RPC node,
   Tokyo's main node, sync4. Each: stop, replace (backup
   `.pre-recipientguard`), start, check it follows London's app hash.
4. **Swap London last, in the same restart as Helicase.** The Osmosis
   plan ([OSMOSIS-MAINNET.md](OSMOSIS-MAINNET.md), step 4) needs one
   London restart for `[helicase]`; when its channel is open before H,
   make that one restart do both: stop London fully, replace the binary
   (backup `.pre-recipientguard`), add `[helicase]` to `app.toml`, start
   it, `systemctl is-active`, and check `helicase started` in its log.
   Blocks pause once, for seconds. `double_sign_check_height` stays 0
   while London is alone. If the channel isn't ready yet, swap the
   binary alone now and add `[helicase]` at a later restart.
5. **Check** each node's running binary by sha256 before H.

**Abort line: 62,760** (H − 600, about 3:35 PM CST on 12-08). An old
binary agrees on every block until the first credit the guard refuses at
or after H, where it splits. If London isn't swapped by the abort line,
move H later in a new release.

**Done 2026-12-07 (Gitty), 7:10–7:14 AM CST:** Tokyo's RPC node, Tokyo's
main node, sync4, then London, one at a time, each with a
`.pre-recipientguard` backup. Gitty's clean build matched the release's
linux and windows `aetherd`, its tarballs and `SHA256SUMS`; every running
binary is `084c945c…`. All four had the same app hash at 39,428. London
paused blocks about 9 s and has signed every block since; its miner was
left alone. `[helicase]` waits for a later restart: aether-1 has no IBC
channels yet. At the block rate then, the abort line falls about 4:00 PM
CST and H about 4:50 PM CST on 12-08, about 25 minutes after the estimate
above.

## After H

- Every node followed 63,350–63,370 with matching app hashes.
- `scripts/recipientguard` against Tokyo still exits 0.
- Then the chain-registry listing (`registry/README.md`, step 3) can go
  in.

**Checked 2026-12-08, 5:15 PM CST (Gitty):** live. All four nodes agreed
on 63,350–63,370, all four run `v1.0.6` (`ddc30f96…`), and the founder
signed the last 20 commits (it was the only validator in the set then, at
90,000,000: the newcomer was out for downtime, the nil-vote problem that
66,240 fixes).

`scripts/recipientguard` exited 1 this time, on one account the 12-07 run
didn't have: `aether1nfut6h3w969dtsm64qvfa4j5hmjpgwhq4fp3p9`, 20 bytes,
no public key, 31.85 AETH. It is the founder's genesis identity, the
miner address `BootstrapValidator` makes from London's consensus address
(`9A78BD5E…143AE0`). From block 1 until the founder's own miner
registered London's key (4,790) and took the seat over at the next
boundary (5,759), that identity was an active validator, so it was
credited every reward's validator share (0.65 AETH; 49 of them) into its
escrow. Its last credit was at 5,758, and the escrow unlocked 43,200
blocks later (`bond_cooldown`): `ReleaseMaturedEscrows` paid the 31.85
AETH to it at 48,958 (8:28 PM CST 12-07), before H. No key can sign for
that address, so the AETH can't move; the guard changed nothing for it
(it only refuses new credits, and nothing credits that address again).

So the 12-07 inventory was right when it ran, and this account is the
one expected exception. It is the founder's, lost by a gap in the code: a
genesis identity taken over by a miner (`keyHeir`) hands on its seat and
power, but not its escrow. aether-1 had one genesis validator, so it
can't happen again here; on a new chain, the heir should inherit the
escrow. Getting the 31.85 AETH back would need a height-gated move (to the
founder's miner or the treasury) in some later release: built
2026-12-12 as `KeyHeirHeight` (to the founder's miner, not yet scheduled),
[UPGRADE-KEY-HEIR.md](UPGRADE-KEY-HEIR.md).
