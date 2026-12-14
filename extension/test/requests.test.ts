import { test } from "node:test";
import assert from "node:assert/strict";
import { base64 } from "@scure/base";
import { bech32 } from "@scure/base";
import { aethText, ERR, isMethod, originOf, parseSendPayment, parseX402, paymentSignature, ProviderError, recipientProblem, uaethOf } from "../src/requests";

const addr = (n: number) => bech32.encode("aether", bech32.toWords(new Uint8Array(n).fill(7)), 200);
const A32 = addr(32);
const A20 = addr(20);
const BOARD = "aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl";

const code = (fn: () => unknown) => {
  try {
    fn();
  } catch (e) {
    return (e as ProviderError).code;
  }
  return undefined;
};

test("requests: only the phase-1 methods", () => {
  for (const m of ["aether_requestAccounts", "aether_accounts", "aether_chainId", "aether_sendPayment", "aether_payX402"]) assert.ok(isMethod(m), m);
  for (const m of ["eth_sendTransaction", "aether_signAndBroadcast", "", 3, undefined]) assert.ok(!isMethod(m), String(m));
});

test("requests: recipients are 32-byte aether1 accounts", () => {
  assert.equal(recipientProblem(A32), undefined);
  assert.match(recipientProblem(A20)!, /20-byte/);
  assert.match(recipientProblem(BOARD)!, /20-byte/);
  assert.match(recipientProblem("cosmos1xyz")!, /not an aether1/);
  assert.match(recipientProblem(addr(33))!, /33 bytes/);
  assert.equal(recipientProblem(A32, A32), "that's this account");
});

test("requests: amounts carry their unit", () => {
  assert.equal(uaethOf("1.5 AETH"), 1_500_000n);
  assert.equal(uaethOf("0.000001 aeth"), 1n);
  assert.equal(uaethOf("41uaeth"), 41n);
  assert.equal(uaethOf(" 2 AETH "), 2_000_000n);
  for (const bad of ["1.5", "0 AETH", "0.0000001 AETH", "-1 AETH", "1 USDC", "1e3 uaeth", ""]) assert.equal(uaethOf(bad), undefined, bad);
  assert.equal(aethText(1_500_000n), "1.5 AETH");
  assert.equal(aethText(41n), "0.000041 AETH");
  assert.equal(aethText(2_000_000n), "2 AETH");
});

test("requests: sendPayment is checked before anything is shown", () => {
  assert.deepEqual(parseSendPayment({ to: A32, amount: "0.5 AETH", memo: "order 7" }), { to: A32, amount: "0.5 AETH", memo: "order 7" });
  assert.equal(parseSendPayment({ to: A32, amount: "1uaeth" }).memo, "");
  assert.equal(code(() => parseSendPayment({ to: A20, amount: "1 AETH" })), ERR.INVALID_PARAMS);
  assert.equal(code(() => parseSendPayment({ to: A32, amount: "1" })), ERR.INVALID_PARAMS);
  assert.equal(code(() => parseSendPayment({ to: A32, amount: "1 AETH", memo: "x".repeat(257) })), ERR.INVALID_PARAMS);
  assert.equal(code(() => parseSendPayment(null)), ERR.INVALID_PARAMS);
});

const required = (accepts: unknown[], extra: Record<string, unknown> = {}) => ({
  x402Version: 2,
  resource: { url: "https://explorer.aethchain.org/svc/hello", description: "Hello" },
  accepts,
  ...extra,
});
const exact = { scheme: "exact", network: "cosmos:aether-1", asset: "uaeth", amount: "1", payTo: A32, maxTimeoutSeconds: 60, extra: { symbol: "AETH", decimals: 6 } };
const header = (o: unknown) => base64.encode(new TextEncoder().encode(JSON.stringify(o)));

test("requests: x402 picks the exact AETH option on this chain, from the header as sent", () => {
  const other = { ...exact, network: "eip155:8453", asset: "0xusdc" };
  const r = parseX402({ paymentRequired: header(required([other, exact])) }, "aether-1");
  assert.deepEqual(r.requirement, exact);
  assert.equal(r.uaeth, 1n);
  assert.equal(r.resource?.url, "https://explorer.aethchain.org/svc/hello");
  assert.deepEqual(parseX402({ paymentRequired: required([exact]) }, "aether-1").requirement, exact);
});

test("requests: x402 refuses what it shouldn't pay", () => {
  const bad = (pr: unknown, chain = "aether-1") => code(() => parseX402({ paymentRequired: pr }, chain));
  assert.equal(bad(required([exact]), "aether-rc-sim"), ERR.INVALID_PARAMS, "another chain");
  assert.equal(bad(required([{ ...exact, scheme: "upto" }])), ERR.INVALID_PARAMS);
  assert.equal(bad(required([{ ...exact, asset: "ibc/X" }])), ERR.INVALID_PARAMS);
  assert.equal(bad(required([{ ...exact, amount: "0" }])), ERR.INVALID_PARAMS);
  assert.equal(bad(required([{ ...exact, amount: "1.5" }])), ERR.INVALID_PARAMS);
  assert.equal(bad(required([{ ...exact, payTo: A20 }])), ERR.INVALID_PARAMS, "a 20-byte payee");
  assert.equal(bad({ ...required([exact]), x402Version: 1 }), ERR.INVALID_PARAMS);
  assert.equal(bad("not base64 json"), ERR.INVALID_PARAMS);
  assert.equal(bad(undefined), ERR.INVALID_PARAMS);
});

test("requests: the PAYMENT-SIGNATURE header is base64 of x402 v2's PaymentPayload", () => {
  const r = parseX402({ paymentRequired: required([exact]) }, "aether-1");
  const h = paymentSignature(r, { transaction: "CgQ=" });
  const body = JSON.parse(new TextDecoder().decode(base64.decode(h)));
  assert.deepEqual(body, { x402Version: 2, resource: r.resource, accepted: exact, payload: { transaction: "CgQ=" } });
});

test("requests: origins are scheme and host only", () => {
  assert.equal(originOf("https://explorer.aethchain.org/svc/hello?x=1"), "https://explorer.aethchain.org");
  assert.equal(originOf("http://127.0.0.1:8899/t.html"), "http://127.0.0.1:8899");
  assert.equal(originOf("chrome-extension://abc/popup.html"), undefined);
  assert.equal(originOf("file:///tmp/x.html"), undefined);
  assert.equal(originOf(undefined), undefined);
});
