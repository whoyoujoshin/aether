// A stand-in for the explorer's site, for the extension's end-to-end test:
// the explorer's built frontend, a test page, /svc/<name> passed to a
// devnet's paywalls (as Caddy does on explorer.aethchain.org), and
// /api/services listing them on this same origin.
//
//   node server.mjs <port> <explorer-web/dist> <payee> <name>=<paywall port>...
import http from "node:http";
import { readFileSync, existsSync, statSync } from "node:fs";
import { join, extname } from "node:path";
import { fileURLToPath } from "node:url";

const [port, dist, payee, ...svcArgs] = process.argv.slice(2);
const here = fileURLToPath(new URL(".", import.meta.url));
const services = Object.fromEntries(svcArgs.map((a) => a.split("=")));
const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".svg": "image/svg+xml", ".png": "image/png", ".json": "application/json" };

function proxy(req, res, target, path) {
  const chunks = [];
  req.on("data", (c) => chunks.push(c));
  req.on("end", () => {
    const up = http.request({ host: "127.0.0.1", port: target, path, method: req.method, headers: { ...req.headers, host: `127.0.0.1:${target}` } }, (r) => {
      res.writeHead(r.statusCode, r.headers);
      r.pipe(res);
    });
    up.on("error", (e) => (res.writeHead(502), res.end(String(e))));
    up.end(Buffer.concat(chunks));
  });
}

http
  .createServer((req, res) => {
    const u = new URL(req.url, `http://127.0.0.1:${port}`);
    const m = /^\/svc\/([a-z-]+)(\/.*)?$/.exec(u.pathname);
    if (m && services[m[1]]) return proxy(req, res, Number(services[m[1]]), (m[2] || "/") + u.search);
    if (u.pathname === "/test.html") return res.writeHead(200, { "content-type": "text/html" }), res.end(readFileSync(join(here, "test.html")));
    if (u.pathname === "/api/services") {
      const list = Object.keys(services).map((name, i) => ({
        name: `Aether ${name}`, description: "A devnet paywall, behind this site as on explorer.aethchain.org.", url: `http://127.0.0.1:${port}/svc/${name}`,
        price: "1", schemes: ["aether-memo"], payTo: payee, listedAtHeight: 1 + i, txHash: "0".repeat(64),
      }));
      return res.writeHead(200, { "content-type": "application/json" }), res.end(JSON.stringify({ directoryAddress: "aether1directory", services: list }));
    }
    if (u.pathname.startsWith("/api/")) return res.writeHead(404, { "content-type": "application/json" }), res.end('{"error":"not in this test"}');
    let f = join(dist, u.pathname);
    if (!existsSync(f) || statSync(f).isDirectory()) f = join(dist, "index.html");
    if (!existsSync(f)) return res.writeHead(404), res.end("not found"); // no built frontend given: only the test page
    res.writeHead(200, { "content-type": types[extname(f)] ?? "application/octet-stream" });
    res.end(readFileSync(f));
  })
  .listen(Number(port), "127.0.0.1", () => console.log(`e2e site on http://127.0.0.1:${port}`));
