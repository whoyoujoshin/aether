export type PublicService = {
  slug: string;
  title: string;
  description: string;
  kind: string;
  methods: string[];
  gatewayUrl: string;
  payToAeth?: string;
  payToBase?: string;
  priceUaeth?: number;
  priceAeth?: string;
  priceUsdc?: string;
  rails: string[];
  health: string;
  calls24h: number;
  paid24h: number;
  status: string;
};

export type Endpoint = {
  id: string;
  slug: string;
  title: string;
  description: string;
  kind: string;
  upstreamUrl: string;
  methods: string[];
  payToAeth?: string;
  payToBase?: string;
  priceUaeth?: number;
  priceUsdc?: number;
  authHeader?: string;
  authSet: boolean;
  timeoutMs: number;
  rateLimit: number;
  status: string;
};

export type Stats = {
  window: string;
  calls: number;
  challenges: number;
  paid: number;
  failed: number;
  revenue: Record<string, number>;
  series: { at: string; calls: number; paid: number }[];
};

export type Call = {
  id: number;
  at: string;
  method: string;
  path: string;
  status: number;
  latencyMs: number;
  paid: boolean;
  rail?: string;
  payer?: string;
  txHash?: string;
  amount?: string;
};

// Kept in memory for this tab only: an API key is a bearer secret and
// must not land in localStorage or sessionStorage.
let memoryKey = "";

export function getKey(): string {
  return memoryKey;
}
export function setKey(v: string) {
  memoryKey = v;
}

async function req<T>(path: string, init: RequestInit = {}, auth = false): Promise<T> {
  const headers = new Headers(init.headers);
  if (auth) {
    const key = getKey();
    if (key) headers.set("Authorization", `Bearer ${key}`);
  }
  if (init.body && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
  const res = await fetch(path, { ...init, headers });
  const text = await res.text();
  const data = text ? JSON.parse(text) : {};
  if (!res.ok) throw new Error(data.error || `${res.status} ${res.statusText}`);
  return data as T;
}

export type GatewayConfig = {
  chainId: string;
  publicUrl: string;
  gatewayHost: string;
  consoleHost: string;
  dryRun: boolean;
};

let gatewayBase = "";

export async function loadConfig(): Promise<GatewayConfig> {
  const cfg = await req<GatewayConfig>("/api/config");
  if (cfg.publicUrl) gatewayBase = cfg.publicUrl.replace(/\/$/, "");
  else if (cfg.gatewayHost) gatewayBase = `${location.protocol}//${cfg.gatewayHost}`;
  return cfg;
}

export function gatewayURL(path: string): string {
  if (/^https?:\/\//i.test(path)) return path;
  if (gatewayBase) return gatewayBase + path;
  return path;
}

export const api = {
  config: () => loadConfig(),
  catalog: () => req<{ services: PublicService[]; dryRun: boolean; openapi: string; mcp: string }>("/api/catalog"),
  challenge: (address: string) =>
    req<{ nonce: string; message: string }>("/api/v1/auth/challenge", { method: "POST", body: JSON.stringify({ address }) }),
  verify: (body: unknown) => req<{ token: string; apiKey?: string }>("/api/v1/auth/verify", { method: "POST", body: JSON.stringify(body) }),
  endpoints: () => req<{ endpoints: Endpoint[] }>("/api/v1/endpoints", {}, true),
  createEndpoint: (body: unknown) => req<Endpoint>("/api/v1/endpoints", { method: "POST", body: JSON.stringify(body) }, true),
  patchEndpoint: (slug: string, body: unknown) =>
    req<Endpoint>(`/api/v1/endpoints/${slug}`, { method: "PATCH", body: JSON.stringify(body) }, true),
  pause: (slug: string) => req(`/api/v1/endpoints/${slug}/pause`, { method: "POST", body: "{}" }, true),
  resume: (slug: string) => req(`/api/v1/endpoints/${slug}/resume`, { method: "POST", body: "{}" }, true),
  stats: (slug: string, window: string) => req<Stats>(`/api/v1/endpoints/${slug}/stats?window=${window}`, {}, true),
  calls: (slug: string) => req<{ calls: Call[] }>(`/api/v1/endpoints/${slug}/calls`, {}, true),
  rotate: () => req<{ apiKey: string }>("/api/v1/keys/rotate", { method: "POST", body: "{}" }, true),
};
