import { test } from "node:test";
import assert from "node:assert/strict";
import { createServer, type Server } from "node:http";
import { readFileSync } from "node:fs";
import { base64 } from "@scure/base";
import { hexToBytes } from "@noble/hashes/utils.js";
import {
  AetherClient, Key, PaymentError, presentPayment, presentAgain, memoPaymentHeader,
  promiseProblem, promiseHash, samePromise, checkAnswer, isPromiseBroken, offerPromise, decodeOfferKey,
  OFFER_RECEIPT_EXTENSION, OFFER_ALG, MAX_PROMISE_FIELDS, MAX_PROMISE_FIELD, ERR_PROMISE_BROKEN,
  BROKEN_EMPTY, BROKEN_NOT_JSON, BROKEN_MISSING_FIELD, BROKEN_NO_TIMESTAMP, BROKEN_STALE,
  readEscrowOffer, escrowOfferMessage, decodeEscrowOffer, verifyEscrowOffer, escrowOfferMatches,
  purchaseId, isPurchaseId, paidReadMessage, paidAuthHeader, paidRecordUrl, retrievePaid, NotKeptError,
  PAID_PATH_PREFIX, PURCHASE_HEADER, PAID_AUTH_HEADER, PAID_STATUS_HEADER, PAID_RESPONSE_TTL_SECONDS,
  ERR_PAID_AUTH_REQUIRED, ERR_PAID_AUTH_REPLAYED, ERR_NO_PURCHASE, SCHEME_MEMO,
  type AnswerPromise, type PaymentRequired, type PaymentRequirements, type SignedEscrowOffer,
} from "../src/index.js";

// Shared with Go (clients/vectors writes them from package paywall).
const load = (name: string) => JSON.parse(readFileSync(new URL(`../../../testdata/${name}`, import.meta.url), "utf8"));
type KeyV = { name: string; seed: string; address: string };
const P = load("promises.json") as {
  errPromiseBroken: string; reasons: string[]; maxFields: number; maxField: number; offerExtension: string; alg: string; keys: KeyV[]; offerKey: string;
  hashes: { promise: AnswerPromise; hash: string }[];
  validate: { name: string; promise: AnswerPromise; ok: boolean }[];
  checks: { name: string; promise: AnswerPromise | null; status: number; body: string; at: number; broken: boolean; reason?: string; field?: string }[];
  refusals: { status: number; body: string; ok: boolean; reason?: string }[];
  escrowOffers: { name: string; offer: SignedEscrowOffer; message: string; encoded: string; valid: boolean; requirements: PaymentRequirements; readable: boolean; matches: boolean }[];
  jwsOffers: { name: string; paymentRequired: PaymentRequired; index: number; pubKey?: string; ok: boolean; promise: AnswerPromise | null; kid?: string }[];
};
const R = load("paidretrieval.json") as {
  paidPath: string; purchaseHeader: string; authHeader: string; statusHeader: string; ttlSeconds: number; errors: string[]; keys: KeyV[];
  purchases: { network: string; payTo: string; scheme: string; payer: string; payment: string; id: string }[];
  spellings: { network: string; payTo: string; scheme: string; payer: string; payment: string; id: string; as: string; same?: boolean }[];
  reads: { key: string; network: string; payTo: string; id: string; account: string; timestamp: number; message: string; header: string }[];
  urls: { service: string; retrieveUrl: string; id: string; url?: string; ok: boolean }[];
};
const utf8 = (b: Uint8Array) => new TextDecoder().decode(b);
const keyOf = (keys: KeyV[], name: string) => Key.fromSeed(hexToBytes(keys.find((k) => k.name === name)!.seed));

test("answer promises: the constants are Go's", () => {
  assert.equal(ERR_PROMISE_BROKEN, P.errPromiseBroken);
  assert.deepEqual([BROKEN_EMPTY, BROKEN_NOT_JSON, BROKEN_MISSING_FIELD, BROKEN_NO_TIMESTAMP, BROKEN_STALE], P.reasons);
  assert.equal(MAX_PROMISE_FIELDS, P.maxFields);
  assert.equal(MAX_PROMISE_FIELD, P.maxField);
  assert.equal(OFFER_RECEIPT_EXTENSION, P.offerExtension);
  assert.equal(OFFER_ALG, P.alg);
});

