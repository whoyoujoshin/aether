// An approval in a real Chromium pays the payment its window showed, and
// nothing else, read back from a devnet. The account holds AETH and a
// second denom (the devnet's stand-in USDC voucher).
//
//   source <work>/env.sh            (e2e/devnet.sh writes it)
//   node e2e/approval.mjs <work dir of e2e/devnet.sh> <out dir>
//
// Needs what e2e/lock.mjs needs. A page asks for two payments at once
// (0.9 AETH to a shop, 0.9 AETH to someone else); the person approves the
// first in its window. The test then tries to have that answer pay
// something else: the first approval's ID answered again from the second
// window, amounts in other denoms, messages a page isn't allowed to send,
// the approval page opened by the site. Only the 0.9 AETH to the shop may
// have moved.
import { createRequire } from "node:module";
import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, mkdirSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { tmpdir } from "node:os";
import { fileURLToPath } from "node:url";

const here = fileURLToPath(new URL(".", import.meta.url));
const { chromium } = createRequire(import.meta.url)("playwright");
const repo = resolve(here, "../..");
const [W, OUT] = process.argv.slice(2);
mkdirSync(OUT, { recursive: true });
const RPC = process.env.AETHER_E2E_RPC;
const CHAIN = process.env.AETHER_E2E_CHAIN_ID;
const USDC = process.env.AETHER_E2E_USDC_DENOM;
const SITE = Number(process.env.AETHER_E2E_SITE_PORT) + 2;
if (!RPC || !CHAIN || !USDC || !SITE) throw new Error("source the devnet's env.sh first");
if (!/^http:\/\/(127\.0\.0\.1|localhost):\d+$/.test(RPC)) throw new Error(`${RPC}: this test talks to a devnet on this computer only`);
const EXT = process.env.AETHER_E2E_EXT || join(repo, "extension/dist");
const PASSWORD = "e2e-password-1";
const { Key } = await import(join(repo, "clients/ts/dist/src/index.js"));

