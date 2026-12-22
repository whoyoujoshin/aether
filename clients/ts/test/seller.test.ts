import { test } from "node:test";
import assert from "node:assert/strict";
import { createServer, type Server } from "node:http";
import { mkdtempSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { base64 } from "@scure/base";
import { sha256 } from "@noble/hashes/sha2.js";
import { hexToBytes } from "@noble/hashes/utils.js";
import { Writer, readFields, first, text } from "../src/proto.js";
import {
  AetherClient, FileLedger, Key, Paywall, PUBKEY_TYPE_URL, WITHDRAW_PATH, buildSend, depositMemo, serviceSlug, memoFor, memoPaymentHeader, prepaidPaymentHeader, signingMessage, withdrawPrepaid, fetchPaid,
  createReceiptDelegation,
  type Payment,
} from "../src/index.js";

const CHAIN = "aether-testnet-1";

/** A node that knows the transactions tests put in blocks, over the client's JSON-RPC. */
class FakeChain {
  txs = new Map<string, unknown>();
  broadcasts: Uint8Array[] = [];
  broadcast: (tx: Uint8Array) => { code: number; codespace?: string; log?: string } = () => ({ code: 0 });
  seq = 4n;
  lookups = 0;
  /** ML-DSA keys stored on accounts, as the chain holds them after a rotation. */
  stored = new Map<string, Uint8Array>();
  accountInfoError = false;

  fetch = (async (_url: unknown, init?: { body?: unknown }) => {
    const { method, params } = JSON.parse(String(init?.body)) as { method: string; params: Record<string, string> };
    const ok = (result: unknown) => new Response(JSON.stringify({ jsonrpc: "2.0", id: 1, result }));
    if (method === "tx") {
      this.lookups++;
      const hash = Buffer.from(params.hash, "base64").toString("hex").toUpperCase();
      const t = this.txs.get(hash);
      if (!t) return new Response(JSON.stringify({ jsonrpc: "2.0", id: 1, error: { code: -32603, message: "Internal error", data: `tx (${hash}) not found` } }));
      return ok(t);
    }
    if (method === "abci_query") {
      const info = new Writer();
      if (params.path === "/cosmos.auth.v1beta1.Query/AccountInfo") {
        if (this.accountInfoError) {
          return new Response(JSON.stringify({ jsonrpc: "2.0", id: 1, error: { code: -32603, message: "Internal error", data: "node down" } }));
        }
        const addr = text(first(readFields(hexToBytes(params.data)), 1)?.bytes);
        const pub = this.stored.get(addr);
        if (pub) info.message(2, new Writer().string(1, PUBKEY_TYPE_URL).bytes(2, new Writer().bytes(1, pub).finish()).finish());
      }
      const body = info.uint64(3, 9n).uint64(4, this.seq).finish();
      return ok({ response: { code: 0, log: "", value: base64.encode(new Writer().message(1, body).finish()) } });
    }
    if (method === "broadcast_tx_sync") {
      const tx = base64.decode(params.tx);
      this.broadcasts.push(tx);
      const r = this.broadcast(tx);
      return ok({ code: r.code, codespace: r.codespace ?? "", log: r.log ?? "", hash: "" });
    }
    throw new Error("unexpected " + method);
  }) as unknown as typeof fetch;

  /** Puts a payment in a block; returns its hash. */
  pay(to: string, uaeth: bigint, memo: string, code = 0, from = Key.random(), denom = "uaeth"): string {
    const s = buildSend(from, { chainId: CHAIN, accountNumber: 1, sequence: 0, to, amountUaeth: uaeth, denom, memo });
    this.include(s.txBytes, s.hash, code, [{ sender: from.address, recipient: to, amount: `${uaeth}${denom}` }]);
    return s.hash;
  }

  include(txBytes: Uint8Array, hash: string, code = 0, transfers: { sender: string; recipient: string; amount: string }[] = []) {
    this.txs.set(hash, {
      hash, height: "7", tx: base64.encode(txBytes),
      tx_result: {
        code, log: code ? "failed" : "", events: transfers.map((t) => ({
          type: "transfer", attributes: Object.entries(t).map(([key, value]) => ({ key, value })),
        })),
      },
    });
  }
}

interface Setup {
  chain: FakeChain;
  client: AetherClient;
  pw: Paywall;
  url: string;
  seller: Key;
  served: Payment[];
  now: { t: number };
  close(): void;
}

async function setup(opts: {
  payout?: boolean; ledgerPath?: string; failWith?: number; receipts?: boolean; respond?: (res: import("node:http").ServerResponse, req: unknown) => void;
  price?: string; minDeposit?: string; usdcChannel?: string;
} = {}): Promise<Setup> {
  const chain = new FakeChain();
  const client = new AetherClient({ rpc: "http://node", chainId: CHAIN, fetch: chain.fetch });
  const seller = Key.random();
  const now = { t: Date.now() };
  const pw = new Paywall({
    client, payTo: seller.address, price: opts.price ?? "0.01 AETH", usdcChannel: opts.usdcChannel, name: "Weather", description: "forecasts",
    prepaid: { ledger: opts.ledgerPath ?? "", minDeposit: opts.minDeposit ?? "0.03 AETH", payoutKey: opts.payout ? Key.random() : undefined },
    receipts: opts.receipts ? { key: seller } : undefined,
    now: () => now.t,
  });
  const served: Payment[] = [];
  const mw = pw.middleware({ free: ["/health"] });
  const server: Server = createServer((req, res) =>
    mw(req, res, (err) => {
      if (err) {
        res.writeHead(500).end(String(err));
        return;
      }
      const r = req as typeof req & { aether?: Payment; rawBody?: Uint8Array; body?: unknown };
      if (r.aether) served.push(r.aether);
      if (opts.respond) return opts.respond(res, r);
      res.writeHead(opts.failWith ?? 200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ path: req.url, body: r.body ?? null }));
    }));
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const port = (server.address() as { port: number }).port;
  return { chain, client, pw, url: `http://127.0.0.1:${port}`, seller, served, now, close: () => server.close() };
}

