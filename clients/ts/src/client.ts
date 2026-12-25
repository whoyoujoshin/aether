import { Writer, readFields, first, text } from "./proto.js";
import { Rpc, RpcError, TxEvent, TxResult } from "./rpc.js";
import { Key, PUBKEY_BYTES, isAddress } from "./keys.js";
import { buildSend, buildTx, memoOf, DEFAULT_GAS_LIMIT, MSG_SEND_TYPE_URL, SEND_AUTHORIZATION_TYPE_URL, type AnyMsg, SignedTx } from "./tx.js";
import { decodeAccountPubKey, decodeRotation, ROTATION_QUERY_PATH, rotationRequest, signsFor, type Rotation } from "./rotation.js";
import { AETH, Assets, DENOM, type Asset, type UsdcSetting } from "./amount.js";
import { DEFAULT_NETWORK, RETIRED_TESTNET_CHAIN_ID, networkByName, networkForChain, usdcWith } from "./networks.js";
import { decodeInflowCaps, INFLOW_CAPS_PATH, type InflowCaps } from "./inflowCaps.js";
import { autoFeeFor, feeFor, parseGasPrices, type Fee, type GasPrice } from "./fees.js";
import type { LightClient } from "./lightClient.js";

export type TxStatus = "pending" | "confirmed" | "failed";

export interface Transfer {
  from: string;
  to: string;
  /** In denom's base units. */
  amount: bigint;
  denom: string;
  /** amount, when denom is uaeth; 0n otherwise. */
  amountUaeth: bigint;
}

export interface TransactionInfo {
  hash: string;
  status: TxStatus;
  height?: number;
  code?: number;
  codespace?: string;
  log?: string;
  memo?: string; // set by the sender: untrusted
  transfers: Transfer[];
}

export interface IncomingPayment {
  hash: string;
  height: number;
  code: number;
  from: string;
  /** Everything this transaction moved to the address in denom, in its base units. */
  amount: bigint;
  denom: string;
  /** amount, when denom is uaeth; 0n otherwise. */
  amountUaeth: bigint;
  memo: string; // set by the sender: untrusted
}

export interface SendResult {
  hash: string;
  /** "pending": accepted, not yet in a block. "confirmed" only when re-sending bytes already in a block. */
  status: "pending" | "confirmed" | "failed";
  code: number;
  log: string;
  /** The signed transaction: re-broadcast these exact bytes to retry without paying twice. */
  signed: SignedTx;
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/** An x/authz permission to send from one account, as the chain stores it. */
export interface SendGrant {
  /** true for unlimited sending (a GenericAuthorization); otherwise spendLimit is what's left. */
  unlimited: boolean;
  /** What's left in the denom asked about, in its base units. */
  spendLimit: bigint;
  denom: string;
  /** spendLimit, when denom is uaeth; 0n otherwise. */
  spendLimitUaeth: bigint;
  /** If non-empty, the only recipients allowed. */
  allowList: string[];
  /** Unix seconds; undefined if it never expires. */
  expiration?: number;
}

const GENERIC_AUTHORIZATION_TYPE_URL = "/cosmos.authz.v1beta1.GenericAuthorization";

/** Decodes a Query/Grants response for MsgSend, reading its limit in denom; undefined if it holds none. */
export function decodeSendGrant(resp: Uint8Array, denom: string = DENOM): SendGrant | undefined {
  const grant = first(readFields(resp), 1)?.bytes;
  if (!grant) return undefined;
  const gf = readFields(grant);
  const auth = first(gf, 1)?.bytes;
  if (!auth) return undefined;
  const af = readFields(auth);
  const typeUrl = text(first(af, 1)?.bytes);
  const value = first(af, 2)?.bytes ?? new Uint8Array();
  const ts = first(gf, 2)?.bytes;
  const expiration = ts ? Number(first(readFields(ts), 1)?.varint ?? 0n) : undefined;
  if (typeUrl === GENERIC_AUTHORIZATION_TYPE_URL) return { unlimited: true, spendLimit: 0n, denom, spendLimitUaeth: 0n, allowList: [], expiration };
  if (typeUrl !== SEND_AUTHORIZATION_TYPE_URL) throw new Error(`unsupported authorization type ${typeUrl}`);
  const sf = readFields(value);
  let limit = 0n;
  for (const c of sf.filter((f) => f.field === 1)) {
    const cf = readFields(c.bytes!);
    if (text(first(cf, 1)?.bytes) === denom) limit += BigInt(text(first(cf, 2)?.bytes) || "0");
  }
  return { unlimited: false, spendLimit: limit, denom, spendLimitUaeth: denom === DENOM ? limit : 0n, allowList: sf.filter((f) => f.field === 2).map((f) => text(f.bytes)), expiration };
}

export class AetherClient {
  readonly rpc: Rpc;
  // Sequences this client has used but the chain may not report yet
  // (a second send within one block would otherwise reuse one).
  private nextSeq = new Map<string, bigint>();
  /** The assets amounts may name: AETH, and USDC when usdcChannel or usdcPath is set. */
  readonly assets: Assets;

