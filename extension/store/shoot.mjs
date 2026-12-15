// Renders Aether Pay's real popup and approval pages (extension/dist) with
// example wallet state, by stubbing the chrome.* API the pages call.
import { createRequire } from "node:module";
import { createServer } from "node:http";
import { readFileSync, existsSync } from "node:fs";
import { join, extname } from "node:path";
import { randomBytes } from "node:crypto";
const { chromium } = createRequire(import.meta.url)("playwright");
const [DIST, OUT] = process.argv.slice(2);

// bech32 for example 32-byte aether1 addresses (display only; no keys).
const CH = "qpzry9x8gf2tvdw0s3jn54khce6mua7l";
function polymod(v) { const G = [0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3]; let c = 1; for (const x of v) { const b = c >> 25; c = ((c & 0x1ffffff) << 5) ^ x; for (let i = 0; i < 5; i++) if ((b >> i) & 1) c ^= G[i]; } return c; }
function addr(seed) {
  const data = []; let acc = 0, bits = 0;
  for (const b of seed) { acc = (acc << 8) | b; bits += 8; while (bits >= 5) { bits -= 5; data.push((acc >> bits) & 31); } }
  if (bits) data.push((acc << (5 - bits)) & 31);
  const hrp = "aether", exp = [...[...hrp].map((c) => c.charCodeAt(0) >> 5), 0, ...[...hrp].map((c) => c.charCodeAt(0) & 31)];
  const pm = polymod([...exp, ...data, 0, 0, 0, 0, 0, 0]) ^ 1;
  return hrp + "1" + [...data, ...[0, 1, 2, 3, 4, 5].map((i) => (pm >> (5 * (5 - i))) & 31)].map((d) => CH[d]).join("");
}
const A1 = addr(randomBytes(32)), A2 = addr(randomBytes(32)), PAY = addr(randomBytes(32)), FRIEND = addr(randomBytes(32));
const now = Date.now(), min = 60_000;
const hash = () => randomBytes(32).toString("hex").toUpperCase();
const state = { initialized: true, unlocked: true, accounts: [{ name: "Main", address: A1 }, { name: "Spending", address: A2 }], selected: A1,
  rpc: "https://rpc.aethchain.org", chainId: "aether-1", explorer: "https://explorer.aethchain.org", autoLockMinutes: 15,
  sites: { "https://explorer.aethchain.org": { account: A1, connectedAt: now - 30 * min } } };
const activity = [
  { at: now - 2 * min, kind: "x402", hash: hash(), to: PAY, uaeth: "500", origin: "https://explorer.aethchain.org", status: "confirmed" },
  { at: now - 9 * min, kind: "x402", hash: hash(), to: PAY, uaeth: "1", origin: "https://explorer.aethchain.org", status: "confirmed" },
  { at: now - 3 * 60 * min, kind: "send", hash: hash(), to: FRIEND, uaeth: "25000000", memo: "thanks", status: "confirmed" },
  { at: now - 26 * 60 * min, kind: "send", hash: hash(), to: A2, uaeth: "100000000", status: "confirmed" },
];
const pending = {
  x: { id: "x", origin: "https://explorer.aethchain.org", type: "x402", account: { name: "Main", address: A1 }, payTo: PAY, uaeth: "500",
    resource: { url: "https://explorer.aethchain.org/svc/verify", description: "Verify a transaction: was it included, and did it pay what it says?" }, feeUaeth: "40", chainId: "aether-1" },
  c: { id: "c", origin: "https://explorer.aethchain.org", type: "connect", accounts: state.accounts, selected: A1 },
};
const replies = { state, balance: "1284530000", activity, pending: null };

const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".png": "image/png" };
const srv = createServer((req, res) => {
  const p = join(DIST, new URL(req.url, "http://x").pathname);
  if (!existsSync(p)) { res.writeHead(404); return res.end(); }
  res.writeHead(200, { "content-type": types[extname(p)] || "application/octet-stream" }); res.end(readFileSync(p));
}).listen(8977);

const browser = await chromium.launch();
async function shoot(file, w, h, name, init, steps) {
  const page = await browser.newPage({ viewport: { width: w, height: h }, deviceScaleFactor: 2, colorScheme: "dark" });
  await page.addInitScript(({ replies, pending }) => {
    window.chrome = {
      runtime: {
        sendMessage: async (m) => {
          const pend = m.op === "pending" ? pending[m.id] : undefined;
          const r = m.op === "pending" ? pend : replies[m.op] ?? replies.state;
          return { ok: true, result: r };
        },
        getURL: (p) => "/" + p, onMessage: { addListener() {} },
      },
      tabs: { query: async () => [], create: async () => {} },
      permissions: { contains: async () => true, request: async () => true },
    };
  }, init);
  await page.goto(`http://127.0.0.1:8977/${file}`);
  await page.waitForTimeout(600);
  if (steps) await steps(page);
  await page.waitForTimeout(400);
  await page.screenshot({ path: join(OUT, name), fullPage: false });
  await page.close();
}
const init = { replies, pending };
await shoot("popup.html", 360, 600, "popup-home.png", init);
await shoot("popup.html", 360, 600, "popup-activity.png", init, (p) => p.getByRole("button", { name: "Activity" }).click());
await shoot("popup.html", 360, 600, "popup-receive.png", init, (p) => p.getByRole("button", { name: "Receive" }).click());
await shoot("approve.html?id=x", 400, 600, "approve-x402.png", init);
await shoot("approve.html?id=c", 400, 600, "approve-connect.png", init);
await browser.close(); srv.close();
console.log("done", A1);
