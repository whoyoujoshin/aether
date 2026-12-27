// End-to-end test of Aether Pay (the extension) against a devnet, in Chromium.
//
//   node e2e/run.mjs <work dir of scripts/agentsim/devnet.sh> <out dir>
//
// Needs: the devnet running (its chain, its paywalls); extension/dist built
// with AETHER_DEV=1 (it may reach 127.0.0.1); explorer-web/dist built;
// clients/ts/dist built (for a test key). It recovers a funded account in
// the popup, points it at the devnet, sends from the popup, then lets a test
// page connect, pay, be refused and be rejected, pay a paywall's x402 402,
// and pays a service from the explorer's Services page.
import { createRequire } from "node:module";
import { execFileSync, spawn } from "node:child_process";
import { mkdtempSync, mkdirSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { tmpdir } from "node:os";
import { fileURLToPath } from "node:url";

const here = fileURLToPath(new URL(".", import.meta.url));
// Playwright as installed (CI, or this machine's preinstalled copy), found by require.
const { chromium } = createRequire(import.meta.url)("playwright");
const repo = resolve(here, "../..");
const [W, OUT] = process.argv.slice(2);
mkdirSync(OUT, { recursive: true });
// The defaults are scripts/agentsim/devnet.sh's; e2e/devnet.sh's env.sh sets
// the AETHER_E2E_* variables for a devnet on its own ports.
const RPC = process.env.AETHER_E2E_RPC || "http://127.0.0.1:26657";
const CHAIN = process.env.AETHER_E2E_CHAIN_ID || "aether-rc-sim";
const HELLO = process.env.AETHER_E2E_HELLO_PORT || "18411";
const { Key, AetherClient } = await import(join(repo, "clients/ts/dist/src/index.js"));

const SITE = Number(process.env.AETHER_E2E_SITE_PORT || 8899);
const results = [];
const check = (name, cond, detail = "") => {
  results.push({ name, ok: !!cond, detail });
  console.log(`${cond ? "ok  " : "FAIL"} ${name}${detail ? `: ${detail}` : ""}`);
  if (!cond) throw new Error(`${name}: ${detail}`);
};

const aetherd = (...a) =>
  execFileSync(join(W, "bin/aetherd"), [...a, "--home", join(W, "a/.aether"), "--keyring-backend", "test"], { env: { ...process.env, HOME: join(W, "a") }, encoding: "utf8" });
const chain = new AetherClient({ rpc: RPC, chainId: CHAIN });
const balance = (addr) => chain.balance(addr);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// --- a funded account to recover in the popup ---
const { key: user, mnemonic } = Key.generate();
const other = Key.generate().key;
const payee = aetherd("keys", "show", "services", "-a").trim();
aetherd("tx", "bank", "send", "miner", user.address, "500000uaeth", "--chain-id", CHAIN, "--node", RPC.replace(/^http/, "tcp"), "--gas-prices", "0.0001uaeth", "--gas", "400000", "-y");
for (let i = 0; i < 30 && (await balance(user.address)) === 0n; i++) await sleep(1000);
check("the test account is funded on the devnet", (await balance(user.address)) === 500_000n, user.address);

// --- the stand-in site ---
const site = spawn("node", [join(here, "server.mjs"), String(SITE), join(repo, "explorer-web/dist"), payee, `hello=${HELLO}`], { stdio: "inherit" });
await sleep(800);

const ext = join(repo, "extension/dist");
const ctx = await chromium.launchPersistentContext(mkdtempSync(join(tmpdir(), "aether-pay-")), {
  channel: "chromium",
  headless: true,
  // Nothing but this computer resolves: a fresh wallet names the public node
  // until Settings moves it, and the test must not reach it.
  args: [`--disable-extensions-except=${ext}`, `--load-extension=${ext}`, "--no-proxy-server", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE localhost, EXCLUDE 127.0.0.1"],
  viewport: { width: 1200, height: 900 },
});
try {
  let [sw] = ctx.serviceWorkers();
  if (!sw) sw = await ctx.waitForEvent("serviceworker");
  const id = new URL(sw.url()).host;
  check("the extension loads", !!id, id);

  // An approval window opens for a request: wait for it, act in it, return what it showed.
  const approval = async (act, shot) => {
    const w = await ctx.waitForEvent("page", { predicate: (p) => p.url().includes("/approve.html") });
    await w.waitForSelector(".origin");
    await w.setViewportSize({ width: 400, height: 660 });
    const text = await w.locator("body").innerText();
    if (shot) await w.screenshot({ path: join(OUT, shot) });
    await act(w);
    return text;
  };

  // --- the popup: recover, point at the devnet, send ---
  const pop = await ctx.newPage();
  await pop.setViewportSize({ width: 360, height: 600 });
  await pop.goto(`chrome-extension://${id}/popup.html`);
  await pop.screenshot({ path: join(OUT, "1-welcome.png") });
  await pop.getByText("I have a recovery phrase").click();
  await pop.locator("textarea").fill(mnemonic);
  await pop.locator('input[type="password"]').nth(0).fill("e2e-password-1");
  await pop.locator('input[type="password"]').nth(1).fill("e2e-password-1");
  await pop.getByRole("button", { name: "Recover" }).click();
  await pop.getByText("AETHER PAY").waitFor();
  const vault = await sw.evaluate(async () => JSON.stringify(await chrome.storage.local.get(null)));
  check("the recovery phrase isn't stored in the clear", !vault.includes(mnemonic.split(" ")[3] + " " + mnemonic.split(" ")[4]) && vault.includes('"ct"'));
  check("the popup shows the recovered account", (await pop.locator("body").innerText()).includes(user.address.slice(0, 12)));

  await pop.getByRole("button", { name: "Settings" }).click();
  await pop.locator("input").first().fill(RPC);
  await pop.getByRole("button", { name: "Use this node" }).click();
  await pop.locator(".chain", { hasText: CHAIN }).waitFor();
  check("Settings moves it to the devnet's node", true, CHAIN);
  await pop.getByRole("button", { name: "Wallet" }).click();
  await pop.locator(".balance", { hasText: "0.5 AETH" }).waitFor({ timeout: 15000 });
  await pop.screenshot({ path: join(OUT, "2-home.png") });
  check("the balance is read from the chain", true, "0.5 AETH");

  await pop.getByRole("button", { name: "Send", exact: true }).click();
  const inputs = pop.locator("form input");
  await inputs.nth(0).fill(user.address.slice(0, -1) + (user.address.endsWith("q") ? "p" : "q"));
  await inputs.nth(1).fill("0.1");
  await pop.getByRole("button", { name: "Send", exact: true }).click();
  await pop.locator(".error").waitFor();
  check("a mistyped address is refused before signing", (await pop.locator(".error").innerText()).includes("not an aether1 address"));
  await inputs.nth(0).fill("aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl");
  await pop.getByRole("button", { name: "Send", exact: true }).click();
  await pop.locator(".error", { hasText: "20-byte" }).waitFor();
  check("a 20-byte address is refused", true);
  await inputs.nth(0).fill(other.address);
  await pop.getByRole("button", { name: "Send", exact: true }).click();
  await pop.getByText("Sent").first().waitFor({ timeout: 60000 });
  await pop.screenshot({ path: join(OUT, "3-sent.png") });
  check("a send from the popup lands", (await balance(other.address)) === 100_000n, other.address);

  // --- a website: connect, pay, refuse, reject ---
  const page = await ctx.newPage();
  await page.goto(`http://127.0.0.1:${SITE}/test.html`);
  check("window.aether is there before the page's scripts", await page.evaluate(() => window.t.has()));
  check("it announces itself", (await page.evaluate(() => window.t.announced())) >= 1);
  check("aether_chainId", (await page.evaluate(() => window.t.chainId())).v === CHAIN);
  check("an unconnected site sees no accounts", (await page.evaluate(() => window.t.accounts())).v.length === 0);
  const early = await page.evaluate((to) => window.t.pay(to, "0.1 AETH"), other.address);
  check("an unconnected site can't ask for payments", !early.ok && early.code === 4100, early.message);
  check("unknown methods are refused", (await page.evaluate(() => window.t.bad("eth_sendTransaction", {}))).code === 4200);

  const conn = page.evaluate(() => window.t.connect());
  const shown = await approval((w) => w.getByRole("button", { name: "Connect" }).click(), "4-connect.png");
  check("the connect window names the site", shown.includes(`http://127.0.0.1:${SITE}`));
  const c = await conn;
  check("connecting returns the account", c.ok && c.v[0] === user.address);

  const before = await balance(other.address);
  const pay = page.evaluate((to) => window.t.pay(to, "0.25 AETH"), other.address);
  const payText = await approval((w) => w.getByRole("button", { name: "Approve" }).click(), "5-payment.png");
  check("the payment window shows the amount and recipient", payText.includes("0.25 AETH") && payText.includes(other.address));
  const p = await pay;
  check("an approved payment is confirmed on chain", p.ok && p.v.status === "confirmed" && (await balance(other.address)) === before + 250_000n, p.v?.txHash);

  const rej = page.evaluate((to) => window.t.pay(to, "1 AETH"), other.address);
  await approval((w) => w.getByRole("button", { name: "Reject" }).click());
  const r = await rej;
  check("a rejected payment returns 4001 and pays nothing", !r.ok && r.code === 4001 && (await balance(other.address)) === before + 250_000n);

  const closed = page.evaluate((to) => window.t.pay(to, "1 AETH"), other.address);
  await approval((w) => w.close());
  check("closing the window rejects", (await closed).code === 4001);

  const bad = await page.evaluate(() => window.t.bad("aether_sendPayment", { to: "aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl", amount: "1 AETH" }));
  check("a site can't ask to pay a 20-byte address", !bad.ok && bad.code === -32602, bad.message);

  // --- x402: a paywall's 402, paid from the approval window ---
  const payeeBefore = await balance(payee);
  const x = page.evaluate(() => window.t.x402());
  const xText = await approval((w) => w.getByRole("button", { name: "Approve" }).click(), "6-x402.png");
  check("the x402 window shows the price and payee", xText.includes("0.000001 AETH") && xText.includes(payee));
  const xr = await x;
  check("the paywall answered 402 first", xr.first === 402);
  check("x402: the paid request is served", xr.status === 200 && xr.paid.ok, `HTTP ${xr.status}: ${String(xr.body).slice(0, 120)}`);
  check("x402: the payee got 1 uaeth", (await balance(payee)) === payeeBefore + 1n);

  // --- locked: the approval window asks for the password first ---
  await pop.bringToFront();
  await pop.getByRole("button", { name: "Lock" }).click();
  const locked = page.evaluate((to) => window.t.pay(to, "0.01 AETH"), other.address);
  await approval(async (w) => {
    await w.locator('input[type="password"]').fill("e2e-password-1");
    await w.getByRole("button", { name: "Approve" }).click();
  }, "7-locked.png");
  check("a locked wallet unlocks in the approval window", (await locked).ok);

  // --- the explorer's Services page ---
  const ex = await ctx.newPage();
  await ex.goto(`http://127.0.0.1:${SITE}/services`);
  await ex.getByRole("button", { name: "Try it with Aether Pay" }).waitFor({ timeout: 15000 });
  const before2 = await balance(payee);
  await ex.getByRole("button", { name: "Try it with Aether Pay" }).click();
  await approval((w) => w.getByRole("button", { name: "Approve" }).click());
  await ex.getByText("HTTP 200").waitFor({ timeout: 60000 });
  await ex.screenshot({ path: join(OUT, "8-services.png"), fullPage: true });
  check("the explorer's Services page pays a service through Aether Pay", (await balance(payee)) === before2 + 1n);

  await pop.bringToFront();
  await pop.reload();
  await pop.locator('input[type="password"]').fill("e2e-password-1").catch(() => {});
  await pop.getByRole("button", { name: "Unlock" }).click().catch(() => {});
  await pop.getByRole("button", { name: "Activity" }).click();
  await pop.waitForTimeout(500);
  await pop.screenshot({ path: join(OUT, "9-activity.png") });
} catch (e) {
  // What every open page showed, to see why.
  for (const [i, pg] of ctx.pages().entries()) {
    console.log(`--- page ${i}: ${pg.url()}\n${(await pg.locator("body").innerText().catch(() => "")).slice(0, 1500)}`);
    await pg.screenshot({ path: join(OUT, `fail-${i}.png`) }).catch(() => {});
  }
  throw e;
} finally {
  writeFileSync(join(OUT, "results.json"), JSON.stringify(results, null, 2));
  await ctx.close();
  site.kill();
}
console.log(`PASS: ${results.length} checks`);
