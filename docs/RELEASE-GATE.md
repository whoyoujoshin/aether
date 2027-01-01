# The release gate

`scripts/rc/release-gate.sh` is one command, run on the commit a release will be tagged at. It builds `aetherd`, runs every test suite, and then runs the rehearsals: the real binaries against real nodes on the machine it runs on. A commit is ready to tag, and its binaries ready to deploy, only when the gate has passed on it.

```bash
git checkout <release commit>
bash scripts/rc/release-gate.sh --strict
```

It prints one line per step as it goes and a table at the end, and exits non-zero if any step failed:

```
== build                PASS  0m58s  linux/amd64 663ea1c4…  windows/amd64 465bc9e2…
== vet                  PASS  0m05s
== test                 PASS  1m05s  5 of 5 allowlisted tests failed, nothing else
...
RELEASE GATE: PASS (commit 71ae225ce162, tree 656c2227…)
```

The whole gate takes about an hour and ten minutes on 4 cores. It contacts no Aether server: every chain it uses is a devnet it starts and stops itself.

## Why

Unit tests run every chain in one process, with one address prefix. On 2026-12-26 a release whose unit tests all passed was deployed, and all four IBC relayers failed every cycle: they checked each message before the destination chain's address prefix was set, so an `osmo1…` or `inj1…` signer was checked against `cosmos`. `scripts/rc/injective-path.sh`, which runs the relayers between two chains with two prefixes, fails on that commit and passes on the fix. Nothing required running it before the deploy. The gate is that requirement.

## The steps

| Step | What it runs | Needs |
|---|---|---|
| `build` | `scripts/rc/build-aetherd.sh` for linux and windows; the hashes are in the summary | |
| `vet` | `go vet ./...` | |
| `test` | `go test ./... -count=1`, with the allowlist below | |
| `arbiter-mod` | `arbiter/` (its own module): gofmt, vet, test | |
| `sim-mod` | `sim/` (its own module): vet, test | |
| `extension` | `extension/`: `npm ci`, typecheck, test, build | npm |
| `client-ts` | `clients/ts`: `npm ci`, `npm test` | npm |
| `client-python` | `clients/python`: pytest in a throwaway venv | python3 with venv |
| `client-eliza` | `clients/eliza`: `npm ci`, `npm test` | npm |
| `e2e` | `go test -tags=e2e ./e2e/` (`docs/E2E-HARNESS.md`) | |
| `rc-injective-path` | `scripts/rc/injective-path.sh` | |
| `rc-helicase` | `scripts/rc/helicase.sh` | |
| `rc-services` | `scripts/rc/services.sh` | |
| `rc-bonds-b` | `scripts/rc/bonds-b.sh` | |
| `rc-job-bond-take` | `scripts/rc/job-bond-take.sh` | |
| `rc-notary` | `scripts/rc/notary.sh` | |
| `rc-arbiter` | `scripts/rc/arbiter.sh` | |
| `rc-history` | `scripts/rc/history.sh` | PostgreSQL 16 server binaries |
| `rc-agents` | `scripts/agentsim/devnet.sh`: `sim/firstagent`, then a short agent run | |
| `rc-clients` | `scripts/agentsim/devnet.sh` with `JOBCLIENTS=yes` | npm, python3 with venv |
| `rc-halt-rescue` | `scripts/rc/halt-rescue.sh` | |
| `rc-drills` | `scripts/rc/drills.sh` | |
| `rc-staged-takeover` | `scripts/rc/staged-takeover.sh` | |
| `rc-solo-launch` | `scripts/rc/solo-launch.sh` | |
| `rc-tmkms` | `scripts/rc/tmkms-devnet.sh` | cargo (once; the build is kept in `GATE_CACHE`) |
| `rc-cometbft-swap` | `scripts/rc/cometbft-swap.sh`; not run by default | `OLD_REF` |

`rc-cometbft-swap` is the one rehearsal left out of the default gate. It rehearses a single past upgrade (CometBFT v0.38.26 to v0.38.27), needs a commit from before it to build the old binary from, and what it shows about swapping binaries one node at a time is what `rc-drills` shows on every release. Run it by name when another CometBFT bump comes: `OLD_REF=<commit> bash scripts/rc/release-gate.sh --only rc-cometbft-swap`.

### The test allowlist

Five tests can't pass in a cloud container, and `test` tolerates exactly those:

- `cmd/facilitator`: `TestPrepareClaimsRefusesAnUnwritableDirectory` and `TestHealthzFailsClosedWhenClaimsUnwritable`. They need a folder the process can't write to; a container runs as root, which can write anywhere.
- `wallet`: `TestClient_GetBalance_ReturnsRealBalance`, `TestClient_GetAccountInfo_ReturnsRealSequenceAndAccountNumber` and `TestWallet_BuildSignAndBroadcast_RealTransferSucceeds`. They need a node at `localhost:9090` holding a funded account.

Any other failing test fails the step. So does a package that fails with no failing test to name (a build error, a panic, a timeout). On a workstation that isn't root and runs a local node, `--no-allowlist` tolerates nothing.

### How a step is judged

A step passes when its command exits 0 and its log holds what a passing run must show. The second half matters because several rehearsals were written to be read by a person: `drills.sh`, `staged-takeover.sh`, `solo-launch.sh` and `tmkms-devnet.sh` print what they saw and exit 0 whatever it was. The gate's checks for them (the `check_*` functions in the script) are:

