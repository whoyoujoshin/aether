export type Status = {
  sandbox: boolean;
  paused: boolean;
  pause_reason?: string;
  treasury_aeth: string;
  remaining_daily_aeth: string;
  fee_bps: number;
  min_usd: number;
  max_usd: number;
  quote_ttl_seconds: number;
  rails: { base: boolean; coinbase: boolean; stripe: boolean; sandbox: boolean };
  base_pay_to: string;
  base_network?: string;
  stripe_publishable_key?: string;
  price: { usdc_per_aeth: string; source: string; stale?: boolean };
};

export type Quote = {
  id: string;
  address: string;
  label?: string;
  usd: string;
  usdc: string;
  pay_usdc_micros: number;
  aeth: string;
  price_usdc_per_aeth: string;
  fee_bps: number;
  fee_usd: string;
  price_source: string;
  expires_at: string;
  account_exists: boolean;
  will_open_account: boolean;
};

export type Order = {
  id: string;
  quote_id: string;
  address: string;
  label?: string;
  rail: string;
  state: string;
  usd: string;
  usdc: string;
  pay_usdc: string;
  aeth: string;
  pay_to: string;
  aether_tx?: string;
  base_tx?: string;
  open_tx?: string;
  fail_reason?: string;
  explorer_tx?: string;
  basescan_tx?: string;
  account_existed: boolean;
  opened_account: boolean;
  steps: { id: string; label: string; done: boolean; current: boolean }[];
};

export type Session = {
  provider: string;
  order_id: string;
  token?: string;
  client_secret?: string;
  widget_url?: string;
  sandbox: boolean;
  pay_to?: string;
  amount_usdc?: string;
};

async function parse<T>(res: Response): Promise<T> {
  const body = await res.json().catch(() => ({}));
  if (!res.ok) {
    const msg = body?.error?.message || res.statusText;
    throw new Error(msg);
  }
  return body as T;
}

export const api = {
  status: () => fetch("/api/status").then((r) => parse<Status>(r)),
  account: (address: string) =>
    fetch("/api/account?address=" + encodeURIComponent(address)).then((r) => parse<{ exists: boolean; will_open: boolean }>(r)),
  quote: (address: string, usd: number, label?: string) =>
    fetch("/api/quote", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ address, usd, label }),
    }).then((r) => parse<Quote>(r)),
  order: (quote_id: string, rail: string) =>
    fetch("/api/orders", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ quote_id, rail }),
    }).then((r) => parse<Order>(r)),
  getOrder: (id: string) => fetch("/api/orders/" + encodeURIComponent(id)).then((r) => parse<Order>(r)),
  baseTx: (id: string, tx_hash: string) =>
    fetch("/api/orders/" + encodeURIComponent(id) + "/base-tx", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ tx_hash }),
    }).then((r) => parse<Order>(r)),
  coinbase: (order_id: string) =>
    fetch("/api/onramp/coinbase/session", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ order_id }),
    }).then((r) => parse<Session>(r)),
  stripe: (order_id: string) =>
    fetch("/api/onramp/stripe/session", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ order_id }),
    }).then((r) => parse<Session>(r)),
  sandboxPay: (order_id: string) =>
    fetch("/api/sandbox/pay", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ order_id }),
    }).then((r) => parse<Order>(r)),
  fundLink: (address: string, usd: string, label: string) =>
    fetch("/api/fund-link", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ address, usd, label }),
    }).then((r) => parse<{ url: string }>(r)),
};
