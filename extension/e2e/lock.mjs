// The auto-lock in a real Chromium, against a devnet: a website's requests
// and an open approval window must not push the lock out; the person's own
// use of the popup must.
//
//   source <work>/env.sh            (e2e/devnet.sh writes it)
//   node e2e/lock.mjs <work dir of e2e/devnet.sh> <out dir>
//
// Needs: the devnet running; extension/dist built with AETHER_DEV=1 (or
// AETHER_E2E_EXT naming another unpacked build); clients/ts/dist built.
//
//   AETHER_E2E_LOCK_MINUTES   the auto-lock under test, default 1. The
//                             popup offers 5, 15 and 60: 1 is written to the
//                             extension's storage, as the popup's setting
//                             is, and armed by a click in the popup. "5"
//                             picks "5 minutes" in Settings instead.
//   AETHER_E2E_CASES          which cases to run, default "reads,pending,window,use"
//   AETHER_E2E_EXPECT         "locks" (default) or "stays-unlocked": what the
//                             first three cases must show. A build from before
//                             the fix shows "stays-unlocked"; with that
//                             setting this script passes only if it does.
//
// Cases:
//   reads    a connected page asks aether_chainId and aether_accounts four
//            times a second, past the lock time
//   pending  the same, plus a payment request left waiting in its approval
//            window; after the lock, the window asks for the password and
//            the approved payment lands
//   window   no page activity: one payment request, its approval window left
//            open past the lock time
//   use      a click in the popup before the lock time moves the lock out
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
const SITE = Number(process.env.AETHER_E2E_SITE_PORT) + 1;
if (!RPC || !CHAIN || !SITE) throw new Error("source the devnet's env.sh first (AETHER_E2E_RPC, AETHER_E2E_CHAIN_ID, AETHER_E2E_SITE_PORT)");
if (!/^http:\/\/(127\.0\.0\.1|localhost):\d+$/.test(RPC)) throw new Error(`${RPC}: this test talks to a devnet on this computer only`);
const EXT = process.env.AETHER_E2E_EXT || join(repo, "extension/dist");
const MINUTES = Number(process.env.AETHER_E2E_LOCK_MINUTES || 1);
const CASES = (process.env.AETHER_E2E_CASES || "reads,pending,window,use").split(",");
const EXPECT_LOCK = (process.env.AETHER_E2E_EXPECT || "locks") === "locks";
const PASSWORD = "e2e-password-1";
const { Key, AetherClient } = await import(join(repo, "clients/ts/dist/src/index.js"));

const results = [];
const t0 = Date.now();
const clock = (ms = Date.now()) => new Date(ms).toISOString().slice(11, 23);
const log = (s) => console.log(`${clock()} ${s}`);
const check = (name, cond, detail = "") => {
  results.push({ name, ok: !!cond, detail });
  console.log(`${clock()} ${cond ? "ok  " : "FAIL"} ${name}${detail ? `: ${detail}` : ""}`);
};
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const aetherd = (...a) =>
  execFileSync(join(W, "bin/aetherd"), [...a, "--home", join(W, "a/.aether"), "--keyring-backend", "test"], { env: { ...process.env, HOME: join(W, "a") }, encoding: "utf8" });
const chain = new AetherClient({ rpc: RPC, chainId: CHAIN });
const balance = (addr) => chain.balance(addr);
const height = async () => Number((await (await fetch(`${RPC}/status`)).json()).result.sync_info.latest_block_height);

const { key: user, mnemonic } = Key.generate();
const other = Key.generate().key;
aetherd("tx", "bank", "send", "miner", user.address, "2000000uaeth", "--chain-id", CHAIN, "--node", RPC.replace(/^http/, "tcp"), "--gas-prices", "0.0001uaeth", "--gas", "400000", "-y");
for (let i = 0; i < 30 && (await balance(user.address)) === 0n; i++) await sleep(1000);
check("the test account is funded on the devnet", (await balance(user.address)) === 2_000_000n, user.address);

