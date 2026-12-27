// The background service worker: the only part of Aether Pay that holds
// keys. It opens the vault, answers the popup and approval windows, and
// answers websites (through content.ts) once the person has approved.
import { base64 } from "@scure/base";
import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import { generateMnemonic } from "@scure/bip39";
import { wordlist } from "@scure/bip39/wordlists/english.js";
import { AetherClient, ExactAetherScheme, GasPriceAboveCeilingError, Key, MAINNET, type Fee } from "./chain";
import * as vault from "./vault";
import type { Sealed, VaultData } from "./vault";
import { ERR, ProviderError, countsAsUse, isMethod, originOf, ownPageOf, parseSendPayment, parseX402, paymentSignature, recipientProblem, uaethOf, type OwnPage, type X402Request } from "./requests";
import type { AccountInfo, Activity, Meta, PendingView, ProviderRequest, UIRequest, WalletState } from "./messages";

declare const __AETHER_DEV__: boolean;

const DEFAULT_META: Meta = { accounts: [], selected: "", rpc: MAINNET.rpc, chainId: MAINNET.chainId, autoLockMinutes: 15, sites: {}, activity: [] };
const MAX_ACTIVITY = 100;
const MAX_PENDING_PER_SITE = 3;
const EXPLORER: Record<string, string> = { [MAINNET.chainId]: "https://explorer.aethchain.org" };

// --- storage ---

async function getMeta(): Promise<Meta> {
  const { meta } = await chrome.storage.local.get("meta");
  return { ...DEFAULT_META, ...(meta as Partial<Meta> | undefined) };
}

async function setMeta(m: Meta): Promise<void> {
  await chrome.storage.local.set({ meta: m });
}

async function getSealed(): Promise<Sealed | undefined> {
  const { vault: v } = await chrome.storage.local.get("vault");
  return v as Sealed | undefined;
}

// --- the unlocked vault ---

let unlocked: { data: VaultData; key: Uint8Array; keys: Map<string, Key> } | null = null;

function open(data: VaultData, key: Uint8Array) {
  const keys = new Map<string, Key>();
  for (const a of data.accounts) {
    const k = Key.fromMnemonic(a.mnemonic);
    keys.set(k.address, k);
  }
  unlocked = { data, key, keys };
}

/** Whether the vault is open, reopening it from session storage after Chrome stopped this worker. */
async function restore(): Promise<boolean> {
  if (unlocked) return true;
  const { vaultKey } = await chrome.storage.session.get("vaultKey");
  const sealed = await getSealed();
  if (typeof vaultKey !== "string" || !sealed) return false;
  try {
    const key = base64.decode(vaultKey);
    open(await vault.openWithKey(sealed, key), key);
    return true;
  } catch {
    await chrome.storage.session.remove("vaultKey");
    return false;
  }
}

async function keep(key: Uint8Array): Promise<void> {
  await chrome.storage.session.set({ vaultKey: base64.encode(key) });
}

async function lock(): Promise<void> {
  unlocked = null;
  await chrome.storage.session.remove("vaultKey");
  await chrome.alarms.clear("autolock");
}

/**
 * Pushes the auto-lock out: the person just used the wallet. Called only
 * for the wallet's own windows, and in the approval window only for the
 * person's answers (countsAsUse); never for a website's request.
 */
async function touch(): Promise<void> {
  if (!unlocked) return;
  const m = await getMeta();
  if (m.autoLockMinutes > 0) await chrome.alarms.create("autolock", { delayInMinutes: m.autoLockMinutes });
  else await chrome.alarms.clear("autolock");
}

chrome.alarms.onAlarm.addListener((a) => {
  if (a.name === "autolock") void lock();
});

function needUnlocked(): NonNullable<typeof unlocked> {
  if (!unlocked) throw new ProviderError(ERR.UNAUTHORIZED, "Aether Pay is locked");
  return unlocked;
}

function keyOf(address: string): Key {
  const k = needUnlocked().keys.get(address);
  if (!k) throw new ProviderError(ERR.UNAUTHORIZED, `no key for ${address} in this wallet`);
  return k;
}

function client(m: Meta): AetherClient {
  return new AetherClient({ rpc: m.rpc, chainId: m.chainId });
}

// --- doing what was approved ---

