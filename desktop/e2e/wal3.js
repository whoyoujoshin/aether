// The auto-lock in the real app (audit3 WAL-3). MODE:
//   idle   (default) walletapi --lock-after 60s (LOCK_SECONDS): (a) left idle with its own
//          timers running, the window locks after one period; (c) the
//          activity route doesn't unlock it; (b) real clicks and keys keep
//          it open for three periods and more, then it locks.
//   poll   only watch an idle window for 3.5 periods and say whether it
//          locked (for a build from before the fix; LOCK_SECONDS=120,
//          since that build's reads counted as use and the window's
//          slowest timers come round every 60 s).
//   ui5    choose "5 min" in Settings → Security, then leave it idle.
const { launch, unlock, nav, logger, sleep } = require("./lib");
const path = require("path");

const MODE = process.env.MODE || "idle";
const SHOTS = process.env.E2E_SHOTS;
const PERIOD = MODE === "ui5" ? 300 : Number(process.env.LOCK_SECONDS || 60); // seconds

(async () => {
  const log = logger(process.env.E2E_LOG);
  const desktopDir = process.env.E2E_DESKTOP || path.resolve(__dirname, "..");
  const { app, page, seen, api } = await launch({ desktopDir, dataDir: process.env.E2E_DATA, walletapi: process.env.E2E_WALLETAPI, lockAfter: MODE === "ui5" ? "" : PERIOD + "s", log });
  log(`mode ${MODE}; electron ${await app.evaluate(() => process.versions.electron)}; app at ${desktopDir}`);
  // What the window's own GET /api/keyring poll is told.
  const polls = [];
  page.on("response", async (r) => {
    if (!r.url().endsWith("/api/keyring") || r.request().method() !== "GET") return;
    try { const j = await r.json(); polls.push({ t: Date.now(), locked: j.locked }); } catch {}
  });
  const secs = (ms) => (ms / 1000).toFixed(1) + " s";
  const iso = (t) => new Date(t).toISOString();
  const lastAct = () => { const acts = seen.filter((r) => r.method === "POST"); return acts[acts.length - 1]; };
  const counts = (from, to) => {
    const m = {};
    for (const r of seen) if (r.t >= from && r.t <= to) { const k = r.method + " " + r.path.split("?")[0]; m[k] = (m[k] || 0) + 1; }
    return JSON.stringify(m);
  };
  // Waits for the window's poll to say locked, or for ms to pass.
  const waitLocked = async (ms) => {
    const start = Date.now(), n = polls.length;
    while (Date.now() - start < ms) {
      const hit = polls.slice(n).find((p) => p.locked);
      if (hit) return hit.t;
      await sleep(500);
    }
    return 0;
  };

  await unlock(page, log);
  if (MODE === "ui5") {
    await nav(page, "Settings");
    await page.click('.tabs button:has-text("5 min")');
    await sleep(1000);
    log("chose 5 min in Settings → Security; walletapi says " + JSON.stringify((await api("GET", "/api/keyring")).json));
    await nav(page, "Home");
  }
  await sleep(1500);
  await page.screenshot({ path: `${SHOTS}/wal3-${MODE}-01-unlocked-home.png` });

  // (a) idle: nothing but the window's own timers.
  const use0 = lastAct();
  log(`(a) idle from the last acting request, ${use0.method} ${use0.path} at ${iso(use0.t)}; lock period ${PERIOD} s; no input from here`);
  if (MODE === "poll") {
    const until = use0.t + 3.5 * PERIOD * 1000;
    while (Date.now() < until) await sleep(1000);
    const st = polls.filter((p) => p.t > use0.t);
    log(`after ${secs(Date.now() - use0.t)} idle (3.5 periods): the window's ${st.length} polls of /api/keyring said locked=${JSON.stringify([...new Set(st.map((p) => p.locked))])}`);
    // The first locked answer after the last unlocked one seen at the start
    // (a poll can cross the unlock itself).
    const open = st.findIndex((p) => !p.locked);
    const first = open < 0 ? null : st.slice(open).find((p) => p.locked);
    log(first ? `first locked=true at ${iso(first.t)}, ${secs(first.t - use0.t)} after last use` : "never locked");
    log("requests the window made while idle: " + counts(use0.t + 1, Date.now()));
    log("POST requests while idle: " + seen.filter((r) => r.t > use0.t && r.method === "POST").length);
    log("unlock screen shown: " + ((await page.locator("text=Unlock your wallet").count()) > 0));
    await page.screenshot({ path: `${SHOTS}/wal3-${MODE}-02-after-3.5-periods.png` });
    await app.close();
    return;
  }
  const lockedAt = await waitLocked((PERIOD + 60) * 1000);
  if (!lockedAt) { log("FAIL (a): not locked " + secs(Date.now() - use0.t) + " after last use"); }
  else log(`(a) the window's poll first saw locked=true at ${iso(lockedAt)}: ${secs(lockedAt - use0.t)} after last use (period ${PERIOD} s, the window asks every 10 s)`);
  log("(a) requests the window made while idle: " + counts(use0.t + 1, lockedAt || Date.now()));
  log("(a) POST requests while idle: " + seen.filter((r) => r.t > use0.t && r.t <= (lockedAt || Date.now()) && r.method === "POST").length);
  await page.waitForSelector("text=Unlock your wallet", { timeout: 15000 });
  await page.screenshot({ path: `${SHOTS}/wal3-${MODE}-02-locked-after-idle.png` });
  if (MODE === "ui5") { await app.close(); return; }

  // (c) the activity route unlocks nothing.
  const a1 = await api("POST", "/api/keyring/activity", {});
  const k1 = await api("GET", "/api/keyring");
  const s1 = await api("POST", "/api/send", { from: "wallet", to: "aether1z3ej4nnr8p5ypuuqcu9cuw3w9wja07zjhy0hp54j7af5u9963a5s3gqt2t", amount: "1" });
  const o1 = await api("POST", "/api/osmosis/create", {});
  log(`(c) locked: POST /api/keyring/activity -> ${a1.status} ${a1.text.trim()}; GET /api/keyring -> locked=${k1.json.locked}; POST /api/send -> ${s1.status} ${s1.text.trim()}; POST /api/osmosis/create -> ${o1.status}`);
  const before = seen.length;
  await page.mouse.click(640, 700); // a real click on the lock screen, outside the form
  await page.keyboard.press("Shift");
  await sleep(1500);
  log("(c) a real click and key on the lock screen: the window sent " + JSON.stringify(seen.slice(before).map((r) => r.method + " " + r.path)) +
    "; still on the unlock screen: " + ((await page.locator("text=Unlock your wallet").count()) > 0) + "; walletapi locked=" + (await api("GET", "/api/keyring")).json.locked);

  // (b) real input at intervals shorter than the period keeps it open.
  await unlock(page, log);
  await sleep(16000); // past the window's 15 s spacing of activity reports
  let n0 = seen.length;
  for (let i = 0; i < 6; i++) { await page.mouse.move(500 + 20 * i, 600 + 10 * i); await sleep(300); }
  await sleep(700);
  log("(b) pointer moves alone (no button): activity reports sent = " + seen.slice(n0).filter((r) => r.path === "/api/keyring/activity").length + " (the window counts keydown and pointerdown only)");
  const bStart = Date.now();
  log(`(b) input every 20 s for 3.5 periods (${3.5 * PERIOD} s), from ${iso(bStart)}`);
  n0 = seen.length;
  const pollsFrom = polls.length;
  for (let i = 0; Date.now() - bStart < 3.5 * PERIOD * 1000; i++) {
    if (i % 2 === 0) await page.mouse.click(640, 720); // empty part of Home
    else await page.keyboard.press("Shift");
    await sleep(20000);
  }
  const acts = seen.slice(n0).filter((r) => r.path === "/api/keyring/activity");
  const during = polls.slice(pollsFrom);
  log(`(b) after ${secs(Date.now() - bStart)}: ${acts.length} activity reports from the window; its ${during.length} polls said locked=${JSON.stringify([...new Set(during.map((p) => p.locked))])}; unlock screen shown: ${(await page.locator("text=Unlock your wallet").count()) > 0}`);
  await page.screenshot({ path: `${SHOTS}/wal3-${MODE}-03-still-unlocked-with-input.png` });
  const lastReport = acts[acts.length - 1].t;
  log(`(b) input stopped; last activity report at ${iso(lastReport)}`);
  const lockedAt2 = await waitLocked((PERIOD + 60) * 1000);
  if (!lockedAt2) log("FAIL (b): not locked after input stopped");
  else log(`(b) locked=true first seen at ${iso(lockedAt2)}: ${secs(lockedAt2 - lastReport)} after the last activity report`);
  await app.close();
})().catch((e) => { console.error(e); process.exit(1); });