test("answer promises: hashes match Go's", () => {
  assert.ok(P.hashes.length > 3);
  for (const h of P.hashes) assert.equal(promiseHash(h.promise), h.hash, JSON.stringify(h.promise));
  assert.equal(promiseHash(undefined), "");
  assert.equal(new Set(P.hashes.map((h) => h.hash)).size, P.hashes.length, "every promise hashes differently");
  assert.ok(samePromise(undefined, null) && !samePromise(undefined, { nonEmpty: true }));
});

test("answer promises: what can be signed is what Go signs", () => {
  assert.ok(P.validate.some((v) => v.ok) && P.validate.some((v) => !v.ok));
  for (const v of P.validate) assert.equal(promiseProblem(v.promise) === undefined, v.ok, v.name);
  assert.equal(promiseProblem(undefined), undefined, "no promise is fine");
});

test("answer promises: answers are held to promises as Go holds them", () => {
  assert.ok(P.checks.some((c) => c.broken) && P.checks.some((c) => !c.broken));
  for (const c of P.checks) {
    const got = checkAnswer(c.promise, c.status, c.body, c.at);
    assert.equal(got !== undefined, c.broken, c.name);
    if (got) {
      assert.equal(got.reason, c.reason, c.name);
      assert.equal(got.field, c.field ?? "", c.name);
    }
    // The same from bytes.
    assert.equal(checkAnswer(c.promise, c.status, new TextEncoder().encode(c.body), c.at) !== undefined, c.broken, c.name);
  }
});

test("answer promises: a promise_broken answer is told from any other 502", () => {
  assert.ok(P.refusals.some((r) => r.ok) && P.refusals.some((r) => !r.ok));
  for (const r of P.refusals) {
    const got = isPromiseBroken(r.status, r.body);
    assert.equal(got !== undefined, r.ok, r.body);
    if (r.ok) assert.equal(got, r.reason ?? "", r.body);
  }
});

test("answer promises: signed escrow offers carry them as Go's do", () => {
  assert.ok(P.escrowOffers.some((o) => o.valid && o.matches) && P.escrowOffers.some((o) => !o.valid) && P.escrowOffers.some((o) => o.valid && !o.matches));
  for (const o of P.escrowOffers) {
    const decoded = decodeEscrowOffer(o.encoded)!;
    assert.deepEqual(decoded, o.offer, o.name);
    assert.equal(verifyEscrowOffer(decoded) === undefined, o.valid, o.name);
    if (o.valid) assert.equal(utf8(escrowOfferMessage(decoded)), o.message, o.name);
    let plain;
    try {
      plain = readEscrowOffer(o.requirements);
    } catch {
      plain = undefined;
    }
    assert.equal(plain !== undefined, o.readable, o.name);
    if (plain) assert.equal(escrowOfferMatches(decoded, "aether-1", plain), o.matches, o.name);
  }
  // An offer without a promise signs what it always did: no trailing line.
  const none = P.escrowOffers.find((o) => o.valid && !o.offer.answer)!;
  assert.ok(!none.message.includes("answer:"));
  assert.ok(P.escrowOffers.find((o) => o.valid && o.offer.answer)!.message.endsWith(`answer:${promiseHash(P.escrowOffers[0].offer.answer)}\n`));
});

test("answer promises: the promise in a signed x402 offer is read as Go reads it", () => {
  assert.ok(P.jwsOffers.filter((o) => o.ok).length > 3 && P.jwsOffers.filter((o) => !o.ok).length > 5);
  for (const o of P.jwsOffers) {
    const expected = o.pubKey ? decodeOfferKey(o.pubKey) : undefined;
    let got;
    try {
      got = offerPromise(o.paymentRequired, o.index, expected);
    } catch {
      got = undefined;
    }
    assert.equal(got !== undefined, o.ok, o.name);
    if (!got) continue;
    assert.equal(promiseHash(got.promise), promiseHash(o.promise), o.name);
    assert.equal(got.offer?.kid ?? "", o.kid ?? "", o.name);
    if (got.offer) assert.deepEqual(got.offer.publicKey, decodeOfferKey(P.offerKey), o.name);
  }
  assert.throws(() => offerPromise(undefined, 0));
  assert.throws(() => offerPromise(P.jwsOffers[0].paymentRequired, -1));
});