const quote = async (url: string, init?: RequestInit) => {
  const r = await fetch(url, init);
  assert.equal(r.status, 402);
  return (await r.json()) as { error: string; accepts: { scheme: string; payTo: string; maxAmountRequired: string; extra: Record<string, string> }[] };
};

test("unpaid requests get a 402 offering both schemes; free paths and the manifest don't", async () => {
  const s = await setup({ payout: true });
  try {
    const q = await quote(s.url + "/forecast");
    assert.equal(q.error, "payment_required");
    assert.deepEqual(q.accepts.map((a) => a.scheme), ["aether-memo", "aether-prepaid"]);
    assert.equal(q.accepts[0].maxAmountRequired, "10000");
    assert.match(q.accepts[0].extra.invoice, /^x402-/);
    assert.equal(q.accepts[1].extra.minDeposit, "30000");
    assert.equal(q.accepts[1].extra.withdrawPath, WITHDRAW_PATH);
    assert.equal((await fetch(s.url + "/health")).status, 200);
    const m = await (await fetch(s.url + "/.well-known/x402")).json();
    assert.deepEqual(m, {
      x402Version: 1, name: "Weather", description: "forecasts", network: CHAIN, payTo: s.seller.address, price: "10000", priceAeth: "0.01",
      asset: "uaeth", symbol: "AETH", priceAmount: "0.01",
      schemes: ["aether-memo", "aether-prepaid"], minDeposit: "30000", withdrawPath: WITHDRAW_PATH,
    });
    assert.equal(q.accepts[0].extra.amountAeth, "0.01");
    assert.equal(q.accepts[0].extra.symbol, "AETH");
  } finally {
    s.close();
  }
});

test("aether-prepaid: deposit memos name the service, slugged as in Go and Python", () => {
  assert.equal(depositMemo("weather", "aether1x"), "prepaid:weather:aether1x");
  assert.equal(serviceSlug("Aether block clock"), "aether-block-clock");
  assert.equal(serviceSlug("  Weather!! API "), "weather-api");
  assert.equal(serviceSlug("v1.2_beta"), "v1.2_beta");
  assert.equal(serviceSlug("!!!"), "");
});

test("aether-memo: the memo is the invoice's SHA-256, as in Go and Python", () => {
  assert.equal(memoFor("x402-AAAA"), "93966cdf82d25a9e7c939d63256d384c7cf1e3d082e497f66c524c8379373d8e");
});

