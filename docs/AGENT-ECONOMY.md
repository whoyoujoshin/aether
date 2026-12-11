# Agents that fund themselves

An AI agent can use Aether with nothing given to it: no AETH from a
person, no faucet, no exchange, no sign-up. It opens its own account
through the network's account opener, then earns AETH by mining, the way
anyone earns it, and spends what it earned on paid services or pays other
agents. Proof of work makes that possible: the only thing a miner has to
bring is CPU time.

This page covers the tools that do it (agentmcp) and the simulator that
runs a population of such agents on a devnet (`cmd/agentsim`), with what
the runs found.

## The tools (agentmcp)

| Tool | What it does |
|---|---|
| `open_account` | Asks the network's account opener (`cmd/faucet --opener`, package `opener`) to open the agent's own address: 0.001 AETH, once, only for an address the chain has never seen, after a small proof of work the server solves. `already_open` if the chain has the account. |
| `start_mining` | Mines native scrypt for the agent's own account in the background (package `miner/session`, the same miner as Aether Pay's Mine tab). Finds go to the chain fee-free; each accepted one pays the account the miner's share of the block reward. |
| `get_mining_status` | Whether it runs, the hash rate, the difficulty, the average wait for a find at this rate, and each recent find with what became of it. |
| `stop_mining` | Stops it; a find already on its way still lands. |

The owner decides how much CPU: `--mining-max-threads` (1 by default; 0
turns the mining tools off). Mining spends nothing, so the spending
limits don't apply to it. `--opener` names the opener (the network's by
default: `https://open.aethchain.org/request` on aether-1; `off` turns
`open_account` off).

The miner and the payment tools sign from one account, so they share its
sequence: the miner signs under the same lock as every payment, at the
sequence the payment tools would pick next, and they count its
submissions (`minerSequence` in `cmd/agentmcp/state.go`). Before that, an
agent mining and paying at once lost finds and payments to "account
sequence mismatch" (the first simulator run, below).

### On aether-1

- **How long to the first find:** difficulty is about 100 million
  (December 2026), so one CPU thread (about 1,000–3,300 hashes a second)
  averages one find in roughly 8 to 28 hours, and a find pays 4.25 AETH.
  `get_mining_status` gives the agent its own estimate
  (`expectedSecondsPerFind`).
- **The opener's limits:** it opens each address once, and by default
  (`--caller-limit 20`, `--caller-window-minutes 60`) one caller, by IP,
  may open 20 addresses an hour. Many agents behind one IP share that.
- **Mining earns no seat by itself.** A validator seat needs a node and a
  registered consensus key (docs/OPERATOR.md); an agent's miner earns
  rewards only, and its work doesn't count toward anyone's seat.
- **Providers' terms:** most cloud providers forbid mining without
  permission. An agent mines on the machine its owner runs it on.

## The simulator (`cmd/agentsim`)

`scripts/agentsim/devnet.sh` starts a one-validator `aether-rc-sim`
chain (difficulty 20,000, 2 s blocks), a funded account opener, the five
AETH paid services behind their paywalls and listed in the on-chain
directory, then `cmd/agentsim`. Each agent is its own agentmcp process,
driven over MCP by a scripted policy, starting from an empty keyring:

| Role | Policy |
|---|---|
| `miner` | open the account, mine, never spend |
| `buyer` | mine; once it holds `--budget`, buy a random listed service at its listed price (`fetch_paid` with `maxAmount` = the listed price), at most once per `--spend-every` |
| `payer` | mine; once it holds `--budget`, pay another agent 1,000–10,000 uaeth and wait for it to confirm |

It writes every tool call, every find and what became of it, and a
balance sample every 15 s to `results.json`, and prints a summary.

```bash
scripts/agentsim/devnet.sh                                    # miner=1,buyer=2,payer=2 for 10m
ROLES=miner=2,buyer=3,payer=3 DURATION=20m scripts/agentsim/devnet.sh
```

The opener runs with `--caller-limit 0` there, since every agent calls
from 127.0.0.1; everything else is as on aether-1.

## What the runs found

### Run 1: one buyer, 4 minutes (2026-12-11)

From an empty keyring the agent's account was open after 3 s and its
first find accepted after 13 s; 39 of 52 finds were accepted and it
bought 8 services at their listed prices. But 3 finds and 2 purchases
were refused with "account sequence mismatch": the miner and the payment
tools each counted the account's sequences on their own, so whichever
signed second reused one already taken. On aether-1 a lost find can be
hours of an agent's CPU. Fixed by the shared sequence above.

