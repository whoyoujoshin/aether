// x/escrow from a client: the messages a hire and its settlement sign,
// the open-escrow query, and how a settled escrow ended (from its events),
// as the Go wallet package reads them.

import type { AetherClient } from "./client.js";
import { addressBytes } from "./keys.js";
import { first, readFields, text, Writer } from "./proto.js";
import { RpcError, type TxEvent } from "./rpc.js";
import type { AnyMsg } from "./tx.js";
import type { BondTake } from "./bonds.js";

export const MSG_CREATE_ESCROW_TYPE_URL = "/aether.escrow.v1.MsgCreateEscrow";
export const MSG_RELEASE_ESCROW_TYPE_URL = "/aether.escrow.v1.MsgReleaseEscrow";
export const MSG_REFUND_ESCROW_TYPE_URL = "/aether.escrow.v1.MsgRefundEscrow";
export const ESCROW_QUERY_PATH = "/aether.escrow.v1.Query/Escrow";

/** What an escrow does at its deadline if nobody settled it. */
export type OnExpiry = "release" | "refund";
const ON_EXPIRY_CODE: Record<OnExpiry, number> = { refund: 1, release: 2 };
const ON_EXPIRY_NAME: Record<number, string> = { 0: "ON_EXPIRY_UNSPECIFIED", 1: "ON_EXPIRY_REFUND", 2: "ON_EXPIRY_RELEASE" };

/** "release"/"refund" for an event's or a query's on_expiry name; anything else lowercased, as Go's jobs package does. */
export function onExpiryOf(name: string): string {
  if (name === "ON_EXPIRY_RELEASE") return "release";
  if (name === "ON_EXPIRY_REFUND") return "refund";
  return name.toLowerCase();
}

const coin = (denom: string, amount: bigint) => new Writer().string(1, denom).string(2, amount.toString()).finish();

export interface CreateEscrowParams {
  payer: string;
  payee: string;
  /** Optional: may release or refund at any time. */
  arbiter?: string;
  amount: bigint;
  denom: string;
  /** Unix seconds, compared with block time. */
  expiresAt: number;
  onExpiry: OnExpiry;
  terms: string;
}

/** MsgCreateEscrow: payer locks amount for payee until expiresAt. */
export function createEscrowMsg(p: CreateEscrowParams): AnyMsg {
  addressBytes(p.payer);
  addressBytes(p.payee);
  if (p.arbiter) addressBytes(p.arbiter);
  if (p.payer === p.payee) throw new Error("an escrow can't pay its own payer");
  if (p.arbiter && (p.arbiter === p.payer || p.arbiter === p.payee)) throw new Error("the arbiter must be neither payer nor payee");
  if (p.amount <= 0n) throw new Error("an escrow needs a positive amount");
  if (!Number.isInteger(p.expiresAt) || p.expiresAt <= 0) throw new Error("expiresAt is a Unix time in seconds");
  const code = ON_EXPIRY_CODE[p.onExpiry];
  if (!code) throw new Error(`onExpiry is "release" or "refund", not "${p.onExpiry}"`);
  const w = new Writer().string(1, p.payer).string(2, p.payee).string(3, p.arbiter ?? "").message(4, coin(p.denom, p.amount));
  w.uint64(5, BigInt(p.expiresAt)).uint64(6, code).string(7, p.terms);
  return { typeUrl: MSG_CREATE_ESCROW_TYPE_URL, value: w.finish() };
}

/** MsgReleaseEscrow: the payer or the arbiter pays the payee now. */
export function releaseEscrowMsg(sender: string, id: bigint | number): AnyMsg {
  addressBytes(sender);
  return { typeUrl: MSG_RELEASE_ESCROW_TYPE_URL, value: new Writer().string(1, sender).uint64(2, BigInt(id)).finish() };
}

/** MsgRefundEscrow: the payee or the arbiter sends it back to the payer now. */
export function refundEscrowMsg(sender: string, id: bigint | number): AnyMsg {
  addressBytes(sender);
  return { typeUrl: MSG_REFUND_ESCROW_TYPE_URL, value: new Writer().string(1, sender).uint64(2, BigInt(id)).finish() };
}

/** An open escrow, as the Escrow query returns it. */
export interface Escrow {
  id: bigint;
  payer: string;
  payee: string;
  arbiter: string;
  amount: { denom: string; amount: bigint }[];
  expiresAt: number;
  onExpiry: string; // "release", "refund", or the name lowercased
  terms: string;
  createdHeight: number;
}

