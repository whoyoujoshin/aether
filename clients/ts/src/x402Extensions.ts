// x402 v2 extension adapters for Aether: escrowed-settlement, spending-policy
// and work-scheme. Validators fail closed. Shared vectors:
// x402/extensions/testdata/vectors.json. Specs: docs/x402/extensions/.

import { encodeSpec, type JobSpec } from "./jobs.js";
import { addressBytes } from "./keys.js";

export const NETWORK_MAINNET = "cosmos:aether-1";
export const ASSET_UAETH = "uaeth";
export const ESCROW_MODULE_ACCOUNT = "aether14pphss726thpwws3yc458hggufynm9x7hnt4kw";
export const JOB_BOARD_ADDRESS = "aether1aenxfv4jqsdprtg3antm0zmf2ksgmpagnkxvsl";
export const MAINNET_ARBITER = "aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c";
export const PROVIDER_AETHER_ESCROW = "aether-escrow";
export const SPENDING_VERSION = "0.1";
export const SPENDING_REGISTRY = "cosmos:aether-1:accountauth";

const AMOUNT = /^(0|[1-9][0-9]*)$/;
const POS_AMOUNT = /^[1-9][0-9]*$/;
const NETWORK = /^cosmos:[a-z0-9]+(-[a-z0-9]+)*$/;
const DENOM = /^[a-zA-Z][a-zA-Z0-9/:._-]{2,127}$/;
const HASH = /^[0-9a-f]{64}$/;
const JOB_ID = /^[0-9a-f]{16}$/;
const NONCE = /^[A-Za-z0-9._:-]{8,128}$/;
const PRICE = /^[0-9]+(\.[0-9]+)? ?[A-Za-z][A-Za-z0-9/]{0,15}$/;

export class ExtensionError extends Error {
  reason: string;
  constructor(reason: string, message: string) {
    super(`${reason}: ${message}`);
    this.reason = reason;
  }
}

function refuse(reason: string, message: string): never {
  throw new ExtensionError(reason, message);
}

export function validAddress(s: unknown): s is string {
  if (typeof s !== "string" || s === "" || s !== s.toLowerCase()) return false;
  try {
    const bz = addressBytes(s);
    return bz.length === 20 || bz.length === 32;
  } catch {
    return false;
  }
}

function requireAddress(field: string, s: unknown): asserts s is string {
  if (!validAddress(s)) refuse("invalid_payload", `${field} must be an aether1 address`);
}

function requireNetwork(n: unknown): asserts n is string {
  if (typeof n !== "string" || !NETWORK.test(n)) refuse("invalid_network", "network must be cosmos:<chain-id>");
}

function asObject(v: unknown, what: string): Record<string, unknown> {
  if (v === null || typeof v !== "object" || Array.isArray(v)) refuse("invalid_payload", `${what} must be an object`);
  return v as Record<string, unknown>;
}

function rejectUnknown(obj: Record<string, unknown>, allowed: string[], reason = "invalid_payload"): void {
  for (const k of Object.keys(obj)) {
    if (!allowed.includes(k)) refuse(reason, `unknown field ${k}`);
  }
}

function looksLikeEnvelope(v: unknown): v is { info: unknown; schema?: unknown } {
  return !!v && typeof v === "object" && !Array.isArray(v) && typeof (v as { info?: unknown }).info === "object" && (v as { info: unknown }).info !== null;
}

function unwrap(raw: unknown, allowedInfo: string[]): Record<string, unknown> {
  const obj = asObject(raw, "payload");
  if (looksLikeEnvelope(obj)) {
    rejectUnknown(obj, ["info", "schema"]);
    const info = asObject(obj.info, "info");
    rejectUnknown(info, allowedInfo);
    return info;
  }
  rejectUnknown(obj, allowedInfo);
  return obj;
}

export interface EscrowCondition {
  type: string;
  arbiter?: string;
  onExpiry?: string;
  jobId?: string;
  index?: number;
  amount?: string;
  terms?: string;
  seller?: string;
  arbiters?: string[];
  windowSeconds?: number;
}