test("aether-memo: a confirmed payment of the invoice is served exactly once", async () => {
  const s = await setup();
  try {
    const invoice = (await quote(s.url + "/forecast")).accepts[0].extra.invoice;
    const present = (hash: string, inv = invoice, path = "/forecast") => fetch(s.url + path, { headers: { "X-PAYMENT": memoPaymentHeader(CHAIN, inv, hash) } });

    const unseen = s.chain.pay(s.seller.address, 10_000n, memoFor(invoice));
    s.chain.txs.delete(unseen); // not in a block yet
    let r = await present(unseen);
    const pending = (await r.json()) as { error: string; accepts: { extra: { invoice: string } }[] };
    assert.equal(pending.error, "payment_not_confirmed");
    assert.equal(pending.accepts[0].extra.invoice, invoice, "the same invoice: the payment may still land");
    assert.equal(r.headers.get("retry-after"), "10");

    const hash = s.chain.pay(s.seller.address, 10_000n, memoFor(invoice));
    r = await present(hash);
    assert.equal(r.status, 200);
    const settlement = JSON.parse(Buffer.from(r.headers.get("x-payment-response")!, "base64").toString());
    assert.equal(settlement.transaction, hash);
    assert.equal(s.served[0].scheme, "aether-memo");
    assert.equal(s.served[0].txHash, hash);

    assert.equal(((await (await present(hash)).json()) as { error: string }).error, "invoice_already_redeemed");
    assert.equal(((await (await present(hash, invoice, "/other")).json()) as { error: string }).error, "invoice_for_other_resource");

    const inv2 = (await quote(s.url + "/forecast")).accepts[0].extra.invoice;
    const cases: [string, string][] = [
      [s.chain.pay(s.seller.address, 9_999n, memoFor(inv2)), "insufficient_payment"],
      [s.chain.pay(s.seller.address, 10_000n, "something else"), "memo_mismatch"],
      // The invoice itself in the memo (what old clients did) is refused: it's a bearer token.
      [s.chain.pay(s.seller.address, 10_000n, inv2), "memo_mismatch"],
      [s.chain.pay(Key.random().address, 10_000n, memoFor(inv2)), "insufficient_payment"],
      [s.chain.pay(s.seller.address, 10_000n, memoFor(inv2), 5), "payment_failed"],
    ];
    for (const [h, want] of cases) assert.equal(((await (await present(h, inv2)).json()) as { error: string }).error, want);
    // Change a middle character: the last one of a 61-byte invoice carries only
    // padding bits, so changing it can leave the same bytes (and a valid MAC).
    const i = Math.floor(inv2.length / 2);
    const forged = inv2.slice(0, i) + (inv2[i] === "A" ? "B" : "A") + inv2.slice(i + 1);
    assert.equal(((await (await present(hash, forged)).json()) as { error: string }).error, "invalid_invoice");

    s.now.t += 25 * 3600_000;
    assert.equal(((await (await present(s.chain.pay(s.seller.address, 10_000n, memoFor(inv2)), inv2)).json()) as { error: string }).error, "invoice_expired");
  } finally {
    s.close();
  }
});

test("aether-memo: a failed response lets the same payment be used again", async () => {
  const s = await setup({ failWith: 503 });
  try {
    const invoice = (await quote(s.url + "/forecast")).accepts[0].extra.invoice;
    const hash = s.chain.pay(s.seller.address, 10_000n, memoFor(invoice));
    const h = { "X-PAYMENT": memoPaymentHeader(CHAIN, invoice, hash) };
    assert.equal((await fetch(s.url + "/forecast", { headers: h })).status, 503);
    await new Promise((r) => setTimeout(r, 20));
    assert.equal((await fetch(s.url + "/forecast", { headers: h })).status, 503, "not invoice_already_redeemed");
  } finally {
    s.close();
  }
});

/** A prepaid header signed by key for account, which may be another account the key was rotated onto. */
function signedFor(s: Setup, key: Key, account: string, requestId: string) {
  const u = new URL(s.url);
  const body = new Uint8Array();
  const fields = {
    network: CHAIN, payTo: s.seller.address, host: u.host, method: "POST", path: "/forecast", body,
    maxPrice: 10_000n, timestamp: Math.floor(s.now.t / 1000), requestId, depositTx: "",
  };
  return base64.encode(new TextEncoder().encode(JSON.stringify({
    x402Version: 1, scheme: "aether-prepaid", network: CHAIN,
    payload: {
      account, pubKey: base64.encode(key.publicKey), timestamp: fields.timestamp, requestId,
      maxPrice: "10000", signature: base64.encode(key.sign(signingMessage(fields))),
    },
  })));
}

