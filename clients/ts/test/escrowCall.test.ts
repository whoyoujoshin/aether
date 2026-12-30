import { test } from "node:test";
import assert from "node:assert/strict";
import { createServer, type IncomingMessage, type Server } from "node:http";
import { readFileSync } from "node:fs";
import { base64 } from "@scure/base";
import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex, hexToBytes } from "@noble/hashes/utils.js";
import { Writer, readFields, first, text } from "../src/proto.js";
import {
  AetherClient, AetherToolkit, Key, PaymentError, fetchPaid, signReceipt, decodeReceipt,
  SCHEME_ESCROW, CALL_TERMS_PREFIX, CALL_PATH_PREFIX, CALL_AUTH_HEADER, CLAIM_NOTHING, CLAIM_BAD, MAX_CLAIM_DETAIL,
  hashHex, receiptHeaderHash, callTerms, isCallTerms, readEscrowOffer, escrowExpiresIn, escrowExpiresAt, escrowOfferMessage, decodeEscrowOffer,
  verifyEscrowOffer, escrowOfferMatches, pickArbiter, escrowPaymentHeader, callRecordUrl, callReadMessage, callAuthHeader, callClaimMessage,
  callClaimHeader, checkCallReceipt, releaseCallEscrow, getEscrowedCall, disputeBody, disputeCall,
  type PaymentRequirements, type SignedEscrowOffer,
} from "../src/index.js";
import { MSG_CREATE_ESCROW_TYPE_URL, MSG_RELEASE_ESCROW_TYPE_URL, ESCROW_QUERY_PATH } from "../src/escrow.js";

// Shared with Go (clients/vectors writes them from package paywall).
const raw = readFileSync(new URL("../../../testdata/escrowcalls.json", import.meta.url), "utf8");
const V = JSON.parse(raw) as {
  scheme: string; termsPrefix: string; callPath: string; callAuthHeader: string; claims: string[]; maxClaimDetail: number;
  keys: { name: string; seed: string; address: string }[];
  terms: { invoice: string; method: string; body: string; requestHash: string; terms: string }[];
  offers: { name: string; requirements: PaymentRequirements; ok: boolean; payTo?: string; denom?: string; price?: string; arbiters?: string[]; windowSeconds?: number; maxSeconds?: number; expiresInSeconds?: number; refundAtExpiry?: boolean }[];
  signedOffers: { name: string; offer: SignedEscrowOffer; message: string; encoded: string; valid: boolean }[];
  payments: { network: string; invoice: string; escrowId: number; txHash?: string; header: string }[];
  reads: { key: string; network: string; payTo: string; escrowId: number; account: string; timestamp: number; message: string; header: string }[];
  claimsSigned: { key: string; network: string; arbiter: string; escrowId: number; account: string; claim: string; detail?: string; timestamp: number; message: string; header: string }[];
  urls: { service: string; callUrl: string; id: number; url?: string; ok: boolean }[];
  receipts: { name: string; receipt: string; sha256: string; escrowId: number; payer: string; payee: string; terms: string; invoice: string; ok: boolean }[];
};
const utf8 = (b: Uint8Array) => new TextDecoder().decode(b);
const keyOf = (name: string) => Key.fromSeed(hexToBytes(V.keys.find((k) => k.name === name)!.seed));

test("escrowed calls: the constants are Go's", () => {
  assert.equal(SCHEME_ESCROW, V.scheme);
  assert.equal(CALL_TERMS_PREFIX, V.termsPrefix);
  assert.equal(CALL_PATH_PREFIX, V.callPath);
  assert.equal(CALL_AUTH_HEADER, V.callAuthHeader);
  assert.deepEqual([CLAIM_NOTHING, CLAIM_BAD], V.claims);
  assert.equal(MAX_CLAIM_DETAIL, V.maxClaimDetail);
  for (const k of V.keys) assert.equal(keyOf(k.name).address, k.address, k.name);
});

test("escrowed calls: terms match Go's", () => {
  assert.ok(V.terms.length > 0);
  for (const t of V.terms) {
    assert.equal(hashHex(t.body), t.requestHash, t.invoice);
    assert.equal(callTerms(t.invoice, t.method, t.requestHash), t.terms, `${t.method} ${t.invoice}`);
    assert.ok(isCallTerms(t.terms));
  }
  assert.equal(isCallTerms("job:0123456789abcdef"), false);
  assert.equal(isCallTerms(CALL_TERMS_PREFIX + "ABC"), false);
});

