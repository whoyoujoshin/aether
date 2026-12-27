// Sell from the Aether account on the one-chain devnet: the transfer over
// channel-0 passes CheckTx and is refused in its block. Shows what the
// window says about it and how long the job takes to say so.
const { launch, unlock, nav, ctl, NORMAL, logger, sleep } = require("./lib");
const path = require("path");

(async () => {
  const log = logger(process.env.E2E_LOG);
  const { app, page, api } = await launch({ desktopDir: process.env.E2E_DESKTOP || path.resolve(__dirname, ".."), dataDir: process.env.E2E_DATA, walletapi: process.env.E2E_WALLETAPI, lockAfter: "", log });
  await unlock(page, log);
  await ctl(Object.assign({}, NORMAL, { Note: "Sell from Aether: transfer refused in its block" }));
  await nav(page, "Swap");
  await page.waitForSelector("text=USDC (on Osmosis)");
  if (!(await page.locator("text=Sell AETH for USDC").count())) await page.click('.tabs button:has-text("Sell AETH")');
  await Promise.all([
    page.waitForResponse((r) => r.url().includes("/api/osmosis/quote?")),
    page.locator('input[placeholder*="0.00"]').fill("3"),
  ]);
  await sleep(400);
  const [resp] = await Promise.all([
    page.waitForResponse((r) => r.url().endsWith("/api/osmosis/sell")),
    page.click('.actions button.primary:has-text("Sell AETH")'),
  ]);
  const t0 = Date.now();
  const id = (await resp.json()).id;
  log(`POST /api/osmosis/sell -> ${resp.status()}, job ${id}`);
  let st;
  for (;;) {
    st = (await api("GET", "/api/osmosis/buy/status?id=" + id)).json;
    if (["sold", "refunded", "failed"].includes(st.status) || Date.now() - t0 > 60000) break;
    await sleep(1000);
  }
  await sleep(4500); // the window asks every 4 s
  log(`after ${((Date.now() - t0) / 1000).toFixed(1)} s the job is ${JSON.stringify(st)}`);
  log("the window shows: " + (await page.locator(".card").first().innerText()).replace(/\s+/g, " "));
  if (process.env.E2E_SHOT) await page.screenshot({ path: process.env.E2E_SHOT });
  // The one-job-at-a-time lock: can another trade start?
  const again = await api("POST", "/api/osmosis/sell", { waiting: true, aeth: "1", minUsdc: "1" });
  log(`a second trade right after -> ${again.status} ${again.text.trim()}`);
  await app.close();
})().catch((e) => { console.error(e); process.exit(1); });