  /**
   * usdcChannel: Aether's end of its direct channel to Noble (e.g.
   * "channel-3"); or usdcPath and usdcBaseDenom for USDC that arrives
   * another way (see UsdcSetting). With one, amounts may be in USDC
   * ("5 USDC"); without, USDC is an unknown unit, never guessed at.
   */
  private gasPriceCache?: { at: number; prices: GasPrice[] };

  /**
   * gasPrice is what to pay per gas: "auto" (the default) pays the node's own
   * minimum, or a price such as "0.0001uaeth". tip multiplies it (at least 1):
   * 2 pays twice the minimum, ahead of those paying the minimum when blocks are full.
   */
  /**
   * network ("mainnet") fills in what isn't given: the chain ID, the public
   * RPC, and the USDC. With neither network nor chainId, the client is on
   * aether-1 (DEFAULT_NETWORK), through its public RPC unless rpc is given;
   * a chainId of a devnet needs its rpc.
   */
  /**
   * lightClient (a LightClient for this chain, docs/LIGHT-CLIENT.md): with
   * it, balance, accountPubKey and so signsFor and keyFor are answered from
   * state proofs checked against the chain's signatures, not from the
   * node's word; a proof that doesn't hold throws.
   */
  constructor(readonly opts: { rpc?: string; chainId?: string; network?: string; fetch?: typeof fetch; gasPrice?: string; tip?: number; lightClient?: LightClient } & UsdcSetting) {
    const given: UsdcSetting = { usdcChannel: opts.usdcChannel, usdcPath: opts.usdcPath, usdcBaseDenom: opts.usdcBaseDenom, usdcIssuer: opts.usdcIssuer };
    let usdc = given;
    let rpc = opts.rpc;
    this.chainIdResolved = opts.chainId ?? DEFAULT_NETWORK.chainId;
    const n = opts.network ? networkByName(opts.network) : opts.chainId ? networkForChain(opts.chainId) : DEFAULT_NETWORK;
    if (n) {
      if (opts.chainId && opts.chainId !== n.chainId) throw new Error(`network ${n.name} is chain ${n.chainId}, but chainId is ${opts.chainId}`);
      this.chainIdResolved = n.chainId;
      rpc = rpc || n.rpc;
      usdc = usdcWith(n, given);
    }
    if (!rpc) {
      if (opts.chainId === RETIRED_TESTNET_CHAIN_ID) networkByName(RETIRED_TESTNET_CHAIN_ID); // throws: retired
      throw new Error(n ? `no public RPC for ${n.name} yet: give rpc` : "rpc is required for a chain with no public network");
    }
    if (opts.lightClient && opts.lightClient.chainId !== this.chainIdResolved) {
      throw new Error(`the light client follows chain ${opts.lightClient.chainId}, but this client is on ${this.chainIdResolved}`);
    }
    this.rpc = new Rpc(rpc, opts.fetch);
    this.assets = new Assets(usdc);
  }