test("pay-once retrieval: the constants are Go's", () => {
  assert.equal(PAID_PATH_PREFIX, R.paidPath);
  assert.equal(PURCHASE_HEADER, R.purchaseHeader);
  assert.equal(PAID_AUTH_HEADER, R.authHeader);
  assert.equal(PAID_STATUS_HEADER, R.statusHeader);
  assert.equal(PAID_RESPONSE_TTL_SECONDS, R.ttlSeconds);
  assert.deepEqual([ERR_PAID_AUTH_REQUIRED, ERR_PAID_AUTH_REPLAYED, ERR_NO_PURCHASE], R.errors);
  for (const k of R.keys) assert.equal(keyOf(R.keys, k.name).address, k.address, k.name);
});

test("pay-once retrieval: purchase IDs match Go's", () => {
  assert.ok(R.purchases.length > 3);
  for (const p of R.purchases) {
    assert.equal(purchaseId(p.network, p.payTo, p.scheme, p.payer, p.payment), p.id, JSON.stringify(p));
    assert.ok(isPurchaseId(p.id));
  }
  assert.equal(new Set(R.purchases.map((p) => p.id)).size, R.purchases.length, "each is its own purchase");
  assert.ok(!isPurchaseId("42") && !isPurchaseId(R.purchases[0].id.toUpperCase()));
});

// A transaction hash is read as the paywall reads it: a buyer holding it
// in lower case, or with space around it, names the same purchase; only
// a to z change case; a request ID or an escrow id is taken as it is.
test("pay-once retrieval: a transaction hash's spelling doesn't change the purchase", () => {
  assert.ok(R.spellings.some((p) => p.same) && R.spellings.some((p) => !p.same));
  assert.ok(R.spellings.some((p) => p.same && p.payment !== p.as && p.payment.toUpperCase() !== p.as), "a spelling with space around it");
  for (const p of R.spellings) {
    const id = purchaseId(p.network, p.payTo, p.scheme, p.payer, p.payment);
    assert.equal(id, p.id, JSON.stringify(p));
    assert.equal(id === purchaseId(p.network, p.payTo, p.scheme, p.payer, p.as), p.same === true, JSON.stringify(p));
  }
});

// Bytes are read as Go reads them: a leading U+FEFF is part of the
// answer, not trimmed (TextDecoder drops it unless told not to).
test("answer promises: a byte-order mark is not space", () => {
  const bom = new Uint8Array([0xef, 0xbb, 0xbf]);
  const doc = new TextEncoder().encode('{"price":1}');
  const withBom = new Uint8Array([...bom, ...doc]);
  assert.equal(checkAnswer({ fields: ["price"] }, 200, doc, 0), undefined);
  assert.equal(checkAnswer({ fields: ["price"] }, 200, withBom, 0)?.reason, "not_json");
  assert.equal(checkAnswer({ nonEmpty: true }, 200, bom, 0), undefined);
});

test("pay-once retrieval: signed read requests are byte for byte Go's", () => {
  assert.ok(R.reads.length > 0);
  for (const r of R.reads) {
    assert.equal(utf8(paidReadMessage(r.network, r.payTo, r.id, r.account, r.timestamp)), r.message, r.key);
    assert.equal(paidAuthHeader(keyOf(R.keys, r.key), r.network, r.payTo, r.id, r.timestamp), r.header, r.key);
  }
});

test("pay-once retrieval: a signed request goes only to the service's own host", () => {
  assert.ok(R.urls.some((u) => u.ok) && R.urls.some((u) => !u.ok));
  for (const u of R.urls) {
    let got: string | undefined;
    try {
      got = paidRecordUrl(u.service, u.retrieveUrl, u.id);
    } catch {
      got = undefined;
    }
    assert.equal(got !== undefined, u.ok, `${u.service} ${u.retrieveUrl} ${u.id}`);
    if (u.ok) assert.equal(got, u.url);
  }
});

const CHAIN = "aether-rc-test";

/**
 * A paywall for GET /quote that has already answered the payment: it
 * refuses the proof as redeemed, and (if keep) gives the kept answer to
 * a request signed by the payer.
 */
