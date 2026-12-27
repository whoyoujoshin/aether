// Buy and Sell in the real app against the Osmosis stand-in (audit3 WAL-1,
// the minimum the user was shown, and WAL-2, the fee ceilings). Every
// check goes through the window's own Buy and Sell screens unless it says
// "direct". PREFIX=1 runs the two contrast checks for a build from before
// the fixes. Results: $E2E_OUT (JSON), log: $E2E_LOG.
const { launch, unlock, nav, ctl, broadcasts, NORMAL, micro, logger, sleep } = require("./lib");
const path = require("path");
const fs = require("fs");

const SHOTS = process.env.E2E_SHOTS;
const PREFIX = !!process.env.PREFIX;
const USDC = "ibc/794C7D7F3B857713878A3A1927251FA6AC1EEE520424C1F6FAFE9BA26D476138";
const AETH = "ibc/62C9E4AC40315320C5A0FA458DD40855F0980CA8D11B03BC790C6260FBD88E87";
const results = [];

(async () => {
  const log = logger(process.env.E2E_LOG);
  const desktopDir = process.env.E2E_DESKTOP || path.resolve(__dirname, "..");
  const { app, page, seen, api } = await launch({ desktopDir, dataDir: process.env.E2E_DATA, walletapi: process.env.E2E_WALLETAPI, lockAfter: "", log });
  log(`electron ${await app.evaluate(() => process.versions.electron)}; app at ${desktopDir}`);
  await unlock(page, log);
  await ctl(NORMAL);

  // The Osmosis account, made in the window.
  await nav(page, "Buy AETH");
  await page.waitForSelector("text=/Create an Osmosis account|USDC \\(on Osmosis\\)/", { timeout: 30000 });
  if (await page.locator("text=Create an Osmosis account").count()) {
    await page.click("text=Create an Osmosis account");
    await page.waitForSelector("text=Your Osmosis account");
    await page.locator('input[type="checkbox"]').check();
    await page.click('button:has-text("Continue")');
    log("created the Osmosis account in the window");
  }
  const osmoAddr = (await api("GET", "/api/osmosis")).json.address;
  const wallet = (await api("GET", "/api/accounts")).json[0];
  log(`Osmosis account ${osmoAddr}; Aether account ${wallet.Name} ${wallet.Address}`);
  const fund = (m) => ctl({ balances: { [osmoAddr]: m } });
  await fund({ [USDC]: "40000000", uosmo: PREFIX ? "100000000" : "5000000", [AETH]: "0" });
  const open = async (label) => { await nav(page, "Home"); await nav(page, label); await page.waitForSelector("text=USDC (on Osmosis)"); await sleep(300); };

  const count = async () => (await broadcasts()).length;
  const since = async (n) => (await broadcasts()).slice(n);
  const brief = (b) => b.map((r) => ({ hash: r.hash.slice(0, 12), messages: r.messages, fee: r.fee, gas_limit: r.gas_limit, result_code: r.result_code }));
  const field = () => page.locator('input[placeholder*="0.00"]');
  // Types an amount, waits for walletapi's answer to the window's quote
  // request for it, and returns the hint under the field.
  const type = async (amt) => {
    await field().fill("");
    await Promise.all([
      page.waitForResponse((r) => r.url().includes("/api/osmosis/quote?"), { timeout: 30000 }),
      field().fill(amt),
    ]);
    await sleep(400);
    return (await page.locator('input[placeholder*="0.00"] + .hint').innerText()).trim();
  };
  const floorOf = (hint) => { const m = /at least ([\d,.]+)/.exec(hint); return m ? micro(m[1].replace(/\.$/, "")) : null; };
  // Clicks the primary button (Buy AETH / Sell AETH) and returns walletapi's answer to the window.
  const press = async (label, route) => {
    const [resp] = await Promise.all([
      page.waitForResponse((r) => r.url().endsWith(route) && r.request().method() === "POST", { timeout: 30000 }),
      page.click(`.actions button.primary:has-text("${label}")`),
    ]);
    let body = null; try { body = await resp.json(); } catch {}
    return { status: resp.status(), body, sent: JSON.parse(resp.request().postData()) };
  };
  // Waits for the job's card to finish and returns its tag and text.
  const job = async () => {
    await page.waitForSelector("h2 .tag.ok, h2 .tag.bad", { timeout: 150000 });
    const tag = await page.locator("h2 .tag").first().textContent();
    const text = (await page.locator(".card").first().innerText()).replace(/\s+/g, " ");
    return { tag, text };
  };
  const done = async () => { await page.click('button:has-text("Done")'); await page.waitForSelector("text=USDC (on Osmosis)"); };
  const banner = async () => { await page.waitForSelector(".card .banner", { timeout: 10000 }); return (await page.locator(".card .banner").first().innerText()).trim(); };
  const record = (name, r) => { results.push(Object.assign({ name }, r)); log(name + ": " + JSON.stringify(r)); };
  const shot = (name) => page.screenshot({ path: `${SHOTS}/${name}.png` });

  if (PREFIX) {
    // Before the fixes: the minimum is whatever the node says at trade time.
    await ctl(Object.assign({}, NORMAL, { Note: "prefix WAL-1: estimate collapses after the quote is shown" }));
    await open("Buy AETH");
    let hint = await type("2.5");
    let n = await count();
    await ctl({ BuyNum: 1, BuyDen: 10000 });
    let r = await press("Buy AETH", "/api/osmosis/buy");
    let j = await job();
    let b = await since(n);
    await shot("prefix-wal1-buy-filled-far-under-shown-minimum");
    record("prefix WAL-1 buy", { hint, shown_min_uaeth: floorOf(hint), window_sent: r.sent, http: r.status, job: j, broadcasts: brief(b), signed_min: b[0] && b[0].messages[0].token_out_min_amount });
    await done();
    // Before the fixes: the fee is whatever the node's base fee works out to.
    await ctl(Object.assign({}, NORMAL, { BaseFeeRaw: '{"base_fee":"100"}', Note: "prefix WAL-2: base fee 100 uosmo per gas" }));
    hint = await type("0.1");
    n = await count();
    r = await press("Buy AETH", "/api/osmosis/buy");
    j = await job();
    b = await since(n);
    record("prefix WAL-2 fee", { hint, window_sent: r.sent, http: r.status, job: j, broadcasts: brief(b) });
    fs.writeFileSync(process.env.E2E_OUT, JSON.stringify(results, null, 1));
    await ctl(NORMAL);
    await app.close();
    return;
  }

  // ---------- WAL-1: the floor shown is the floor signed ----------
  await open("Buy AETH");
  await ctl(Object.assign({}, NORMAL, { Note: "WAL-1 (a) buy 2.5 USDC, estimate unchanged" }));
  let hint = await type("2.5");
  await shot("wal1-01-buy-screen-shows-the-floor");
  let n = await count();
  let r = await press("Buy AETH", "/api/osmosis/buy");
  let j = await job();
  let b = await since(n);
  record("WAL-1 (a) buy", { hint, shown_min_uaeth: floorOf(hint), window_sent: r.sent, http: r.status, job: j, broadcasts: brief(b),
    signed_min: b[0].messages[0].token_out_min_amount, match: floorOf(hint) === b[0].messages[0].token_out_min_amount && r.sent.minAeth === floorOf(hint) });
  await done();

  await ctl(Object.assign({}, NORMAL, { Note: "WAL-1 (a) buy 2.5 USDC, estimate 0.5% lower at trade time (still above the floor)" }));
  hint = await type("2.5");
  n = await count();
  await ctl({ BuyNum: 198 });
  r = await press("Buy AETH", "/api/osmosis/buy");
  j = await job();
  b = await since(n);
  record("WAL-1 (a) buy, estimate slipped within the floor", { hint, shown_min_uaeth: floorOf(hint), window_sent: r.sent, http: r.status, job: j, broadcasts: brief(b),
    signed_min: b[0].messages[0].token_out_min_amount, match: floorOf(hint) === b[0].messages[0].token_out_min_amount });
  await done();

  await ctl(Object.assign({}, NORMAL, { Note: "WAL-1 (b) buy: estimate drops under the floor between display and confirm" }));
  hint = await type("2.5");
  n = await count();
  await ctl({ BuyNum: 150 });
  r = await press("Buy AETH", "/api/osmosis/buy");
  let ban = await banner();
  await shot("wal1-02-buy-refused-409-estimate-under-floor");
  record("WAL-1 (b) buy, estimate under the floor", { hint, shown_min_uaeth: floorOf(hint), window_sent: r.sent, http: r.status, answer: r.body, window_shows: ban, new_broadcasts: (await count()) - n });

  // (c) no usable estimate: the window has no floor to show or send.
  let amt = 26;
  for (const [what, knobs] of [
    ["missing", { EstimateRaw: "{}" }],
    ["zero", { EstimateRaw: '{"token_out_amount":"0"}' }],
    ["not a number", { EstimateRaw: '{"token_out_amount":"lots"}' }],
    ["negative", { EstimateRaw: '{"token_out_amount":"-5"}' }],
    ["HTTP 500", { EstimateStatus: 500, EstimateRaw: '{"message":"boom"}' }],
  ]) {
    await ctl(Object.assign({}, NORMAL, knobs, { Note: "WAL-1 (c) estimate " + what }));
    n = await count();
    hint = await type("2." + amt++);
    const disabled = await page.locator('.actions button.primary:has-text("Buy AETH")').isDisabled();
    if (what === "zero") await shot("wal1-03-buy-no-usable-estimate-button-disabled");
    record("WAL-1 (c) estimate " + what, { window_shows: hint, shown_min_uaeth: floorOf(hint), buy_button_disabled: disabled, new_broadcasts: (await count()) - n });
  }
  await ctl(Object.assign({}, NORMAL, { Note: "WAL-1 (c) estimate turns to garbage between display and confirm" }));
  hint = await type("2.5");
  n = await count();
  await ctl({ EstimateRaw: '{"token_out_amount":"lots"}' });
  r = await press("Buy AETH", "/api/osmosis/buy");
  ban = await banner();
  record("WAL-1 (c) estimate garbage at confirm", { hint, window_sent: r.sent, http: r.status, window_shows: ban, new_broadcasts: (await count()) - n });

  await ctl(Object.assign({}, NORMAL, { Note: "WAL-1 (c) direct calls with no usable floor" }));
  n = await count();
  const direct = [];
  for (const [route, body] of [
    ["/api/osmosis/buy", { usdc: "2500000", to: wallet.Name }],
    ["/api/osmosis/buy", { usdc: "2500000", to: wallet.Name, minAeth: "" }],
    ["/api/osmosis/buy", { usdc: "2500000", to: wallet.Name, minAeth: "0" }],
    ["/api/osmosis/buy", { usdc: "2500000", to: wallet.Name, minAeth: "-1" }],
    ["/api/osmosis/buy", { usdc: "2500000", to: wallet.Name, minAeth: "0x10" }],
    ["/api/osmosis/buy", { usdc: "2500000", to: wallet.Name, minAeth: "1.5" }],
    ["/api/osmosis/buy", { usdc: "2500000", to: wallet.Name, minAeth: "abc" }],
    ["/api/osmosis/sell", { aeth: "1000000", from: wallet.Name }],
    ["/api/osmosis/sell", { aeth: "1000000", from: wallet.Name, minUsdc: "0" }],
    ["/api/osmosis/sell", { waiting: true }],
    ["/api/osmosis/sell", { waiting: true, aeth: "1000000" }],
  ]) {
    const a = await api("POST", route, body);
    direct.push({ route, body, http: a.status, answer: a.json });
  }
  record("WAL-1 (c) direct, no floor", { calls: direct, new_broadcasts: (await count()) - n });

  // ---------- Sell ----------
  await open("Swap");
  if (!(await page.locator("text=Sell AETH for USDC").count())) await page.click('.tabs button:has-text("Sell AETH")');
  const aethBal = async () => (await api("GET", "/api/balance?address=" + wallet.Address)).text.trim();
  await ctl(Object.assign({}, NORMAL, { Note: "WAL-1 (b) sell: estimate drops under the floor between display and confirm" }));
  hint = await type("5");
  n = await count();
  const before = await aethBal();
  await ctl({ SellDen: 300 });
  r = await press("Sell AETH", "/api/osmosis/sell");
  ban = await banner();
  await shot("wal1-04-sell-refused-409-before-any-aeth-leaves");
  record("WAL-1 (b) sell, estimate under the floor", { hint, shown_min_uusdc: floorOf(hint), window_sent: r.sent, http: r.status, window_shows: ban, new_broadcasts: (await count()) - n, aether_balance_before: before, aether_balance_after: await aethBal() });

  // Sell waiting AETH: the swap leg, with AETH already on Osmosis.
  await ctl(Object.assign({}, NORMAL, { Note: "WAL-1 (a) sell waiting 300 AETH" }));
  await fund({ [AETH]: "300000000" });
  await open("Swap");
  await page.waitForSelector("text=AETH waiting on Osmosis");
  await page.click('button:has-text("Sell waiting AETH")');
  await page.waitForSelector('button:has-text("Sell for at least")');
  let card = (await page.locator(".card").first().innerText()).replace(/\s+/g, " ");
  await shot("wal1-05-sell-waiting-shows-the-floor");
  n = await count();
  r = await press("Sell for at least", "/api/osmosis/sell");
  j = await job();
  b = await since(n);
  record("WAL-1 (a) sell waiting AETH", { window_shows: card, shown_min_uusdc: floorOf(card), window_sent: r.sent, http: r.status, job: j, broadcasts: brief(b),
    signed_min: b[0].messages[0].token_out_min_amount, match: floorOf(card) === b[0].messages[0].token_out_min_amount && r.sent.minUsdc === floorOf(card) });
  await done();

  await ctl(Object.assign({}, NORMAL, { Note: "WAL-1 (b) sell waiting: estimate drops under the floor between display and confirm" }));
  await fund({ [AETH]: "300000000" });
  await open("Swap");
  await page.waitForSelector("text=AETH waiting on Osmosis");
  await page.click('button:has-text("Sell waiting AETH")');
  await page.waitForSelector('button:has-text("Sell for at least")');
  card = (await page.locator(".card").first().innerText()).replace(/\s+/g, " ");
  n = await count();
  await ctl({ SellDen: 300 });
  r = await press("Sell for at least", "/api/osmosis/sell");
  ban = await banner();
  record("WAL-1 (b) sell waiting, estimate under the floor", { window_shows_before: card, shown_min_uusdc: floorOf(card), window_sent: r.sent, http: r.status, window_shows: ban, new_broadcasts: (await count()) - n });
  await fund({ [AETH]: "0" });

  // ---------- WAL-2: fee ceilings ----------
  await open("Buy AETH");
  const feeCase = async (name, knobs, shotName) => {
    await ctl(Object.assign({}, NORMAL, knobs, { Note: "WAL-2 " + name }));
    const hint = await type("1");
    const n = await count();
    const r = await press("Buy AETH", "/api/osmosis/buy");
    const j = await job();
    if (shotName) await shot(shotName);
    const b = await since(n);
    record("WAL-2 " + name, { knobs, http: r.status, window_sent: r.sent, job: j, new_broadcasts: b.length, broadcasts: brief(b) });
    await done();
  };
  await feeCase("normal fee, paid in OSMO", {});
  await feeCase("base fee 100 uosmo per gas", { BaseFeeRaw: '{"base_fee":"100"}' }, "wal2-01-buy-refused-fee-above-ceiling");
  await feeCase("base fee 1e30", { BaseFeeRaw: '{"base_fee":"1000000000000000000000000000000"}' });
  await feeCase("base fee NaN", { BaseFeeRaw: '{"base_fee":"NaN"}' });
  await feeCase("base fee missing", { BaseFeeRaw: "{}" });
  await feeCase("base fee negative", { BaseFeeRaw: '{"base_fee":"-0.01"}' });
  await feeCase("base fee 1e9 (exponent)", { BaseFeeRaw: '{"base_fee":"1e9"}' });
  await feeCase("simulated gas 30,000,000", { GasUsed: "30000000" }, "wal2-02-buy-refused-simulated-gas-over-20M");
  await feeCase("simulated gas 2^64 (overflows uint64)", { GasUsed: "18446744073709551616" });
  await feeCase("simulated gas 2^64-1", { GasUsed: "18446744073709551615" });
  await feeCase("simulated gas 1e40", { GasUsed: "10000000000000000000000000000000000000000" });
  await feeCase("simulated gas 0", { GasUsed: "0" });
  await feeCase("simulated gas -5", { GasUsed: "-5" });
  // The USDC-fee path: the account holds no OSMO.
  await fund({ uosmo: "0" });
  await open("Buy AETH");
  await feeCase("USDC fee path, normal spot price", {});
  await feeCase("USDC fee path, spot price 0.001 (fee works out to 6.94 USDC)", { SpotRaw: '{"spot_price":"0.001"}' }, "wal2-03-buy-refused-usdc-fee-above-ceiling");
  await feeCase("USDC fee path, spot price 1e-30", { SpotRaw: '{"spot_price":"0.000000000000000000000000000001"}' });
  await feeCase("USDC fee path, spot price 0", { SpotRaw: '{"spot_price":"0"}' });
  await feeCase("USDC fee path, spot price missing", { SpotRaw: "{}" });
  await feeCase("USDC fee path, base fee 100", { BaseFeeRaw: '{"base_fee":"100"}' });
  await fund({ uosmo: "5000000" });

  // Last, because it holds walletapi's one-job-at-a-time lock: Sell from
  // the Aether account. Its first leg is a transfer over channel-0, which
  // this one-chain devnet doesn't have, so the transfer fails in its block
  // and the sale goes no further.
  await ctl(Object.assign({}, NORMAL, { Note: "Sell from Aether: the transfer leg on the devnet (no channel-0 there)" }));
  await open("Swap");
  if (!(await page.locator("text=Sell AETH for USDC").count())) await page.click('.tabs button:has-text("Sell AETH")');
  hint = await type("4");
  n = await count();
  r = await press("Sell AETH", "/api/osmosis/sell");
  await sleep(30000);
  const st = (await api("GET", "/api/osmosis/buy/status?id=" + r.body.id)).json;
  const shown = (await page.locator(".card").first().innerText()).replace(/\s+/g, " ");
  record("Sell from Aether (stops at the transfer: the devnet has no channel to Osmosis)", { hint, shown_min_uusdc: floorOf(hint), window_sent: r.sent, http: r.status, job_after_30s: st, window_shows: shown, new_broadcasts: (await count()) - n, aether_balance: await aethBal() });
  await ctl(Object.assign({}, NORMAL, { Note: "" }));
  fs.writeFileSync(process.env.E2E_OUT, JSON.stringify(results, null, 1));
  log("non-GET requests the window made: " + seen.filter((s) => s.method === "POST").length);
  await app.close();
})().catch((e) => { try { fs.writeFileSync(process.env.E2E_OUT + ".partial", JSON.stringify(results, null, 1)); } catch {} console.error(e); process.exit(1); });
