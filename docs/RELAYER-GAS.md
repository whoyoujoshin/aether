# Relayer gas: what `--max-gas` and `--fee-reserve-updates` are set against

`cmd/outbound` and `cmd/inbound` sign nothing above `--max-gas`
(10,000,000 by default) and stop relaying packets, sending only client
updates, once the signer's balance is down to `--fee-reserve-updates`
(72 by default) client updates' fees. This page records what a client
update and a full batch actually use, so the two defaults can be judged.

## Measured on two local chains

`scripts/rc/injective-path.sh` (an `aether-rc-inj` chain and
`counterpartyd` as `injective-1`, one validator each, real `aether1…`
and `cparty1…` signers, file keyrings), then 20 transfers queued each
way with the relayers stopped, then the relayers run with
`--refresh-after 40s`. Gas is from each transaction's result.

| Transaction | Signed on | Gas used | Gas limit signed | Fee |
| --- | --- | --- | --- | --- |
| client update alone | Aether (ML-DSA signer) | 201,151 | 287,257 | 29 uaeth |
| client update alone | the other chain | 95,795 | 146,775 | 15 stake |
| update + 1 packet received | Aether | 240,733 to 262,044 | up to 366,418 | 37 uaeth |
| update + 1 packet received | the other chain | 171,811 | 260,799 | 27 stake |
| update + 20 packets received | Aether | 1,435,952 | 1,892,446 | 190 uaeth |
| update + 20 packets received | the other chain | 1,639,549 | 2,462,376 | 247 stake |
| update + 20 acknowledgements | Aether | 758,010 | 1,011,121 | 102 uaeth |
| update + 20 acknowledgements | the other chain | 651,793 | 980,772 | 99 stake |

An update on Aether costs about 105,000 gas more than on the other chain
because the relayer's ML-DSA-44 signature and key make the transaction
about 3.6 KB larger (10 gas a byte) and cost more to verify.

## How it grows with the followed chain's validator set

A client update carries the followed chain's validator set twice and one
commit signature per validator. `relayer/updategas` measures that on
in-process chains (`go test ./relayer/updategas -v`):

| Validators | Header bytes | Gas used |
| --- | --- | --- |
| 1 | 842 | 79,938 |
| 6 | 2,037 | 92,488 |
| 20 | 5,230 | 123,985 |
| 60 | 14,350 | 215,415 |
| 100 | 23,471 | 307,232 |

About 2,300 gas a validator, linear (the test holds every sample to the
line within 5%). Read off the line, a client of a 150-validator chain
adds about 342,000 gas over a one-validator one and a 180-validator
chain about 411,000.

## What that means for aether-1's paths

| Relayer | Follows | Update alone, gas used (estimate) | Limit signed | Fee per update |
| --- | --- | --- | --- | --- |
| inbound, Osmosis onto Aether | Osmosis, ~150 validators | ~545,000 | ~780,000 | ~78 uaeth |
| inbound, Injective onto Aether | Injective, ~60 validators | ~340,000 | ~480,000 | ~48 uaeth |
| outbound, Aether onto Osmosis | Aether, 6 validators | ~110,000 | ~165,000 | ~0.008 OSMO at 0.05 uosmo |
| outbound, Aether onto Injective | Aether, 6 validators | ~110,000 | ~165,000 | ~0.00003 INJ at 160,000,000 inj |

These are estimates from the two tables above; Osmosis and Injective
run their own fee and ante code, so their real figures can be higher
(an Injective update cost about 0.00006 INJ on 2026-12-19, a limit of
about 375,000).

- **`--max-gas 10,000,000`**: the largest transaction a relayer builds,
  an update of a 150-validator chain with 20 packets, uses about
  2,000,000 gas and is signed for under 3,000,000. The ceiling leaves
  more than three times that, and caps what one lying simulation can
  cost at 0.001 AETH on Aether, 0.5 OSMO at 0.05 uosmo, or 0.0016 INJ
  at 160,000,000 inj. 5,000,000 would also carry everything measured
  here; there is no reason found to go lower or higher.
- **`--fee-reserve-updates 72`**: with the default hourly refresh that is
  three days of client upkeep held back: about 0.006 AETH on Aether,
  0.6 OSMO on Osmosis, 0.005 INJ on Injective at the fees above. A
  relayer key holding less than that relays no packets (healthz 503
  with `low_balance`), so a key should be funded well above it.

## Checking against the live relayers

From this change on, each landed transaction is logged:

```
landed: 1 message(s), gas limit 146686, fee 15stake
```

One message is a client update alone. The gas limit is the node's
simulation times `--gas-adjustment` (1.5 outbound, 1.3 inbound); gas
used is a little under limit ÷ adjustment. `/healthz` reports the
signer's `balance` and `low_balance`.