test("escrowed calls: offers are read as Go reads them", () => {
  assert.ok(V.offers.some((o) => o.ok) && V.offers.some((o) => !o.ok));
  for (const o of V.offers) {
    if (!o.ok) {
      assert.throws(() => readEscrowOffer(o.requirements), Error, o.name);
      continue;
    }
    const got = readEscrowOffer(o.requirements);
    assert.equal(got.payTo, o.payTo, o.name);
    assert.equal(got.denom, o.denom, o.name);
    assert.equal(got.price.toString(), o.price, o.name);
    assert.deepEqual(got.arbiters, o.arbiters, o.name);
    assert.equal(got.windowSeconds, o.windowSeconds, o.name);
    assert.equal(got.maxSeconds, o.maxSeconds, o.name);
    assert.equal(got.refundAtExpiry, o.refundAtExpiry ?? false, o.name);
    assert.equal(escrowExpiresIn(got), o.expiresInSeconds, o.name);
    assert.equal(escrowExpiresAt(got, 1_800_000_000_999), 1_800_000_000 + o.expiresInSeconds!, o.name);
  }
});

test("escrowed calls: signed offers verify as in Go", () => {
  assert.ok(V.signedOffers.some((s) => s.valid) && V.signedOffers.some((s) => !s.valid));
  for (const s of V.signedOffers) {
    // message is what the signer signed: an offer changed afterwards no longer hashes to it.
    if (s.valid) assert.equal(utf8(escrowOfferMessage(s.offer)), s.message, s.name);
    const decoded = decodeEscrowOffer(s.encoded);
    assert.deepEqual(decoded, s.offer, s.name);
    assert.equal(verifyEscrowOffer(decoded!) === undefined, s.valid, `${s.name}: ${verifyEscrowOffer(decoded!)}`);
  }
  assert.equal(decodeEscrowOffer("not base64 json"), undefined);
  // The good offer's signed form is the plain offer's, and no other's.
  const plain = readEscrowOffer(V.offers[0].requirements);
  const so = V.signedOffers[0].offer;
  assert.equal(escrowOfferMatches(so, "aether-1", plain), true);
  assert.equal(escrowOfferMatches(so, "aether-2", plain), false);
  assert.equal(escrowOfferMatches(so, "aether-1", { ...plain, invoice: "another" }), false);
  assert.equal(escrowOfferMatches(so, "aether-1", { ...plain, arbiters: [...plain.arbiters, plain.arbiters[0]] }), false);
  assert.equal(escrowOfferMatches(so, "aether-1", { ...plain, windowSeconds: plain.windowSeconds + 1 }), false);
});

test("escrowed calls: X-PAYMENT is byte for byte Go's", () => {
  // An escrow id is a uint64, which JSON.parse rounds: read from the file's text.
  const ids = [...raw.slice(raw.indexOf('"payments"'), raw.indexOf('"reads"')).matchAll(/"escrowId":\s*([0-9]+)/g)].map((m) => BigInt(m[1]));
  assert.equal(ids.length, V.payments.length);
  assert.ok(ids.some((id) => id > BigInt(Number.MAX_SAFE_INTEGER)));
  V.payments.forEach((p, i) => assert.equal(escrowPaymentHeader(p.network, p.invoice, ids[i], p.txHash ?? ""), p.header, `payment ${i}`));
});

test("escrowed calls: signed reads and claims are byte for byte Go's", () => {
  assert.ok(V.reads.length > 0 && V.claimsSigned.length > 0);
  for (const r of V.reads) {
    assert.equal(utf8(callReadMessage(r.network, r.payTo, r.escrowId, r.account, r.timestamp)), r.message, r.key);
    assert.equal(callAuthHeader(keyOf(r.key), r.network, r.payTo, r.escrowId, r.timestamp), r.header, r.key);
  }
  for (const c of V.claimsSigned) {
    assert.equal(utf8(callClaimMessage(c.network, c.arbiter, c.escrowId, c.account, c.claim, c.detail ?? "", c.timestamp)), c.message, c.claim);
    assert.equal(callClaimHeader(keyOf(c.key), c.network, c.arbiter, c.escrowId, c.claim, c.detail ?? "", c.timestamp), c.header, c.claim);
  }
  const k = keyOf("buyer");
  assert.throws(() => callClaimHeader(k, "aether-1", V.keys[2].address, 1, "late", "", 1), /claim/);
  assert.throws(() => callClaimHeader(k, "aether-1", V.keys[2].address, 1, "bad", "x".repeat(MAX_CLAIM_DETAIL + 1), 1), /at most/);
});

test("escrowed calls: record URLs follow Go's rule", () => {
  assert.ok(V.urls.some((u) => u.ok) && V.urls.some((u) => !u.ok));
  for (const u of V.urls) {
    if (u.ok) assert.equal(callRecordUrl(u.service, u.callUrl, u.id), u.url, u.service);
    else assert.throws(() => callRecordUrl(u.service, u.callUrl, u.id), Error, `${u.service} ${u.callUrl}`);
  }
});

