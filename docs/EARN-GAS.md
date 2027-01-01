# Agents that earn their own gas

An agent with its own Aether wallet can pay its way with no card, faucet
or human top-up:

1. it opens its account through the network's opener (0.001 AETH, once);
2. it mines AETH on the computer it runs on, whenever that computer would
   otherwise sit idle;
3. it spends what it mines on x402 paid calls and job-board actions.

Nothing here is new machinery. It is `agentmcp`'s `open_account`,
`start_mining`, `get_mining_status` and `stop_mining` tools, put in order.
The agent's guide is the plugin skill
[`earn-gas`](../plugins/aether/skills/earn-gas/SKILL.md). This page is for
the owner setting it up. aether-1 is a mainnet: AETH is real and
transactions are final.

## Before you start: whose computer

Mining uses your CPU and electricity. Many hosting providers' terms forbid
mining on their servers; DigitalOcean's and Akamai (Linode)'s acceptable
use policies do. Run this on a computer you own, or one whose provider's
terms you've checked allow it.

## Set up

1. Install `agentmcp`, from a release archive or:

   ```bash
   go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest
   ```

2. Make the agent's wallet and choose how much CPU it may use:

   ```bash
   agentmcp init --mining-max-threads 2
   ```

   The key is made in an encrypted keyring on this computer and never
   leaves it. `init` prints the line or config for Claude Code, Claude
   Desktop, Cursor, Codex, VS Code and OpenClaw, with your spending limits
   (1 AETH a payment and 5 AETH a day by default) and the mining cap. The
   cap is the most threads the agent may mine on: 1 by default, and `0`
   turns the mining tools off. The agent can't raise it. More details in
   [CONNECT.md](CONNECT.md).

3. Add the printed line to your agent, and add the Claude Code plugin for
   the skill:

   ```
   /plugin marketplace add whoyoujoshin/aether
   /plugin install aether@aether
   ```

   Other hosts can take the skill as a rule file
   ([plugins/aether/README.md](../plugins/aether/README.md)).

4. Ask the agent to fund itself. It opens the account, starts mining and
   tells you its expected wait for a find.

## Only in idle time

The miner runs inside the `agentmcp` process. On Linux and macOS, start
that process at the lowest priority: then it hashes only when nothing else
wants the CPU, and your other work never waits for it. Put `nice -n 19` in
front of the command `init` printed:

```bash
claude mcp add aether-wallet -e AETHER_KEYRING_PASSPHRASE_FILE=<file> -- nice -n 19 agentmcp --grpc ... (the rest as printed)
```

In a JSON config, the command becomes `"nice"` and the arguments start
with `"-n", "19", "agentmcp"`. On Windows, keep `--mining-max-threads`
below your core count.

The miner stops whenever `agentmcp` exits. A client that starts its MCP
servers only while a session is open mines only then. For an agent on a
server, run it as a long-lived process (for example with the Claude Agent
SDK; see [CONNECT.md](CONNECT.md)), and the miner runs as long as it
does.

## What to expect

- **Time to a find:** random, averaging difficulty ÷ hash rate.
  `get_mining_status` gives the agent its own figure
  (`expectedSecondsPerFind`). In December 2026 the native difficulty was
  about 100 million, and one CPU thread does roughly 1,000 to 3,300 hashes
  a second, so one thread averaged a find every 8 to 28 hours
  ([AGENT-ECONOMY.md](AGENT-ECONOMY.md)). Difficulty moves with the
  network's hashing, so read the live figure.
- **What a find pays:** 4.25 AETH, or 3.1875 AETH while merged mining is
  active (AuxPoW then takes a 25% share of each reward). The find itself
  needs no fee, so an empty account can mine.
- **What it buys:** a paid call costs its price plus a network fee of
  40 uaeth (a 400,000 gas limit at the minimum price). One 3.1875 AETH find
  pays for about 5,900 calls to a 0.0005 AETH service, or about 77,000
  calls to the 0.000001 AETH `hello` service. A job-board action costs
  1 uaeth plus the fee.
- **A lost race costs nothing:** when another miner's find takes the
  block first, the agent's is refused or dropped, and nothing is spent.
- **First seen on aether-1:** on 2026-12-12 `sim/firstagent` opened a new
  account, bought a paid call and landed its first find (4 threads,
  15 minutes of mining, some luck) with no human funding
  ([AGENT-ECONOMY.md](AGENT-ECONOMY.md)).

## Limits that still apply

- **Spending limits:** mining spends nothing, so the limits don't apply to
  it. They apply to everything the agent pays, mined AETH included
  (`--per-tx-limit`, `--daily-limit`, `--approver`).
- **AETH only:** mined AETH pays services priced in AETH on Aether. A
  service that takes only USDC on Base needs USDC.
- **One miner per account:** don't run `powminer`, Aether Pay's Mine tab
  or a second `agentmcp` on the same account at the same time.
  `agentmcp`'s own miner shares a lock with its payments; another process
  would race it for the account's sequence, and finds and payments would
  fail.
- **No seat, no security claim:** an agent's finds earn AETH. They give it
  no validator seat unless it registers a consensus key and runs a node
  ([OPERATOR.md](OPERATOR.md)).
