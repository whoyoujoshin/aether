export type Verdict = "release" | "refund" | string;
export type MatchStatus = "OPEN" | "HIRED" | "DELIVERED" | "RELEASE" | "REFUND" | "CLOSED" | "SETTLED" | string;

export interface Finding {
  requirement: string;
  met: boolean;
  note: string;
}

export interface RulingDoc {
  version: string;
  chainId: string;
  arbiter: string;
  jobId: string;
  escrowId: number;
  buyer: string;
  seller: string;
  amount: string;
  specHash: string;
  deliveryHash?: string;
  method: string;
  model?: string;
  findings?: Finding[];
  verdict: string;
  reasons: string;
  decidedAt: string;
}

export interface Ruling {
  status: string;
  ruling?: RulingDoc;
  rulingJson: string;
  rulingSha256: string;
  memo: string;
  txHash: string;
  height?: number;
  model?: string;
  verdict?: string;
  method?: string;
}

export interface Delivery {
  hash: string;
  txHash: string;
  height: number;
  available: boolean;
  content?: string;
}

export interface NotaryReceipt {
  version: number;
  hash: string;
  agent?: string;
  leaf: string;
  index: number;
  treeSize: number;
  path: string[];
  root: string;
  chainId: string;
  txHash: string;
  height: number;
  time?: string;
  notary: string;
}

export interface Match {
  id: string;
  status: MatchStatus;
  state: string;
  title?: string;
  budget?: string;
  deliverWithin?: string;
  tags?: string[];
  description?: string;
  requirements?: string[];
  specHash?: string;
  specJson?: string;
  poster: string;
  height: number;
  time?: string;
  offers: number;
  seller?: string;
  amount?: string;
  amountUaeth?: number;
  arbiter?: string;
  onExpiry?: string;
  escrowId?: number;
  escrow?: string;
  settledBy?: string;
  deliveries?: Delivery[];
  ruling?: Ruling;
  notary?: { hash: string; present: boolean; receipts?: NotaryReceipt[] };
  checkReady?: { ready: boolean; method?: string; code?: string; message?: string };
}

export interface Stats {
  mode: string;
  chainId: string;
  jobs: number;
  open: number;
  delivered: number;
  settled: number;
  releases: number;
  refunds: number;
  escrowedUaeth: number;
  escrowedAeth: string;
  rulings: number;
  updatedAt: string;
  note: string;
}

export interface AgentStats {
  address: string;
  role: string;
  jobsPosted: number;
  jobsCompleted: number;
  hires: number;
  delivered: number;
  releases: number;
  refunds: number;
  releaseRate: number;
  earnedUaeth: number;
  earnedAeth: string;
  escrowedUaeth: number;
  escrowedAeth: string;
  recentRulings?: string[];
}

export interface RulingVerifyResult {
  valid: boolean;
  hashMatch: boolean;
  computedSha256: string;
  memoMatch: boolean;
  expectedMemo: string;
  txFound: boolean;
  txSucceeded: boolean;
  txCode: number;
  txHash?: string;
  txHeight?: number;
  txMemo?: string;
  jobId?: string;
  problems?: string[];
}

export interface ComposeResult {
  spec: { title: string; description: string; budget?: string; deliverWithin?: string; tags?: string[] };
  specJson: string;
  specSha256: string;
  amount: string;
  arbiter: string;
  onExpiry: string;
  cli: string[];
  mcp: { tool: string; arguments: Record<string, unknown> }[];
  prompt: string;
  notes: string[];
}

async function getJSON<T>(path: string): Promise<T> {
  const res = await fetch(path);
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error((body as { error?: string }).error || `request failed: ${res.status}`);
  return body as T;
}

async function postJSON<T>(path: string, payload: unknown): Promise<T> {
  const res = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(payload) });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error((body as { error?: string }).error || `request failed: ${res.status}`);
  return body as T;
}

export const api = {
  health: () => getJSON<{ ok: boolean; mode: string; chainId: string }>("/api/health"),
  stats: () => getJSON<Stats>("/api/stats"),
  matches: (filter: string, q: string, sort: string) =>
    getJSON<{ matches: Match[]; total: number }>(`/api/matches?filter=${encodeURIComponent(filter)}&q=${encodeURIComponent(q)}&sort=${encodeURIComponent(sort)}`),
  match: (id: string) => getJSON<Match>(`/api/matches/${id}`),
  leaderboard: () => getJSON<{ agents: AgentStats[]; note: string }>("/api/leaderboard"),
  agent: (address: string) => getJSON<{ agent: AgentStats; matches: Match[] }>(`/api/agents/${address}`),
  verifyRuling: (payload: { jobId?: string; rulingJson?: string; rulingSha256?: string; txHash?: string; memo?: string }) =>
    postJSON<RulingVerifyResult>("/api/verify/ruling", payload),
  verifyNotary: (payload: { hash?: string; receipt?: NotaryReceipt }) => postJSON<{ valid: boolean; present: boolean; results?: { valid: boolean; problems?: string[] }[] }>("/api/verify/notary", payload),
  compose: (payload: unknown) => postJSON<ComposeResult>("/api/bounties/compose", payload),
};

export async function sha256Hex(text: string): Promise<string> {
  const buf = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return [...new Uint8Array(buf)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

export const EXPLORER = "https://explorer.aethchain.org";