  /**
   * A client whose chain ID is read from the node's /status. Use this on a
   * devnet so paying a 402 doesn't fail with a cosmos:aether-1 mismatch.
   * Other options (usdc, gasPrice, tip, fetch) pass through. A chainId
   * given here must match the node.
   */
  static async fromNode(opts: { rpc: string; chainId?: string; network?: string; fetch?: typeof fetch; gasPrice?: string; tip?: number; lightClient?: LightClient } & UsdcSetting): Promise<AetherClient> {
    if (!opts.rpc) throw new Error("fromNode needs rpc");
    const chainId = await new Rpc(opts.rpc, opts.fetch).chainId();
    if (opts.chainId && opts.chainId !== chainId) {
      throw new Error(`the node at ${opts.rpc} is chain ${chainId}, but chainId is ${opts.chainId}`);
    }
    if (opts.network) {
      const n = networkByName(opts.network);
      if (n.chainId !== chainId) throw new Error(`network ${n.name} is chain ${n.chainId}, but the node at ${opts.rpc} is ${chainId}`);
    }
    return new AetherClient({ ...opts, chainId, network: undefined });
  }

  private readonly chainIdResolved: string;

  /**
   * The node's minimum gas prices (cosmos.base.node.v1beta1 Config), kept for
   * a minute. A node that can't say (an older aetherd, which doesn't serve the
   * query) is taken to ask nothing, and asked again next time: if it does ask
   * a price, it refuses the transaction with "insufficient fees", which says so.
   */
  async minimumGasPrices(): Promise<GasPrice[]> {
    if (this.gasPriceCache && Date.now() - this.gasPriceCache.at < 60_000) return this.gasPriceCache.prices;
    try {
      const resp = await this.rpc.abciQuery("/cosmos.base.node.v1beta1.Service/Config", new Uint8Array());
      const prices = parseGasPrices(text(first(readFields(resp), 1)?.bytes));
      this.gasPriceCache = { at: Date.now(), prices };
      return prices;
    } catch {
      return [];
    }
  }

  /** The fee a transaction asking gas pays under this client's gasPrice and tip, preferably in denom. */
  async fee(gas: bigint | number, denom: string = DENOM): Promise<Fee | undefined> {
    const setting = (this.opts.gasPrice ?? "auto").trim();
    if (setting === "" || setting === "auto") return autoFeeFor(await this.minimumGasPrices(), denom, gas, this.opts.tip ?? 1);
    return feeFor(parseGasPrices(setting), denom, gas, this.opts.tip ?? 1);
  }

  get chainId(): string {
    return this.chainIdResolved;
  }

  latestHeight(): Promise<number> {
    return this.rpc.latestHeight();
  }

  /** Balance in the base units of asset (an Asset or a denom): uaeth by default. */
  async balance(address: string, asset: Asset | string = AETH): Promise<bigint> {
    const denom = typeof asset === "string" ? asset : asset.denom;
    if (this.opts.lightClient) return this.opts.lightClient.verifyBalance(address, denom);
    const req = new Writer().string(1, address).string(2, denom).finish();
    const resp = await this.rpc.abciQuery("/cosmos.bank.v1beta1.Query/Balance", req);
    const c = first(readFields(resp), 1)?.bytes;
    return c ? BigInt(text(first(readFields(c), 2)?.bytes) || "0") : 0n;
  }

  /** The balance of every asset this client knows, AETH first. */
  async balances(address: string): Promise<{ asset: Asset; amount: bigint }[]> {
    return Promise.all(this.assets.list().map(async (asset) => ({ asset, amount: await this.balance(address, asset) })));
  }

  /**
   * The tokens other chains may send onto Aether and the room each has
   * left (x/inflowcap). active is false on a chain without it yet.
   */
  async inflowCaps(): Promise<InflowCaps> {
    try {
      return { active: true, caps: decodeInflowCaps(await this.rpc.abciQuery(INFLOW_CAPS_PATH, new Uint8Array())) };
    } catch (e) {
      if (e instanceof RpcError && /unknown query path/i.test(e.message)) return { active: false, caps: [] };
      throw e;
    }
  }

