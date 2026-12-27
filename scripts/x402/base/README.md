# Checking the paywall's USDC-on-Base offer

Both scripts use Coinbase's own x402 client (`@x402/fetch` and `@x402/evm`,
pinned in `package.json`) to buy from `cmd/paywall`'s Base offer
(`docs/PAID-SERVICES-MAINNET.md`, "USDC on Base"). Run `npm ci` here first.

**`interop.mjs`, offline.** It starts a stand-in facilitator on
127.0.0.1:8601 (it checks each signature with viem and settles each
authorization once) and an upstream on 127.0.0.1:8602, then buys from a
paywall you started on 127.0.0.1:8603:

```sh
go build -o /tmp/paywall ./cmd/paywall
/tmp/paywall --listen 127.0.0.1:8603 --upstream http://127.0.0.1:8602 \
  --pay-to aether1... --price "0.0005 AETH" --name hello \
  --base-usdc-price 0.001 --base-pay-to 0x... --base-network base-sepolia \
  --base-facilitator http://127.0.0.1:8601 --settlement-claims /tmp/paywall-claims &
PAYWALL=http://127.0.0.1:8603/hello node interop.mjs
```

It exits 0 when the payment was verified, the upstream answered and the
payment settled.

**`buy.mjs`, live.** It pays a real paywall from a key file (a throwaway
key, mode 600, holding a little test USDC from faucet.circle.com on Base
Sepolia):

```sh
node buy.mjs buyer.key https://<host>/svc/hello eip155:84532
```

For Base Sepolia the paywall runs with `--base-network base-sepolia`, which
settles through x402.org's free facilitator: the session or host running
it must reach x402.org.
