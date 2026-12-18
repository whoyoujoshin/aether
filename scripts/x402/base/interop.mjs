// Buys from a local cmd/paywall (see README.md) with Coinbase's x402 client (@x402/fetch,
// @x402/evm, viem), against a stand-in facilitator that checks each
// payment with viem's EIP-712 verification and settles each nonce once.
import http from "node:http";
import { wrapFetchWithPaymentFromConfig } from "@x402/fetch";
import { ExactEvmScheme } from "@x402/evm";
import { privateKeyToAccount } from "viem/accounts";
import { verifyTypedData } from "viem";

const PAYWALL = process.env.PAYWALL;
const used = new Set();
const log = [];
const types = { TransferWithAuthorization: [
  { name: "from", type: "address" }, { name: "to", type: "address" }, { name: "value", type: "uint256" },
  { name: "validAfter", type: "uint256" }, { name: "validBefore", type: "uint256" }, { name: "nonce", type: "bytes32" } ] };

async function check(body) {
  const { paymentPayload: p, paymentRequirements: r } = body;
  const a = p.payload.authorization;
  if (body.x402Version !== 2) return "invalid_x402_version";
  if (a.to.toLowerCase() !== r.payTo.toLowerCase()) return "invalid_exact_evm_payload_recipient_mismatch";
  if (a.value !== r.amount) return "invalid_exact_evm_payload_authorization_value_mismatch";
  const now = Math.floor(Date.now() / 1000);
  if (Number(a.validBefore) < now || Number(a.validAfter) > now) return "invalid_exact_evm_payload_authorization_valid_before";
  const ok = await verifyTypedData({ address: a.from, signature: p.payload.signature, types, primaryType: "TransferWithAuthorization",
    domain: { name: r.extra.name, version: r.extra.version, chainId: Number(r.network.split(":")[1]), verifyingContract: r.asset },
    message: { ...a, value: BigInt(a.value), validAfter: BigInt(a.validAfter), validBefore: BigInt(a.validBefore) } });
  if (!ok) return "invalid_exact_evm_payload_signature";
  if (used.has(a.nonce)) return "invalid_exact_evm_payload_authorization_used";
  return "";
}

const fac = http.createServer(async (req, res) => {
  let data = ""; for await (const c of req) data += c;
  const body = JSON.parse(data);
  const reason = await check(body);
  const from = body.paymentPayload.payload.authorization.from;
  log.push(`${req.url} ${reason || "ok"}`);
  res.setHeader("content-type", "application/json");
  if (req.url === "/verify") return res.end(JSON.stringify({ isValid: !reason, invalidReason: reason || undefined, payer: from }));
  if (reason) return res.end(JSON.stringify({ success: false, errorReason: reason, transaction: "", network: body.paymentRequirements.network }));
  used.add(body.paymentPayload.payload.authorization.nonce);
  res.end(JSON.stringify({ success: true, payer: from, transaction: "0x" + "cd".repeat(32), network: body.paymentRequirements.network }));
});
fac.listen(8601, "127.0.0.1");

const up = http.createServer((req, res) => {
  log.push(`upstream payer=${req.headers["x-aether-payer"]}`);
  res.setHeader("content-type", "application/json");
  res.end(JSON.stringify({ hello: "world" }));
});
up.listen(8602, "127.0.0.1");

if (process.argv[2] === "serve") { console.log("serving"); } else {
  const account = privateKeyToAccount("0x" + "22".repeat(32));
  console.log("buyer", account.address);
  const pay = wrapFetchWithPaymentFromConfig(fetch, { schemes: [{ network: "eip155:84532", client: new ExactEvmScheme(account) }] });
  await new Promise((r) => setTimeout(r, 300));
  const unpaid = await fetch(PAYWALL);
  const pr = JSON.parse(Buffer.from(unpaid.headers.get("payment-required"), "base64").toString());
  console.log("402 offers:", pr.accepts.map((a) => `${a.network} ${a.amount} ${a.asset}`).join(" | "));
  const resp = await pay(PAYWALL);
  console.log("paid:", resp.status, await resp.text());
  const settle = resp.headers.get("payment-response");
  console.log("settlement:", settle && Buffer.from(settle, "base64").toString());
  console.log(log.join("\n"));
  process.exit(resp.status === 200 ? 0 : 1);
}