export interface EscrowedInfo {
  required?: boolean;
  provider: string;
  agreementId: string;
  nonce: string;
  network: string;
  asset: string;
  amount: string;
  payTo: string;
  escrowContract?: string;
  conditions?: EscrowCondition[];
  expiresAt?: number;
  verifyUrl?: string;
  fundingTx?: string;
  payer?: string;
}

export interface CreateEscrowParams {
  payer: string;
  payee: string;
  arbiter?: string;
  amount: string;
  denom: string;
  expiresAt: number;
  onExpiry: string;
  terms: string;
}

const ESCROW_INFO_KEYS = ["required", "provider", "agreementId", "nonce", "network", "asset", "amount", "payTo", "escrowContract", "conditions", "expiresAt", "verifyUrl", "fundingTx", "payer"];
const COND_KEYS = ["type", "arbiter", "onExpiry", "jobId", "index", "amount", "terms", "seller", "arbiters", "windowSeconds"];

export function parseEscrowed(raw: unknown): EscrowedInfo {
  const info = unwrap(raw, ESCROW_INFO_KEYS) as unknown as EscrowedInfo;
  validateEscrowed(info);
  return info;
}

export function validateEscrowed(info: EscrowedInfo): void {
  if (info.provider !== PROVIDER_AETHER_ESCROW) refuse("invalid_payload", "provider must be aether-escrow");
  if (typeof info.agreementId !== "string" || info.agreementId === "" || info.agreementId.length > 128) refuse("invalid_payload", "agreementId is required");
  if (typeof info.nonce !== "string" || !NONCE.test(info.nonce)) refuse("invalid_payload", "nonce must be 8 to 128 token characters");
  requireNetwork(info.network);
  if (typeof info.asset !== "string" || !DENOM.test(info.asset)) refuse("invalid_payload", "asset must be a bank denom");
  if (typeof info.amount !== "string" || !POS_AMOUNT.test(info.amount)) refuse("invalid_payload", "amount must be a positive integer string");
  requireAddress("payTo", info.payTo);
  if (info.escrowContract) requireAddress("escrowContract", info.escrowContract);
  if (info.payer) {
    requireAddress("payer", info.payer);
    if (info.payer === info.payTo) refuse("invalid_payload", "payer and payTo are the same account");
  }
  if (info.expiresAt !== undefined && (typeof info.expiresAt !== "number" || info.expiresAt < 0 || !Number.isInteger(info.expiresAt))) {
    refuse("invalid_payload", "expiresAt must be a unix time");
  }
  if (info.verifyUrl && !info.verifyUrl.startsWith("https://") && !info.verifyUrl.startsWith("http://")) refuse("invalid_payload", "verifyUrl must be an http(s) URL");
  const seen = new Set<string>();
  let milestoneSum = 0n;
  let milestones = 0;
  for (const [i, c] of (info.conditions ?? []).entries()) {
    rejectUnknown(c as unknown as Record<string, unknown>, COND_KEYS);
    switch (c.type) {
      case "arbiter":
        requireAddress("arbiter", c.arbiter);
        if (c.arbiter === info.payTo || (info.payer && c.arbiter === info.payer)) refuse("invalid_payload", "the arbiter must be a third account");
        break;
      case "onExpiry":
        if (c.onExpiry !== "release" && c.onExpiry !== "refund") refuse("invalid_payload", "onExpiry must be release or refund");
        break;
      case "job":
        if (!c.jobId || !JOB_ID.test(c.jobId)) refuse("invalid_payload", "jobId is 16 lowercase hex digits");
        break;
      case "milestone":
        if (!c.index || c.index < 1) refuse("invalid_payload", "milestone index starts at 1");
        if (!c.amount || !POS_AMOUNT.test(c.amount)) refuse("invalid_payload", "milestone amount must be a positive integer string");
        milestoneSum += BigInt(c.amount);
        milestones++;
        break;
      case "bond":
        requireAddress("bond seller", c.seller);
        if ((c.arbiters ?? []).length > 2) refuse("invalid_payload", "a bond names at most 2 arbiters");
        for (const a of c.arbiters ?? []) {
          requireAddress("bond arbiter", a);
          if (a === c.seller) refuse("invalid_payload", "bond arbiters must be distinct third accounts");
        }
        break;
      case "optimistic":
        if (!c.windowSeconds || c.windowSeconds < 60) refuse("invalid_payload", "optimistic windowSeconds is at least 60");
        break;
      default:
        refuse("invalid_payload", `conditions[${i}]: unknown type ${JSON.stringify(c.type)}`);
    }
    const key = c.type === "milestone" ? `milestone:${c.index}` : c.type;
    if (c.type !== "milestone" && seen.has(key)) refuse("invalid_payload", `duplicate condition ${c.type}`);
    seen.add(key);
  }
  if (milestones > 0 && milestoneSum !== BigInt(info.amount)) refuse("agreement_terms_mismatch", "milestone amounts must sum to amount");
}