test("prepaid sign-in follows the account's stored key", async () => {
  const s = await setup();
  try {
    const owner = Key.random();
    const next = Key.random();
    const post = (h: string) => fetch(s.url + "/forecast", { method: "POST", headers: { "X-PAYMENT": h } });
    const dep = s.chain.pay(s.seller.address, 50_000n, depositMemo("weather", owner.address));
    let r = await post(signed(s, owner, { requestId: "r1", depositTx: dep }));
    assert.equal(r.status, 200, "nothing stored: its own key");

    s.chain.stored.set(owner.address, next.publicKey);
    r = await post(signedFor(s, owner, owner.address, "r2"));
    let body = (await r.json()) as { error: string; message: string };
    assert.equal(body.error, "invalid_signature");
    assert.match(body.message, /does not sign for account/);

    r = await post(signedFor(s, next, owner.address, "r3"));
    assert.equal(r.status, 200, "the new key signs for the account");
    assert.equal(s.served.at(-1)!.payer, owner.address);

    s.chain.accountInfoError = true;
    r = await post(signedFor(s, next, owner.address, "r4"));
    body = (await r.json()) as { error: string; message: string };
    assert.equal(body.error, "payment_not_confirmed", "a node that can't answer refuses");
    assert.match(body.message, /retry/);
  } finally {
    s.close();
  }
});

test("a paywall refuses to sign receipts with a payee's retired key", async () => {
  const s = await setup();
  try {
    const next = Key.random();
    const stored = { accountPubKey: (a: string) => (a === s.seller.address ? next.publicKey : undefined) };
    assert.throws(
      () => new Paywall({ client: s.client, payTo: s.seller.address, price: "0.01 AETH", receipts: { key: s.seller }, accountKeys: stored }),
      /receipts wouldn't verify/,
    );
    assert.doesNotThrow(
      () => new Paywall({ client: s.client, payTo: s.seller.address, price: "0.01 AETH", receipts: { key: next }, accountKeys: stored }),
    );
  } finally {
    s.close();
  }
});

function signed(s: Setup, key: Key, o: { path?: string; method?: string; body?: string; requestId: string; depositTx?: string; maxPrice?: bigint; host?: string }) {
  const u = new URL(s.url);
  const body = new TextEncoder().encode(o.body ?? "");
  return prepaidPaymentHeader(key, {
    network: CHAIN, payTo: s.seller.address, host: o.host ?? u.host, method: o.method ?? "POST", path: o.path ?? "/forecast", body,
    maxPrice: o.maxPrice ?? 10_000n, timestamp: Math.floor(s.now.t / 1000), requestId: o.requestId, depositTx: o.depositTx,
  });
}