  /**
   * The ML-DSA-44 key stored on the account: what signs for it after a
   * rotation. Undefined if the account doesn't exist or has signed nothing
   * yet. A node that can't answer throws (fail closed).
   */
  async accountPubKey(address: string): Promise<Uint8Array | undefined> {
    if (this.opts.lightClient) return this.opts.lightClient.verifyAccountKey(address);
    try {
      const resp = await this.rpc.abciQuery("/cosmos.auth.v1beta1.Query/AccountInfo", new Writer().string(1, address).finish());
      return decodeAccountPubKey(resp);
    } catch (e) {
      if (e instanceof RpcError && /not found/i.test(e.message)) return undefined;
      throw e;
    }
  }

  /** Whether pubKey signs for account: the stored key, or the key the address hashes from while none is stored. Throws if the lookup fails. A key that isn't ML-DSA-44 does not sign, and isn't looked up. */
  async signsFor(account: string, pubKey: Uint8Array): Promise<boolean> {
    if (pubKey.length !== PUBKEY_BYTES) return false;
    return signsFor(account, pubKey, await this.accountPubKey(account));
  }

  /**
   * key, signing for account once a rotation has made it the key stored
   * there: what sends from a rotated account (key.forAccount), checked
   * against the chain first. Throws if key doesn't sign for account now,
   * for example while the rotation is still pending.
   */
  async keyFor(key: Key, account: string): Promise<Key> {
    if (!(await this.signsFor(account, key.publicKey))) {
      throw new Error(`key ${key.keyAddress} doesn't sign for ${account}: it isn't the key stored on that account (is the rotation still pending?)`);
    }
    return key.forAccount(account);
  }

  /** The account's rotation record: nonces, recovery set, pending changes, and the key stored on it. */
  async rotation(account: string): Promise<Rotation> {
    return decodeRotation(await this.rpc.abciQuery(ROTATION_QUERY_PATH, rotationRequest(account)));
  }

  /** Account number and next sequence; undefined if the account doesn't exist yet (never received funds). */
  async accountInfo(address: string): Promise<{ accountNumber: bigint; sequence: bigint } | undefined> {
    try {
      const resp = await this.rpc.abciQuery("/cosmos.auth.v1beta1.Query/AccountInfo", new Writer().string(1, address).finish());
      const info = first(readFields(resp), 1)?.bytes ?? new Uint8Array();
      const f = readFields(info);
      return { accountNumber: first(f, 3)?.varint ?? 0n, sequence: first(f, 4)?.varint ?? 0n };
    } catch (e) {
      if (e instanceof RpcError && /not found/i.test(e.message)) return undefined;
      throw e;
    }
  }

  /**
   * Signs and broadcasts a payment. `amount` must carry its unit ("1.5 AETH",
   * or "5 USDC" when the client has a usdcChannel): it sends that asset.
   * Returns once the node accepts it -- call waitForTransaction to confirm.
   * To retry after an error without risking a second payment, re-broadcast
   * result.signed.txBytes (rebroadcast) rather than calling send again.
   * opts.fee pays exactly that fee (null: none) instead of asking the node,
   * e.g. the one a user approved.
   */
  async send(key: Key, to: string, amount: string, opts: { memo?: string; gasLimit?: bigint | number; fee?: Fee | null } = {}): Promise<SendResult> {
    if (!isAddress(to)) throw new Error(`invalid recipient address "${to}"`);
    const { asset, amount: base } = this.assets.parse(amount);
    if ((opts.memo ?? "").length > 256) throw new Error("memo is limited to 256 characters");
    const info = await this.accountInfo(key.address);
    if (!info) throw new Error(`account ${key.address} doesn't exist on chain yet: fund it first`);
    const known = this.nextSeq.get(key.address) ?? 0n;
    const sequence = info.sequence > known ? info.sequence : known;
    const gasLimit = opts.gasLimit ?? DEFAULT_GAS_LIMIT;
    const fee = opts.fee !== undefined ? (opts.fee ?? undefined) : await this.fee(gasLimit, asset.denom);
    const signed = buildSend(key, { chainId: this.chainId, accountNumber: info.accountNumber, sequence, to, amountUaeth: base, denom: asset.denom, memo: opts.memo, gasLimit, fee });
    const r = await this.rebroadcast(signed);
    if (r.status !== "failed") this.nextSeq.set(key.address, sequence + 1n);
    return r;
  }

