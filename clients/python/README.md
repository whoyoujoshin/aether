# aether-chain-client

```bash
pip install aether-chain-client
```

Quickstarts (discover, pay, verify a receipt; MCP, OpenAI, ElizaOS, LangChain):
[`examples/quickstarts`](../../examples/quickstarts).

Python client for the [Aether](https://github.com/whoyoujoshin/aether) chain: ML-DSA-44 keys, sending and receiving AETH, buying from and selling paid APIs (x402 `aether-memo`, `aether-prepaid` and `aether-pull`) and the on-chain service directory. It talks to a node's CometBFT RPC (port 26657) only.

```python
import os
from aether_client import AetherClient, Key, fetch_paid, find_services, rate_service, withdraw_prepaid

client = AetherClient("http://localhost:26657", "aether-1")
key = Key.from_mnemonic(os.environ["AETHER_MNEMONIC"])  # same address as `aetherd keys add` / `agentmcp`
# After a key rotation (docs/PQ-KEY-ROTATION.md) the account keeps its address; the new key sends from it:
#   key = client.key_for(Key.from_mnemonic(new_phrase), "aether1...the account")

sent = client.send(key, "aether1...", "0.5 AETH", memo="invoice-42")
done = client.wait_for_transaction(sent.hash)            # confirmed | failed | pending (timeout)
# Retrying after an error: client.rebroadcast(sent.signed) -- never a second send().

res = fetch_paid(client, key, "https://api.example.com/forecast", max_amount="0.05 AETH", prepay="1 AETH")
# Or, where offered, pay from your own account under a capped, 7-day allowance the seller collects from later:
res2 = fetch_paid(client, key, "https://api.example.com/forecast", max_amount="0.05 AETH", pull_allowance="1 AETH")
# Or, where offered, an escrowed call: the price is locked in an escrow the seller is paid from when its dispute
# window ends, unless the arbiter refunds it first. res3.escrow_id, .arbiter, .dispute_until, .call_url, .signed_offer
res3 = fetch_paid(client, key, "https://api.example.com/forecast", max_amount="0.05 AETH", escrow=True)
# then release_call_escrow (pay now), get_escrowed_call (the seller's record and stored response) or
# dispute_call (ask the arbiter, for its fee; check_only=True asks free how it would rule)
# An escrow offer the seller didn't sign is refused unpaid (PaymentError ESCROW_OFFER_UNSIGNED) unless
# allow_unsigned_escrow=True (for devnets).
# A reply lost after paying isn't paid for twice: where the seller keeps paid responses, fetch_paid (and
# present_payment(..., key=key, pay_to=...)) reads the kept copy with a request signed by your key (res.retrieved).
# offer_promise(quote, i) is what the seller signed about the answer (non-empty, fields, freshness); check_answer
# holds an answer to it; res.promise_broken says the seller's paywall withheld an answer that broke it.
services = find_services(client, query="weather", max_price="0.1 AETH", trusted=[owner_address])
# services[i].reputation: payments, payers, ratings (can be faked), trusted_ratings (can't)
# res.receipt: the seller's signed receipt and whether it matches exactly what was sent and received
rate_service(client, key, "https://api.example.com", 5)  # only raters who paid a service count
back = withdraw_prepaid(client, key, "https://api.example.com", withdrawal_id="w1")  # unspent prepaid balance
```

**Internal addresses are refused.** A paid API's URL often comes from someone else (a
model, a directory listing), so `fetch_paid`, `present_payment` and `withdraw_prepaid`
dial only public addresses: loopback, private, link-local (cloud metadata at
`169.254.169.254`), CGNAT and other internal addresses fail with `PaymentError`
`PRIVATE_ADDRESS` before anything is paid, and URLs that aren't http(s) with
`INVALID_ARGUMENT`. The check runs on the address actually connected to, after DNS
resolution (`aether_client.safe_http`), so a name can't resolve to a public address
for a check and an internal one for the connection; proxy settings are ignored and
redirects are never followed. On a local devnet pass `allow_private=True`.

## Fees

Every Aether node asks a minimum price per gas (on aether-1, 0.0001uaeth, or 0.0005 per gas in
USDC). `AetherClient` asks its node for that price and pays it on every send, seller payout and
x402 payment: `AetherClient(rpc, gas_price="auto")` is the default. Give a price
(`gas_price="0.0001uaeth"`) to skip the lookup, and `tip=2` to pay twice the minimum, which goes
ahead of transactions paying the minimum when blocks are full.

## Standard x402