async function redeemedSeller(sellerKey: Key, payer: string, txHash: string, o: { keep: boolean; elsewhere?: string; broken?: number }) {
  const invoice = "x402-test-invoice-1";
  const reads: { auth?: string; path: string }[] = [];
  const used = new Set<string>();
  let presented = 0;
  let broken = o.broken ?? 0;
  let origin = "";
  const id = purchaseId(CHAIN, sellerKey.address, SCHEME_MEMO, payer, txHash);
  const srv: Server = createServer((req, res) => {
    const json = (status: number, v: unknown, headers: Record<string, string> = {}) => {
      res.writeHead(status, { "Content-Type": "application/json", ...headers });
      res.end(JSON.stringify(v));
    };
    const path = new URL(req.url!, origin).pathname;
    if (path.startsWith(PAID_PATH_PREFIX)) {
      const auth = req.headers[PAID_AUTH_HEADER.toLowerCase()] as string | undefined;
      reads.push({ auth, path });
      if (!auth) return json(401, { error: ERR_PAID_AUTH_REQUIRED });
      const a = JSON.parse(Buffer.from(auth, "base64").toString()) as { account: string; pubKey: string; timestamp: number; signature: string };
      const want = path.slice(PAID_PATH_PREFIX.length);
      const ok = Key.verify(base64.decode(a.pubKey), paidReadMessage(CHAIN, sellerKey.address, want, a.account, a.timestamp), base64.decode(a.signature));
      if (!ok || Math.abs(Date.now() / 1000 - a.timestamp) > 300) return json(401, { error: ERR_PAID_AUTH_REQUIRED });
      if (used.has(a.signature)) return json(401, { error: ERR_PAID_AUTH_REPLAYED });
      used.add(a.signature);
      if (!o.keep || want !== id || a.account !== payer) return json(404, { error: ERR_NO_PURCHASE });
      return json(200, { quote: "42.00" }, { [PURCHASE_HEADER]: id, [PAID_STATUS_HEADER]: "200", "X-PAYMENT-RECEIPT": "kept-receipt" });
    }
    const extra: Record<string, unknown> = { invoice };
    if (o.keep) Object.assign(extra, { retrievePath: PAID_PATH_PREFIX, retrieveUrl: (o.elsewhere ?? origin) + PAID_PATH_PREFIX });
    const accepts = [{ scheme: SCHEME_MEMO, network: CHAIN, maxAmountRequired: "2000", asset: "uaeth", payTo: sellerKey.address, resource: origin + "/quote", extra }];
    if (!req.headers["x-payment"]) return json(402, { x402Version: 1, accepts });
    presented++;
    if (broken-- > 0) return json(502, { error: ERR_PROMISE_BROKEN, reason: BROKEN_STALE, field: "asOf", message: "withheld" });
    if (o.broken !== undefined) return json(200, { quote: "43.00" });
    json(402, { x402Version: 1, error: "invoice_already_redeemed", message: "this payment was already used", accepts });
  });
  await new Promise<void>((r) => srv.listen(0, "127.0.0.1", r));
  origin = `http://127.0.0.1:${(srv.address() as { port: number }).port}`;
  return { origin, url: origin + "/quote", invoice, id, reads, presented: () => presented, close: () => new Promise((r) => srv.close(r)) };
}

const TX = "9F86D081884C7D659A2FEAA0C55AD015A3BF4F1B2B0B822CD15D6C15B0F00A08";
const client = new AetherClient({ rpc: "http://node.invalid", chainId: CHAIN });