function cond(info: EscrowedInfo, type: string): EscrowCondition | undefined {
  return (info.conditions ?? []).find((c) => c.type === type);
}

export function offerToEscrows(info: EscrowedInfo): CreateEscrowParams[] {
  validateEscrowed(info);
  if (!info.payer) refuse("invalid_payload", "payer is required to map an offer to MsgCreateEscrow");
  if (!info.expiresAt || info.expiresAt <= 0) refuse("invalid_payload", "expiresAt is required to map an offer to MsgCreateEscrow");
  const bond = cond(info, "bond");
  if (bond) {
    let terms = `bond:${bond.seller}`;
    if (bond.arbiters?.length) terms += `:${bond.arbiters.join(",")}`;
    return [{ payer: bond.seller!, payee: JOB_BOARD_ADDRESS, amount: info.amount, denom: info.asset, expiresAt: info.expiresAt, onExpiry: "refund", terms }];
  }
  const arbiter = cond(info, "arbiter")?.arbiter;
  let onExpiry = cond(info, "onExpiry")?.onExpiry ?? (cond(info, "job") ? "release" : "refund");
  const job = cond(info, "job");
  const terms = job ? `job:${job.jobId}` : "";
  const milestones = (info.conditions ?? []).filter((c) => c.type === "milestone");
  if (milestones.length === 0) {
    const out: CreateEscrowParams = { payer: info.payer, payee: info.payTo, amount: info.amount, denom: info.asset, expiresAt: info.expiresAt, onExpiry, terms };
    if (arbiter) out.arbiter = arbiter;
    return [out];
  }
  return milestones.map((m) => {
    let mt = `milestone:${m.index}`;
    if (terms) mt += `:${terms}`;
    if (m.terms) mt += `:${m.terms}`;
    const out: CreateEscrowParams = { payer: info.payer!, payee: info.payTo, amount: m.amount!, denom: info.asset, expiresAt: info.expiresAt!, onExpiry, terms: mt };
    if (arbiter) out.arbiter = arbiter;
    return out;
  });
}

export function settlementToEscrow(action: string, sender: string, id: number): { action: string; sender: string; id: number } {
  if (action !== "release" && action !== "refund") refuse("invalid_payload", "settlement action must be release or refund");
  requireAddress("sender", sender);
  if (!Number.isInteger(id) || id < 1) refuse("invalid_payload", "escrow id must be at least 1");
  return { action, sender, id };
}

export interface Policy {
  perTxMax: string;
  perWindowMax: string;
  windowSecs: number;
  allowList: string[] | null;
  denyList: string[];
  expiry: number | null;
  escalation: string | null;
  asset: string | null;
}

export interface Spend {
  amount: string;
  payee: string;
  now: number;
  spentInWindow: string;
  asset?: string;
}

