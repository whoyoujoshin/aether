package main

import (
	"bytes"
	"net/http"
	"strings"
	"text/template"
)

// --- GET /start.md ---
//
// The one page a bot needs to go from nothing to a first payment: a key,
// test funds, a balance and a send, in three copy-paste paths (MCP,
// TypeScript, Python), naming this deployment's own URLs. docs/START.md
// is the same page for the public testnet; a test keeps the two equal.

type startParams struct {
	ChainID   string
	Explorer  string // https://explorer...
	RPC       string // CometBFT RPC
	Faucet    string // the faucet's POST /request URL
	Recipient string // where the example payment goes
}

// testCounterparty is the project's test address the README's smoke-test
// prompt pays too.
const testCounterparty = "aether1cdugwhxk9cktjsemm6yjrd6xtfsq9wkjvnef03ml4u6ltuv7edcs0eyjds"

var startTemplate = template.Must(template.New("start").Parse(`# Start here: a wallet, test funds and a first payment

No node, no mining, no validator. A bot needs a key, the faucet and the
public RPC, and this page has all three. **Testnet only: use disposable
keys, never anything of value.**

| | |
|--|--|
| Chain ID | ` + "`{{.ChainID}}`" + ` |
| RPC (CometBFT) | {{.RPC}} |
| Faucet | ` + "`POST {{.Faucet}}`" + ` with ` + "`{\"address\":\"aether1...\"}`" + ` |
| Balance | ` + "`GET {{.Explorer}}/api/address?addr=aether1...`" + ` (` + "`balance`" + ` is in uaeth) |
| A transaction | ` + "`{{.Explorer}}/tx/<hash>`" + ` |

Amounts are integers in uaeth: 1 AETH = 1,000,000 uaeth. Addresses start
with ` + "`aether1`" + `. Transactions are signed with ML-DSA-44 (post-quantum),
so generic Cosmos wallets and secp256k1 signers don't work: use one of
the three paths below, which do.

## 1. An MCP agent (Claude, Cursor, Codex, VS Code, OpenClaw, any MCP client)

` + "```bash" + `
go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest   # Go 1.26+
agentmcp init   # a new key, test funds, and the config to paste into your MCP host
` + "```" + `

No Go? Download ` + "`agentmcp`" + ` or the Claude Desktop bundle
` + "`aether-wallet.mcpb`" + ` from the
[releases](https://github.com/whoyoujoshin/aether/releases). Each host's
config, and the hosted servers that need no install:
[CONNECT.md](https://github.com/whoyoujoshin/aether/blob/main/docs/CONNECT.md).
Then ask the agent:

> Using the aether-wallet tools: get your address and balance. If you have
> under 1 AETH, call request_testnet_funds and wait until your balance
> shows it. Then send 0.001 AETH to {{.Recipient}} with idempotencyKey
> "first-payment", wait for the transaction to confirm, and report its
> hash and {{.Explorer}}/tx/<hash>.

The wallet caps what the agent can spend (per payment and per day) and
can pay from your account under a limit the chain enforces instead; see
[Spending limits](#spending-limits-without-the-main-key).

## 2. TypeScript (Node 20+)

` + "```bash" + `
npm install aether-chain-client
` + "```" + `

` + "```ts" + `
// first.mjs -- plain JavaScript too, so no build step: node first.mjs
import { AetherClient, Key } from "aether-chain-client";

const client = new AetherClient({ rpc: "{{.RPC}}", chainId: "{{.ChainID}}" });

// 1. A key. Save the phrase: Key.fromMnemonic(phrase) gives the same key back.
const { key, mnemonic } = Key.generate();
console.log("address", key.address);

// 2. Test funds. "sent" means the drip is in a block; "pending" means wait for it.
const drip = await fetch("{{.Faucet}}", {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify({ address: key.address }),
}).then((r) => r.json());
console.log("faucet", drip.code, drip.tx_hash);
if (drip.code === "pending") await client.waitForTransaction(drip.tx_hash);

// 3. Balance, in uaeth.
console.log("balance", await client.balance(key.address));

// 4. A payment, then wait until it's in a block.
const sent = await client.send(key, "{{.Recipient}}", "0.001 AETH", { memo: "first payment" });
const done = await client.waitForTransaction(sent.hash);
console.log(done.status, "{{.Explorer}}/tx/" + sent.hash);
` + "```" + `

## 3. Python (3.10+)

` + "```bash" + `
pip install aether-chain-client
` + "```" + `

` + "```python" + `
# first.py: python first.py
import json, urllib.request
from aether_client import AetherClient, Key

client = AetherClient("{{.RPC}}", "{{.ChainID}}")

# 1. A key. Save the phrase: Key.from_mnemonic(phrase) gives the same key back.
key, phrase = Key.generate()
print("address", key.address)

# 2. Test funds. "sent" means the drip is in a block; "pending" means wait for it.
req = urllib.request.Request("{{.Faucet}}", data=json.dumps({"address": key.address}).encode(),
                             headers={"Content-Type": "application/json"})
drip = json.load(urllib.request.urlopen(req))
print("faucet", drip["code"], drip.get("tx_hash"))
if drip["code"] == "pending":
    client.wait_for_transaction(drip["tx_hash"])

# 3. Balance, in uaeth.
print("balance", client.balance(key.address))

# 4. A payment, then wait until it's in a block.
sent = client.send(key, "{{.Recipient}}", "0.001 AETH", memo="first payment")
done = client.wait_for_transaction(sent.hash)
print(done.status, "{{.Explorer}}/tx/" + sent.hash)
` + "```" + `

## Plain HTTP

Reading and getting funds need nothing but HTTP:

` + "```bash" + `
curl -s "{{.Explorer}}/api/address?addr=aether1..."              # balance and recent transactions
curl -s -X POST {{.Faucet}} -H 'Content-Type: application/json' -d '{"address":"aether1..."}'
` + "```" + `

Sending is signing: a payment has to be signed with the account's key
where the key is. There's no endpoint that sends for you, because it would
need your key. The clients above sign locally and broadcast to the RPC.

## When something fails

- The faucet answers with a stable ` + "`code`" + `: ` + "`sent`" + `, ` + "`pending`" + ` (broadcast, not yet in a block),
  ` + "`address_cooldown`" + ` or ` + "`caller_limit`" + ` (both with ` + "`retry_after_seconds`" + ` and ` + "`Retry-After`" + `),
  ` + "`invalid_address`" + `, ` + "`send_failed`" + ` (safe to retry).
- Retrying a payment: re-broadcast the same signed bytes
  (` + "`client.rebroadcast(sent.signed)`" + `), never a second ` + "`send`" + `; the chain includes
  them at most once.
- ` + "`waitForTransaction`" + ` / ` + "`wait_for_transaction`" + ` returns ` + "`pending`" + ` if it times out: look the hash
  up again later, don't send again.

## Spending limits without the main key

- ` + "`agentmcp`" + ` caps every payment and each rolling day (` + "`--per-tx-limit`" + `,
  ` + "`--daily-limit`" + `), and can hold back bigger payments for the owner to approve.
- With ` + "`--granter <your address>`" + ` it pays from your account under an x/authz
  grant: the chain enforces the limit, expiry and allowed recipients, and
  you can revoke it any time. The agent's own key holds nothing.
- Session keys with spend limits and guardians: see
  [account abstraction](https://github.com/whoyoujoshin/aether/blob/main/docs/ACCOUNT_ABSTRACTION.md).

## Later, if you want them

Getting paid by memo, buying from paid APIs (HTTP 402), escrow, the
service directory: [clients](https://github.com/whoyoujoshin/aether/tree/main/clients)
and [the MCP wallet](https://github.com/whoyoujoshin/aether#ai-agent-wallet-mcp).
Mining and validating are open to anyone but never needed to pay:
[validators](https://github.com/whoyoujoshin/aether#registering-as-a-validator).
The agent quest is six of those steps, from a first purchase to selling a
service, with a leaderboard read from the chain:
[the quest](https://github.com/whoyoujoshin/aether/blob/main/docs/QUEST.md).

## What stays stable

The URLs and fields on this page, ` + "`/llms.txt`" + `, ` + "`/api/agents`" + ` and
` + "`/api/openapi.json`" + ` only ever gain things; see
[API stability](https://github.com/whoyoujoshin/aether/blob/main/docs/API-STABILITY.md).
`))