test("escrowed calls: receipts check as in Go", () => {
  assert.ok(V.receipts.some((r) => r.ok) && V.receipts.some((r) => !r.ok));
  for (const r of V.receipts) {
    assert.equal(receiptHeaderHash(r.receipt), r.sha256, r.name);
    const problem = checkCallReceipt(decodeReceipt(r.receipt), "aether-1", { id: r.escrowId, payer: r.payer, payee: r.payee, terms: r.terms }, r.invoice);
    assert.equal(problem === undefined, r.ok, `${r.name}: ${problem}`);
  }
});

test("escrowed calls: the arbiter is the asked one, or one the network knows", () => {
  const [a, b] = [V.keys[2].address, V.keys[3].address];
  assert.equal(pickArbiter("aether-1", { arbiters: [a, b] }, b), b);
  assert.throws(() => pickArbiter("aether-1", { arbiters: [a] }, b), (e: PaymentError) => e.code === "PAYMENT_UNSUPPORTED" && /Nothing was paid/.test(e.message));
  assert.throws(() => pickArbiter("aether-rc-none", { arbiters: [a, b] }), (e: PaymentError) => e.code === "ARBITER_NOT_KNOWN");
});

test("escrowed calls: a dispute's body carries only what is given", () => {
  assert.equal(disputeBody(7), '{"escrowId":7}');
  assert.equal(disputeBody(18446744073709551615n, { claim: "bad", detail: "wrong city", auth: "QQ==", method: "POST", requestHash: "ab", offer: "o", receipt: "r", request: "{}" }),
    '{"auth":"QQ==","claim":"bad","detail":"wrong city","escrowId":18446744073709551615,"method":"POST","offer":"o","receipt":"r","request":"{}","requestHash":"ab"}');
});

// ---- the flow, against a fake chain and a fake seller ----

const CHAIN = "aether-rc-escrowcall";
type Held = { id: bigint; payer: string; payee: string; arbiter: string; denom: string; amount: bigint; expiresAt: number; onExpiry: number; terms: string };

/** A node that applies x/escrow's create and release; every accepted transaction goes straight into a block. */
class EscrowChain {
  txs = new Map<string, unknown>();
  escrows = new Map<bigint, Held>();
  created: Held[] = [];
  released: bigint[] = [];
  seq = new Map<string, bigint>();
  next = 41n;

  fetch = (async (_url: unknown, init?: { body?: unknown }) => {
    const { method, params } = JSON.parse(String(init?.body)) as { method: string; params: Record<string, string> };
    const ok = (result: unknown) => new Response(JSON.stringify({ jsonrpc: "2.0", id: 1, result }));
    const fail = (message: string) => new Response(JSON.stringify({ jsonrpc: "2.0", id: 1, error: { code: -32603, message: "Internal error", data: message } }));
    if (method === "tx") {
      const hash = Buffer.from(params.hash, "base64").toString("hex").toUpperCase();
      const t = this.txs.get(hash);
      return t ? ok(t) : fail(`tx (${hash}) not found`);
    }
    if (method === "abci_query") {
      const data = Buffer.from(params.data, "hex");
      if (params.path === "/cosmos.auth.v1beta1.Query/AccountInfo") {
        const addr = text(first(readFields(data), 1)?.bytes);
        const info = new Writer().uint64(3, 9n).uint64(4, this.seq.get(addr) ?? 0n).finish();
        return ok({ response: { code: 0, log: "", value: base64.encode(new Writer().message(1, info).finish()) } });
      }
      if (params.path === ESCROW_QUERY_PATH) {
        const e = this.escrows.get(first(readFields(data), 1)?.varint ?? 0n);
        if (!e) return ok({ response: { code: 22, log: "escrow not found", value: null } });
        const w = new Writer().uint64(1, e.id).string(2, e.payer).string(3, e.payee).string(4, e.arbiter)
          .message(5, new Writer().string(1, e.denom).string(2, e.amount.toString()).finish()).uint64(6, BigInt(e.expiresAt)).uint64(7, BigInt(e.onExpiry)).string(8, e.terms).uint64(9, 5n);
        return ok({ response: { code: 0, log: "", value: base64.encode(new Writer().message(1, w.finish()).finish()) } });
      }
      throw new Error("unexpected query " + params.path);
    }
    if (method === "tx_search") return ok({ txs: [], total_count: "0" });
    if (method === "broadcast_tx_sync") return ok(this.apply(base64.decode(params.tx)));
    throw new Error("unexpected " + method);
  }) as unknown as typeof fetch;