export function decodeEscrow(b: Uint8Array): Escrow {
  const f = readFields(b);
  const all = (n: number) => f.filter((x) => x.field === n);
  return {
    id: first(f, 1)?.varint ?? 0n,
    payer: text(first(f, 2)?.bytes),
    payee: text(first(f, 3)?.bytes),
    arbiter: text(first(f, 4)?.bytes),
    amount: all(5).map((c) => {
      const cf = readFields(c.bytes ?? new Uint8Array());
      return { denom: text(first(cf, 1)?.bytes), amount: BigInt(text(first(cf, 2)?.bytes) || "0") };
    }),
    expiresAt: Number(BigInt.asIntN(64, first(f, 6)?.varint ?? 0n)),
    onExpiry: onExpiryOf(ON_EXPIRY_NAME[Number(first(f, 7)?.varint ?? 0n)] ?? ""),
    terms: text(first(f, 8)?.bytes),
    createdHeight: Number(first(f, 9)?.varint ?? 0n),
  };
}

/** The open escrow with this id, or undefined once it is settled (or if it never existed). */
export async function getEscrow(client: AetherClient, id: bigint | number): Promise<Escrow | undefined> {
  let resp: Uint8Array;
  try {
    resp = await client.rpc.abciQuery(ESCROW_QUERY_PATH, new Writer().uint64(1, BigInt(id)).finish());
  } catch (e) {
    if (e instanceof RpcError && /not open|not found/i.test(e.message)) return undefined;
    throw e;
  }
  const inner = first(readFields(resp), 1)?.bytes;
  return inner ? decodeEscrow(inner) : undefined;
}

/** One escrow_created event, from its transaction (as Go's wallet.EscrowCreated). */
export interface EscrowCreated {
  id: bigint;
  payer: string;
  payee: string;
  arbiter: string;
  amount: string; // coins, e.g. "2000000uaeth"
  expiresAt: number;
  onExpiry: string; // the enum's name, e.g. "ON_EXPIRY_RELEASE"
  terms: string;
  txHash: string;
  height: number;
}

const attrs = (e: TxEvent): Record<string, string> => Object.fromEntries(e.attributes.map((a) => [a.key, a.value]));

/**
 * Every escrow created at or above sinceHeight whose terms contain substr
 * (letters, digits and ":-_" only), oldest first, reading every page.
 */
export async function escrowsCreatedWithTerms(client: AetherClient, substr: string, sinceHeight = 1, maxResults = 20000): Promise<EscrowCreated[]> {
  if (!/^[A-Za-z0-9:_-]+$/.test(substr)) throw new Error(`terms filter "${substr}" may hold only letters, digits and ":-_"`);
  const query = `escrow_created.terms CONTAINS '${substr}' AND tx.height>=${Math.max(1, sinceHeight)}`;
  const out: EscrowCreated[] = [];
  for (let page = 1; ; page++) {
    const { txs, total } = await client.rpc.txSearch(query, page, 100);
    for (const t of txs) {
      if (t.code !== 0) continue;
      for (const e of t.events) {
        if (e.type !== "escrow_created") continue;
        const a = attrs(e);
        if (!/^[0-9]+$/.test(a.id ?? "") || !(a.terms ?? "").includes(substr)) continue;
        out.push({
          id: BigInt(a.id), payer: a.payer ?? "", payee: a.payee ?? "", arbiter: a.arbiter ?? "", amount: a.amount ?? "",
          expiresAt: Number(a.expires_at ?? 0) || 0, onExpiry: a.on_expiry ?? "", terms: a.terms ?? "", txHash: t.hash, height: t.height,
        });
      }
    }
    if (out.length >= maxResults) throw new Error(`more than ${maxResults} escrows since height ${sinceHeight}`);
    if (txs.length < 100 || page * 100 >= total) return out;
  }
}

/**
 * Every escrow_bond_taken event at or above sinceHeight (an arbiter's
 * refund of a hire paid from the seller's bonds), oldest first, reading
 * every page (Go's wallet.BondTakes).
 */
