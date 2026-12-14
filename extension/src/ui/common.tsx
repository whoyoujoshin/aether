import type { ReactNode } from "react";
import type { Reply, UIRequest } from "../messages";

/** Omit over each member of a union, keeping each one's own fields. */
type Without<T, K extends PropertyKey> = T extends unknown ? Omit<T, K> : never;

/** Asks the background worker. Throws its error's message. */
export async function call<T>(req: Without<UIRequest, "kind">): Promise<T> {
  const r = (await chrome.runtime.sendMessage({ kind: "ui", ...req })) as Reply<T> | undefined;
  if (!r) throw new Error("Aether Pay's background didn't answer: try again");
  if (!r.ok) throw new Error(r.error.message);
  return r.result;
}

export function short(a: string): string {
  return a.length > 20 ? `${a.slice(0, 12)}…${a.slice(-6)}` : a;
}

export function aeth(uaeth: string | bigint | undefined): string {
  if (uaeth === undefined) return "—";
  const v = BigInt(uaeth);
  const whole = v / 1_000_000n;
  const frac = (v % 1_000_000n).toString().padStart(6, "0").replace(/0+$/, "");
  return `${whole.toLocaleString("en-US")}${frac ? "." + frac : ""} AETH`;
}

export function ErrorLine({ error }: { error?: string }) {
  return error ? <div className="error">{error}</div> : null;
}

export function Row({ label, children, mono }: { label: string; children: ReactNode; mono?: boolean }) {
  return (
    <div className="kv">
      <span className="k">{label}</span>
      <span className={mono ? "v mono" : "v"}>{children}</span>
    </div>
  );
}

export function Copy({ text, label = "Copy" }: { text: string; label?: string }) {
  return (
    <button
      className="link"
      onClick={(e) => {
        void navigator.clipboard.writeText(text);
        const b = e.currentTarget;
        b.textContent = "Copied";
        setTimeout(() => (b.textContent = label), 1200);
      }}
    >
      {label}
    </button>
  );
}