  /**
   * The permission granter gave grantee to send from its account (x/authz),
   * with its limit in denom, or undefined if there's none (never granted,
   * revoked, used up or expired).
   */
  async sendGrant(granter: string, grantee: string, denom: string = DENOM): Promise<SendGrant | undefined> {
    const req = new Writer().string(1, granter).string(2, grantee).string(3, MSG_SEND_TYPE_URL).finish();
    let resp: Uint8Array;
    try {
      resp = await this.rpc.abciQuery("/cosmos.authz.v1beta1.Query/Grants", req);
    } catch (e) {
      if (e instanceof RpcError && /authorization not found|not found/i.test(e.message)) return undefined;
      throw e;
    }
    return decodeSendGrant(resp, denom);
  }

  /**
   * Signs and broadcasts a transaction carrying msgs from key's account.
   * Like send, but for any messages; opts.fee as in send.
   */
  async signAndBroadcast(key: Key, msgs: AnyMsg[], opts: { memo?: string; gasLimit?: bigint | number; noFee?: boolean; fee?: Fee | null } = {}): Promise<SendResult> {
    const info = await this.accountInfo(key.address);
    if (!info) throw new Error(`account ${key.address} doesn't exist on chain yet: fund it first`);
    const known = this.nextSeq.get(key.address) ?? 0n;
    const sequence = info.sequence > known ? info.sequence : known;
    const gasLimit = opts.gasLimit ?? DEFAULT_GAS_LIMIT;
    // noFee: a lone native MsgSubmitPoW, which every node takes without a fee.
    const fee = opts.noFee ? undefined : opts.fee !== undefined ? (opts.fee ?? undefined) : await this.fee(gasLimit);
    const signed = buildTx(key, msgs, { chainId: this.chainId, accountNumber: info.accountNumber, sequence, memo: opts.memo, gasLimit, fee });
    const r = await this.rebroadcast(signed);
    if (r.status !== "failed") this.nextSeq.set(key.address, sequence + 1n);
    return r;
  }

  /**
   * (Re)broadcasts already-signed bytes: the chain includes them at most
   * once. When the node already knows them (in its cache, its mempool, or a
   * block), reports where they actually stand instead of an error.
   */
  async rebroadcast(signed: SignedTx): Promise<SendResult> {
    let r: { code: number; codespace: string; log: string };
    try {
      r = await this.rpc.broadcastSync(signed.txBytes);
    } catch (e) {
      if (!(e instanceof RpcError && /already exists in cache/i.test(e.message))) throw e;
      return this.known(signed, 19, e.message);
    }
    if (r.code === 0) return { hash: signed.hash, status: "pending", code: 0, log: r.log, signed };
    // 19: already in the mempool; 32: its sequence is used -- possibly by
    // these very bytes, already in a block.
    if (r.codespace === "sdk" && (r.code === 19 || r.code === 32)) return this.known(signed, r.code, r.log);
    return { hash: signed.hash, status: "failed", code: r.code, log: r.log, signed };
  }

  private async known(signed: SignedTx, code: number, log: string): Promise<SendResult> {
    const t = await this.getTransaction(signed.hash);
    if (t.status === "confirmed") return { hash: signed.hash, status: "confirmed", code: 0, log: t.log ?? "", signed };
    if (t.status === "failed") return { hash: signed.hash, status: "failed", code: t.code ?? code, log: t.log ?? log, signed };
    // Not in a block: in flight (19), or superseded by another transaction (32).
    return { hash: signed.hash, status: code === 19 ? "pending" : "failed", code, log, signed };
  }

