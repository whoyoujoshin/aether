// audit3 WAL-4: a website's requests must not push the auto-lock out. The
// real background worker runs here against a stand-in for chrome.*; the
// test counts how often the "autolock" alarm is (re-)armed.
import { test } from "node:test";
import assert from "node:assert/strict";
import { bech32 } from "@scure/base";

type Listener = (msg: unknown, sender: Record<string, unknown>, sendResponse: (r: unknown) => void) => boolean | void;

const EXT = "chrome-extension://abcdefghijklmnopabcdefghijklmnop/";
const local: Record<string, unknown> = {};
const session: Record<string, unknown> = {};
const armed: { name: string; delayInMinutes?: number }[] = [];
const cleared: string[] = [];
const windowsOpened: string[] = [];
let onMessage: Listener | undefined;
let onAlarm: ((a: { name: string }) => void) | undefined;

const area = (store: Record<string, unknown>) => ({
  get: async (key: string) => (key in store ? { [key]: structuredClone(store[key]) } : {}),
  set: async (items: Record<string, unknown>) => {
    for (const [k, v] of Object.entries(items)) store[k] = structuredClone(v);
  },
  remove: async (key: string) => {
    delete store[key];
  },
});

(globalThis as Record<string, unknown>).chrome = {
  storage: { local: area(local), session: area(session) },
  alarms: {
    create: async (name: string, info: { delayInMinutes?: number }) => {
      armed.push({ name, ...info });
    },
    clear: async (name: string) => {
      cleared.push(name);
      return true;
    },
    onAlarm: { addListener: (f: (a: { name: string }) => void) => (onAlarm = f) },
  },
  runtime: {
    getURL: (path: string) => EXT + path.replace(/^\//, ""),
    onMessage: { addListener: (f: Listener) => (onMessage = f) },
  },
  windows: {
    create: async (o: { url: string }) => {
      windowsOpened.push(o.url);
      return { id: windowsOpened.length };
    },
    onRemoved: { addListener: () => {} },
  },
  tabs: { query: async () => [], sendMessage: async () => undefined },
};
// Nothing in this test may reach a node: every fetch fails.
(globalThis as Record<string, unknown>).fetch = async () => {
  throw new Error("no network in this test");
};

await import("../src/background");

interface Reply {
  ok: boolean;
  result?: unknown;
  error?: { code: number; message: string };
}

function send(msg: unknown, sender: Record<string, unknown>): Promise<Reply> {
  return new Promise((resolve) => {
    onMessage!(msg, sender, (r) => resolve(r as Reply));
  });
}

const popup = { url: EXT + "popup.html" };
const approval = (id: string) => ({ url: `${EXT}approve.html?id=${id}` });
const page = (origin: string) => ({ origin, url: origin + "/shop", tab: { id: 7 }, frameId: 0 });
const ui = (op: string, more: Record<string, unknown> = {}, from: Record<string, unknown> = popup) => send({ kind: "ui", op, ...more }, from);
const ask = (origin: string, method: string, params?: unknown) => send({ kind: "provider", method, params }, page(origin));

/** How often the lock alarm was armed while f ran. */
async function rearmed(f: () => Promise<unknown>): Promise<number> {
  const before = armed.length;
  await f();
  return armed.length - before;
}

const EVIL = "https://evil.example";
const TO = bech32.encode("aether", bech32.toWords(new Uint8Array(32).fill(7)), 200);
const SHOP = "https://shop.example";
let account = "";

test("audit3 autolock: set the wallet up, unlocked, with a 15-minute lock", async () => {
  assert.ok(onMessage && onAlarm, "the background worker registered its listeners");
  const g = await ui("generate");
  assert.ok(g.ok);
  const s = await ui("init", { password: "correct horse battery", mnemonic: (g.result as { mnemonic: string }).mnemonic, name: "Main" });
  assert.ok(s.ok, s.error?.message);
  const st = s.result as { unlocked: boolean; selected: string; autoLockMinutes: number };
  assert.equal(st.unlocked, true);
  assert.equal(st.autoLockMinutes, 15);
  account = st.selected;
  assert.ok(armed.length > 0 && armed.at(-1)!.name === "autolock" && armed.at(-1)!.delayInMinutes === 15, "unlocking arms the lock");
});

test("audit3 autolock: a page that was never connected can't push the lock out", async () => {
  const n = await rearmed(async () => {
    for (let i = 0; i < 3; i++) {
      const r = await ask(EVIL, "aether_chainId");
      assert.equal(r.result, "aether-1");
    }
  });
  assert.equal(n, 0, `the lock alarm was re-armed ${n} times by an unconnected page asking for the chain ID`);
});

test("audit3 autolock: nor with any other request, answered or refused", async () => {
  for (const [method, params] of [
    ["aether_accounts", undefined],
    ["aether_sendPayment", { to: account, amount: "1 AETH" }], // refused: not connected
    ["aether_payX402", {}], // refused: not connected
    ["eth_sendTransaction", undefined], // refused: unsupported
    ["", undefined],
  ] as const) {
    const n = await rearmed(() => ask(EVIL, method, params));
    assert.equal(n, 0, `the lock alarm was re-armed ${n} times by an unconnected page calling ${method || "(no method)"}`);
  }
  // From a frame or without a tab: refused before anything, and no re-arm.
  let n = await rearmed(() => send({ kind: "provider", method: "aether_chainId" }, { origin: EVIL, url: EVIL + "/", tab: { id: 7 }, frameId: 3 }));
  assert.equal(n, 0, "a subframe re-armed the lock");
  n = await rearmed(() => send({ kind: "provider", method: "aether_chainId" }, { origin: EVIL, url: EVIL + "/" }));
  assert.equal(n, 0, "a sender with no tab re-armed the lock");
  // A page can't pass itself off as one of the wallet's windows.
  n = await rearmed(async () => {
    const r = await send({ kind: "ui", op: "state" }, page(EVIL));
    assert.equal(r.ok, false);
  });
  assert.equal(n, 0, "a page's ui message re-armed the lock");
});

test("audit3 autolock: an approval window a page opened doesn't push the lock out while it waits", async () => {
  // The page asks to connect: an approval window opens and waits.
  let id = "";
  let connecting: Promise<Reply> | undefined;
  let n = await rearmed(async () => {
    connecting = ask(SHOP, "aether_requestAccounts");
    for (let i = 0; i < 50 && windowsOpened.length === 0; i++) await new Promise((r) => setTimeout(r, 10));
    assert.equal(windowsOpened.length, 1, "the approval window opened");
    id = new URL(windowsOpened[0]).searchParams.get("id")!;
  });
  assert.equal(n, 0, `the lock alarm was re-armed ${n} times by a page asking to connect`);

  // The window loads and then keeps the worker awake every 20 s.
  n = await rearmed(async () => {
    assert.ok((await ui("pending", { id }, approval(id))).ok);
    assert.ok((await ui("state", {}, approval(id))).ok);
    for (let i = 0; i < 3; i++) assert.ok((await ui("pending", { id }, approval(id))).ok);
  });
  assert.equal(n, 0, `the lock alarm was re-armed ${n} times by an approval window that a page opened and nobody answered`);

  // The person answers: that is use.
  n = await rearmed(async () => {
    const r = await ui("decide", { id, approve: true, account }, approval(id));
    assert.ok(r.ok, r.error?.message);
  });
  assert.ok(n >= 1, "approving in the approval window counts as use");
  assert.deepEqual((await connecting!).result, [account]);
});

test("audit3 autolock: a connected page can't push the lock out either", async () => {
  const n = await rearmed(async () => {
    for (let i = 0; i < 3; i++) {
      assert.deepEqual((await ask(SHOP, "aether_accounts")).result, [account]);
      assert.equal((await ask(SHOP, "aether_chainId")).result, "aether-1");
      assert.deepEqual((await ask(SHOP, "aether_requestAccounts")).result, [account]);
    }
  });
  assert.equal(n, 0, `the lock alarm was re-armed ${n} times by a connected page's polling`);

  // A payment request it leaves unanswered, then one the person rejects.
  const before = windowsOpened.length;
  const other = "aether1" + "q".repeat(3); // not a real address: refused, still no re-arm
  let m = await rearmed(() => ask(SHOP, "aether_sendPayment", { to: other, amount: "1 AETH" }));
  assert.equal(m, 0, "a refused payment request re-armed the lock");
  let paying: Promise<Reply> | undefined;
  m = await rearmed(async () => {
    paying = ask(SHOP, "aether_sendPayment", { to: TO, amount: "0.5 AETH" });
    for (let i = 0; i < 100 && windowsOpened.length === before; i++) await new Promise((r) => setTimeout(r, 10));
    assert.equal(windowsOpened.length, before + 1, "the approval window opened");
  });
  assert.equal(m, 0, `the lock alarm was re-armed ${m} times by a connected page asking for a payment`);
  const id = new URL(windowsOpened.at(-1)!).searchParams.get("id")!;
  m = await rearmed(async () => {
    for (let i = 0; i < 3; i++) await ui("pending", { id }, approval(id));
  });
  assert.equal(m, 0, "the waiting payment window re-armed the lock");
  m = await rearmed(() => ui("decide", { id, approve: false }, approval(id)));
  assert.ok(m >= 1, "rejecting is the person's answer too");
  assert.equal((await paying!).ok, false);
});

test("audit3 autolock: the wallet's own popup still counts as use", async () => {
  for (const op of ["state", "activity"]) {
    const n = await rearmed(() => ui(op));
    assert.ok(n >= 1, `${op} from the popup no longer pushes the lock out`);
  }
  const n = await rearmed(() => ui("select", { address: account }));
  assert.ok(n >= 1);
});

test("audit3 autolock: the alarm locks, and unlocking from the approval window arms it again", async () => {
  onAlarm!({ name: "autolock" });
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(((await ui("state", {}, approval("x"))).result as { unlocked: boolean }).unlocked, false, "locked");
  // Locked: nothing re-arms, from anyone.
  let n = await rearmed(async () => {
    await ask(SHOP, "aether_chainId");
    await ui("state");
  });
  assert.equal(n, 0);
  n = await rearmed(async () => {
    const r = await ui("unlock", { password: "correct horse battery" }, approval("x"));
    assert.ok(r.ok, r.error?.message);
  });
  assert.ok(n >= 1, "an unlocked vault always has its alarm");
  assert.equal(armed.at(-1)!.delayInMinutes, 15);
});