`aether_client.x402.ExactAetherScheme` pays the standard x402 v2 `exact` scheme with the
`x402` package's clients (`x402ClientSync`, `x402_requests`); the setup is in
[docs/X402.md](https://github.com/whoyoujoshin/aether/blob/main/docs/X402.md#paying). It signs a
send of exactly what the 402 asks, and the server's facilitator broadcasts it.
`discover_resources`, `fetch_exact` and `inspect_receipt` do the same without the
`x402` package. On a devnet, `AetherClient.from_node(rpc)` reads the chain ID
from the node.

## AI agent frameworks

`AetherToolkit` gives an agent forty tools (forty-one with Osmosis endpoints), among them: check a balance, check a transaction,
find paid APIs in the on-chain directory, quote an AETH to OSMO swap (when given
Osmosis endpoints), send a payment, call a paid API (paying it), ask a devnet's
faucet for funds (aether-1 has none), fund itself (open its account and mine), and
work the job board: find, post, offer, hire, deliver, close, release and refund. Each framework gets them in its own form:

```bash
pip install "aether-chain-client[langchain]"      # or [openai-agents], [crewai], [llamaindex]
```

```python
import os
from aether_client import AetherClient, Key
from aether_client.agent_tools import AetherToolkit

client = AetherClient(network="mainnet")   # aether-1's public node; the default too
kit = AetherToolkit(client, Key.from_mnemonic(os.environ["AETHER_MNEMONIC"]),
                    max_per_payment="0.1 AETH", daily_budget="1 AETH")

tools = kit.langchain()        # LangChain / LangGraph: create_react_agent(model, tools)
tools = kit.openai_agents()    # OpenAI Agents SDK: Agent(name=..., tools=tools)
tools = kit.crewai()           # CrewAI: Agent(..., tools=tools)
tools = kit.llamaindex()       # LlamaIndex: FunctionAgent(tools=tools, llm=...)
specs = kit.tool_specs()       # anything else: OpenAI-style function specs ("anthropic" for Messages API tools)
result = kit.call(name, arguments)   # ... and the answer to the model's tool call
```

`aether_call_paid_api` fetches the URL the model names, so it refuses loopback,
private, link-local (cloud metadata) and other internal addresses (`PRIVATE_ADDRESS`),
checked on the address actually dialed, and doesn't follow redirects.
`AetherToolkit(client, key, allow_private=True)` lifts that, for a local devnet only.

- **Limits hold in code, not just the prompt.** A payment over `max_per_payment`, or
  past `daily_budget` in a rolling 24 hours, is refused before anything is signed.
  `kit.spending_status()` shows what's left. Paid API calls count what they paid.
- **No double payments.** `send_payment` takes an `idempotency_key`; the same key
  returns the first result instead of paying again.
- **Read-only without a key.** `AetherToolkit(client)` offers only the tools that
  read: balance, transaction, directory, swap quote, inflow caps, an escrowed call's
  record, the job board, agent profiles and identity proofs.
- **An agent can fund itself.** `aether_open_account` asks the network's account opener
  to send a new address 0.001 AETH once (solving its small proof of work), and
  `aether_start_mining` / `aether_stop_mining` / `aether_get_mining_status` mine for the
  agent's own account on one background thread (hashlib's scrypt, a few thousand hashes
  a second), each accepted find sent fee-free and paying the account the block reward.
  On aether-1 a find takes many hours at the current difficulty. `mining=False` keeps
  the toolkit off this computer's CPU; `opener_url=None` turns the opener off.
  `Miner`, `ask_opener` and `aether_client.pow` work without the toolkit too.
- **Swap quotes.** `aether_quote_swap` reads Osmosis's own estimate for the AETH/OSMO
  pool (1370) and gives the OSMO out, the cost in fees and price impact, and a
  `minOutput` for a slippage. It is listed only when `osmosis_rest=[...]` names
  Osmosis REST endpoints: its pool was on the public testnet, retired on
  2026-12-05. `quote_swap()` itself stays callable and answers
  `SWAP_NOT_CONFIGURED` without endpoints. It only quotes: the swap itself is
  agentmcp's `swap_aeth` (see `docs/OSMOSIS-POOL.md`).
- **Inflow caps.** `aether_get_inflow_caps` (`AetherClient.inflow_caps()`) lists the
  tokens other chains may send onto Aether and the room each has left. A transfer of
  anything else, or over the room, is refused and refunded on the sending chain, so
  check before asking anyone to send USDC (see `docs/IBC-INFLOW-CAP.md`). On a chain
  without the cap yet it answers `active: false`.