  /** A transaction's status, memo and transfers of denom (default uaeth). */
  async getTransaction(hash: string, denom: string = DENOM): Promise<TransactionInfo> {
    const t = await this.rpc.tx(hash);
    if (!t) return { hash: hash.toUpperCase(), status: "pending", transfers: [] };
    return {
      hash: t.hash, status: t.code === 0 ? "confirmed" : "failed", height: t.height, code: t.code, codespace: t.codespace,
      log: t.log, memo: memoOf(t.tx), transfers: transfers(t.events, denom),
    };
  }

  /** Waits until hash is confirmed or failed, or timeoutMs passes (then: pending). */
  async waitForTransaction(hash: string, timeoutMs = 90_000, pollMs = 3_000): Promise<TransactionInfo> {
    const deadline = Date.now() + timeoutMs;
    for (;;) {
      const info = await this.getTransaction(hash);
      if (info.status !== "pending" || Date.now() >= deadline) return info;
      await sleep(Math.min(pollMs, Math.max(0, deadline - Date.now())));
    }
  }

  /** Every payment of denom (default uaeth) to address at or above sinceHeight, oldest first (reads all pages). */
  async incomingPayments(address: string, sinceHeight = 1, maxResults = 5000, denom: string = DENOM): Promise<IncomingPayment[]> {
    if (!isAddress(address)) throw new Error(`invalid address "${address}"`); // it goes into a query string
    const query = `transfer.recipient='${address}' AND tx.height>=${Math.max(1, sinceHeight)}`;
    const out: IncomingPayment[] = [];
    for (let page = 1; ; page++) {
      const { txs, total } = await this.rpc.txSearch(query, page, 100);
      for (const t of txs) {
        const to = transfers(t.events, denom).filter((x) => x.to === address);
        if (to.length === 0) continue;
        const amount = to.reduce((s, x) => s + x.amount, 0n);
        out.push({ hash: t.hash, height: t.height, code: t.code, from: to[0].from, amount, denom, amountUaeth: denom === DENOM ? amount : 0n, memo: memoOf(t.tx) });
      }
      if (out.length >= maxResults) throw new Error(`more than ${maxResults} incoming transactions since height ${sinceHeight}: pass a later sinceHeight`);
      if (txs.length < 100 || page * 100 >= total) return out;
    }
  }

  /** Waits for a confirmed payment to address with exactly memo and at least minAmount, in minAmount's asset. */
  async waitForPayment(opts: { address: string; memo: string; minAmount: string; sinceHeight?: number; timeoutMs?: number; pollMs?: number }): Promise<IncomingPayment | undefined> {
    const { asset, amount: min } = this.assets.parse(opts.minAmount);
    const deadline = Date.now() + (opts.timeoutMs ?? 90_000);
    for (;;) {
      const found = (await this.incomingPayments(opts.address, opts.sinceHeight ?? 1, 5000, asset.denom)).find((p) => p.code === 0 && p.memo === opts.memo && p.amount >= min);
      if (found || Date.now() >= deadline) return found;
      await sleep(Math.min(opts.pollMs ?? 3_000, Math.max(0, deadline - Date.now())));
    }
  }
}

/** The transfers of denom (default uaeth) in a transaction's events. */
export function transfers(events: TxEvent[], denom: string = DENOM): Transfer[] {
  const out: Transfer[] = [];
  for (const e of events) {
    if (e.type !== "transfer") continue;
    const a = Object.fromEntries(e.attributes.map((x) => [x.key, x.value]));
    for (const part of (a.amount ?? "").split(",")) {
      const m = /^([0-9]+)(.+)$/.exec(part.trim());
      if (!m || m[2] !== denom) continue;
      const amount = BigInt(m[1]);
      out.push({ from: a.sender ?? "", to: a.recipient ?? "", amount, denom, amountUaeth: denom === DENOM ? amount : 0n });
    }
  }
  return out;
}

export type { TxResult };