const POLICY_KEYS = ["perTxMax", "perWindowMax", "windowSecs", "allowList", "denyList", "expiry", "escalation", "asset"];
const SPEND_INFO_KEYS = ["registry", "account", "version", "limits", "policy", "aether"];

export function parseSpending(raw: unknown): Record<string, unknown> {
  const info = unwrap(raw, SPEND_INFO_KEYS);
  if (typeof info.registry !== "string" || info.registry === "") refuse("policy_invalid", "registry is required");
  if (info.version !== undefined && info.version !== SPENDING_VERSION) refuse("policy_invalid", "version must be 0.1");
  if (info.account !== undefined && !validAddress(info.account)) refuse("policy_invalid", "account must be an aether1 address");
  if (info.policy) validatePolicy(info.policy as Policy);
  return info;
}

export function validatePolicy(p: Policy): void {
  const obj = asObject(p, "policy");
  rejectUnknown(obj, POLICY_KEYS, "policy_invalid");
  if (typeof p.perTxMax !== "string" || !AMOUNT.test(p.perTxMax)) refuse("policy_invalid", "perTxMax must be an integer string");
  if (typeof p.perWindowMax !== "string" || !AMOUNT.test(p.perWindowMax)) refuse("policy_invalid", "perWindowMax must be an integer string");
  if (!Number.isInteger(p.windowSecs) || p.windowSecs < 1) refuse("policy_invalid", "windowSecs must be at least 1");
  if (p.expiry !== null && p.expiry !== undefined && (!Number.isInteger(p.expiry) || p.expiry < 1)) refuse("policy_invalid", "expiry 0 is invalid; use null for never");
  if (p.allowList !== null && p.allowList !== undefined) {
    if (!Array.isArray(p.allowList)) refuse("policy_invalid", "allowList must be an array or null");
    for (const a of p.allowList) if (!validAddress(a)) refuse("policy_invalid", "allowList entries must be aether1 addresses");
  }
  if (!Array.isArray(p.denyList)) refuse("policy_invalid", "denyList must be an array");
  for (const a of p.denyList) if (!validAddress(a)) refuse("policy_invalid", "denyList entries must be aether1 addresses");
}

export function checkPolicy(p: Policy, spend: Spend): void {
  validatePolicy(p);
  if (!AMOUNT.test(spend.amount)) refuse("invalid_payload", "spend amount must be an integer string");
  requireAddress("payee", spend.payee);
  const spent = spend.spentInWindow || "0";
  if (!AMOUNT.test(spent)) refuse("invalid_payload", "spentInWindow must be an integer string");
  if (p.expiry !== null && p.expiry !== undefined && spend.now >= p.expiry) refuse("policy_expired", "policy expired");
  if (p.denyList.includes(spend.payee)) refuse("payee_denied", "payee is denied");
  if (p.allowList !== null && p.allowList !== undefined && !p.allowList.includes(spend.payee)) refuse("payee_not_allowed", "payee is not on the allow list");
  if (BigInt(spend.amount) > BigInt(p.perTxMax)) refuse("per_tx_exceeded", "amount exceeds perTxMax");
  if (BigInt(spent) + BigInt(spend.amount) > BigInt(p.perWindowMax)) refuse("per_window_exceeded", "window cap exceeded");
}

function mandateAmount(s: string): string {
  const m = /^(0|[1-9][0-9]*)(uaeth)?$/.exec(s);
  if (!m) refuse("policy_invalid", "mandate amount is malformed");
  return m[1];
}