const site = spawn("node", [join(here, "server.mjs"), String(SITE), here, "aether1none"], { stdio: "inherit" });
await sleep(800);

const ctx = await chromium.launchPersistentContext(mkdtempSync(join(tmpdir(), "aether-pay-lock-")), {
  channel: "chromium",
  headless: !process.env.AETHER_E2E_HEADED,
  // Nothing but this computer resolves, and no proxy is used.
  args: [`--disable-extensions-except=${EXT}`, `--load-extension=${EXT}`, "--no-proxy-server", "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE localhost, EXCLUDE 127.0.0.1"],
  viewport: { width: 1000, height: 700 },
  deviceScaleFactor: 1,
});
// Requests to anywhere else (a fresh wallet names the public node until
// Settings moves it): each must fail to resolve, none may be answered.
const outside = { asked: [], unresolved: 0, answered: [] };
const isOutside = (url) => {
  const u = new URL(url);
  return (u.protocol === "http:" || u.protocol === "https:") && u.hostname !== "127.0.0.1" && u.hostname !== "localhost";
};
ctx.on("request", (r) => isOutside(r.url()) && outside.asked.push(new URL(r.url()).host));
ctx.on("requestfailed", (r) => isOutside(r.url()) && r.failure()?.errorText === "net::ERR_NAME_NOT_RESOLVED" && outside.unresolved++);
ctx.on("response", (r) => isOutside(r.url()) && outside.answered.push(r.url()));
let failed;
try {
  let [sw] = ctx.serviceWorkers();
  if (!sw) sw = await ctx.waitForEvent("serviceworker");
  const id = new URL(sw.url()).host;
  log(`Chromium ${ctx.browser()?.version() ?? "?"}, extension ${id} loaded unpacked from ${EXT}`);

  // Reads the extension's storage and alarm from one of its own URLs that
  // runs no script and sends the worker nothing, so looking never counts
  // as use and works whether or not Chrome has stopped the worker.
  const obs = await ctx.newPage();
  await obs.goto(`chrome-extension://${id}/icon.png`);
  const look = () =>
    obs.evaluate(async () => {
      const [s, a] = await Promise.all([chrome.storage.session.get("vaultKey"), chrome.alarms.get("autolock")]);
      return { unlocked: typeof s.vaultKey === "string", alarm: a?.scheduledTime };
    });

  const approval = async () => {
    const w = await ctx.waitForEvent("page", { predicate: (p) => p.url().includes("/approve.html") });
    await w.waitForSelector(".origin");
    await w.setViewportSize({ width: 400, height: 660 });
    return w;
  };

  // --- set up: recover, point at the devnet, connect the page ---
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
  if (MINUTES === 5) {
    await pop.locator("select").last().selectOption("5");
  } else {
    // What Settings writes, with a shorter time than it offers.
    await obs.evaluate(async (m) => {
      const { meta } = await chrome.storage.local.get("meta");
      await chrome.storage.local.set({ meta: { ...meta, autoLockMinutes: m } });
    }, MINUTES);
  }
  await pop.getByRole("button", { name: "Wallet" }).click();
  await pop.locator(".balance", { hasText: "2 AETH" }).waitFor({ timeout: 15000 });
  await pop.screenshot({ path: join(OUT, "1-unlocked.png") });

  const page = await ctx.newPage();
  await page.goto(`http://127.0.0.1:${SITE}/test.html`);
  const conn = page.evaluate(() => window.t.connect());
  const cw = await approval();
  await cw.getByRole("button", { name: "Connect" }).click();
  check("the page is connected", (await conn).v?.[0] === user.address);

  // The person's last use: a click in the popup, which arms the alarm.
  const use = async () => {
    await pop.bringToFront();
    await pop.getByRole("button", { name: "Activity" }).click();
    await pop.getByRole("button", { name: "Wallet" }).click();
    await sleep(700);
    return look();
  };
  const unlock = async () => {
    await pop.bringToFront();
    await pop.reload();
    const field = pop.locator('input[type="password"]');
    if (await field.count()) {
      await field.fill(PASSWORD);
      await pop.getByRole("button", { name: "Unlock" }).click();
    }
    await pop.getByText("AETHER PAY").waitFor();
  };
  const hammer = (on) =>
    page.evaluate((on) => {
      clearInterval(window.__h);
      window.__n ??= { sent: 0, ok: 0, err: 0 };
      if (!on) return window.__n;
      window.__h = setInterval(() => {
        for (const method of ["aether_chainId", "aether_accounts"]) {
          window.__n.sent++;
          window.aether.request({ method }).then(
            () => window.__n.ok++,
            () => window.__n.err++,
          );
        }
      }, 250);
      return window.__n;
    }, on);

  // Watches until `until`, a second at a time: when the vault key went, and
  // every time the alarm moved.
  const watch = async (until, armed) => {
    let lockedAt;
    let alarm = armed;
    const moves = [];
    while (Date.now() < until) {
      const s = await look();
      if (s.alarm !== undefined && s.alarm !== alarm) {
        moves.push(s.alarm);
        alarm = s.alarm;
      }
      if (!s.unlocked && lockedAt === undefined) {
        lockedAt = Date.now();
        break;
      }
      await sleep(500);
    }
    return { lockedAt, moves, last: await look() };
  };
  const verdict = (name, armed, r) => {
    const late = r.lockedAt === undefined ? undefined : r.lockedAt - armed;
    const detail =
      `lock due ${clock(armed)}; ` +
      (r.lockedAt === undefined ? `still unlocked ${Math.round((Date.now() - armed) / 1000)} s after it` : `locked by ${clock(r.lockedAt)} (${late >= 0 ? "+" : ""}${Math.round(late)} ms)`) +
      `; the alarm moved ${r.moves.length} time(s)${r.moves.length ? `, last to ${clock(r.moves.at(-1))}` : ""}`;
    if (EXPECT_LOCK) check(name, r.lockedAt !== undefined && Math.abs(late) < 5000 && r.moves.length === 0, detail);
    else check(`${name} [before the fix: expected to stay unlocked]`, r.lockedAt === undefined && r.moves.length > 0, detail);
    return r.lockedAt !== undefined;
  };
  const grace = 20_000;

  if (CASES.includes("reads")) {
    log("--- reads: a connected page asks four times a second");
    await unlock();
    const { alarm: armed } = await use();
    log(`armed by a click in the popup: lock due ${clock(armed)} (${MINUTES} min)`);
    await page.bringToFront();
    await hammer(true);
    const r = await watch(armed + grace, armed);
    const n = await hammer(false);
    verdict("page requests don't keep the wallet unlocked", armed, r);
    log(`the page sent ${n.sent} requests, ${n.ok} answered, ${n.err} refused`);
    if (r.lockedAt !== undefined) {
      const acc = await page.evaluate(() => window.t.accounts());
      log(`after the lock the page still reads its account: ${JSON.stringify(acc.v)}`);
      await pop.bringToFront();
      await pop.reload();
      await pop.locator('input[type="password"]').waitFor();
      await pop.screenshot({ path: join(OUT, "2-locked-after-page-requests.png") });
      check("the popup asks for the password after the lock", true);
    } else {
      await pop.bringToFront();
      await pop.reload();
      await pop.getByText("AETHER PAY").waitFor();
      await pop.screenshot({ path: join(OUT, "2-still-unlocked-after-page-requests.png") });
    }
  }

  for (const c of ["pending", "window"]) {
    if (!CASES.includes(c)) continue;
    log(c === "pending" ? "--- pending: page requests and a payment left waiting" : "--- window: an approval window left open, no page activity");
    await unlock();
    const { alarm: armed0 } = await use();
    await page.bringToFront();
    const before = await balance(other.address);
    const pay = page.evaluate((to) => window.t.pay(to, "0.3 AETH"), other.address);
    const w = await approval();
    // Before the fix the request itself moved the alarm: the lock is due
    // from whatever the alarm says once the window is up.
    const armed = EXPECT_LOCK ? armed0 : (await look()).alarm;
    log(`lock due ${clock(armed)}; the approval window is open`);
    if (c === "pending") await w.screenshot({ path: join(OUT, "3-approval-window.png") });
    if (c === "pending") await hammer(true);
    const r = await watch(armed + grace + (c === "window" ? 25_000 : 0), armed);
    if (c === "pending") log(`the page sent ${(await hammer(false)).sent} requests`);
    const locked = verdict(c === "pending" ? "a waiting payment and page requests don't keep the wallet unlocked" : "an open approval window doesn't keep the wallet unlocked", armed, r);
    check(`${c}: nothing was paid while it waited`, (await balance(other.address)) === before);
    await w.bringToFront();
    await w.getByRole("button", { name: "Approve" }).click();
    if (locked) {
      await w.locator(".error", { hasText: "locked" }).waitFor({ timeout: 10000 });
      await w.locator('input[type="password"]').waitFor();
      check(`${c}: Approve in the stale window is refused and asks for the password`, (await balance(other.address)) === before, (await w.locator(".error").innerText()).trim());
      await w.screenshot({ path: join(OUT, c === "pending" ? "4-approve-refused-locked.png" : "5-window-locked.png") });
      await w.locator('input[type="password"]').fill(PASSWORD);
      await w.getByRole("button", { name: "Approve" }).click();
    }
    const p = await pay;
    const h = await height();
    check(`${c}: the payment ${locked ? "lands once the password is given" : "was sent with no password asked"}`, p.ok && (await balance(other.address)) === before + 300_000n, `${p.v?.txHash} ${p.v?.status}, tip ${h}, recipient ${before} -> ${await balance(other.address)} uaeth`);
    const after = await look();
    log(`after approving: unlocked ${after.unlocked}, lock due ${after.alarm ? clock(after.alarm) : "-"}`);
  }

  if (CASES.includes("use")) {
    log("--- use: a click in the popup moves the lock out");
    await unlock();
    const { alarm: first } = await use();
    log(`armed: lock due ${clock(first)}`);
    await sleep(Math.max(0, first - Date.now() - 20_000));
    const { alarm: second } = await use();
    log(`a click in the popup at ${clock()}: lock now due ${clock(second)}`);
    check("a click in the popup moves the lock out", second - first > 5_000, `${clock(first)} -> ${clock(second)}`);
    await sleep(Math.max(0, first + 8_000 - Date.now()));
    check("still unlocked after the first lock time", (await look()).unlocked, `at ${clock()}, ${Math.round((Date.now() - first) / 1000)} s past it`);
    const r = await watch(second + grace, second);
    const late = r.lockedAt === undefined ? undefined : r.lockedAt - second;
    check("and locks at the new time", late !== undefined && Math.abs(late) < 5000, r.lockedAt === undefined ? "still unlocked" : `locked by ${clock(r.lockedAt)} (${late >= 0 ? "+" : ""}${Math.round(late)} ms)`);
  }
  check(
    "nothing outside this computer was reached",
    outside.answered.length === 0 && outside.unresolved === outside.asked.length,
    outside.asked.length ? `${outside.asked.length} request(s) to ${[...new Set(outside.asked)].join(", ")}: ${outside.unresolved} failed to resolve (--host-resolver-rules), ${outside.answered.length} answered` : "no request left it",
  );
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
console.log(bad.length ? `FAIL: ${bad.length} of ${results.length} checks` : `PASS: ${results.length} checks (${Math.round((Date.now() - t0) / 1000)} s)`);
process.exit(bad.length ? 1 : 0);
