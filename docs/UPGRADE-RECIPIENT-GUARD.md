# Upgrade: the recipient guard (aether-1)

A consensus change after launch. From **H** (`RecipientGuardHeight`,
`app/recipient_guard.go`; not chosen yet, so the code carries "never"
and changes no block until a release sets it) bank refuses to credit a
20-byte address that no Aether key can sign for.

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

## Before choosing H (Gitty, on Tokyo)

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

Anything REFUSED: stop and look at it before choosing H (whatever it
holds stays, the guard only refuses new credits). x/escrow should hold
nothing (no open escrows), or each open escrow's payee is checked with
`aetherd q escrow list <payer>`.

## Steps

As for every aether-1 consensus change ([UPGRADE-ICA-HOST.md](UPGRADE-ICA-HOST.md)):

1. **Choose H** (Joshua), far enough out for a release and the swaps,
   and set `RecipientGuardHeight` to it; release.
2. **Build** the tag with `scripts/rc/build-aetherd.sh` on a workstation,
   never on a node; compare sha256 with the release's.
3. **Swap the non-validators first, one at a time:** Tokyo's RPC node,
   Tokyo's main node, sync4. Each: stop, replace (backup
   `.pre-recipientguard`), start, check it follows London's app hash.
4. **Swap London last**, stopped fully before the new binary starts,
   `systemctl is-active` after (`double_sign_check_height` stays 0 while
   London is alone).
5. **Check** each node's running binary by sha256 before H.

**Abort line: H − 600.** An old binary agrees on every block until the
first credit the guard refuses at or after H, where it splits. If London
isn't swapped by the abort line, move H later in a new release.

## After H

- Every node followed H − 10 to H + 10 with matching app hashes.
- Then the chain-registry listing (`registry/README.md`, step 3) can go
  in.