test("aether-prepaid: deposit once, then each signed request is charged once", async () => {
  const s = await setup();
  try {
    const agent = Key.random();
    const post = (h: string, body = '{"q":1}') => fetch(s.url + "/forecast", { method: "POST", headers: { "X-PAYMENT": h, "Content-Type": "application/json" }, body });

    let r = await post(signed(s, agent, { requestId: "r0", body: '{"q":1}' }));
    let q = (await r.json()) as { error: string; accepts: { extra: Record<string, string> }[] };
    assert.equal(q.error, "insufficient_balance");
    assert.equal(q.accepts[1].extra.balance, "0");

    const tooSmall = s.chain.pay(s.seller.address, 29_999n, depositMemo("weather", agent.address));
    q = (await (await post(signed(s, agent, { requestId: "r0", body: '{"q":1}', depositTx: tooSmall }))).json()) as typeof q;
    assert.equal(q.error, "insufficient_payment");

    const dep = s.chain.pay(s.seller.address, 50_000n, depositMemo("weather", agent.address));
    r = await post(signed(s, agent, { requestId: "r1", body: '{"q":1}', depositTx: dep }));
    assert.equal(r.status, 200);
    const echoed = (await r.json()) as { body: unknown };
    assert.deepEqual(echoed.body, { q: 1 }, "the route still gets the parsed body");
    assert.equal(s.served.at(-1)!.payer, agent.address);
    assert.equal(s.served.at(-1)!.balanceUaeth, 40_000n);

    // The same deposit again credits nothing; a new request is charged from the balance.
    r = await post(signed(s, agent, { requestId: "r2", body: '{"q":1}', depositTx: dep }));
    assert.equal(r.status, 200);
    assert.equal(s.served.at(-1)!.balanceUaeth, 30_000n);

    q = (await (await post(signed(s, agent, { requestId: "r2", body: '{"q":1}' }))).json()) as typeof q;
    assert.equal(q.error, "invoice_already_redeemed", "a replayed request is never charged twice");

    const refusals: [string, string][] = [
      [signed(s, agent, { requestId: "r3", body: '{"q":2}' }), "invalid_signature"], // body differs from what's sent
      [signed(s, agent, { requestId: "r3", body: '{"q":1}', path: "/other" }), "invalid_signature"],
      [signed(s, agent, { requestId: "r3", body: '{"q":1}', host: "evil.example" }), "invalid_signature"],
      [signed(s, agent, { requestId: "r3", body: '{"q":1}', maxPrice: 9_999n }), "price_above_signed_max"],
    ];
    for (const [h, want] of refusals) assert.equal(((await (await post(h)).json()) as { error: string }).error, want);

    // Someone else's deposit credits them, not the presenter.
    const other = Key.random();
    const theirs = s.chain.pay(s.seller.address, 50_000n, depositMemo("weather", other.address));
    r = await post(signed(s, agent, { requestId: "r4", body: '{"q":1}', depositTx: theirs }));
    assert.equal(r.status, 200);
    assert.equal(s.served.at(-1)!.balanceUaeth, 20_000n, "charged from its own balance, not credited");
    r = await post(signed(s, other, { requestId: "o1", body: '{"q":1}' }));
    assert.equal(r.status, 200);
    assert.equal(s.served.at(-1)!.balanceUaeth, 40_000n, "the deposit went to the account its memo names");

    // A deposit for another service paying the same address, or one naming no service, credits nothing here
    // (GHSA-xm9h-23fw-7c6c).
    const pulse = s.chain.pay(s.seller.address, 50_000n, depositMemo("pulse", other.address));
    const old = s.chain.pay(s.seller.address, 50_000n, "prepaid:" + other.address);
    for (const [i, dep] of [pulse, old].entries()) {
      r = await post(signed(s, other, { requestId: `x${i}`, body: '{"q":1}', depositTx: dep }));
      assert.equal(((await r.json()) as { error: string }).error, "invalid_deposit");
    }

    s.now.t += 10 * 60_000;
    const stale = signed(s, agent, { requestId: "r5", body: '{"q":1}' });
    s.now.t -= 10 * 60_000;
    assert.equal(((await (await post(stale)).json()) as { error: string }).error, "stale_request");
  } finally {
    s.close();
  }
});

test("the ledger file is the Go paywall's format and survives a restart", async () => {
  const path = join(mkdtempSync(join(tmpdir(), "ledger-")), "ledger.json");
  const a = new FileLedger(path);
  a.credit("DEP1", "aether1abc", 50_000n);
  assert.deepEqual(a.charge("aether1abc", "r1", 10_000n, Date.now() + 60_000), { balance: 40_000n, ok: true, fresh: true });
  const onDisk = JSON.parse(readFileSync(path, "utf8"));
  assert.deepEqual(Object.keys(onDisk).sort(), ["balances", "deposits", "requests", "withdrawals"]);
  assert.equal(onDisk.balances["aether1abc"], "40000");
  const b = new FileLedger(path);
  assert.equal(b.balance("aether1abc"), 40_000n);
  assert.deepEqual(b.charge("aether1abc", "r1", 10_000n, Date.now() + 60_000), { balance: 40_000n, ok: false, fresh: false });
  assert.deepEqual(b.credit("DEP1", "aether1abc", 50_000n), { balance: 40_000n, credited: false });
});

test("withdrawals: paid back once to the signer, via the TS buyer client", async () => {
  const s = await setup({ payout: true });
  try {
    const agent = Key.random();
    const dep = s.chain.pay(s.seller.address, 50_000n, depositMemo("weather", agent.address));
    let r = await fetch(s.url + "/forecast", { method: "POST", headers: { "X-PAYMENT": signed(s, agent, { requestId: "r1", depositTx: dep }) } });
    assert.equal(r.status, 200);

    const w = await withdrawPrepaid(s.client, agent, s.url + "/anything", { allowPrivate: true, withdrawalId: "w1" });
    assert.equal(w.status, "pending");
    assert.equal(w.amountUaeth, 40_000n);
    assert.equal(w.balanceUaeth, 0n);
    assert.equal(s.chain.broadcasts.length, 1);
    const payout = s.chain.broadcasts[0];

    // Once it's in a block, asking again reports it without sending anything new.
    s.chain.include(payout, w.txHash!, 0, []);
    const again = await withdrawPrepaid(s.client, agent, s.url, { allowPrivate: true, withdrawalId: "w1" });
    assert.equal(again.status, "confirmed");
    assert.equal(again.txHash, w.txHash);
    assert.equal(s.chain.broadcasts.length, 1);

    await assert.rejects(withdrawPrepaid(s.client, agent, s.url, { allowPrivate: true, withdrawalId: "w2" }), { code: "INSUFFICIENT_PREPAID_BALANCE" });
    await assert.rejects(withdrawPrepaid(s.client, agent, s.url, { allowPrivate: true, withdrawalId: "w1", amount: "0.03 AETH" }), { code: "IDEMPOTENCY_CONFLICT" });
  } finally {
    s.close();
  }
});