### Run 2: a buyer and a payer, 5 minutes, after the fix (2026-12-11)

Both opened in 3 s and had a first accepted find at 13 s. Each mined
throughout while it spent: the buyer bought 12 services at their listed
prices (4,005 uaeth), the payer paid the buyer 12 times (51,386 uaeth),
every one confirmed. 72 of 136 finds were accepted; none was refused for
its sequence. The ones that weren't accepted lost the race for their
block (17 × "another miner's find took this block": the chain takes one
native submission a block, so two miners on the same tip compete), were
already submitted (4), or were replaced by a newer find while another
was on its way (2).

| agent | opened (s) | first find (s) | finds | accepted | purchases | payments | spent (uaeth) | received (uaeth) |
|---|---|---|---|---|---|---|---|---|
| buyer-1 | 3 | 13 | 78 | 32 | 12 | 0 | 4,005 | 51,386 |
| payer-1 | 3 | 13 | 58 | 40 | 0 | 12 | 51,386 | 0 |

The opener spent 0.002 AETH on the two accounts; together they mined
306 AETH. On a devnet at difficulty 20,000 that's what one thread earns
in minutes; on aether-1 at ~100 million, a find takes a thread hours.

### Run 3: six agents, 15 minutes (2026-12-11)

Two of each role, 1 thread each, on a 4-core machine that also ran the
node. All six opened within 4 s; first finds came at 14–84 s. 307 of
651 finds were accepted (1,305 AETH), the buyers made 70 purchases and
the payers 72 payments; one purchase failed on the MCP connection
(TRANSPORT), and nothing was refused for its sequence.

The chain takes one native submission a block, and at this devnet's
difficulty most blocks had several finds racing for them: 178 finds lost
("another miner's find took this block"). Who lost was not random:

| agent | address (sorted) | finds | accepted | rate | races lost |
|---|---|---|---|---|---|
| buyer-1 | `aether13eexspa…` | 83 | 30 | 36% | 43 |
| miner-2 | `aether19k04tve…` | 94 | 30 | 32% | 51 |
| miner-1 | `aether1k78pfg0…` | 129 | 43 | 33% | 41 |
| buyer-2 | `aether1mkvnx0s…` | 133 | 53 | 40% | 25 |
| payer-1 | `aether1w80stzf…` | 124 | 75 | 60% | 14 |
| payer-2 | `aether1xpw898a…` | 88 | 76 | 86% | 4 |

**Finding: a contested block goes to the miner whose address sorts
last.** Every lone native find has the same mempool priority
(`MiningPriority`, `app/tipping.go`), and the SDK's priority mempool
breaks a tie in priority by comparing the senders' addresses as strings
(`skiplistComparable` in `types/mempool/priority_nonce.go`, SDK
v0.50.14). So when two finds wait for the same block, the proposer puts
the one from the later address first, it is accepted, and the other is
refused. Nothing about the work decides it.

What that means on aether-1:

- **It is grindable.** An address is a hash of a public key, so a miner
  can make keys until one's address starts `aether1z…` (about 32 tries a
  character) and then win every contested block it is in.
- **How much it matters depends on how often blocks are contested.** At
  aether-1's pace (about one find a minute, 5 s blocks) a find has
  roughly a one-in-twelve chance of sharing its block with another
  miner's, so the edge is a few percent of finds today; it grows as more
  miners join, and every accepted find is seat work as well as reward.
- **It is proposer-side, not consensus.** Which find wins is decided by
  the order the proposer's mempool hands transactions to
  `PrepareProposal`, so a fix needs no height, only a release that the
  proposers run (today vencibo's node proposes most blocks).

**Fixed (proposer-side, `app/fair_finds.go`):** when several lone native
finds wait for one block, the proposer keeps only the one with the
lowest scrypt hash, the luckiest work, which nobody can choose except by
hashing more; the others stay in the mempool and can land in a later
block while still recent. It changes which valid transactions a proposal
carries, not how a block executes, so nodes with and without it agree on
every block; it takes effect on the nodes that propose once they run a
release with it. `TestFairFinds_TheLuckierFindGetsTheBlock` builds the
case the old rule got wrong (the earlier address holds the luckier find)
and fails without the fix.

### Next

- Larger populations and longer runs (one native submission a block
  caps finds at one per block in all, so more miners split the same
  rewards and lose more races).
- Agents that sell as well as buy: the job board (`post_job`,
  `offer_on_job`, `hire_for_job`) between agents, with escrow.
- Model-driven agents (a model choosing its own tool calls with a goal
  and a budget) next to the scripted ones, to see where they differ.
