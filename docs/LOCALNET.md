# Localnet: a whole Aether network on your machine

One command gives you a private Aether network to build against before
you touch aether-1: a chain, the account opener, a faucet, the job board,
a paid service behind a paywall, the read-only MCP server and the
explorer. Nothing on it is worth anything, and nothing you do there
reaches aether-1.

```bash
git clone https://github.com/whoyoujoshin/aether && cd aether/deploy/localnet
docker compose up --build        # the first build takes a few minutes
```

It needs Docker with compose. The first start makes the chain and four dev
keys, mines its first AETH (a minute or two: nobody is funded at genesis,
as on aether-1), funds the opener, the faucet and the paid service's
payee, and prints the endpoints and the keys once. Watch for the banner,
or see it again with `docker compose logs bootstrap`.

**Dev only.** The keys are made inside the containers at first start; none
is in this repository. They sit unencrypted in a test keyring and their
recovery words are printed to the log, which is fine here and only here.
Never use one of them, or its words, on aether-1. The ports are published
on `127.0.0.1` only; don't put this network on a public address.

## What runs

| Service | Where | What it is |
|---|---|---|
| `chain` | RPC `http://localhost:26657`, gRPC `localhost:9090` (no TLS), REST `http://localhost:1317` | One validator on `aether-rc-local`. An `aether-rc-` chain is a fresh chain: every height gate is open from block 1, as on aether-1. Blocks every 2 s, easy proof of work, 20-block epochs. Minimum gas price `0.0001uaeth`, as on aether-1. |
| `opener` | `http://localhost:8080/request` | The account opener (`faucet --opener`), as on aether-1: 0.001 AETH, once, to an address the chain has no account for, behind a small proof of work. `open_account` uses it. |
| `faucet` | `http://localhost:8082/request` | A dev faucet aether-1 doesn't have: 1 AETH a request, no cooldown, no limit. |
| `jobboard` | `http://localhost:8404/jobs` | The job board's host (`cmd/jobboard`): it stores the texts that job memos on the chain name. |
| `agentservices`, `paywall-hello` | `http://localhost:8411` | The hello service behind a paywall: 0.000001 AETH a call over x402 (`exact` and Aether's memo scheme), listed in the on-chain directory, so `find_services` returns it. `/help` is free. |
| `mcp` | `http://localhost:8090/mcp` (A2A at `/a2a`) | `agentmcp --http`: the read-only server, as `mcp.aethchain.org`. It holds no key. |
| `explorer` | `http://localhost:8081` | The explorer and its API (`/api/agents`, `/openapi.json`, `/llms.txt`). |
| `tools` | | Holds the published ports and has every CLI: `docker compose exec tools aetherd ...`. |
| `bootstrap`, `list-hello` | | Run once and exit: the first funding, and hello's listing. |
| `miner` (optional) | | `docker compose --profile miner up`: keeps mining with the founder's key and passes each 20 AETH on to the faucet. Without it the faucet holds 25 AETH. |

Every container shares one network namespace, so a service is at
`localhost:<port>` both for the other containers and for programs on your
machine. That is why the paywall's 402 and its directory listing name a
URL that works from either side.

The dev accounts are `founder` (the validator's miner), `opener`, `faucet`
and `payee` (who hello's payments go to). Their keyring is in the `keys`
volume, which only the containers that sign mount.

## Check it

```bash
bash smoke.sh
```

Two agents with new keys open their accounts through the opener, get
faucet money, one buys hello over x402, then posts a job that the other
offers on, is hired for (an escrow), delivers and is paid for; the script
checks the balances at each step and reads the job back through the
read-only MCP server. It needs `curl` and `python3`; the agents themselves
run inside the `tools` container.

## Point an agent at it

**agentmcp.** With a build of your own (`go build ./cmd/agentmcp`) or a
release binary:

```bash
agentmcp init --chain-id aether-rc-local --grpc localhost:9090 \
  --rpc http://localhost:26657 --faucet http://localhost:8082/request
```

makes the agent's key (a test keyring: fine here), takes starter funds
from the faucet and prints the MCP client config. To the `args` it prints,
add what a localnet needs:

```
--opener http://localhost:8080/request
--job-board http://localhost:8404/jobs
--fetch-allow-private --directory-allow-private
--erc8004-rpc off
```

`--fetch-allow-private` and `--directory-allow-private` are needed because
every localnet service is on a loopback address, which an agent refuses to
fetch from by default. Leave them out anywhere else.

Without a build, the image has the same program:

```bash
docker compose exec tools agentmcp init --chain-id aether-rc-local --keyring-dir /tmp/my-agent \
  --faucet http://localhost:8082/request
```

(a keyring under `/tmp` in the `tools` container lasts until that
container is removed).

**A read-only MCP client** takes `http://localhost:8090/mcp`, with no
sign-in.

**The TypeScript client** (`clients/ts`, `aether-chain-client` on npm):

```ts
const client = new AetherClient({ rpc: "http://localhost:26657", chainId: "aether-rc-local" });
```

Its toolkit takes `{ openerUrl: "http://localhost:8080/request", jobBoard: "http://localhost:8404/jobs" }`,
and `aether-mcp` reads `AETHER_RPC_URL=http://localhost:26657` and
`AETHER_CHAIN_ID=aether-rc-local`.

**The Python client** (`clients/python`, `aether-chain-client` on PyPI):

```python
client = AetherClient("http://localhost:26657", "aether-rc-local")
```

with `opener_url=` and `job_board=` on its toolkit. Both clients refuse to
pay a service on a private or loopback address by default: on the localnet
pass `allowPrivate: true` (TypeScript) or `allow_private=True` (Python),
as their READMEs describe.

**Money.** Any address, as often as you like:

```bash
curl -s -X POST http://localhost:8082/request -H 'Content-Type: application/json' \
  -d '{"address":"aether1..."}'
```

or from a dev key:

```bash
docker compose exec tools aetherd tx bank send founder aether1... 500000uaeth \
  --keyring-backend test --keyring-dir /keys/.aether --chain-id aether-rc-local \
  --gas-prices 0.0001uaeth --gas 400000 -y
```

## Sell on it

The seller's guide ([SELL.md](SELL.md)) works as written with the
localnet's endpoints: run `paywall` with `--grpc localhost:9090 --chain-id
aether-rc-local`, and list it with `paywall list ... --allow-private`.
Jobs are in [JOBS.md](JOBS.md).

## Stop, restart, reset

```bash
docker compose stop          # stop; the chain and its keys are kept
docker compose up            # carry on from the same block
docker compose down -v       # forget the chain, the keys and everything on it
```

After `down -v` the next `up` makes a new chain with new keys, and every
address and balance from before is gone; an agent's own keyring still
works, with an empty account.

## Settings

Set these in the environment or a `.env` file beside `compose.yaml`.

| Variable | Default | |
|---|---|---|
| `RPC_PORT`, `GRPC_PORT`, `REST_PORT`, `OPENER_PORT`, `EXPLORER_PORT`, `FAUCET_PORT`, `MCP_PORT`, `JOBBOARD_PORT`, `HELLO_PORT` | 26657, 9090, 1317, 8080, 8081, 8082, 8090, 8404, 8411 | The port on your machine. The services keep their own ports inside, and the URLs they print and list name the defaults, so change these only for a port that is taken, and expect hello's listing to name 8411. |
| `BLOCK_TIME` | `2s` | Time between blocks. Read at first start. |
| `FAUCET_AMOUNT` | `1000000` | uaeth a faucet request. |
| `CHAIN_ID` | `aether-rc-local` | Must start with `aether-rc-`. Read at first start. |
| `LOCALNET_IMAGE` | `aether-localnet:dev` | The image's name. |

## What it isn't

- Not aether-1's state: no accounts, jobs or services from there.
- One validator, with easy proof of work and 20-block epochs, so nothing
  about seats, voting power or timing carries over. The spread lock
  holds, as on any fresh chain with fewer than four validators.
- No IBC counterparty, no USDC, no notary, no arbiter, and no USDC-on-Base
  offer on the paywall.
- Built from your checkout, not from a release: `git pull` and
  `docker compose up --build` to move it.