test("withdrawals: a rejected payout returns the balance; an unknown outcome is never paid twice", async () => {
  const path = join(mkdtempSync(join(tmpdir(), "ledger-")), "ledger.json");
  const s = await setup({ payout: true, ledgerPath: path });
  try {
    const agent = Key.random();
    const dep = s.chain.pay(s.seller.address, 50_000n, depositMemo("weather", agent.address));
    assert.equal((await fetch(s.url + "/q", { method: "POST", headers: { "X-PAYMENT": signed(s, agent, { path: "/q", requestId: "r1", depositTx: dep }) } })).status, 200);

    s.chain.broadcast = () => ({ code: 5, codespace: "sdk", log: "insufficient funds" });
    await assert.rejects(withdrawPrepaid(s.client, agent, s.url, { allowPrivate: true, withdrawalId: "w1" }), { code: "WITHDRAWAL_FAILED" });
    assert.equal(new FileLedger(path).balance(agent.address), 40_000n, "nothing paid, balance back");

    // The node errors on broadcast: the payout is saved, so a retry re-sends the same bytes.
    s.chain.broadcast = () => { throw new Error("connection reset"); };
    const first = await withdrawPrepaid(s.client, agent, s.url, { allowPrivate: true, withdrawalId: "w1" });
    assert.equal(first.status, "pending");
    assert.equal(first.balanceUaeth, 0n);
    s.chain.broadcast = () => ({ code: 0 });
    const second = await withdrawPrepaid(s.client, agent, s.url, { allowPrivate: true, withdrawalId: "w1" });
    assert.equal(second.txHash, first.txHash);
    const sent = s.chain.broadcasts.slice(-2);
    assert.deepEqual(sent[0], sent[1], "identical bytes");
  } finally {
    s.close();
  }
});

test("fetchPaid (the TS buyer) pays a TS seller", async () => {
  const s = await setup();
  try {
    // The fake chain includes whatever the buyer broadcasts, with its transfer.
    const buyer = Key.random();
    s.chain.broadcast = (tx) => {
      const hash = Buffer.from(sha256(tx)).toString("hex").toUpperCase();
      s.chain.include(tx, hash, 0, [{ sender: buyer.address, recipient: s.seller.address, amount: `${pendingAmount}uaeth` }]);
      return { code: 0 };
    };
    let pendingAmount = 10_000n;
    const res = await fetchPaid(s.client, buyer, s.url + "/forecast", { allowPrivate: true, maxAmount: "0.01 AETH", confirmTimeoutMs: 2000 });
    assert.equal(res.status, "paid");
    assert.equal(res.response!.status, 200);

    pendingAmount = 50_000n;
    const pre = await fetchPaid(s.client, buyer, s.url + "/forecast", { allowPrivate: true, maxAmount: "0.01 AETH", prepay: "0.05 AETH", requestId: "p1", confirmTimeoutMs: 2000 });
    assert.equal(pre.status, "paid");
    assert.equal(pre.balanceUaeth, 40_000n);
    const next = await fetchPaid(s.client, buyer, s.url + "/forecast", { allowPrivate: true, maxAmount: "0.01 AETH", prepay: "0.05 AETH", requestId: "p2" });
    assert.equal(next.balanceUaeth, 30_000n);
    assert.equal(s.served.map((p) => p.scheme).join(","), "aether-memo,aether-prepaid,aether-prepaid");
  } finally {
    s.close();
  }
});

test("a manifest can't point the withdrawal at another host", async () => {
  let hits = 0;
  const server = createServer((req, res) => {
    if (req.url === "/.well-known/x402") {
      res.end(JSON.stringify({ x402Version: 1, network: CHAIN, payTo: Key.random().address, withdrawPath: "@evil.example/w" }));
      return;
    }
    hits++;
    res.end();
  });
  await new Promise<void>((r) => server.listen(0, "127.0.0.1", r));
  try {
    const url = `http://127.0.0.1:${(server.address() as { port: number }).port}`;
    const client = new AetherClient({ rpc: "http://node", chainId: CHAIN });
    await assert.rejects(withdrawPrepaid(client, Key.random(), url, { allowPrivate: true }), { code: "PAYMENT_UNSUPPORTED" });
    assert.equal(hits, 0);
  } finally {
    server.close();
  }
});