async function record(a: Activity): Promise<void> {
  const m = await getMeta();
  m.activity = [a, ...m.activity].slice(0, MAX_ACTIVITY);
  await setMeta(m);
}

/**
 * The fee the person approved, to sign exactly: undefined (ask the node
 * again, capped by the client's ceiling) only when the window showed it as
 * unknown. Asking again after approval would let a node change it.
 */
function approvedFee(feeUaeth: string | undefined): Fee | null | undefined {
  if (feeUaeth === undefined) return undefined;
  const n = BigInt(feeUaeth);
  return n > 0n ? { denom: "uaeth", amount: n } : null;
}

async function doSend(from: string, to: string, uaeth: bigint, memo: string, feeUaeth: string | undefined, origin?: string): Promise<{ txHash: string; status: string }> {
  const m = await getMeta();
  const c = client(m);
  const r = await c.send(keyOf(from), to, `${uaeth}uaeth`, { memo, fee: approvedFee(feeUaeth) });
  if (r.status === "failed") throw new ProviderError(ERR.INTERNAL, `the node refused the payment: ${r.log}`);
  let status: string = r.status;
  try {
    status = (await c.waitForTransaction(r.hash, 45_000, 2_000)).status;
  } catch {
    status = "pending";
  }
  await record({ at: Date.now(), kind: "send", hash: r.hash, to, uaeth: uaeth.toString(), memo: memo || undefined, origin, status });
  if (status === "failed") throw new ProviderError(ERR.INTERNAL, `payment ${r.hash} failed in its block`);
  return { txHash: r.hash, status };
}

async function doX402(from: string, req: X402Request, feeUaeth: string | undefined, origin: string): Promise<{ paymentSignature: string; txHash: string }> {
  const m = await getMeta();
  // It expires shortly after the site's maxTimeoutSeconds (exactTimeoutHeight).
  const out = await new ExactAetherScheme(client(m), keyOf(from), { fee: approvedFee(feeUaeth) }).createPaymentPayload(2, req.requirement);
  const header = paymentSignature(req, out.payload);
  const tx = base64.decode(String((out.payload as { transaction: string }).transaction));
  const txHash = bytesToHex(sha256(tx)).toUpperCase();
  // The paywall broadcasts it when it settles the request.
  await record({ at: Date.now(), kind: "x402", hash: txHash, to: req.requirement.payTo, uaeth: req.uaeth.toString(), origin, status: "signed" });
  return { paymentSignature: header, txHash };
}

/**
 * The fee to show and then sign, in uaeth; undefined when the node can't
 * say. A node asking above the client's ceiling (MAX_AUTO_GAS_PRICE) is
 * refused before the person is asked anything.
 */
async function fee(m: Meta): Promise<string | undefined> {
  try {
    return (await client(m).fee(400_000n, "uaeth"))?.amount.toString() ?? "0";
  } catch (e) {
    if (e instanceof GasPriceAboveCeilingError) throw new ProviderError(ERR.INTERNAL, e.message);
    return undefined;
  }
}

// --- approvals ---

interface Pending {
  view: PendingView;
  resolve: (v: unknown) => void;
  reject: (e: ProviderError) => void;
  windowId?: number;
}

const pending = new Map<string, Pending>();

function ask(view: PendingView): Promise<unknown> {
  const waiting = [...pending.values()].filter((p) => p.view.origin === view.origin).length;
  if (waiting >= MAX_PENDING_PER_SITE) throw new ProviderError(ERR.UNAUTHORIZED, "this site already has requests waiting for an answer");
  return new Promise((resolve, reject) => {
    pending.set(view.id, { view, resolve, reject });
    void chrome.windows
      .create({ url: chrome.runtime.getURL(`approve.html?id=${view.id}`), type: "popup", width: 400, height: 660, focused: true })
      .then((w) => {
        const p = pending.get(view.id);
        if (p && w?.id !== undefined) p.windowId = w.id;
      });
  });
}

chrome.windows.onRemoved.addListener((windowId) => {
  for (const [id, p] of pending) {
    if (p.windowId === windowId) {
      pending.delete(id);
      p.reject(new ProviderError(ERR.REJECTED, "the request was closed without approving it"));
    }
  }
});