  private apply(tx: Uint8Array) {
    const hash = bytesToHex(sha256(tx)).toUpperCase();
    const events: unknown[] = [];
    for (const m of readFields(first(readFields(tx), 1)!.bytes!).filter((x) => x.field === 1)) {
      const any = readFields(m.bytes!);
      const typeUrl = text(first(any, 1)?.bytes);
      const v = readFields(first(any, 2)?.bytes ?? new Uint8Array());
      if (typeUrl === MSG_CREATE_ESCROW_TYPE_URL) {
        const coin = readFields(first(v, 4)!.bytes!);
        const e: Held = {
          id: ++this.next, payer: text(first(v, 1)?.bytes), payee: text(first(v, 2)?.bytes), arbiter: text(first(v, 3)?.bytes),
          denom: text(first(coin, 1)?.bytes), amount: BigInt(text(first(coin, 2)?.bytes)), expiresAt: Number(first(v, 5)?.varint ?? 0n),
          onExpiry: Number(first(v, 6)?.varint ?? 0n), terms: text(first(v, 7)?.bytes),
        };
        this.escrows.set(e.id, e);
        this.created.push(e);
        this.seq.set(e.payer, (this.seq.get(e.payer) ?? 0n) + 1n);
        events.push({ type: "escrow_created", attributes: [{ key: "id", value: e.id.toString() }, { key: "terms", value: e.terms }] });
      } else if (typeUrl === MSG_RELEASE_ESCROW_TYPE_URL) {
        const id = first(v, 2)?.varint ?? 0n;
        this.escrows.delete(id);
        this.released.push(id);
      } else throw new Error("unexpected message " + typeUrl);
    }
    this.txs.set(hash, { hash, height: "5", tx: base64.encode(tx), tx_result: { code: 0, log: "", events } });
    return { code: 0, codespace: "", log: "", hash };
  }
}

const body = (req: IncomingMessage) => new Promise<Buffer>((res) => {
  const chunks: Buffer[] = [];
  req.on("data", (c) => chunks.push(c)).on("end", () => res(Buffer.concat(chunks)));
});

interface SellerOpts { price?: string; arbiters?: string[]; signOffer?: "good" | "stranger" | "other-invoice" | "none"; notOpenTimes?: number; refuse?: string; noEscrowOffer?: boolean }

/** A paywall selling POST /report by escrowed call, with a record of each call, and an arbiter's two endpoints. */
async function seller(chain: EscrowChain, sellerKey: Key, arbiter: string, o: SellerOpts = {}) {
  const invoice = "x402-test-invoice-1";
  const seen: { payment?: string; method: string; body: string }[] = [];
  const records = new Map<string, Record<string, unknown>>();
  const arbiterAsked: { path: string; body: string; paid: boolean }[] = [];
  let notOpen = o.notOpenTimes ?? 0;
  let origin = "";
  const srv: Server = createServer(async (req, res) => {
    const reqBody = await body(req);
    const json = (status: number, v: unknown, headers: Record<string, string> = {}) => {
      res.writeHead(status, { "Content-Type": "application/json", ...headers });
      res.end(typeof v === "string" ? v : JSON.stringify(v));
    };
    const path = new URL(req.url!, origin).pathname;
    if (path.startsWith(CALL_PATH_PREFIX)) {
      const rec = records.get(path.slice(CALL_PATH_PREFIX.length));
      if (!rec) return json(404, { error: "no such call" });
      const { response, ...pub } = rec;
      return json(200, req.headers[CALL_AUTH_HEADER.toLowerCase()] ? rec : pub);
    }
    if (path === "/arbiter/check") {
      arbiterAsked.push({ path, body: reqBody.toString(), paid: false });
      return json(200, { wouldRule: "refund" });
    }
    if (path === "/arbiter") {
      // Free here: what matters is the body the buyer sends.
      arbiterAsked.push({ path, body: reqBody.toString(), paid: false });
      return json(200, { verdict: "refund" });
    }
    const plain = { network: CHAIN, payTo: sellerKey.address, invoice, arbiters: o.arbiters ?? [arbiter], disputeWindowSeconds: 3600, maxEscrowSeconds: 4200, callUrl: origin + CALL_PATH_PREFIX };
    const extra: Record<string, unknown> = { invoice, arbiters: plain.arbiters, disputeWindowSeconds: 3600, maxEscrowSeconds: 4200, onExpiry: "release", callPath: CALL_PATH_PREFIX, callUrl: plain.callUrl };
    if ((o.signOffer ?? "good") !== "none") {
      const signer = o.signOffer === "stranger" ? keyOf("stranger") : sellerKey;
      const so = { ...plain, at: 1_800_000_000, signer: base64.encode(signer.publicKey), signature: "" } as SignedEscrowOffer;
      if (o.signOffer === "other-invoice") so.invoice = "x402-another-invoice";
      so.signature = base64.encode(signer.sign(escrowOfferMessage(so)));
      extra.signedOffer = base64.encode(new TextEncoder().encode(JSON.stringify(so)));
    }
    const accepts = [
      { scheme: "aether-memo", network: CHAIN, maxAmountRequired: o.price ?? "2000", asset: "uaeth", payTo: sellerKey.address, resource: origin + "/report", extra: { invoice } },
      ...(o.noEscrowOffer ? [] : [{ scheme: SCHEME_ESCROW, network: CHAIN, maxAmountRequired: o.price ?? "2000", asset: "uaeth", payTo: sellerKey.address, resource: origin + "/report", extra }]),
    ];
    const pay = req.headers["x-payment"] as string | undefined;
    seen.push({ payment: pay, method: req.method!, body: reqBody.toString() });
    if (!pay) return json(402, { x402Version: 1, accepts });
    const p = JSON.parse(Buffer.from(pay, "base64").toString()) as { scheme: string; payload: { invoice: string; escrowId: number } };
    if (notOpen-- > 0) return json(402, { x402Version: 1, error: "escrow_not_open", message: "not yet", accepts });
    if (o.refuse) return json(402, { x402Version: 1, error: o.refuse, message: "no", accepts });
    const e = chain.escrows.get(BigInt(p.payload.escrowId))!;
    const answer = JSON.stringify({ report: "sunny" });
    const receipt = signReceipt(sellerKey, {
      network: CHAIN, payTo: sellerKey.address, payer: e.payer, scheme: SCHEME_ESCROW, payment: e.id.toString(), amount: e.amount.toString(),
      method: req.method!, host: new URL(origin).host, path, requestHash: hashHex(reqBody), status: 200, responseHash: hashHex(answer), at: 1_800_000_000,
    });
    const header = base64.encode(new TextEncoder().encode(JSON.stringify(receipt)));
    records.set(e.id.toString(), {
      escrowId: Number(e.id), network: CHAIN, payTo: sellerKey.address, payer: e.payer, arbiter: e.arbiter, amount: `${e.amount}uaeth`, expiresAt: e.expiresAt,
      terms: e.terms, invoice, method: req.method, path, requestHash: hashHex(reqBody), status: 200, contentType: "application/json", responseHash: hashHex(answer),
      responseStored: true, receipt: header, receiptHash: receiptHeaderHash(header), servedAt: 1_800_000_000, response: base64.encode(new TextEncoder().encode(answer)),
    });
    json(200, answer, { "X-PAYMENT-RECEIPT": header });
  });
  await new Promise<void>((r) => srv.listen(0, "127.0.0.1", r));
  origin = `http://127.0.0.1:${(srv.address() as { port: number }).port}`;
  return { origin, url: origin + "/report", invoice, seen, records, arbiterAsked, close: () => new Promise((r) => srv.close(r)) };
}

