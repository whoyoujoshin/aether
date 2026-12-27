// Shared by the end-to-end scripts: starts the real app (desktop/main.js,
// its preload, the walletapi it spawns) under Playwright and drives its
// window. See README.md.
const { _electron } = require("playwright");
const path = require("path");
const fs = require("fs");
const http = require("http");

const STANDIN = process.env.E2E_OSMOSIS_REST || "http://127.0.0.1:37317";
const WALLETAPI = "http://localhost:8090";
const PASSWORD = "e2e-devnet-password";

const now = () => new Date().toISOString();

function request(method, url, body, headers = {}) {
  return new Promise((resolve, reject) => {
    const data = body === undefined ? null : Buffer.from(typeof body === "string" ? body : JSON.stringify(body));
    const req = http.request(url, { method, headers: Object.assign(data ? { "Content-Type": "application/json", "Content-Length": data.length } : {}, headers) }, (res) => {
      let s = "";
      res.on("data", (d) => (s += d));
      res.on("end", () => { let json = null; try { json = JSON.parse(s); } catch {} resolve({ status: res.statusCode, text: s, json }); });
    });
    req.on("error", reject);
    if (data) req.write(data);
    req.end();
  });
}

// The stand-in's switches (desktop/e2e/standin).
const ctl = async (knobs) => (await request("POST", STANDIN + "/_ctl", knobs)).json;
const broadcasts = async () => (await request("GET", STANDIN + "/_broadcasts")).json || [];
const NORMAL = { BuyNum: 199, BuyDen: 1, SellNum: 1, SellDen: 201, EstimateRaw: "", EstimateStatus: 0, BaseFeeRaw: "", SpotRaw: "", GasUsed: "250000" };

// launch starts the app from desktopDir with its data under dataDir.
// Its window resolves no host name but localhost.
async function launch({ desktopDir, dataDir, walletapi, lockAfter, log }) {
  fs.mkdirSync(dataDir, { recursive: true });
  const env = Object.assign({}, process.env, {
    HOME: path.join(dataDir, "home"),
    XDG_CONFIG_HOME: path.join(dataDir, "config"),
    E2E_WALLETAPI: walletapi,
    E2E_OSMOSIS_REST: STANDIN,
    NO_PROXY: "localhost,127.0.0.1",
  });
  for (const k of ["HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "ALL_PROXY"]) delete env[k];
  if (lockAfter) env.E2E_LOCK_AFTER = lockAfter; else delete env.E2E_LOCK_AFTER;
  fs.mkdirSync(env.HOME, { recursive: true });
  const app = await _electron.launch({
    executablePath: require(path.join(desktopDir, "node_modules", "electron")),
    args: [desktopDir, "--no-sandbox", "--force-device-scale-factor=1",
      "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE localhost, EXCLUDE 127.0.0.1"],
    env,
  });
  app.process().stdout.on("data", (d) => log("[app] " + String(d).trimEnd()));
  app.process().stderr.on("data", (d) => { const s = String(d).trimEnd(); if (s.includes("[walletapi]")) log("[app] " + s); });
  const page = await app.firstWindow();
  // Every request the window makes, with its time: what polls, what acts.
  const seen = [];
  page.on("request", (r) => {
    const u = r.url();
    if (!u.startsWith(WALLETAPI)) { if (!u.startsWith("file:")) log("[window] non-local request " + u); return; }
    seen.push({ t: Date.now(), method: r.method(), path: u.slice(WALLETAPI.length), body: r.postData() });
  });
  page.on("requestfailed", (r) => { if (!r.url().startsWith("file:") && !r.url().startsWith(WALLETAPI)) log("[window] blocked " + r.url() + " " + (r.failure() || {}).errorText); });
  await page.waitForLoadState("domcontentloaded");
  const token = new URL(page.url()).searchParams.get("token");
  // walletapi as the window reaches it, for calls the window has no button for.
  const api = (method, p, body) => request(method, WALLETAPI + p, body, { "X-Wallet-Token": token });
  return { app, page, seen, api, token };
}

// unlock types the password: chooses it on first run, and makes the first
// account if there is none. Leaves the window on Home.
async function unlock(page, log) {
  await page.waitForSelector("text=/Choose a password|Unlock your wallet|Set up your wallet/", { timeout: 30000 });
  if (await page.locator("text=Choose a password").count()) {
    const pw = page.locator('input[type="password"]');
    await pw.nth(0).fill(PASSWORD);
    await pw.nth(1).fill(PASSWORD);
    await page.locator('input[type="checkbox"]').check();
    await page.click("text=Encrypt my wallet");
    log("chose the app password in the window");
  } else if (await page.locator("text=Unlock your wallet").count()) {
    await page.locator('input[type="password"]').fill(PASSWORD);
    await page.click('button:has-text("Unlock")');
    log("unlocked in the window");
  }
  await page.waitForSelector("text=/Set up your wallet|Home/", { timeout: 30000 });
  if (await page.locator("text=Set up your wallet").count()) {
    await page.click('button:has-text("Create account")');
    await page.waitForSelector("text=Write down your recovery phrase");
    await page.locator('input[type="checkbox"]').check();
    await page.click("text=Open my wallet");
    log("created the account 'wallet' in the window");
  }
  await page.waitForSelector("button.nav", { timeout: 30000 });
}

const nav = (page, label) => page.click(`button.nav:has-text("${label}")`);

// micro is a displayed amount ("492.525", "1,234.5") in millionths.
function micro(shown) {
  const [w, f = ""] = shown.replace(/,/g, "").split(".");
  return (BigInt(w) * 1000000n + BigInt(f.padEnd(6, "0").slice(0, 6) || "0")).toString();
}

function logger(file) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const out = fs.createWriteStream(file, { flags: "a" });
  return (s) => { const line = now() + " " + s; out.write(line + "\n"); console.log(line); };
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

module.exports = { launch, unlock, nav, ctl, broadcasts, NORMAL, micro, logger, sleep, request, STANDIN, PASSWORD };
