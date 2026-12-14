// The messages between the extension's parts. The background worker is the
// only part that holds keys: pages get addresses and signed results, the
// popup and approval windows get what they display.

export interface AccountInfo {
  name: string;
  address: string;
}

export interface Site {
  account: string;
  connectedAt: number;
}

export interface Activity {
  at: number;
  kind: "send" | "x402";
  hash: string;
  to: string;
  uaeth: string;
  memo?: string;
  /** The site that asked, or undefined for a send from the popup. */
  origin?: string;
  /** confirmed, failed, pending, or signed (an x402 payment the paywall broadcasts). */
  status: string;
}

/** What chrome.storage.local holds besides the sealed vault: public information only. */
export interface Meta {
  accounts: AccountInfo[];
  selected: string;
  rpc: string;
  chainId: string;
  /** 0: never. */
  autoLockMinutes: number;
  sites: Record<string, Site>;
  activity: Activity[];
}

export interface WalletState {
  initialized: boolean;
  unlocked: boolean;
  accounts: AccountInfo[];
  selected: string;
  rpc: string;
  chainId: string;
  explorer?: string;
  autoLockMinutes: number;
  sites: Record<string, Site>;
}

/** A request waiting for the person, as the approval window shows it. */
export type PendingView =
  | { id: string; origin: string; type: "connect"; accounts: AccountInfo[]; selected: string }
  | { id: string; origin: string; type: "send"; account: AccountInfo; to: string; uaeth: string; memo: string; feeUaeth?: string; chainId: string }
  | {
      id: string;
      origin: string;
      type: "x402";
      account: AccountInfo;
      payTo: string;
      uaeth: string;
      resource?: { url?: string; description?: string };
      feeUaeth?: string;
      chainId: string;
    };

export type UIRequest =
  | { kind: "ui"; op: "state" }
  | { kind: "ui"; op: "generate" }
  | { kind: "ui"; op: "init"; password: string; mnemonic: string; name: string }
  | { kind: "ui"; op: "unlock"; password: string }
  | { kind: "ui"; op: "lock" }
  | { kind: "ui"; op: "addAccount"; mnemonic: string; name: string }
  | { kind: "ui"; op: "select"; address: string }
  | { kind: "ui"; op: "balance"; address: string }
  | { kind: "ui"; op: "send"; to: string; amount: string; memo: string }
  | { kind: "ui"; op: "activity" }
  | { kind: "ui"; op: "settings"; rpc?: string; autoLockMinutes?: number }
  | { kind: "ui"; op: "disconnect"; origin: string }
  | { kind: "ui"; op: "reveal"; password: string; address: string }
  | { kind: "ui"; op: "changePassword"; oldPassword: string; newPassword: string }
  | { kind: "ui"; op: "pending"; id: string }
  | { kind: "ui"; op: "decide"; id: string; approve: boolean; account?: string };

export interface ProviderRequest {
  kind: "provider";
  method: string;
  params?: unknown;
}

export type Reply<T = unknown> = { ok: true; result: T } | { ok: false; error: { code: number; message: string } };