export async function bondTakes(client: AetherClient, sinceHeight = 1, maxResults = 20000): Promise<BondTake[]> {
  const query = `escrow_bond_taken.seller CONTAINS 'aether1' AND tx.height>=${Math.max(1, sinceHeight)}`;
  const out: BondTake[] = [];
  for (let page = 1; ; page++) {
    const { txs, total } = await client.rpc.txSearch(query, page, 100);
    for (const t of txs) {
      if (t.code !== 0) continue;
      for (const e of t.events) {
        if (e.type !== "escrow_bond_taken") continue;
        const a = attrs(e);
        if (!/^[0-9]+$/.test(a.id ?? "") || !/^[0-9]+$/.test(a.hire_id ?? "")) continue;
        out.push({
          bondId: Number(a.id), hireId: Number(a.hire_id), seller: a.seller ?? "", buyer: a.buyer ?? "", arbiter: a.arbiter ?? "",
          amount: a.amount ?? "", txHash: t.hash, height: t.height,
        });
      }
    }
    if (out.length >= maxResults) throw new Error(`more than ${maxResults} bond takes since height ${sinceHeight}`);
    if (txs.length < 100 || page * 100 >= total) return out;
  }
}

/** The id of the escrow a confirmed MsgCreateEscrow transaction created, or undefined if it isn't in a block (yet). */
export async function escrowCreatedId(client: AetherClient, txHash: string): Promise<bigint | undefined> {
  const t = await client.rpc.tx(txHash);
  if (!t) return undefined;
  for (const e of t.events) {
    if (e.type !== "escrow_created") continue;
    const id = attrs(e).id;
    if (id && /^[0-9]+$/.test(id)) return BigInt(id);
  }
  throw new Error(`transaction ${txHash} created no escrow`);
}

/** How a settled escrow ended (as Go's wallet.EscrowOutcome). */
export interface EscrowOutcome {
  id: bigint;
  released: boolean; // to the payee; false: refunded to the payer
  by: string; // who settled it, or "expiry"
  txHash: string; // empty when settled at its deadline
  height: number;
  payer: string;
  payee: string;
  amount: string;
}

/**
 * How escrow id was settled, or undefined if none of that is on chain (it
 * is still open, or the node lags). Settled at its deadline, nothing is
 * signed: its creation event's deadline and outcome, with the latest
 * block's time, say so.
 */
export async function escrowOutcome(client: AetherClient, id: bigint | number): Promise<EscrowOutcome | undefined> {
  const want = BigInt(id).toString();
  for (const type of ["escrow_released", "escrow_refunded"]) {
    const { txs } = await client.rpc.txSearch(`${type}.id='${want}'`, 1, 1);
    for (const t of txs) {
      for (const e of t.events) {
        if (e.type !== type) continue;
        const a = attrs(e);
        if (a.id !== want) continue;
        return { id: BigInt(want), released: type === "escrow_released", by: a.by ?? "", txHash: t.hash, height: t.height, payer: a.payer ?? "", payee: a.payee ?? "", amount: a.amount ?? "" };
      }
    }
  }
  const { txs } = await client.rpc.txSearch(`escrow_created.id='${want}'`, 1, 1);
  for (const t of txs) {
    for (const e of t.events) {
      if (e.type !== "escrow_created") continue;
      const a = attrs(e);
      if (a.id !== want) continue;
      const expiresAt = Number(a.expires_at);
      if (!Number.isFinite(expiresAt)) throw new Error(`escrow ${want}'s creation event has no deadline`);
      const st = await client.rpc.call<{ sync_info: { latest_block_time: string } }>("status");
      if (Date.parse(st.sync_info.latest_block_time) / 1000 < expiresAt) return undefined; // not due
      return { id: BigInt(want), released: a.on_expiry === "ON_EXPIRY_RELEASE", by: "expiry", txHash: "", height: 0, payer: a.payer ?? "", payee: a.payee ?? "", amount: a.amount ?? "" };
    }
  }
  return undefined;
}

/** Where an escrow's money is now (as Go's jobs.EscrowState). */
export interface EscrowState {
  status: "open" | "released" | "refunded" | "unknown";
  by?: string;
  txHash?: string;
}

/** Whether escrow id is still open, and if not how it was settled. */
export async function escrowState(client: AetherClient, id: bigint | number): Promise<EscrowState> {
  if (await getEscrow(client, id)) return { status: "open" };
  const o = await escrowOutcome(client, id);
  if (!o) return { status: "unknown" }; // settled moments ago, or the node lags
  return { status: o.released ? "released" : "refunded", by: o.by, ...(o.txHash ? { txHash: o.txHash } : {}) };
}