async function decide(id: string, approve: boolean, account?: string): Promise<unknown> {
  const p = pending.get(id);
  if (!p) throw new ProviderError(ERR.INVALID_PARAMS, "this request is no longer waiting");
  if (!approve) {
    pending.delete(id);
    p.reject(new ProviderError(ERR.REJECTED, "the person rejected the request"));
    return { rejected: true };
  }
  needUnlocked();
  const v = p.view;
  let result: unknown;
  try {
    if (v.type === "connect") {
      const m = await getMeta();
      const chosen = account ?? m.selected;
      if (!m.accounts.some((a) => a.address === chosen)) throw new ProviderError(ERR.INVALID_PARAMS, "pick one of this wallet's accounts");
      m.sites[v.origin] = { account: chosen, connectedAt: Date.now() };
      await setMeta(m);
      result = [chosen];
    } else if (v.type === "send") {
      result = await doSend(v.account.address, v.to, BigInt(v.uaeth), v.memo, v.feeUaeth, v.origin);
    } else {
      result = await doX402(v.account.address, x402Of.get(id)!, v.feeUaeth, v.origin);
    }
  } catch (e) {
    pending.delete(id);
    x402Of.delete(id);
    const err = e instanceof ProviderError ? e : new ProviderError(ERR.INTERNAL, (e as Error)?.message ?? String(e));
    p.reject(err);
    throw err;
  }
  pending.delete(id);
  x402Of.delete(id);
  p.resolve(result);
  return result;
}

/** The parsed x402 request behind each waiting x402 approval. */
const x402Of = new Map<string, X402Request>();

// --- websites ---

function siteAccount(m: Meta, origin: string): AccountInfo {
  const s = m.sites[origin];
  const a = s && m.accounts.find((x) => x.address === s.account);
  if (!a) throw new ProviderError(ERR.UNAUTHORIZED, "this site isn't connected: ask with aether_requestAccounts first");
  return a;
}

async function provider(origin: string, req: ProviderRequest): Promise<unknown> {
  if (!isMethod(req.method)) throw new ProviderError(ERR.UNSUPPORTED, `Aether Pay doesn't support ${String(req.method)}`);
  const m = await getMeta();
  // A page's request is not the person using the wallet: it never pushes
  // the auto-lock out, whether or not the page is connected.
  await restore();
  switch (req.method) {
    case "aether_chainId":
      return m.chainId;
    case "aether_accounts": {
      const s = m.sites[origin];
      return s && m.accounts.some((a) => a.address === s.account) ? [s.account] : [];
    }
    case "aether_requestAccounts": {
      if (!m.accounts.length) throw new ProviderError(ERR.UNAUTHORIZED, "Aether Pay isn't set up yet: open it from the browser's toolbar");
      const s = m.sites[origin];
      if (s && m.accounts.some((a) => a.address === s.account)) return [s.account];
      return ask({ id: crypto.randomUUID(), origin, type: "connect", accounts: m.accounts, selected: m.selected });
    }
    case "aether_sendPayment": {
      const account = siteAccount(m, origin);
      const sp = parseSendPayment(req.params);
      const problem = recipientProblem(sp.to, account.address);
      if (problem) throw new ProviderError(ERR.INVALID_PARAMS, `to: ${problem}`);
      return ask({ id: crypto.randomUUID(), origin, type: "send", account, to: sp.to, uaeth: uaethOf(sp.amount)!.toString(), memo: sp.memo, feeUaeth: await fee(m), chainId: m.chainId });
    }
    case "aether_payX402": {
      const account = siteAccount(m, origin);
      const x = parseX402(req.params, m.chainId);
      if (x.requirement.payTo === account.address) throw new ProviderError(ERR.INVALID_PARAMS, "payTo: that's this account");
      const id = crypto.randomUUID();
      x402Of.set(id, x);
      try {
        return await ask({ id, origin, type: "x402", account, payTo: x.requirement.payTo, uaeth: x.uaeth.toString(), resource: x.resource, feeUaeth: await fee(m), chainId: m.chainId });
      } finally {
        x402Of.delete(id);
      }
    }
  }
}

async function notifyAccounts(origin: string, accounts: string[]): Promise<void> {
  for (const t of await chrome.tabs.query({})) {
    if (t.id !== undefined) chrome.tabs.sendMessage(t.id, { kind: "event", origin, event: "accountsChanged", data: accounts }).catch(() => {});
  }
}

// --- the popup and approval windows ---