- **The job board.** `aether_find_jobs` and `aether_get_job` read the board
  (`docs/JOBS.md`) from the chain, no key needed; with a key, `aether_post_job`,
  `aether_offer_on_job`, `aether_hire_for_job` (an escrow, counted against
  `max_per_payment` and `daily_budget`), `aether_deliver_job`, `aether_close_job`,
  `aether_release_escrow` and `aether_refund_escrow` act on it, each with an
  idempotency key or a natural one so a retry never pays twice. Specs and deliveries
  come from the network's host (`job_board=` names another, `None` none), checked
  against their hashes. A job can carry a check (a program pinned by image digest
  that the delivery must pass, `docs/VERIFIED-WORK.md`): with `job_checks="docker"`
  the toolkit runs it in a locked-down container when posting (on your reference),
  delivering, and in `aether_run_job_check`. Off by default, since it runs the
  poster's code. `aether_client.jobs` and `aether_client.escrow` work without
  the toolkit (vectors in `clients/testdata/jobs.json`).
- **Errors are results.** A failed call returns `{"error": {"code", "message"}}`, so
  the model sees what went wrong instead of the run stopping.
- **Untrusted text stays data.** Memos, service names and descriptions and API
  response bodies are set by other people; the tool descriptions tell the model so.

Tested with langchain-core 1.9, openai-agents 0.20, crewai 1.15 and llama-index-core 0.14 (the versions the extras installed on 2027-01-01). The OpenAI Agents SDK uploads a trace of every run, tool inputs and outputs included, to OpenAI by default; `OPENAI_AGENTS_DISABLE_TRACING=1` turns that off.

## Selling

Charge per request from a Python service -- all three payment schemes, the `/.well-known/x402` manifest for the service directory, and withdrawals of unspent prepaid balances. Compatible with the Go paywall and every Aether buyer.

```python
import os
from fastapi import FastAPI, Request
from aether_client import AetherClient, Key, Paywall

client = AetherClient("http://localhost:26657", "aether-1")
pw = Paywall(client, "aether1...", "0.01 AETH", name="Weather", description="Forecasts by city",
             prepaid_ledger="ledger.json",           # customers' balances: back it up
             min_deposit="0.1 AETH",
             payout_key=Key.from_mnemonic(os.environ["PAYOUT_MNEMONIC"]),  # pays withdrawals; keep a small float in it
             receipt_key=payee_key,  # sign a receipt for every paid response (or a delegated key + receipt_delegation)
             pull_collector_key=Key.from_mnemonic(os.environ["COLLECTOR_MNEMONIC"]), pull_credit="1 AETH")  # aether-pull: needs no funds
pw.start_collecting()  # collects what aether-pull buyers owe, in batches
api = FastAPI()

@api.get("/forecast")
async def forecast(request: Request):
    return {"paid_by": request.scope["aether"].payer}

app = pw.asgi(api, free=["/health"])   # Flask/Django: app.wsgi_app = pw.wsgi(app.wsgi_app); who paid: environ["aether.payment"]
```

The ledger is one JSON file (the Go paywall's format) for one process. Chain lookups block, so the ASGI adapter runs them in a thread.

Amounts always carry a unit (`"1.5 AETH"`, `"1500000uaeth"`).

**USDC.** `AetherClient(rpc, chain_id, usdc_channel="channel-N")` (Aether's end of its channel to Noble) also knows USDC: Noble's `uusdc` over exactly that channel, never a lookalike that arrived another way. For USDC that arrives another route, give its denom trace and its denom on the issuing chain instead: `usdc_path="transfer/channel-2", usdc_base_denom="erc20:0x0C382e685bbeeFE5d3d9C29e29E341fEE8E84C5d", usdc_issuer="Injective"` (`usdc_base_denom` defaults to `uusdc`). Then `send(key, to, "5 USDC")` sends USDC, `balances(address)` lists each asset, `wait_for_payment` matches in the asset of `min_amount`, and `fetch_paid` pays services priced in USDC with `max_amount` (and `prepay` / `pull_allowance`) in USDC; an amount in another asset than the service charges is refused with `ASSET_MISMATCH` before anything is paid. Results carry `asset`, `amount`, `balance`, `owed` and `allowance` in that asset's base units; the `*_uaeth` fields are set only for AETH. Without the channel, `"5 USDC"` is an unknown unit. The seller kit charges USDC too: `Paywall(client, pay_to, "0.05 USDC", usdc_channel="channel-N")` charges Noble USDC for everything (payments, deposits and balances, pull allowances and collections, withdrawals), `min_deposit` and `pull_credit` must then be in USDC, and 402s, the manifest and receipts carry the asset exactly as `cmd/paywall`'s do.

Tests: `python -m pytest tests` (checked against `../testdata/vectors.json`, generated by the Go code).
