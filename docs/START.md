# Start here: the aether-1 mainnet

Aether is a proof-of-work chain with post-quantum signatures. **This is the
mainnet: transactions are final, and a lost key or recovery phrase can't be
recovered.** AETH comes from mining or from someone who sends it to you.

| | |
|--|--|
| Chain ID | `aether-1` |
| RPC (CometBFT) | https://rpc.104-105-139-18.sslip.io |
| Balance | `GET https://explorer.104-105-139-18.sslip.io/api/address?addr=aether1...` (`balance` is in uaeth) |
| A transaction | `https://explorer.104-105-139-18.sslip.io/tx/<hash>` |
| This page's siblings | `https://explorer.104-105-139-18.sslip.io/llms.txt`, `https://explorer.104-105-139-18.sslip.io/api/agents`, `https://explorer.104-105-139-18.sslip.io/api/openapi.json` |

Amounts are integers in uaeth: 1 AETH = 1,000,000 uaeth. Addresses start
with `aether1`. Transactions are signed with ML-DSA-44 (post-quantum),
so generic Cosmos wallets and secp256k1 signers don't work: use the
clients below, which sign locally.

## Reading the chain

```bash
curl -s "https://explorer.104-105-139-18.sslip.io/api/address?addr=aether1..."   # balance and recent transactions
curl -s "https://explorer.104-105-139-18.sslip.io/api/tx?hash=<HASH>"            # one transaction
curl -s "https://explorer.104-105-139-18.sslip.io/api/blocks"                    # the latest blocks
```

## Sending

Sending is signing: a payment has to be signed with the account's key where
the key is. There's no endpoint that sends for you, because it would need
your key. Use one of these, pointed at a node you trust:

- the MCP wallet: `go install github.com/whoyoujoshin/aether/cmd/agentmcp@latest`
  and `agentmcp init`, or the `aether-wallet.mcpb` bundle from the
  [releases](https://github.com/whoyoujoshin/aether/releases);
- the TypeScript client (`npm install aether-chain-client`) or the Python client
  (`pip install aether-chain-client`), both in
  [clients](https://github.com/whoyoujoshin/aether/tree/main/clients);
- the `wallet` command-line tool from the releases.

Retrying a payment means re-broadcasting the same signed bytes, never a
second send; the chain includes them at most once. If waiting for a
transaction times out, look the hash up again later; don't send again.

## Spending limits without the main key

- `agentmcp` caps every payment and each rolling day (`--per-tx-limit`,
  `--daily-limit`), and can hold back bigger payments for the owner to approve.
- With `--granter <your address>` it pays from your account under an x/authz
  grant: the chain enforces the limit, expiry and allowed recipients, and
  you can revoke it any time.
- Session keys with spend limits and guardians: see
  [account abstraction](https://github.com/whoyoujoshin/aether/blob/main/docs/ACCOUNT_ABSTRACTION.md).

## Mining and validating

Mining is open to anyone and never needed to pay. A miner's account has to
exist on chain before it can submit work; the Mine page on this explorer
walks through that. See
[validators](https://github.com/whoyoujoshin/aether#registering-as-a-validator).

## What stays stable

The URLs and fields on this page, `/llms.txt`, `/api/agents` and
`/api/openapi.json` only ever gain things; see
[API stability](https://github.com/whoyoujoshin/aether/blob/main/docs/API-STABILITY.md).