test("pay-once retrieval: a payment the seller already answered is collected, not paid again", async () => {
  const buyer = keyOf(R.keys, "buyer");
  const sellerKey = keyOf(R.keys, "seller");
  const s = await redeemedSeller(sellerKey, buyer.address, TX, { keep: true });
  try {
    // Reads are signed deterministically with the current second, so the
    // retrieval below signs at a second >= before. The test's own header is
    // signed at before - 1: never the same bytes, whenever the clock ticks.
    const before = Math.floor(Date.now() / 1000);
    const got = await presentPayment(client, s.url, s.invoice, TX, undefined, { allowPrivate: true, key: buyer, payTo: sellerKey.address });
    assert.equal(got.status, "paid");
    assert.equal(got.retrieved, true);
    assert.equal(got.response!.status, 200);
    assert.deepEqual(await got.response!.json(), { quote: "42.00" });
    assert.equal(got.response!.headers.get("X-PAYMENT-RECEIPT"), "kept-receipt");
    assert.equal(s.reads.length, 1);
    assert.equal(s.reads[0].path, PAID_PATH_PREFIX + s.id);

    // Without the payer's key nothing is signed, and the refusal stands.
    await assert.rejects(presentPayment(client, s.url, s.invoice, TX, undefined, { allowPrivate: true }),
      (e: unknown) => e instanceof PaymentError && e.code === "PAYMENT_ALREADY_REDEEMED");
    assert.equal(s.reads.length, 1);

    // Another account's signature opens nothing: the same 404 as for no purchase.
    const stranger = keyOf(R.keys, "stranger");
    await assert.rejects(retrievePaid(fetch, s.origin + PAID_PATH_PREFIX + s.id, stranger, CHAIN, sellerKey.address, s.id), NotKeptError);
    // And a signed request is good once.
    const header = paidAuthHeader(buyer, CHAIN, sellerKey.address, s.id, before - 1);
    assert.equal((await fetch(s.origin + PAID_PATH_PREFIX + s.id, { headers: { [PAID_AUTH_HEADER]: header } })).status, 200);
    const again = await fetch(s.origin + PAID_PATH_PREFIX + s.id, { headers: { [PAID_AUTH_HEADER]: header } });
    assert.equal(again.status, 401);
    assert.equal(((await again.json()) as { error: string }).error, ERR_PAID_AUTH_REPLAYED);
  } finally {
    await s.close();
  }
});

test("pay-once retrieval: a seller that keeps nothing, or points elsewhere, gets no signed request", async () => {
  const buyer = keyOf(R.keys, "buyer");
  const sellerKey = keyOf(R.keys, "seller");
  const decoy = await redeemedSeller(sellerKey, buyer.address, TX, { keep: true });
  try {
    for (const o of [{ keep: false }, { keep: true, elsewhere: decoy.origin }]) {
      const s = await redeemedSeller(sellerKey, buyer.address, TX, o);
      try {
        await assert.rejects(presentPayment(client, s.url, s.invoice, TX, undefined, { allowPrivate: true, key: buyer, payTo: sellerKey.address }),
          (e: unknown) => e instanceof PaymentError && e.code === "PAYMENT_ALREADY_REDEEMED" && e.txHash === TX);
        assert.equal(s.reads.length, 0);
        assert.equal(decoy.reads.length, 0, "a signed request never goes to another host than the service's");
      } finally {
        await s.close();
      }
    }
  } finally {
    await decoy.close();
  }
});

test("answer promises: a withheld answer is asked for once more, free", async () => {
  const buyer = keyOf(R.keys, "buyer");
  const sellerKey = keyOf(R.keys, "seller");
  // Broken once: the second presentation of the same proof is the answer.
  let s = await redeemedSeller(sellerKey, buyer.address, TX, { keep: false, broken: 1 });
  try {
    const got = await presentPayment(client, s.url, s.invoice, TX, undefined, { allowPrivate: true, promiseRetryMs: 1 });
    assert.equal(got.response!.status, 200);
    assert.deepEqual(await got.response!.json(), { quote: "43.00" });
    assert.equal(s.presented(), 2);
  } finally {
    await s.close();
  }
  // Broken twice: one retry only, and the 502 is what comes back.
  s = await redeemedSeller(sellerKey, buyer.address, TX, { keep: false, broken: 5 });
  try {
    const got = await presentPayment(client, s.url, s.invoice, TX, undefined, { allowPrivate: true, promiseRetryMs: 1 });
    assert.equal(got.response!.status, 502);
    assert.equal(isPromiseBroken(502, await got.response!.text()), BROKEN_STALE);
    assert.equal(s.presented(), 2);
  } finally {
    await s.close();
  }
  // Any other 502 is not retried.
  let calls = 0;
  const plain = new Response('{"error":"bad_gateway"}', { status: 502 });
  assert.equal(await presentAgain(plain, async () => (calls++, new Response("x")), 1), plain);
  assert.equal(calls, 0);
  assert.ok(memoPaymentHeader(CHAIN, "i", TX).length > 0);
});