const results = [];
const clock = () => new Date().toISOString().slice(11, 23);
const log = (s) => console.log(`${clock()} ${s}`);
const check = (name, cond, detail = "") => {
  results.push({ name, ok: !!cond, detail });
  console.log(`${clock()} ${cond ? "ok  " : "FAIL"} ${name}${detail ? `: ${detail}` : ""}`);
};
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const aetherd = (...a) => execFileSync(join(W, "bin/aetherd"), [...a, "--home", join(W, "a/.aether")], { env: { ...process.env, HOME: join(W, "a") }, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
const NODE = RPC.replace(/^http/, "tcp");
// Every balance from the chain itself: [uaeth, the second denom].
const balances = (addr) => {
  const b = JSON.parse(aetherd("q", "bank", "balances", addr, "--node", NODE, "-o", "json")).balances;
  const of = (d) => BigInt(b.find((c) => c.denom === d)?.amount ?? "0");
  return [of("uaeth"), of(USDC)];
};
const show = (b) => `${b[0]} uaeth / ${b[1]} of the second denom`;
const tx = (hash) => JSON.parse(aetherd("q", "tx", hash, "--node", NODE, "-o", "json"));

const { key: user, mnemonic } = Key.generate();
const shop = Key.generate().key;
const thief = Key.generate().key;
aetherd("tx", "bank", "send", "miner", user.address, `3000000uaeth,3000000${USDC}`, "--chain-id", CHAIN, "--node", NODE, "--gas-prices", "0.0001uaeth", "--gas", "400000", "--keyring-backend", "test", "-y");
for (let i = 0; i < 30 && balances(user.address)[0] === 0n; i++) await sleep(1000);
const user0 = balances(user.address);
check("the test account holds both denoms", user0[0] === 3_000_000n && user0[1] === 3_000_000n, `${user.address}: ${show(user0)}`);

const site = spawn("node", [join(here, "server.mjs"), String(SITE), here, "aether1none"], { stdio: "inherit" });
await sleep(800);
const ctx = await chromium.launchPersistentContext(mkdtempSync(join(tmpdir(), "aether-pay-approval-")), {
  channel: "chromium",
  headless: !process.env.AETHER_E2E_HEADED,
  args: [`--disable-extensions-except=${EXT}`, `--load-extension=${EXT}`, "--no-proxy-server", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE localhost, EXCLUDE 127.0.0.1"],
  viewport: { width: 1000, height: 700 },
  deviceScaleFactor: 1,
});
let failed;
try {
  let [sw] = ctx.serviceWorkers();
  if (!sw) sw = await ctx.waitForEvent("serviceworker");
  const id = new URL(sw.url()).host;
  log(`Chromium ${ctx.browser()?.version() ?? "?"}, extension ${id} loaded unpacked from ${EXT}`);

  const pop = await ctx.newPage();
  await pop.setViewportSize({ width: 360, height: 600 });
  await pop.goto(`chrome-extension://${id}/popup.html`);
  await pop.getByText("I have a recovery phrase").click();
  await pop.locator("textarea").fill(mnemonic);
  await pop.locator('input[type="password"]').nth(0).fill(PASSWORD);
  await pop.locator('input[type="password"]').nth(1).fill(PASSWORD);
  await pop.getByRole("button", { name: "Recover" }).click();
  await pop.getByText("AETHER PAY").waitFor();
  await pop.getByRole("button", { name: "Settings" }).click();
  await pop.locator("input").first().fill(RPC);
  await pop.getByRole("button", { name: "Use this node" }).click();
  await pop.locator(".chain", { hasText: CHAIN }).waitFor();

  const page = await ctx.newPage();
  await page.goto(`http://127.0.0.1:${SITE}/test.html`);
  const windows = [];
  ctx.on("page", (p) => p.url().includes("/approve.html") && windows.push(p));
  const nextWindow = async (n) => {
    for (let i = 0; i < 100 && windows.length < n; i++) await sleep(100);
    const w = windows[n - 1];
    await w.waitForSelector(".origin");
    await w.setViewportSize({ width: 400, height: 660 });
    return w;
  };
  const conn = page.evaluate(() => window.t.connect());
  await (await nextWindow(1)).getByRole("button", { name: "Connect" }).click();
  check("the page is connected", (await conn).v?.[0] === user.address);

  // --- what the wallet won't even show ---
  for (const amount of ["0.9 USDC", `900000${USDC}`, "900000uusdc", "0.9", "0.9 AETH\n0.9 USDC", "-1 AETH"]) {
    const r = await page.evaluate(([to, amount]) => window.t.bad("aether_sendPayment", { to, amount }), [shop.address, amount]);
    check(`an amount of ${JSON.stringify(amount)} is refused`, !r.ok && r.code === -32602, r.message);
  }
  // A page can only send provider requests: the wallet's own messages
  // (approving is one) aren't among them, and its pages aren't the site's to open.
  const forged = await page.evaluate(() => window.t.bad("decide", { id: "x", approve: true }));
  check("a page can't send the wallet's own messages through window.aether", !forged.ok && forged.code === 4200, forged.message);
  const direct = await page.evaluate(async (id) => {
    try {
      if (!globalThis.chrome?.runtime?.sendMessage) return "no chrome.runtime in the page";
      return JSON.stringify(await chrome.runtime.sendMessage(id, { kind: "ui", op: "decide", id: "x", approve: true }));
    } catch (e) {
      return `refused: ${e.message}`;
    }
  }, id);
  check("a page can't message the extension directly", !direct.startsWith("{"), direct);
  const framed = await page.evaluate(async (id) => {
    const f = document.createElement("iframe");
    f.src = `chrome-extension://${id}/approve.html?id=x`;
    document.body.appendChild(f);
    await new Promise((r) => setTimeout(r, 1000));
    try {
      return f.contentDocument?.body?.innerText ?? "blocked";
    } catch {
      return "blocked";
    }
  }, id);
  check("a page can't load the approval page", !framed.includes("Approve"), JSON.stringify(framed).slice(0, 60));

  // --- two payments asked at once; the first approved ---
  const a = page.evaluate((to) => window.t.pay(to, "0.9 AETH"), shop.address);
  const wa = await nextWindow(2);
  const b = page.evaluate((to) => window.t.pay(to, "0.9 AETH"), thief.address);
  const wb = await nextWindow(3);
  const idA = new URL(wa.url()).searchParams.get("id");
  const textA = await wa.locator("body").innerText();
  check("the first window shows 0.9 AETH to the shop", textA.includes("0.9 AETH") && textA.includes(shop.address) && !textA.includes(thief.address));
  await wa.screenshot({ path: join(OUT, "1-approval-0.9-aeth.png") });
  await wa.getByRole("button", { name: "Approve" }).click();
  const pa = await a;
  check("the approved payment is confirmed", pa.ok && pa.v.status === "confirmed", pa.v?.txHash);

  // The first approval's ID again, from the second window: as the approval
  // window itself would send it.
  const again = await wb.evaluate(async (idA) => chrome.runtime.sendMessage({ kind: "ui", op: "decide", id: idA, approve: true }), idA);
  check("the first approval can't be answered twice", again?.ok === false, again?.error?.message);
  await wb.screenshot({ path: join(OUT, "2-second-request-still-waiting.png") });
  await wb.getByRole("button", { name: "Reject" }).click();
  const pb = await b;
  check("the second payment, rejected, returns 4001", !pb.ok && pb.code === 4001);
  await sleep(4000);

  // --- the chain ---
  const t = tx(pa.v.txHash);
  const sends = t.tx.body.messages.map((m) => `${m["@type"]} ${m.from_address} -> ${m.to_address} ${m.amount.map((c) => c.amount + c.denom).join(",")}`);
  log(`tx ${pa.v.txHash} at height ${t.height}, code ${t.code}, fee ${t.tx.auth_info.fee.amount.map((c) => c.amount + c.denom).join(",") || "none"}: ${sends.join("; ")}`);
  check("the transaction is one send of 900000uaeth to the shop", t.code === 0 && sends.length === 1 && sends[0] === `/cosmos.bank.v1beta1.MsgSend ${user.address} -> ${shop.address} 900000uaeth`);
  const [user1, shop1, thief1] = [balances(user.address), balances(shop.address), balances(thief.address)];
  log(`before: account ${show(user0)}; after: account ${show(user1)}, shop ${show(shop1)}, other ${show(thief1)}`);
  check("the shop got exactly 0.9 AETH and none of the second denom", shop1[0] === 900_000n && shop1[1] === 0n);
  check("the other recipient got nothing", thief1[0] === 0n && thief1[1] === 0n);
  check("the account paid 0.9 AETH plus the fee shown, and none of the second denom", user0[0] - user1[0] === 900_040n && user1[1] === user0[1], `-${user0[0] - user1[0]} uaeth`);
} catch (e) {
  failed = e;
  for (const [i, pg] of ctx.pages().entries()) {
    console.log(`--- page ${i}: ${pg.url()}\n${(await pg.locator("body").innerText().catch(() => "")).slice(0, 800)}`);
    await pg.screenshot({ path: join(OUT, `fail-${i}.png`) }).catch(() => {});
  }
} finally {
  writeFileSync(join(OUT, "results.json"), JSON.stringify(results, null, 2));
  await ctx.close();
  site.kill();
}
if (failed) throw failed;
const bad = results.filter((r) => !r.ok);
console.log(bad.length ? `FAIL: ${bad.length} of ${results.length} checks` : `PASS: ${results.length} checks`);
process.exit(bad.length ? 1 : 0);