export function mandateToPolicy(m: { owner: string; agent: string; maxPerPayment: string; maxTotal?: string; payTo?: string[]; notBefore: number; expires: number }): Policy {
  requireAddress("mandate.owner", m.owner);
  requireAddress("mandate.agent", m.agent);
  if (m.expires <= m.notBefore) refuse("policy_invalid", "mandate.expires must be after notBefore");
  for (const p of m.payTo ?? []) requireAddress("mandate.payTo", p);
  const perTx = mandateAmount(m.maxPerPayment);
  const perWin = m.maxTotal ? mandateAmount(m.maxTotal) : perTx;
  return {
    perTxMax: perTx,
    perWindowMax: perWin,
    windowSecs: 86400,
    allowList: m.payTo?.length ? [...m.payTo] : null,
    denyList: [],
    expiry: m.expires,
    escalation: null,
    asset: ASSET_UAETH,
  };
}

export interface WorkInfo {
  kind: string;
  network: string;
  jobId?: string;
  poster?: string;
  seller?: string;
  arbiter?: string;
  price?: string;
  note?: string;
  spec?: JobSpec;
  specHash?: string;
  workHash?: string;
  amount?: string;
  asset?: string;
  expiresAt?: number;
  onExpiry?: string;
  escrowId?: number;
  outcome?: string;
  rulingHash?: string;
}

const WORK_KEYS = ["kind", "network", "jobId", "poster", "seller", "arbiter", "price", "note", "spec", "specHash", "workHash", "amount", "asset", "expiresAt", "onExpiry", "escrowId", "outcome", "rulingHash"];

export function parseWork(raw: unknown): WorkInfo {
  const info = unwrap(raw, WORK_KEYS) as unknown as WorkInfo;
  validateWork(info);
  return info;
}

export function validateWork(info: WorkInfo): void {
  requireNetwork(info.network);
  switch (info.kind) {
    case "job":
      requireAddress("poster", info.poster);
      if (!info.spec) {
        if (!info.specHash || !HASH.test(info.specHash)) refuse("invalid_payload", "job spec or specHash is required");
        return;
      }
      try {
        const { hash } = encodeSpec(info.spec);
        if (info.specHash && info.specHash !== hash) refuse("invalid_payload", "specHash does not match the spec");
        info.specHash = hash;
      } catch (e) {
        refuse("invalid_payload", e instanceof Error ? e.message : String(e));
      }
      return;
    case "offer":
      if (!info.jobId || !JOB_ID.test(info.jobId)) refuse("invalid_payload", "jobId is 16 lowercase hex digits");
      requireAddress("seller", info.seller);
      if (!info.price || !PRICE.test(info.price)) refuse("invalid_payload", "price must be an amount with its unit, e.g. \"1.5 AETH\"");
      if (info.note && new TextEncoder().encode(info.note).length > 120) refuse("invalid_payload", "note is over 120 bytes");
      return;
    case "hire":
      if (!info.jobId || !JOB_ID.test(info.jobId)) refuse("invalid_payload", "jobId is 16 lowercase hex digits");
      requireAddress("poster", info.poster);
      requireAddress("seller", info.seller);
      if (info.poster === info.seller) refuse("invalid_payload", "poster and seller are the same account");
      if (info.arbiter) {
        requireAddress("arbiter", info.arbiter);
        if (info.arbiter === info.poster || info.arbiter === info.seller) refuse("invalid_payload", "the arbiter must be a third account");
      }
      if (!info.amount || !POS_AMOUNT.test(info.amount)) refuse("invalid_payload", "amount must be a positive integer string");
      if (!info.asset) info.asset = ASSET_UAETH;
      if (!DENOM.test(info.asset)) refuse("invalid_payload", "asset must be a bank denom");
      if (!info.expiresAt || info.expiresAt <= 0) refuse("invalid_payload", "expiresAt is required");
      if (!info.onExpiry) info.onExpiry = "release";
      if (info.onExpiry !== "release" && info.onExpiry !== "refund") refuse("invalid_payload", "onExpiry must be release or refund");
      return;
    case "delivery":
      if (!info.jobId || !JOB_ID.test(info.jobId)) refuse("invalid_payload", "jobId is 16 lowercase hex digits");
      requireAddress("seller", info.seller);
      if (!info.workHash || !HASH.test(info.workHash)) refuse("invalid_payload", "workHash is a lowercase hex sha256");
      return;
    case "ruling":
      if (!info.jobId || !JOB_ID.test(info.jobId)) refuse("invalid_payload", "jobId is 16 lowercase hex digits");
      requireAddress("arbiter", info.arbiter);
      if (!info.escrowId || info.escrowId < 1) refuse("invalid_payload", "escrowId must be at least 1");
      if (info.outcome !== "release" && info.outcome !== "refund") refuse("invalid_payload", "outcome must be release or refund");
      if (info.rulingHash && !HASH.test(info.rulingHash)) refuse("invalid_payload", "rulingHash is a lowercase hex sha256");
      return;
    default:
      refuse("invalid_payload", "kind must be job, offer, hire, delivery or ruling");
  }
}