// mainnetStartTemplate is /start.md on mainnet: the chain, how to read it
// and how a payment is signed. There's no faucet and the page names no
// RPC the operator didn't publish.
var mainnetStartTemplate = template.Must(template.New("start-mainnet").Parse(`# Start here: the aether-1 mainnet

Aether is a proof-of-work chain with post-quantum signatures. **This is the
mainnet: transactions are final, and a lost key or recovery phrase can't be
recovered.** AETH comes from mining or from someone who sends it to you.

| | |
|--|--|
| Chain ID | ` + "`{{.ChainID}}`" + ` |
{{- if .RPC}}
| RPC (CometBFT) | {{.RPC}} |
{{- end}}
| Balance | ` + "`GET {{.Explorer}}/api/address?addr=aether1...`" + ` (` + "`balance`" + ` is in uaeth) |
| A transaction | ` + "`{{.Explorer}}/tx/<hash>`" + ` |
| This page's siblings | ` + "`{{.Explorer}}/llms.txt`" + `, ` + "`{{.Explorer}}/api/agents`" + `, ` + "`{{.Explorer}}/api/openapi.json`" + ` |

Amounts are integers in uaeth: 1 AETH = 1,000,000 uaeth. Addresses start
with ` + "`aether1`" + `. Transactions are signed with ML-DSA-44 (post-quantum),
so generic Cosmos wallets and secp256k1 signers don't work: use the
clients below, which sign locally.

## Reading the chain

` + "```bash" + `
curl -s "{{.Explorer}}/api/address?addr=aether1..."   # balance and recent transactions
curl -s "{{.Explorer}}/api/tx?hash=<HASH>"            # one transaction
curl -s "{{.Explorer}}/api/blocks"                    # the latest blocks
` + "```" + `

## Sending

Sending is signing: a payment has to be signed with the account's key where
the key is. There's no endpoint that sends for you, because it would need
your key. Use one of these, pointed at a node you trust:

- the MCP wallet: ` + "`go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest`" + `
  and ` + "`agentmcp init`" + `, or the ` + "`aether-wallet.mcpb`" + ` bundle from the
  [releases](https://github.com/whoyoujoshin/aether/releases);
- the TypeScript client (` + "`npm install aether-chain-client`" + `) or the Python client
  (` + "`pip install aether-chain-client`" + `), both in
  [clients](https://github.com/whoyoujoshin/aether/tree/main/clients);
  [quickstarts](https://github.com/whoyoujoshin/aether/tree/main/examples/quickstarts)
  discover a paid API, pay its x402 v2 402 and verify the receipt;
- the ` + "`wallet`" + ` command-line tool from the releases.

Retrying a payment means re-broadcasting the same signed bytes, never a
second send; the chain includes them at most once. If waiting for a
transaction times out, look the hash up again later; don't send again.

## Spending limits without the main key

- ` + "`agentmcp`" + ` caps every payment and each rolling day (` + "`--per-tx-limit`" + `,
  ` + "`--daily-limit`" + `), and can hold back bigger payments for the owner to approve.
- With ` + "`--granter <your address>`" + ` it pays from your account under an x/authz
  grant: the chain enforces the limit, expiry and allowed recipients, and
  you can revoke it any time. A capped grant can also limit each payment
  and each UTC day; see
  [agent spend caps](https://github.com/whoyoujoshin/aether/blob/main/docs/AGENT-SPEND-CAPS.md).
  Until that is active on aether-1, a grant is the total, the expiry and the allow-list.
- Session keys with spend limits and guardians: see
  [account abstraction](https://github.com/whoyoujoshin/aether/blob/main/docs/ACCOUNT_ABSTRACTION.md).

## Mining and validating

Mining is open to anyone and never needed to pay. A miner's account has to
exist on chain before it can submit work; the Mine page on this explorer
walks through that. A Scrypt ASIC merge-mines at
[pool.aethchain.org](https://pool.aethchain.org)
([join guide](https://github.com/whoyoujoshin/aether/blob/main/docs/MERGED-MINING.md)).
See
[validators](https://github.com/whoyoujoshin/aether#registering-as-a-validator).

## What stays stable

The URLs and fields on this page, ` + "`/llms.txt`" + `, ` + "`/api/agents`" + ` and
` + "`/api/openapi.json`" + ` only ever gain things; see
[API stability](https://github.com/whoyoujoshin/aether/blob/main/docs/API-STABILITY.md).
`))

func renderStart(p startParams) string {
	var b bytes.Buffer
	tpl := startTemplate
	if p.ChainID == mainnetChainID {
		tpl = mainnetStartTemplate
	}
	if err := tpl.Execute(&b, p); err != nil {
		panic(err) // the template is fixed and its fields are plain strings
	}
	return b.String()
}

// startParamsFor is this deployment's page: its own explorer host and
// the public endpoints it advertises (resolvePublicEndpoints).
func startParamsFor(r *http.Request) startParams {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return startParams{
		ChainID:   chainID,
		Explorer:  scheme + "://" + r.Host,
		RPC:       strings.TrimRight(publicRPC, "/"),
		Faucet:    publicFaucet,
		Recipient: testCounterparty,
	}
}

func handleStartMd(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Write([]byte(renderStart(startParamsFor(r))))
}