function setup() {
  const chain = new EscrowChain();
  const client = new AetherClient({ rpc: "http://node.invalid", chainId: CHAIN, fetch: chain.fetch });
  return { chain, client, buyer: keyOf("buyer"), sellerKey: keyOf("seller"), arbiter: keyOf("arbiter").address };
}
const REQ = '{"city":"Oslo"}';
const refusedWith = (code: string, re?: RegExp) => (e: unknown) => e instanceof PaymentError && e.code === code && (!re || re.test(e.message));

test("escrowed calls: fetchPaid locks the price, presents the escrow and checks the receipt", async () => {
  const { chain, client, buyer, sellerKey, arbiter } = setup();
  const s = await seller(chain, sellerKey, arbiter, { notOpenTimes: 2 });
  try {
    const before = Math.floor(Date.now() / 1000);
    const res = await fetchPaid(client, buyer, s.url, { maxAmount: "0.01 AETH", method: "post", body: REQ, escrow: true, escrowArbiter: arbiter, escrowRetryMs: 1, allowPrivate: true });
    assert.equal(res.status, "paid");
    assert.equal(res.scheme, SCHEME_ESCROW);
    assert.deepEqual(await res.response!.json(), { report: "sunny" });

    // One escrow, as the offer asks: the price to the seller, the arbiter, released at its deadline, terms for this request.
    assert.equal(chain.created.length, 1);
    const e = chain.created[0];
    assert.deepEqual({ payer: e.payer, payee: e.payee, arbiter: e.arbiter, denom: e.denom, amount: e.amount, onExpiry: e.onExpiry },
      { payer: buyer.address, payee: sellerKey.address, arbiter, denom: "uaeth", amount: 2000n, onExpiry: 2 });
    assert.equal(e.terms, callTerms(s.invoice, "POST", hashHex(REQ)));
    assert.ok(e.expiresAt >= before + 3900 && e.expiresAt <= before + 3902, `expires ${e.expiresAt - before}s out`);

    // The escrow is presented (again while the seller's node can't see it), with the same request.
    assert.equal(s.seen.length, 4);
    assert.equal(s.seen[0].payment, undefined);
    for (const r of s.seen.slice(1)) {
      assert.equal(r.payment, escrowPaymentHeader(CHAIN, s.invoice, e.id, res.txHash));
      assert.deepEqual([r.method, r.body], ["POST", REQ]);
    }

    assert.equal(res.escrowId, e.id);
    assert.equal(res.arbiter, arbiter);
    assert.equal(res.disputeUntil, e.expiresAt);
    assert.equal(res.callUrl, `${s.origin}${CALL_PATH_PREFIX}${e.id}`);
    assert.equal(res.amount, 2000n);
    assert.equal(res.method, "POST");
    assert.equal(res.requestHash, hashHex(REQ));
    assert.ok(verifyEscrowOffer(decodeEscrowOffer(res.signedOffer!)!) === undefined);
    assert.equal(res.receipt?.verified, true, res.receipt?.problem);
    assert.equal(res.receipt?.receipt?.payment, e.id.toString());

    // The record: anyone reads it, the payer also gets the response.
    const anon = await getEscrowedCall(client, undefined, s.url, e.id, { allowPrivate: true });
    assert.equal(anon.url, res.callUrl);
    assert.equal(anon.call?.terms, e.terms);
    assert.equal(anon.receipt?.verified, true, anon.receipt?.problem);
    assert.equal(anon.response, undefined);
    assert.match(anon.message!, /payer or arbiter/);
    const mine = await getEscrowedCall(client, buyer, res.callUrl!, e.id, { allowPrivate: true });
    assert.equal(utf8(mine.response!), '{"report":"sunny"}');
    assert.equal(mine.responseMatchesReceipt, true);
    assert.equal((mine.call as unknown as Record<string, unknown>).response, undefined);
    // A stored response that isn't the one the receipt names.
    s.records.get(e.id.toString())!.response = base64.encode(new TextEncoder().encode("something else"));
    assert.equal((await getEscrowedCall(client, buyer, s.url, e.id, { allowPrivate: true })).responseMatchesReceipt, false);
    const none = await getEscrowedCall(client, buyer, s.url, 999, { allowPrivate: true });
    assert.equal(none.call, undefined);
    assert.match(none.message!, /no record/);

    // A dispute: the buyer's claim, signed to the arbiter, with what it kept of the call.
    const receiptHeader = res.response!.headers.get("X-PAYMENT-RECEIPT")!;
    const now = () => 1_800_000_000_000;
    const kept = { escrowId: e.id, arbiterUrl: s.origin + "/arbiter/", receipt: receiptHeader, offer: res.signedOffer, method: res.method, requestHash: res.requestHash, allowPrivate: true, now };
    const check = await disputeCall(client, buyer, { ...kept, claim: "bad", detail: "it rained", checkOnly: true });
    assert.deepEqual(check.check, { status: 200, body: '{"wouldRule":"refund"}' });
    assert.equal(check.arbiter, arbiter);
    const want = disputeBody(e.id, { ...kept, claim: "bad", detail: "it rained", auth: callClaimHeader(buyer, CHAIN, arbiter, e.id, "bad", "it rained", 1_800_000_000) });
    assert.deepEqual(s.arbiterAsked.pop(), { path: "/arbiter/check", body: want, paid: false });
    const ruled = await disputeCall(client, buyer, { ...kept, maxAmount: "1 AETH" });
    assert.equal(ruled.result?.status, "ok");
    assert.deepEqual(await ruled.result!.response!.json(), { verdict: "refund" });
    assert.equal(s.arbiterAsked.pop()!.body, disputeBody(e.id, kept));
    await assert.rejects(disputeCall(client, buyer, { ...kept, detail: "words", checkOnly: true }), refusedWith("INVALID_ARGUMENT", /detail goes with a claim/));
    await assert.rejects(disputeCall(client, buyer, { ...kept }), refusedWith("INVALID_ARGUMENT", /maxAmount/));
    await assert.rejects(disputeCall(client, keyOf("stranger"), { ...kept, checkOnly: true }), refusedWith("ESCROW_NOT_ALLOWED", /buyer's to dispute/));
    await assert.rejects(disputeCall(client, buyer, { escrowId: e.id, checkOnly: true }), refusedWith("INVALID_ARGUMENT", /arbiterUrl is required/));

    // Release: only an escrowed call's escrow.
    chain.escrows.set(7n, { ...e, id: 7n, terms: "job:0123456789abcdef" });
    await assert.rejects(releaseCallEscrow(client, buyer, 7), refusedWith("ESCROW_NOT_ALLOWED", /isn't an escrowed call/));
    const rel = await releaseCallEscrow(client, buyer, e.id);
    assert.equal(rel.status, "confirmed");
    assert.deepEqual(chain.released, [e.id]);
    await assert.rejects(releaseCallEscrow(client, buyer, e.id), refusedWith("ESCROW_NOT_FOUND"));
    await assert.rejects(disputeCall(client, buyer, { ...kept, checkOnly: true }), refusedWith("ESCROW_NOT_FOUND"));
  } finally {
    await s.close();
  }
});

test("escrowed calls: nothing is locked for an offer that must not be paid", async () => {
  const { chain, client, buyer, sellerKey, arbiter } = setup();
  const stranger = keyOf("stranger").address;
  const opts = { maxAmount: "0.01 AETH", method: "POST", body: REQ, escrow: true, escrowArbiter: arbiter, escrowRetryMs: 1, allowPrivate: true };
  const cases: [string, SellerOpts, Partial<typeof opts> & { allowUnsignedEscrow?: boolean }, string, RegExp][] = [
    ["price over the limit", { price: "20000" }, {}, "PRICE_EXCEEDS_MAX", /Nothing was paid/],
    ["no arbiter the network knows", {}, { escrowArbiter: undefined }, "ARBITER_NOT_KNOWN", /escrowArbiter/],
    ["an arbiter the seller doesn't accept", {}, { escrowArbiter: stranger }, "PAYMENT_UNSUPPORTED", /doesn't accept/],
    ["an offer signed by a stranger", { signOffer: "stranger" }, {}, "PAYMENT_UNSUPPORTED", /signed escrow offer doesn't check out/],
    ["a signed offer for another invoice", { signOffer: "other-invoice" }, {}, "PAYMENT_UNSUPPORTED", /isn't the offer the server made/],
    ["an offer the seller didn't sign", { signOffer: "none" }, {}, "ESCROW_OFFER_UNSIGNED", /isn't signed.*Nothing was paid.*allowUnsignedEscrow/],
    ["an offer signed by a stranger, with unsigned ones allowed", { signOffer: "stranger" }, { allowUnsignedEscrow: true }, "PAYMENT_UNSUPPORTED", /signed escrow offer doesn't check out/],
    ["no escrow offer", { noEscrowOffer: true }, {}, "PAYMENT_UNSUPPORTED", /doesn't offer escrowed calls/],
    ["an unusable offer", { arbiters: [] }, {}, "PAYMENT_UNSUPPORTED", /unusable/],
  ];
  for (const [name, so, fo, code, re] of cases) {
    const s = await seller(chain, sellerKey, arbiter, so);
    try {
      await assert.rejects(fetchPaid(client, buyer, s.url, { ...opts, ...fo }), refusedWith(code, re), name);
      assert.equal(s.seen.length, 1, name);
    } finally {
      await s.close();
    }
  }
  assert.equal(chain.created.length, 0);
});

test("escrowed calls: an unsigned offer is taken only when the caller allows it", async () => {
  const { chain, client, buyer, sellerKey, arbiter } = setup();
  const s = await seller(chain, sellerKey, arbiter, { signOffer: "none" });
  try {
    const opts = { maxAmount: "0.01 AETH", method: "POST", body: REQ, escrow: true, escrowArbiter: arbiter, escrowRetryMs: 1, allowPrivate: true };
    await assert.rejects(fetchPaid(client, buyer, s.url, opts), refusedWith("ESCROW_OFFER_UNSIGNED"));
    assert.equal(chain.created.length, 0, "nothing is locked for an offer the seller didn't sign");
    const res = await fetchPaid(client, buyer, s.url, { ...opts, allowUnsignedEscrow: true });
    assert.equal(res.status, "paid");
    assert.equal(res.signedOffer, undefined);
    assert.equal(chain.created.length, 1);

    // The toolkit: refused by default, with the code; taken with allow_unsigned_escrow.
    const kit = new AetherToolkit(client, buyer, { maxPerPayment: "1 AETH", dailyBudget: "5 AETH", allowPrivate: true });
    const args = { url: s.url, max_amount: "0.01 AETH", method: "POST", body: REQ, escrow: true, escrow_arbiter: arbiter };
    const refused = (await kit.callPaidApi(args)) as { error?: { code: string } };
    assert.equal(refused.error?.code, "ESCROW_OFFER_UNSIGNED");
    assert.equal(chain.created.length, 1);
    const taken = (await kit.callPaidApi({ ...args, allow_unsigned_escrow: true })) as { status?: string; escrowId?: string };
    assert.equal(taken.status, "paid");
    assert.equal(chain.created.length, 2);
  } finally {
    await s.close();
  }
});

test("escrowed calls: a refusal after the escrow keeps its transaction", async () => {
  const { chain, client, buyer, sellerKey, arbiter } = setup();
  const opts = { maxAmount: "0.01 AETH", method: "POST", body: REQ, escrow: true, escrowArbiter: arbiter, escrowRetryMs: 1, allowPrivate: true };
  const cases: [SellerOpts, string, number][] = [
    [{ refuse: "invoice_already_redeemed" }, "PAYMENT_ALREADY_REDEEMED", 2],
    [{ refuse: "escrow_mismatch" }, "PAYMENT_REJECTED", 2],
    [{ notOpenTimes: 99 }, "PAYMENT_PENDING", 7], // the first request, then six presentations
  ];
  for (const [so, code, requests] of cases) {
    const s = await seller(chain, sellerKey, arbiter, so);
    try {
      await assert.rejects(fetchPaid(client, buyer, s.url, opts), (e: unknown) => e instanceof PaymentError && e.code === code && !!e.txHash, code);
      assert.equal(s.seen.length, requests, code);
    } finally {
      await s.close();
    }
  }
  assert.equal(chain.created.length, 3);
});

test("escrowed calls: the toolkit's tools", async () => {
  const { chain, client, buyer, sellerKey, arbiter } = setup();
  const s = await seller(chain, sellerKey, arbiter);
  try {
    const kit = new AetherToolkit(client, buyer, { maxPerPayment: "1 AETH", dailyBudget: "5 AETH", allowPrivate: true });
    const names = kit.specs().map((t) => t.name);
    for (const n of ["aether_release_call_escrow", "aether_get_escrowed_call", "aether_dispute_call"]) assert.ok(names.includes(n), n);
    const paid = kit.specs().find((t) => t.name === "aether_call_paid_api")!;
    assert.ok("escrow" in paid.parameters.properties && "escrow_arbiter" in paid.parameters.properties);

    const r = await kit.call("aether_call_paid_api", { url: s.url, max_amount: "0.01 AETH", method: "POST", body: REQ, escrow: true, escrow_arbiter: arbiter });
    assert.equal(r.error, undefined, JSON.stringify(r.error));
    assert.equal(r.scheme, SCHEME_ESCROW);
    assert.equal(r.escrowId, "42");
    assert.equal(r.arbiter, arbiter);
    assert.equal(r.body, '{"report":"sunny"}');
    assert.match(String(r.disputeUntil), /^20\d\d-.*Z$/);
    assert.match(String(r.message), /aether_release_call_escrow 42/);
    assert.equal(kit.spendingStatus().spentLast24h, "0.002 AETH");

    // The toolkit kept the call: no URL needed, and a dispute carries the receipt and the offer.
    const rec = await kit.call("aether_get_escrowed_call", { escrow_id: "42" });
    assert.equal(rec.body, '{"report":"sunny"}');
    assert.equal(rec.bodyMatchesReceipt, true);
    const chk = await kit.call("aether_dispute_call", { escrow_id: "42", claim: "bad", detail: "it rained", arbiter_url: s.origin + "/arbiter", check_only: true });
    assert.deepEqual(chk.check, { wouldRule: "refund" });
    const sent = JSON.parse(s.arbiterAsked.pop()!.body) as Record<string, unknown>;
    assert.deepEqual(Object.keys(sent).sort(), ["auth", "claim", "detail", "escrowId", "method", "offer", "receipt", "requestHash"]);
    assert.equal(sent.method, "POST");
    const first1 = await kit.call("aether_dispute_call", { escrow_id: "42", arbiter_url: s.origin + "/arbiter", max_amount: "1 AETH", idempotency_key: "d1" });
    assert.equal(first1.httpStatus, 200);
    assert.equal((await kit.call("aether_dispute_call", { escrow_id: "42", arbiter_url: s.origin + "/arbiter", max_amount: "1 AETH", idempotency_key: "d1" })).replayed, true);
    assert.equal(s.arbiterAsked.length, 1, "a retry under its key isn't sent again");
    assert.equal(kit.spendingStatus().spentLast24h, "0.002 AETH", "a free ruling spends nothing");
    assert.equal((await kit.call("aether_dispute_call", { escrow_id: "42", max_amount: "1 AETH" })).error !== undefined, true);

    const rel = await kit.call("aether_release_call_escrow", { escrow_id: "42" });
    assert.equal(rel.status, "confirmed");
    assert.deepEqual(chain.released, [42n]);
    assert.equal((rel as { error?: unknown }).error, undefined);
    assert.equal(((await kit.call("aether_release_call_escrow", { escrow_id: "42" })).error as { code: string }).code, "ESCROW_NOT_FOUND");

    // Without a key the record is still readable; nothing else is offered.
    const ro = new AetherToolkit(client, undefined, { allowPrivate: true });
    const pub = await ro.call("aether_get_escrowed_call", { escrow_id: "42", url: s.url });
    assert.equal((pub.call as { escrowId: number }).escrowId, 42);
    assert.equal(pub.body, undefined);
    assert.equal(((await ro.releaseCallEscrow({ escrow_id: "42" })).error as { code: string }).code, "READ_ONLY");
  } finally {
    await s.close();
  }
});