export function workToBoard(info: WorkInfo): { from: string; to: string; amount: string; denom: string; memo: string } {
  validateWork(info);
  if (info.kind === "job") {
    const hash = info.spec ? encodeSpec(info.spec).hash : info.specHash!;
    return { from: info.poster!, to: JOB_BOARD_ADDRESS, amount: "1", denom: ASSET_UAETH, memo: `job-post:${hash}` };
  }
  if (info.kind === "offer") {
    let memo = `job-offer:${info.jobId}:${info.price}`;
    if (info.note) memo += `:${info.note}`;
    return { from: info.seller!, to: JOB_BOARD_ADDRESS, amount: "1", denom: ASSET_UAETH, memo };
  }
  if (info.kind === "delivery") {
    return { from: info.seller!, to: JOB_BOARD_ADDRESS, amount: "1", denom: ASSET_UAETH, memo: `job-deliver:${info.jobId}:${info.workHash}` };
  }
  refuse("invalid_payload", `kind ${info.kind} is not a board memo`);
}

export function workToHire(info: WorkInfo): CreateEscrowParams {
  validateWork(info);
  if (info.kind !== "hire") refuse("invalid_payload", "kind must be hire");
  const out: CreateEscrowParams = {
    payer: info.poster!, payee: info.seller!, amount: info.amount!, denom: info.asset!, expiresAt: info.expiresAt!,
    onExpiry: info.onExpiry!, terms: `job:${info.jobId}`,
  };
  if (info.arbiter) out.arbiter = info.arbiter;
  return out;
}

export function workToRuling(info: WorkInfo): { action: string; sender: string; id: number } {
  validateWork(info);
  if (info.kind !== "ruling") refuse("invalid_payload", "kind must be ruling");
  return settlementToEscrow(info.outcome!, info.arbiter!, info.escrowId!);
}

export function runVector(v: { extension: string; op: string; input: unknown }): unknown {
  if (v.extension === "escrowed-settlement") {
    if (v.op === "parse") return parseEscrowed(v.input);
    if (v.op === "map") return offerToEscrows(parseEscrowed(v.input));
    if (v.op === "settle") {
      const i = asObject(v.input, "settle");
      rejectUnknown(i, ["action", "sender", "id"]);
      return settlementToEscrow(String(i.action), String(i.sender), Number(i.id));
    }
  }
  if (v.extension === "spending-policy") {
    if (v.op === "parse") return parseSpending(v.input);
    if (v.op === "check") {
      const i = asObject(v.input, "check");
      rejectUnknown(i, ["policy", "spend"]);
      checkPolicy(i.policy as Policy, i.spend as Spend);
      return { ok: true };
    }
    if (v.op === "mandate") return mandateToPolicy(v.input as Parameters<typeof mandateToPolicy>[0]);
  }
  if (v.extension === "work-scheme") {
    if (v.op === "parse") return parseWork(v.input);
    if (v.op === "board") return workToBoard(parseWork(v.input));
    if (v.op === "hire") return workToHire(parseWork(v.input));
    if (v.op === "ruling") return workToRuling(parseWork(v.input));
  }
  refuse("invalid_payload", "unknown vector op");
}
