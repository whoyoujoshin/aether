import { test } from "node:test";
import assert from "node:assert/strict";
import { createServer, type IncomingMessage, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { AetherClient, AetherToolkit, Key, PaymentError, PrivateAddressError, fetchPaid, isInternalAddress, safeFetch, withdrawPrepaid } from "../src/index.js";

// aether_call_paid_api (and fetchPaid / withdrawPrepaid under it) refuse
// internal addresses unless allowPrivate, checked on the address dialed.

type Hit = { method: string; url: string; headers: IncomingMessage["headers"]; body: string };

async function serve(host: string): Promise<{ port: number; hits: Hit[]; close: () => Promise<void> }> {
  const hits: Hit[] = [];
  const srv: Server = createServer((req, res) => {
    const chunks: Buffer[] = [];
    req.on("data", (c: Buffer) => chunks.push(c));
    req.on("end", () => {
      hits.push({ method: req.method ?? "", url: req.url ?? "", headers: req.headers, body: Buffer.concat(chunks).toString() });
      if (req.url === "/redirect") {
        res.writeHead(302, { Location: "http://169.254.169.254/latest/meta-data/" }).end();
      } else if (req.url === "/empty") {
        res.writeHead(204).end();
      } else if (req.url === "/paid") {
        res.writeHead(402, { "Content-Type": "application/json", "X-Two": "a" }).end(JSON.stringify({ x402Version: 1, error: "pay", accepts: [] }));
      } else {
        res.writeHead(200, { "Content-Type": "application/json" }).end('{"free":true}');
      }
    });
  });
  await new Promise<void>((resolve, reject) => {
    srv.once("error", reject);
    srv.listen(0, host, () => resolve());
  });
  return { port: (srv.address() as AddressInfo).port, hits, close: () => new Promise((r) => srv.close(() => r())) };
}

function kit(allowPrivate = false) {
  const client = new AetherClient({ rpc: "http://127.0.0.1:1", chainId: "aether-rc-test" });
  return new AetherToolkit(client, Key.random(), {
    maxPerPayment: "0.5 AETH", dailyBudget: "1 AETH", faucetUrl: null, openerUrl: null, erc8004Rpc: null, allowPrivate,
  });
}

const code = (r: Record<string, unknown>) => (r.error as { code: string } | undefined)?.code;

/** Replaces the global fetch (the allowPrivate path) with one that records and refuses, so 10.x and 169.254.169.254 are never contacted. */
async function withRecordedFetch(fn: (seen: string[]) => Promise<void>) {
  const real = globalThis.fetch;
  const seen: string[] = [];
  globalThis.fetch = (async (input: string | URL | Request) => {
    seen.push(String(input instanceof Request ? input.url : input));
    throw new TypeError("test: not dialing out");
  }) as typeof fetch;
  try {
    await fn(seen);
  } finally {
    globalThis.fetch = real;
  }
}

test("isInternalAddress: internal ranges, mapped and NAT64 forms; public ones pass", () => {
  for (const a of ["127.0.0.1", "127.8.9.1", "::1", "[::1]", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "fe80::1", "fe80::1%eth0",
    "100.64.0.1", "0.0.0.0", "::", "fd00::1", "fc00::1", "ff02::1", "224.0.0.1", "255.255.255.255", "::ffff:127.0.0.1", "::ffff:7f00:1",
    "::ffff:a9fe:a9fe", "64:ff9b::a9fe:a9fe", "0:0:0:0:0:0:0:1", "not-an-ip"]) {
    assert.ok(isInternalAddress(a), a);
  }
  for (const a of ["8.8.8.8", "1.1.1.1", "172.32.0.1", "100.128.0.1", "2606:4700:4700::1111", "::ffff:8.8.8.8", "64:ff9b::808:808"]) {
    assert.ok(!isInternalAddress(a), a);
  }
});

for (const host of ["127.0.0.1", "localhost", "[::1]"]) {
  test(`aether_call_paid_api refuses ${host} by default and never connects`, async () => {
    const s = await serve("127.0.0.1");
    try {
      const k = kit();
      const out = await k.callPaidApi({ url: `http://${host}:${s.port}/hello`, max_amount: "0.1 AETH" });
      assert.equal(code(out), "PRIVATE_ADDRESS", JSON.stringify(out));
      assert.match((out.error as { message: string }).message, /allowPrivate/);
      assert.equal(s.hits.length, 0, "nothing reached the local server");
      assert.equal(k.spendingStatus().spentLast24h, "0 AETH", "a refused call spends nothing");
    } finally {
      await s.close();
    }
  });
}

for (const host of ["10.1.2.3", "169.254.169.254"]) {
  test(`aether_call_paid_api refuses ${host} by default`, async () => {
    await withRecordedFetch(async (seen) => {
      const out = await kit().callPaidApi({ url: `http://${host}/latest/meta-data/`, max_amount: "0.1 AETH" });
      assert.equal(code(out), "PRIVATE_ADDRESS", JSON.stringify(out));
      assert.deepEqual(seen, []);
    });
  });
}

test("aether_call_paid_api refuses other schemes", async () => {
  assert.equal(code(await kit().callPaidApi({ url: "file:///etc/passwd", max_amount: "0.1 AETH" })), "INVALID_ARGUMENT");
  assert.equal(code(await kit(true).callPaidApi({ url: "file:///etc/passwd", max_amount: "0.1 AETH" })), "INVALID_ARGUMENT");
});

for (const host of ["127.0.0.1", "localhost"]) {
  test(`aether_call_paid_api reaches ${host} with allowPrivate`, async () => {
    const s = await serve("127.0.0.1");
    try {
      const out = await kit(true).callPaidApi({ url: `http://${host}:${s.port}/hello`, max_amount: "0.1 AETH" });
      assert.equal(out.status, "ok", JSON.stringify(out));
      assert.equal(out.httpStatus, 200);
      assert.equal(out.body, '{"free":true}');
      assert.deepEqual(s.hits.map((h) => h.url), ["/hello"]);
    } finally {
      await s.close();
    }
  });
}

for (const host of ["10.1.2.3", "169.254.169.254", "[::1]"]) {
  test(`aether_call_paid_api dials ${host} with allowPrivate`, async () => {
    await withRecordedFetch(async (seen) => {
      const out = await kit(true).callPaidApi({ url: `http://${host}/latest/meta-data/`, max_amount: "0.1 AETH" });
      assert.equal(code(out), "REQUEST_FAILED", JSON.stringify(out));
      assert.deepEqual(seen, [`http://${host}/latest/meta-data/`]);
    });
  });
}

test("aether_call_paid_api reaches a real ::1 server with allowPrivate, where there is one", async (t) => {
  let s;
  try {
    s = await serve("::1");
  } catch {
    t.skip("no IPv6 loopback here");
    return;
  }
  try {
    assert.equal(code(await kit().callPaidApi({ url: `http://[::1]:${s.port}/hello`, max_amount: "0.1 AETH" })), "PRIVATE_ADDRESS");
    const out = await kit(true).callPaidApi({ url: `http://[::1]:${s.port}/hello`, max_amount: "0.1 AETH" });
    assert.equal(out.httpStatus, 200, JSON.stringify(out));
    assert.equal(s.hits.length, 1);
  } finally {
    await s.close();
  }
});

test("redirects are not followed", async () => {
  const s = await serve("127.0.0.1");
  try {
    const out = await kit(true).callPaidApi({ url: `http://127.0.0.1:${s.port}/redirect`, max_amount: "0.1 AETH" });
    assert.equal(out.httpStatus, 302, JSON.stringify(out));
    assert.deepEqual(s.hits.map((h) => h.url), ["/redirect"]);
  } finally {
    await s.close();
  }
});

test("fetchPaid and withdrawPrepaid refuse internal addresses unless allowPrivate", async () => {
  const s = await serve("127.0.0.1");
  const client = new AetherClient({ rpc: "http://127.0.0.1:1", chainId: "aether-rc-test" });
  const key = Key.random();
  try {
    await assert.rejects(fetchPaid(client, key, `http://127.0.0.1:${s.port}/hello`, { maxAmount: "0.1 AETH" }), (e: PaymentError) => e.code === "PRIVATE_ADDRESS");
    await assert.rejects(withdrawPrepaid(client, key, `http://localhost:${s.port}`), (e: PaymentError) => e.code === "PRIVATE_ADDRESS");
    assert.equal(s.hits.length, 0);
    assert.equal((await fetchPaid(client, key, `http://127.0.0.1:${s.port}/hello`, { maxAmount: "0.1 AETH", allowPrivate: true })).status, "ok");
  } finally {
    await s.close();
  }
});

test("safeFetch: the check runs on the resolved address, and a request it allows goes through whole", async () => {
  const s = await serve("127.0.0.1");
  // Only 127.0.0.1 counts as public here, so "localhost" is resolved, checked and dialed by safeFetch itself.
  const f = safeFetch({ isInternal: (a) => a !== "127.0.0.1" });
  try {
    const got = await f(`http://localhost:${s.port}/hello?x=1`, { method: "POST", headers: { "X-Payment": "p1", "Content-Type": "application/json" }, body: '{"d":1}' });
    assert.equal(got.status, 200);
    assert.deepEqual(await got.json(), { free: true });
    const hit = s.hits[0];
    assert.equal(hit.method, "POST");
    assert.equal(hit.url, "/hello?x=1");
    assert.equal(hit.headers["x-payment"], "p1");
    assert.equal(hit.body, '{"d":1}');

    const paid = await f(`http://localhost:${s.port}/paid`);
    assert.equal(paid.status, 402);
    assert.equal(paid.headers.get("x-two"), "a");
    assert.equal(((await paid.json()) as { error: string }).error, "pay");

    assert.equal((await f(`http://localhost:${s.port}/redirect`)).status, 302, "a redirect comes back as it is");
    const empty = await f(`http://localhost:${s.port}/empty`);
    assert.equal(empty.status, 204);
    assert.equal(empty.body, null);

    // The default check: "localhost" resolves to loopback, refused at connect time.
    await assert.rejects(safeFetch()(`http://localhost:${s.port}/hello`), PrivateAddressError);
    assert.equal(s.hits.length, 4);
  } finally {
    await s.close();
  }
});
