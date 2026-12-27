# Aether Pay end to end

Runs the real desktop app (`desktop/main.js`, its preload, the window in
`web/aether-pay-desktop.html` and the `walletapi` it starts) under
Playwright and Xvfb, against a one-validator `aether-rc-pay` devnet and a
stand-in for an Osmosis REST node that can be told to lie. Everything
listens on localhost; nothing here contacts aether-1, Osmosis or any other
network, and the window is started resolving no host name but localhost.

What it checks (audit pass 3):

- **WAL-1** `wal12.js`: the minimum the Buy and Sell screens show is the
  `token_out_min_amount` in the transaction the stand-in receives; an
  estimate that falls under it between display and confirm is a 409 and
  nothing is broadcast; with no usable estimate the window has no floor
  and the button stays off; walletapi answers 400 to a trade without one.
- **WAL-2** `wal12.js`: a base fee, simulated gas or USDC spot price that
  works out over the ceilings (2 OSMO, 1 USDC, 20,000,000 gas) is refused
  before anything is signed, and the window says why.
- **WAL-3** `wal3.js`: with the window open and its timers polling, the
  wallet locks after one lock period; real clicks and keys keep it open;
  the activity route unlocks nothing.

## Pieces

| File | What it is |
|---|---|
| `devnet.sh` | the devnet: RPC 37657, gRPC 37090, a funded `miner` key (`devnet.sh fund <address> <uaeth>`) |
| `standin/` | the Osmosis stand-in (Go): the REST calls package `osmo` makes, a record of every broadcast with the swap minimum and fee it carried, and `/_ctl` to set the estimate, base fee, simulated gas and spot price |
| `walletapi-shim.sh` | goes where `main.js` expects `walletapi`: starts the real one with the devnet's chain ID, the stand-in as Osmosis and, if asked, a short `--lock-after` |
| `lib.js` | starts the app with Playwright's `_electron` and drives first run (password, account) |
| `wal12.js`, `wal3.js` | the checks |

`main.js` gives walletapi a fixed command line (`--network mainnet`,
port 8090, no Osmosis or lock flags), and the window's shortest auto-lock
is 5 minutes, so the shim is how the app is pointed at the devnet and
given a one-minute lock. `MODE=ui5 wal3.js` uses the window's own
"5 min" setting instead. The window always calls `localhost:8090`: run
one copy at a time, or each in its own network namespace
(`unshare -n`, which also guarantees nothing leaves the machine).

## Running

```sh
cd desktop && npm ci && cd ..
WORK=/tmp/aether-pay-e2e; mkdir -p $WORK/bin
go build -o $WORK/bin/ ./cmd/rcgenesis ./cmd/powminer ./desktop/e2e/standin
CGO_ENABLED=0 go build -trimpath -o $WORK/bin/walletapi ./cmd/walletapi
scripts/rc/build-aetherd.sh   # or any aetherd of this commit
mkdir -p desktop/resources/linux-x64
cp desktop/e2e/walletapi-shim.sh desktop/resources/linux-x64/walletapi

$WORK/bin/standin --listen 127.0.0.1:37317 --record $WORK/broadcasts.jsonl &
AETHERD=dist/rc/aetherd-linux-amd64 BIN=$WORK/bin WORK=$WORK/devnet desktop/e2e/devnet.sh

export E2E_WALLETAPI=$WORK/bin/walletapi E2E_DATA=$WORK/data E2E_SHOTS=$WORK/shots
mkdir -p $E2E_SHOTS
E2E_LOG=$WORK/wal3.log xvfb-run -a node desktop/e2e/wal3.js      # about 6 minutes
# fund the account wal3.js made (its address is in the log) before selling:
AETHERD=dist/rc/aetherd-linux-amd64 BIN=$WORK/bin WORK=$WORK/devnet desktop/e2e/devnet.sh fund <aether1…> 12000000
E2E_LOG=$WORK/wal12.log E2E_OUT=$WORK/wal12.json xvfb-run -a node desktop/e2e/wal12.js
```

`playwright` must be resolvable by Node (`NODE_PATH` if it is installed
globally). To compare with another commit, check it out elsewhere, build
its walletapi, put the shim in its `desktop/resources/linux-x64/`, link
`desktop/node_modules` and pass `E2E_DESKTOP=<that>/desktop`
(`MODE=poll wal3.js`, `PREFIX=1 wal12.js`).

## What the devnet can't show

Sell from an Aether account starts with a transfer over `channel-0`. This
devnet is one chain with no channel, so that transfer is refused in its
block and the sale stops there; the sale's swap is exercised through
"Sell waiting AETH", which sells AETH already in the Osmosis account. A
buy's AETH "arrives" when the stand-in drops the packet's commitment:
nothing is relayed to the devnet.