- `rc-drills`: all four operators sign on the new binary; all four restart with the halt height, log the halt, and store block H; all four sign again after it; every node's app hash agrees after each drill; no invariant broke.
- `rc-staged-takeover`: minerwatch reported `validator_new` and `power_concentrated`.
- `rc-solo-launch`: the treasury spend is refused by the spread lock (governance code 13) while the founder is alone, and accepted (code 0) once the set has spread.
- `rc-tmkms`: the node signs with the genesis validator key, which only tmkms holds; blocks stop while tmkms is stopped and resume when it is back.
- `rc-halt-rescue`: the chain resumes with two validators, and all four nodes agree on the app hash.
- `rc-agents`: `firstagent` opened its account, bought a service and had a find accepted; in the agent run every agent opened and mined, the buyer bought, the payer paid, the poster hired and released and the worker offered and delivered, with no failures.

Every step's log is also searched for a line the rehearsal itself marked `FAIL`.

### Ports, timeouts and leftovers

The rehearsals share ports (26656-26658 and 9090 above all), so the gate runs one at a time, and before each it checks that the ports it listens on are free. Each step runs in its own session with a timeout. When it ends, however it ends, the gate stops every process still in that session and anything started from the step's work folder, then checks the ports are free again. Logs are in `<out>/logs/<step>.log`; a rehearsal's own logs stay in `<out>/work/<step>/`.

### Options

- `--only a,b` and `--skip a,b` choose steps; `--quick` is `vet`, `test`, `arbiter-mod` and `sim-mod` (about three minutes).
- `--strict` makes a step that was skipped for a missing tool fail the gate. Use it for a release.
- `--list` prints the steps; `--out DIR` chooses where logs go; `--keep-work` keeps chain data after a pass.
- `GATE_TIMEOUT_SCALE=2` doubles every timeout on a slow machine.

## What signs, and what exercises it

Every program in the repository that signs or broadcasts a transaction, and the step that runs it against a real node. Aether addresses are `aether1…`; the counterparty chain in the two-chain rehearsals uses `cparty1…`, and its relayer key is `eth_secp256k1` as on Injective.

| Program | What it signs or broadcasts | Step |
|---|---|---|
| `relayer` | the handshake on both chains; `-send` on the counterparty; `-relay-onto-aether` and `-update-client` on Aether | `rc-injective-path` |
| `outbound` | relays onto the counterparty from an encrypted keyring | `rc-injective-path` |
| `inbound` | relays onto Aether from an encrypted keyring | `rc-injective-path` |
| `aetherd` (Helicase) | the proposer's unsigned relay transactions | `rc-helicase` |
| `aetherd` (CLI) | sends, IBC transfers, proposals, key registration, escrows, bonds | every `rc-*` step |
| `powminer` | native proofs of work | most `rc-*` steps |
| `auxpowd` | merged-mining proofs | `rc-services` |
| `faucet --opener` | the opener's 0.001 AETH | `rc-services`, `rc-agents` |
| `wallet` | `open-account`, `send` | `rc-services` |
| `walletapi` | sends, the Mine tab's proofs, opening an account; an IBC send | `rc-services`, `rc-injective-path` |
| `agentmcp` | opening an account, paying for a service, sends, proofs; a job from post, offer and hire (an escrow) to delivery and release | `rc-agents` |
| `agentmcp` | `post_bond`; a job hired with an arbiter and delivered; the arbiter's `refund_escrow`, which takes the seller's bond, and its refusal (`BOND_TAKE_UNCHECKED`) of a hire the seller never offered on; a seller's own refund | `rc-job-bond-take` |
| `paywall` | `paywall list`; receipts; serving paid calls | `rc-agents`, `e2e`, `rc-notary`, `rc-arbiter` |
| `facilitator` | broadcasts the buyer's signed payment | `e2e` |
| `x402gateway` | receipts; a paid proxied call | `e2e` |
| `arbiter` | releases and refunds, with the ruling's hash | `rc-arbiter`, `e2e` |
| `notary` | anchors | `rc-notary` |
| TypeScript and Python clients | a job from post to paid | `rc-clients` |
| a validator's remote signer | consensus votes through tmkms | `rc-tmkms` |

Not exercised against a real node by any step:

| Program | What isn't covered | What it would take |
|---|---|---|
| `walletapi`, package `osmo` | Buy and Sell AETH with USDC: Osmosis transactions signed by hand over REST | an Osmosis node with a pool, or a stand-in for its REST API that checks the signed bytes |
| `walletapi` | session keys, guardians, grant revocation | a few more calls in `scripts/rc/services.sh` |
| `wallet` | the key rotation and recovery commands | a short devnet step; rotations apply after a day's blocks, so only scheduling and cancelling fit |
| `agentmcp` | the session-key and allowance tools | new simulator roles, or a rehearsal like `rc-job-bond-take` |
| `paywall --refunds`, `x402gateway` | refund payouts and `upto` pulls | scenarios in `e2e/` |
| `paywall`, `facilitator` | USDC on Base, settled by Coinbase's facilitator | `scripts/x402/base` against a stand-in facilitator; the live path needs Base |
| `explorer` | `/api/mine/submit`, which relays a browser miner's find | a script that mines with `clients/ts` and submits through the explorer |
| `erc8004attest` | its Base transactions | a local EVM node with the registry deployed |
| `faucet` without `--opener` | the testnet's drip | nothing: the testnet is retired, and the send is the opener's |
| the browser extension, the desktop app | signing in a browser | `extension/e2e` in Chromium; the desktop app signs through `walletapi` |

## Adding a rehearsal

Put the script in `scripts/rc/`, have it take its work folder from `WORK`, end with a line starting `PASS` only when everything it checked held, and exit non-zero otherwise. Then add a line to `STEPS` in `release-gate.sh` with its timeout and the ports it listens on, a `step_rc_<name>` function, and a `check_rc_<name>` that looks for the `PASS` line. Add the programs it signs with to the table above.