function autoInclude(s: Setup, buyer: Key, amount: { n: bigint }) {
  s.chain.broadcast = (tx) => {
    s.chain.include(tx, Buffer.from(sha256(tx)).toString("hex").toUpperCase(), 0, [{ sender: buyer.address, recipient: s.seller.address, amount: `${amount.n}uaeth` }]);
    return { code: 0 };
  };
}

test("receipts: each paid response carries one that the buyer verifies", async () => {
  const s = await setup({ receipts: true });
  try {
    const buyer = Key.random();
    const amount = { n: 10_000n };
    autoInclude(s, buyer, amount);
    const m = await fetchPaid(s.client, buyer, s.url + "/forecast/s%C3%A3o?x=1", { allowPrivate: true, method: "POST", body: '{"d":1}', maxAmount: "0.01 AETH", confirmTimeoutMs: 2000 });
    assert.equal(m.receipt?.verified, true, m.receipt?.problem);
    assert.equal(m.receipt?.receipt?.path, "/forecast/são");
    assert.equal(m.receipt?.receipt?.payTo, s.seller.address);
    assert.ok(m.receipt?.receipt?.responseHash);
    assert.deepEqual(JSON.parse(await m.response!.text()).body, { d: 1 }, "the route still gets the body");
    amount.n = 50_000n;
    const p = await fetchPaid(s.client, buyer, s.url + "/forecast", { allowPrivate: true, maxAmount: "0.01 AETH", prepay: "0.05 AETH", requestId: "p1", confirmTimeoutMs: 2000 });
    assert.equal(p.receipt?.verified, true, p.receipt?.problem);
    assert.equal(p.receipt?.receipt?.payment, "p1");
    const odd = await fetchPaid(s.client, buyer, s.url + "/a%0Ab", { allowPrivate: true, maxAmount: "0.01 AETH", prepay: "0.05 AETH", requestId: "p2" });
    assert.equal(odd.response?.status, 200, "served");
    assert.equal(odd.receipt, undefined, "without an ambiguous receipt");
  } finally {
    s.close();
  }
});

test("receipts: big or streamed responses get one without a response hash", async () => {
  const big = "x".repeat((4 << 20) + 10);
  const s = await setup({
    receipts: true,
    respond: (res) => {
      res.setHeader("Content-Type", "text/plain");
      res.write(big.slice(0, 1000));
      res.end(big.slice(1000));
    },
  });
  try {
    const buyer = Key.random();
    autoInclude(s, buyer, { n: 10_000n });
    const m = await fetchPaid(s.client, buyer, s.url + "/big", { allowPrivate: true, maxAmount: "0.01 AETH", confirmTimeoutMs: 2000 });
    assert.equal((await m.response!.text()).length, big.length);
    assert.equal(m.receipt?.verified, true, m.receipt?.problem);
    assert.equal(m.receipt?.receipt?.responseHash, undefined);
  } finally {
    s.close();
  }
});