async function state(): Promise<WalletState> {
  const m = await getMeta();
  return {
    initialized: (await getSealed()) !== undefined,
    unlocked: await restore(),
    accounts: m.accounts,
    selected: m.selected,
    rpc: m.rpc,
    chainId: m.chainId,
    explorer: EXPLORER[m.chainId],
    autoLockMinutes: m.autoLockMinutes,
    sites: m.sites,
  };
}

function nameOk(name: string): string {
  const n = name.trim().slice(0, 40);
  return n || "Account";
}

async function ui(req: UIRequest, from: OwnPage): Promise<unknown> {
  await restore();
  // The cases below that open the vault or change the auto-lock setting
  // (init, unlock, settings) arm the alarm themselves, whoever asked: an
  // open vault always has its alarm.
  if (countsAsUse(from, req.op)) await touch();
  switch (req.op) {
    case "state":
      return state();
    case "generate":
      return { mnemonic: generateMnemonic(wordlist, 256) };
    case "init": {
      if (await getSealed()) throw new ProviderError(ERR.INVALID_PARAMS, "this wallet is already set up");
      const key = Key.fromMnemonic(req.mnemonic);
      const data: VaultData = { accounts: [{ name: nameOk(req.name), mnemonic: req.mnemonic.trim().split(/\s+/).join(" ") }] };
      const { sealed, key: vk } = await vault.create(data, req.password);
      await chrome.storage.local.set({ vault: sealed });
      const m = await getMeta();
      m.accounts = [{ name: data.accounts[0].name, address: key.address }];
      m.selected = key.address;
      await setMeta(m);
      open(data, vk);
      await keep(vk);
      await touch();
      return state();
    }
    case "unlock": {
      const sealed = await getSealed();
      if (!sealed) throw new ProviderError(ERR.INVALID_PARAMS, "this wallet isn't set up yet");
      try {
        const { data, key } = await vault.unlock(sealed, req.password);
        open(data, key);
        await keep(key);
      } catch {
        throw new ProviderError(ERR.UNAUTHORIZED, "wrong password");
      }
      await touch();
      return state();
    }
    case "lock":
      await lock();
      return state();
    case "addAccount": {
      const u = needUnlocked();
      const mnemonic = req.mnemonic.trim() ? req.mnemonic.trim().split(/\s+/).join(" ") : generateMnemonic(wordlist, 256);
      const key = Key.fromMnemonic(mnemonic);
      if (u.keys.has(key.address)) throw new ProviderError(ERR.INVALID_PARAMS, "that account is already in this wallet");
      const data: VaultData = { accounts: [...u.data.accounts, { name: nameOk(req.name), mnemonic }] };
      await chrome.storage.local.set({ vault: await vault.reseal((await getSealed())!, data, u.key) });
      open(data, u.key);
      const m = await getMeta();
      m.accounts = [...m.accounts, { name: nameOk(req.name), address: key.address }];
      m.selected = key.address;
      await setMeta(m);
      return { address: key.address, mnemonic: req.mnemonic.trim() ? undefined : mnemonic };
    }
    case "select": {
      const m = await getMeta();
      if (!m.accounts.some((a) => a.address === req.address)) throw new ProviderError(ERR.INVALID_PARAMS, "no such account");
      m.selected = req.address;
      await setMeta(m);
      return state();
    }
    case "balance":
      return (await client(await getMeta()).balance(req.address)).toString();
    case "send": {
      const m = await getMeta();
      const problem = recipientProblem(req.to.trim(), m.selected);
      if (problem) throw new ProviderError(ERR.INVALID_PARAMS, `to: ${problem}`);
      const uaeth = uaethOf(req.amount);
      if (uaeth === undefined) throw new ProviderError(ERR.INVALID_PARAMS, 'amount: a positive amount with its unit, e.g. "0.5 AETH"');
      if (req.memo.length > 256) throw new ProviderError(ERR.INVALID_PARAMS, "memo: at most 256 characters");
      // The popup states the usual fee; the client's ceiling caps what the node may ask.
      return doSend(m.selected, req.to.trim(), uaeth, req.memo, undefined);
    }
    case "activity":
      return (await getMeta()).activity;
    case "settings": {
      const m = await getMeta();
      if (req.rpc !== undefined && req.rpc.trim() !== m.rpc) {
        const rpc = req.rpc.trim().replace(/\/+$/, "");
        const u = new URL(rpc);
        const local = u.hostname === "127.0.0.1" || u.hostname === "localhost";
        if (u.protocol !== "https:" && !(__AETHER_DEV__ && local)) throw new ProviderError(ERR.INVALID_PARAMS, "the node's RPC must be https://");
        let chainId: string;
        try {
          const st = await (await fetch(`${rpc}/status`)).json();
          chainId = String(st?.result?.node_info?.network ?? "");
        } catch {
          throw new ProviderError(ERR.INVALID_PARAMS, `can't reach ${rpc}/status`);
        }
        if (!/^[a-z0-9-]{3,50}$/.test(chainId)) throw new ProviderError(ERR.INVALID_PARAMS, `${rpc} didn't say which chain it's on`);
        if (chainId !== m.chainId) {
          // Sites approved one chain: switching chains disconnects them.
          for (const origin of Object.keys(m.sites)) void notifyAccounts(origin, []);
          m.sites = {};
        }
        m.rpc = rpc;
        m.chainId = chainId;
      }
      if (req.autoLockMinutes !== undefined) {
        if (![0, 5, 15, 60].includes(req.autoLockMinutes)) throw new ProviderError(ERR.INVALID_PARAMS, "auto-lock: 5, 15, 60 minutes or never");
        m.autoLockMinutes = req.autoLockMinutes;
      }
      await setMeta(m);
      await touch();
      return state();
    }
    case "disconnect": {
      const m = await getMeta();
      delete m.sites[req.origin];
      await setMeta(m);
      await notifyAccounts(req.origin, []);
      return state();
    }
    case "reveal": {
      const sealed = await getSealed();
      if (!sealed) throw new ProviderError(ERR.INVALID_PARAMS, "this wallet isn't set up yet");
      let data: VaultData;
      try {
        data = (await vault.unlock(sealed, req.password)).data;
      } catch {
        throw new ProviderError(ERR.UNAUTHORIZED, "wrong password");
      }
      const a = data.accounts.find((x) => Key.fromMnemonic(x.mnemonic).address === req.address);
      if (!a) throw new ProviderError(ERR.INVALID_PARAMS, "no such account");
      return { mnemonic: a.mnemonic };
    }
    case "changePassword": {
      const sealed = await getSealed();
      if (!sealed) throw new ProviderError(ERR.INVALID_PARAMS, "this wallet isn't set up yet");
      let next: { sealed: Sealed; key: Uint8Array };
      try {
        next = await vault.changePassword(sealed, req.oldPassword, req.newPassword);
      } catch (e) {
        if (e instanceof vault.WrongPassword) throw new ProviderError(ERR.UNAUTHORIZED, "wrong password");
        throw new ProviderError(ERR.INVALID_PARAMS, (e as Error).message);
      }
      await chrome.storage.local.set({ vault: next.sealed });
      open(await vault.openWithKey(next.sealed, next.key), next.key);
      await keep(next.key);
      return state();
    }
    case "pending": {
      const p = pending.get(req.id);
      if (!p) throw new ProviderError(ERR.INVALID_PARAMS, "this request is no longer waiting");
      return p.view;
    }
    case "decide":
      return decide(req.id, req.approve, req.account);
  }
}

// --- routing ---

chrome.runtime.onMessage.addListener((msg: UIRequest | ProviderRequest, sender, sendResponse) => {
  const run = async (): Promise<unknown> => {
    if (msg?.kind === "ui") {
      if (!sender.url?.startsWith(chrome.runtime.getURL(""))) throw new ProviderError(ERR.UNAUTHORIZED, "not from Aether Pay's own pages");
      return ui(msg, ownPageOf(sender.url));
    }
    if (msg?.kind === "provider") {
      const origin = originOf(sender.origin ?? sender.url);
      if (!origin || sender.tab === undefined || sender.frameId !== 0) throw new ProviderError(ERR.UNAUTHORIZED, "requests come from a page's top frame");
      return provider(origin, msg);
    }
    throw new ProviderError(ERR.UNSUPPORTED, "unknown message");
  };
  run().then(
    (result) => sendResponse({ ok: true, result }),
    (e) => sendResponse({ ok: false, error: { code: e instanceof ProviderError ? e.code : ERR.INTERNAL, message: e instanceof Error ? e.message : String(e) } }),
  );
  return true;
});
