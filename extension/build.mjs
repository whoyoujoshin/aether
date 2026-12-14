// Builds the extension into dist/ (or the tests into dist-test/).
//
//   node build.mjs            the release build
//   AETHER_DEV=1 node build.mjs   also lets it reach nodes on localhost (devnets)
//   node build.mjs --tests    test/*.test.ts into dist-test/, for node --test
//
// Everything is bundled: the extension loads no remote code. The TypeScript
// client's source (../clients/ts/src) is bundled in, its packages taken from
// this folder's node_modules.
import * as esbuild from "esbuild";
import { cpSync, mkdirSync, readFileSync, rmSync, writeFileSync, readdirSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const pkg = JSON.parse(readFileSync(join(here, "package.json"), "utf8"));
// A release builds with the tag's version (AETHER_PAY_VERSION=1.0.18); Chrome
// takes one to four dot-separated numbers.
const version = process.env.AETHER_PAY_VERSION || pkg.version;
if (!/^\d+(\.\d+){0,3}$/.test(version)) throw new Error(`version "${version}": one to four numbers with dots`);
const dev = process.env.AETHER_DEV === "1";
const common = {
  bundle: true,
  target: "chrome120",
  nodePaths: [join(here, "node_modules")],
  define: { "process.env.NODE_ENV": '"production"', __AETHER_DEV__: String(dev) },
  legalComments: "none",
  logLevel: "warning",
};

if (process.argv.includes("--tests")) {
  rmSync(join(here, "dist-test"), { recursive: true, force: true });
  const tests = readdirSync(join(here, "test")).filter((f) => f.endsWith(".test.ts")).map((f) => join(here, "test", f));
  await esbuild.build({ ...common, entryPoints: tests, outdir: join(here, "dist-test"), platform: "node", format: "esm", target: "node22",
    banner: { js: "import { createRequire } from 'node:module'; const require = createRequire(import.meta.url);" } });
  process.exit(0);
}

const out = join(here, "dist");
rmSync(out, { recursive: true, force: true });
mkdirSync(out, { recursive: true });
await esbuild.build({ ...common, entryPoints: { background: "src/background.ts" }, outdir: out, format: "esm", platform: "browser" });
await esbuild.build({ ...common, entryPoints: { content: "src/content.ts", inpage: "src/inpage.ts" }, outdir: out, format: "iife", platform: "browser" });
await esbuild.build({ ...common, entryPoints: { popup: "src/ui/popup.tsx", approve: "src/ui/approve.tsx" }, outdir: out, format: "iife", platform: "browser", jsx: "automatic", loader: { ".css": "css" } });
cpSync(join(here, "static"), out, { recursive: true });

// Pages that may use window.aether: any https site, and pages on this computer.
const sites = ["https://*/*", "http://localhost/*", "http://127.0.0.1/*"];
const hosts = ["https://rpc.aethchain.org/*"];
if (dev) hosts.push("http://127.0.0.1/*", "http://localhost/*");
const manifest = {
  manifest_version: 3,
  name: "Aether Pay",
  version,
  description: "Your Aether accounts in the browser: send and receive AETH, and pay websites that ask, with every payment approved by you.",
  icons: { 16: "icon.png", 32: "icon.png", 48: "icon.png", 128: "icon.png" },
  action: { default_popup: "popup.html", default_title: "Aether Pay" },
  background: { service_worker: "background.js", type: "module" },
  content_scripts: [
    { matches: sites, js: ["inpage.js"], run_at: "document_start", world: "MAIN" },
    { matches: sites, js: ["content.js"], run_at: "document_start" },
  ],
  permissions: ["storage", "alarms"],
  host_permissions: hosts,
  optional_host_permissions: ["https://*/*"],
  content_security_policy: { extension_pages: "script-src 'self'; object-src 'self'" },
};
writeFileSync(join(out, "manifest.json"), JSON.stringify(manifest, null, 2) + "\n");
console.log(`built dist/ (Aether Pay ${version}${dev ? ", dev: localhost nodes allowed" : ""})`);
