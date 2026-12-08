# Upgrade: the interchain-accounts host off (aether-1)

aether-1's third consensus change after launch. From **H = 43,200**
(`ICAHostOffHeight`, `app/ica_host_gate.go`) the interchain-accounts
(ICA) host is off: it behaves as if `host_enabled` were false.

## Why

aether-1's genesis has the ICA host on with `allow_messages ["*"]`. IBC
needs no one's permission: once any connection to aether-1 exists (ours
to Osmosis or Injective, or anyone's), an account on the other chain can
open an interchain account on Aether and run any message from it. Such
an account can spend only what is sent to it, but nothing on aether-1
needs the host, and every message type is more surface than any review
covered.

The host's params can't change by proposal while the spread lock holds
(every param change is refused until four validators are active and none
holds over a third), so it is a binary change, gated by height. It goes
live **before** the first IBC connection we open, for the AETH/USDC pool.

## What changes

- From H on aether-1 the host refuses to open a host channel
  (`ErrHostSubModuleDisabled`, as ibc-go answers for a disabled host)
  and answers every host packet with an error acknowledgement. No host
  channel exists on aether-1 today, so nothing in flight is affected.
- The ICA **controller** is unchanged: Aether accounts can still control
  interchain accounts on chains whose host allows it.
- Nothing is written to state, and no store is added: no halt at H. The
  stored params still read `host_enabled: true` and `["*"]`; the gate
  overrides them in code.
- Rehearsal chains (`aether-rc-*`) have the host off from block 1. The
  retired testnet and other devnets keep it as it was
  (`gates.AfterLaunch`).
- Turning it back on (or on with a short `allow_messages` list) is a
  param change once the spread lock lifts, plus a later release that
  lifts this gate.

## Mixed binaries

An old binary agrees on every block until the first host channel
handshake (`ChanOpenTry` on port `icahost`) or host packet at or after
H, where it splits. Nobody can send one without a connection, and none
exists, but every node still swaps before H.

## Steps

Builds run on a workstation, never on a node.

`v1.0.4` (`2065df5`) carries H: linux `aetherd`
`c39c98e282e2003019efb7d9c0868f59d65152880e48e877586731931d62dd08`,
windows `aabdf2211e934be6e27202adc22a5376deeed311bf7c482bc61c3f2df2b71791`
(the release and a clean `build-aetherd.sh` build match).

1. **Build** the release tag (it carries H) with
   `scripts/rc/build-aetherd.sh`, linux and windows; compare sha256 with
   the release's `aetherd`.
2. **Swap the non-validators first, one at a time:** Tokyo's RPC node,
   Tokyo's main node, sync4. Each: stop, replace the binary (keep a
   `.pre-icahost` backup), start, check it follows the tip with the same
   app hash as London.
3. **Swap London last.** It holds all the power, so blocks pause while
   it restarts (seconds); stop it fully before starting the new binary,
   never both, and check it's running again (`systemctl is-active`).
   The founder's miner keeps running. A lone validator needs
   `double_sign_check_height = 0` to start (see SOLO-LAUNCH.md, "London's
   restarts and the double-sign check").
4. **Check** each node's running binary by sha256, before H.

**Abort line: 42,600** (H − 600). If London isn't swapped by then, move
H later in a new release; no IBC connection opens until all four nodes
run it.

## After H

- Every node followed H − 10 to H + 10 with matching app hashes.
- Only then open the Aether ↔ Osmosis connection and channel.

**Done (Gitty, 2026-12-07):** block 43,200 at 12:31:47 PM CST. All four
nodes, by then on `v1.0.5` (`084c945c…9f40`), agreed on 43,190–43,210:
at 43,200 block hash `8D662593…15B5`, app hash `937C5EFE…F7A5`. The
founder signed every block in the range; tip 43,250 at 12:35:59 PM CST.