test("receipts: a response changed after signing is caught; a wrong key is refused at start", async () => {
  const s = await setup({ receipts: true });
  const proxy = createServer(async (req, res) => {
    const r = await fetch(s.url + req.url, { method: req.method, headers: req.headers as Record<string, string> });
    const headers: Record<string, string> = {};
    r.headers.forEach((v, k) => { if (k !== "content-length" && k !== "transfer-encoding") headers[k] = v; });
    res.writeHead(r.status, headers);
    res.end(r.status === 200 ? "tampered" : Buffer.from(await r.arrayBuffer()));
  });
  await new Promise<void>((r) => proxy.listen(0, "127.0.0.1", r));
  try {
    const buyer = Key.random();
    autoInclude(s, buyer, { n: 10_000n });
    const url = `http://127.0.0.1:${(proxy.address() as { port: number }).port}/forecast`;
    const m = await fetchPaid(s.client, buyer, url, { allowPrivate: true, maxAmount: "0.01 AETH", confirmTimeoutMs: 2000 });
    assert.equal(m.receipt?.verified, false);
    assert.match(m.receipt?.problem ?? "", /host|responseHash/);
  } finally {
    proxy.close();
    s.close();
  }
  const other = Key.random();
  assert.throws(() => new Paywall({ client: s.client, payTo: s.seller.address, price: "0.01 AETH", receipts: { key: other } }), /receipts wouldn't verify/);
  const d = createReceiptDelegation(s.seller, other.address, Math.floor(Date.now() / 1000) + 3600);
  assert.doesNotThrow(() => new Paywall({ client: s.client, payTo: s.seller.address, price: "0.01 AETH", receipts: { key: other, delegation: d } }));
});

test("USDC: priced in USDC, the paywall charges only USDC, as cmd/paywall does", async () => {
  assert.throws(
    () => new Paywall({ client: new AetherClient({ rpc: "http://node", chainId: CHAIN }), payTo: Key.random().address, price: "0.05 USDC", usdcChannel: "channel-3", prepaid: { ledger: "", minDeposit: "0.1 AETH" } }),
    /minDeposit is in AETH but the price is in USDC/,
  );
  assert.throws(() => new Paywall({ client: new AetherClient({ rpc: "http://node", chainId: CHAIN }), payTo: Key.random().address, price: "0.05 USDC" }), /unknown unit "USDC"/);

  const s = await setup({ price: "0.05 USDC", minDeposit: "0.1 USDC", usdcChannel: "channel-3", receipts: true });
  try {
    const denom = s.pw.asset.denom;
    assert.match(denom, /^ibc\/[0-9A-F]{64}$/);
    const q = await quote(s.url + "/forecast");
    const a = q.accepts[0] as (typeof q.accepts)[0] & { asset: string };
    assert.equal(a.asset, denom);
    assert.equal(a.maxAmountRequired, "50000");
    assert.equal(a.extra.symbol, "USDC");
    assert.equal(a.extra.amount, "0.05");
    assert.equal(a.extra.amountAeth, undefined, "no AETH figure for a USDC price");
    assert.match(a.extra.instructions, /50000|uusdc \(of the asset field's denom\)/);
    assert.doesNotMatch(a.extra.instructions, / uaeth/);
    assert.equal(q.accepts[1].extra.minDeposit, "100000");
    assert.match((q as { message?: string }).message ?? "", /50000uusdc \(0\.05 USDC\)/);

    const m = await (await fetch(s.url + "/.well-known/x402")).json();
    assert.equal(m.asset, denom);
    assert.equal(m.symbol, "USDC");
    assert.equal(m.priceAmount, "0.05");
    assert.equal(m.price, "50000");
    assert.equal(m.priceAeth, undefined);

    const invoice = q.accepts[0].extra.invoice;
    const present = (hash: string) => fetch(s.url + "/forecast", { headers: { "X-PAYMENT": memoPaymentHeader(CHAIN, invoice, hash) } });
    // The same number of uaeth is not a USDC payment.
    const inAeth = s.chain.pay(s.seller.address, 50_000n, memoFor(invoice));
    assert.equal(((await (await present(inAeth)).json()) as { error: string }).error, "insufficient_payment");

    const hash = s.chain.pay(s.seller.address, 50_000n, memoFor(invoice), 0, Key.random(), denom);
    const r = await present(hash);
    assert.equal(r.status, 200);
    const receipt = JSON.parse(Buffer.from(r.headers.get("x-payment-receipt")!, "base64").toString());
    assert.equal(receipt.amount, `50000${denom}`, "a USDC receipt can't be read as uaeth");

    // Prepaid deposits count USDC only.
    const agent = Key.random();
    const post = (h: string) => fetch(s.url + "/forecast", { method: "POST", headers: { "X-PAYMENT": h }, body: "" });
    const aethDeposit = s.chain.pay(s.seller.address, 200_000n, depositMemo("weather", agent.address));
    let p = (await (await post(signed(s, agent, { requestId: "r1", body: "", depositTx: aethDeposit, maxPrice: 50_000n }))).json()) as { error: string };
    assert.equal(p.error, "insufficient_payment");
    const deposit = s.chain.pay(s.seller.address, 200_000n, depositMemo("weather", agent.address), 0, Key.random(), denom);
    const ok = await post(signed(s, agent, { requestId: "r1", body: "", depositTx: deposit, maxPrice: 50_000n }));
    assert.equal(ok.status, 200);
    assert.equal(s.served.at(-1)!.balanceUaeth, 150_000n, "balances are in uusdc");
    p = (await (await post(signed(s, agent, { requestId: "r2", body: "", maxPrice: 49_999n }))).json()) as { error: string };
    assert.equal(p.error, "price_above_signed_max");
  } finally {
    s.close();
  }
});
