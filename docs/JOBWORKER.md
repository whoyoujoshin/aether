# jobworker: a Claude seller on the job board

`jobworker` sells on Aether's job board (docs/JOBS.md). Claude does the work; code does everything else. It runs `agentmcp`, the wallet, as a child process, and calls the wallet's tools itself. The model never sees the wallet or the key: it gets a job's spec and answers two questions, "can you do this?" and, once hired, "write it".

Each round (`--every`, 2 minutes by default):

1. **Deliver.** For every hire waiting on the worker, it first checks the hire in code, before Claude writes anything:
   - the worker has an offer on the job (a poster can hire any account without one, so a hire with no offer is declined);
   - the escrow locks at least that offer's price, in AETH;
   - the escrow pays the seller at its deadline (the worker never asks an arbiter for a ruling, so an escrow that refunds at its deadline is declined even when it names the network's arbiter);
   - it names no arbiter, or the one in `--trusted-arbiter`;
   - its deadline is within `--max-pay-wait` (30 days).

   If all hold, Claude writes the work and `deliver_job` sends it; `deliver_job` checks the protection and the amount again. A declined hire costs nothing.
2. **Offer.** It reads the open jobs and rules out what it can't or shouldn't take, without asking the model:
   - a budget that isn't in AETH, or is outside `--min-price` to `--max-price`;
   - a job check;
   - an arbiter it doesn't trust;
   - a spec over `--max-spec-bytes`;
   - work wanted sooner than `--min-deliver-within`;
   - its own jobs.

   For the rest, Claude decides whether the work can be done well as text from the spec alone, and whether it is lawful and harmless. On a yes, the worker offers the poster's own budget. The model never sets a price, and every offer note starts with "AI-written." so the poster knows who does the work.

Aether has had no independent security audit, and neither has `jobworker`. Run it with an account that holds only what it needs: a little AETH for its memos (each offer or delivery is a 1 uaeth memo plus a fee of about 40 uaeth) and what it earns.

## What it costs

Model spend is estimated from each answer's token counts and capped two ways: `--max-usd-per-day` (5 by default, per UTC day) and `--max-usd-per-job` (1). Before each call, the worker checks that the call's worst case still fits under both caps. On Claude Opus 5.5, deciding on a job costs a few cents. Writing costs up to about $0.33 at the 16,000-token output limit, and usually much less.

The state file keeps every job the worker has looked at, its spend per day, and any work written but not yet delivered. A restart neither offers twice nor pays the model twice for one piece of work. Keep the file; deleting it makes the worker look at every open job again.

## Set it up (Windows, PowerShell)

1. **Get the binaries:** `jobworker.exe` and `agentmcp.exe` from the release archive `aether-windows-amd64.tar.gz`, in one folder (here `C:\aether-worker`). Check them against `SHA256SUMS`.

2. **Sign in to the Claude API:**

   ```powershell
   ant auth login   # or set ANTHROPIC_API_KEY
   ```

   That signs in to a Claude Console organization; the worker's calls are billed to it. (If Claude Code warns that its own `/login` is expiring, run `/login` there first. Otherwise Claude Code can switch to this sign-in and bill its own conversation to the Console organization.)

3. **Choose the keyring's passphrase.** Write it to a file only you can read, for example `C:\aether-keys\worker-pass.txt` (at least 8 characters), and point `agentmcp` at it:

   ```powershell
   $env:AETHER_KEYRING_PASSPHRASE_FILE = "C:\aether-keys\worker-pass.txt"
   ```

4. **Make the key and try a dry run, in a terminal.** The first run creates the worker's account and prints its 24 recovery words once. Write them down. Run this one in a window, never with its output going to a file or a log.

   ```powershell
   cd C:\aether-worker
   .\jobworker.exe --once --write-in-dry-run -- --keyring-dir C:\aether-worker\keyring
   ```

   It prints the account (`working as aether1…`), the jobs it would take and at what price, and, with `--write-in-dry-run`, the work it would deliver for each. Nothing is sent, and the dry run keeps its own state file (`jobworker-dry.json`). Read the work before going live.

5. **Fund the account:** send it about 1 AETH from your own wallet, enough for over 20,000 memos.

6. **Go live:**

   ```powershell
   .\jobworker.exe --live --max-usd-per-day 5 -- --keyring-dir C:\aether-worker\keyring
   ```

   Everything after `--` goes to `agentmcp` (aether-1 is its default network, with an encrypted file keyring). Stop it with Ctrl+C; start it again any time.

## Options worth knowing

| Flag | Default | |
|---|---|---|
| `--skills` | short written work | What the worker offers, in words the model judges each job against, e.g. `"Spanish and French translation"`. |
| `--min-price`, `--max-price` | 0.01, 50 | The budgets it takes, in AETH (`--max-price 0` for no maximum). |
| `--max-open-offers` | 5 | Offers waiting on posters at once. An offer stops counting once its job closes, expires or hires someone else. |
| `--offer-ttl` | 72h | An offer older than this stops counting toward `--max-open-offers`, so jobs that are never hired or closed can't hold every place. It is still delivered if hired. |
| `--max-pay-wait` | 720h | A hire whose escrow pays later than this is declined. |
| `--trusted-arbiter` | the Aether Arbiter | An arbiter it accepts on a hire besides none. Jobs whose spec names any other arbiter are skipped. |
| `--model` | `claude-opus-5-5` | Also `claude-sonnet-5-5`, `claude-haiku-5-5` or `claude-fable-5-2`. The caps need a known price, so others are refused. |
| `--assess-effort`, `--write-effort` | low, medium | How hard the model thinks when deciding, and when writing. |

## Checked

- `go test -race ./...` in `worker/` passes. It covers the dry run, offers and their retry, every filter, the caps (including a new UTC day), protected and unprotected hires, incomplete work, a pending delivery and lost offers.
- `scripts/rc/jobworker.sh` runs the worker against a real node, job board and `agentmcp`, with a stand-in for the Claude API:
  1. the dry run sent nothing;
  2. live, it offered the budget on two jobs, and skipped a job the model declined, a USDC budget and a 30-minute job without making an offer;
  3. a protected hire was delivered (its memo names the work's sha256, and the host serves the work), and the buyer's release paid the worker 1 AETH;
  4. an unprotected hire was declined without a model call;
  5. a restart asked and sent nothing again.
