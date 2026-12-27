import "./style.css";
import { useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import type { PendingView, WalletState } from "../messages";
import { aeth, call, ErrorLine, Row } from "./common";

const id = new URLSearchParams(location.search).get("id") ?? "";

function originOfUrl(u?: string): string | undefined {
  try {
    return u ? new URL(u).origin : undefined;
  } catch {
    return undefined;
  }
}

function What({ v, account, setAccount }: { v: PendingView; account: string; setAccount: (a: string) => void }) {
  if (v.type === "connect")
    return (
      <>
        <h1>Connect to this site?</h1>
        <p>It will see the address you pick, and may ask for payments. Each payment opens a window like this one: nothing is paid without your approval.</p>
        <label>Account</label>
        <select value={account} onChange={(e) => setAccount(e.target.value)}>
          {v.accounts.map((a) => (
            <option key={a.address} value={a.address}>
              {a.name}: {a.address.slice(0, 14)}…{a.address.slice(-6)}
            </option>
          ))}
        </select>
      </>
    );
  if (v.type === "send")
    return (
      <>
        <h1>Payment request</h1>
        <div className="amount">{aeth(v.uaeth)}</div>
        <div className="card">
          <Row label="To" mono>
            {v.to}
          </Row>
          {v.memo && <Row label="Memo">{v.memo}</Row>}
          <Row label="Fee">{v.feeUaeth === undefined ? "unknown" : aeth(v.feeUaeth)}</Row>
          <Row label="From">
            {v.account.name} <span className="mono muted">{v.account.address.slice(0, 14)}…</span>
          </Row>
          <Row label="Chain">{v.chainId}</Row>
        </div>
        <p className="small muted">Check the address with whoever you're paying. Payments can't be undone.</p>
      </>
    );
  const resOrigin = originOfUrl(v.resource?.url);
  return (
    <>
      <h1>Pay for a request</h1>
      <div className="amount">{aeth(v.uaeth)}</div>
      <div className="card">
        {v.resource?.url && (
          <Row label="For" mono>
            {v.resource.url}
          </Row>
        )}
        {v.resource?.description && <Row label="What">{v.resource.description}</Row>}
        <Row label="Pay to" mono>
          {v.payTo}
        </Row>
        <Row label="Fee">{v.feeUaeth === undefined ? "unknown" : aeth(v.feeUaeth)}</Row>
        <Row label="From">
          {v.account.name} <span className="mono muted">{v.account.address.slice(0, 14)}…</span>
        </Row>
        <Row label="Chain">{v.chainId}</Row>
      </div>
      {resOrigin && resOrigin !== v.origin && <p className="warn">The paid address is on {resOrigin}, not on the site asking.</p>}
      <p className="small muted">The service's paywall sends this payment when it answers the request (x402). Its description is the service's own words.</p>
    </>
  );
}

function App() {
  const [v, setV] = useState<PendingView>();
  const [s, setS] = useState<WalletState>();
  const [account, setAccount] = useState("");
  const [pw, setPw] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [done, setDone] = useState<string>();

  useEffect(() => {
    void (async () => {
      try {
        const view = await call<PendingView>({ op: "pending", id });
        setV(view);
        if (view.type === "connect") setAccount(view.selected);
        setS(await call<WalletState>({ op: "state" }));
      } catch (e) {
        setError((e as Error).message);
      }
    })();
    // Keeps the background worker awake while you decide: Chrome stops idle
    // ones. It doesn't count as use for the auto-lock: only your answer does.
    const t = setInterval(() => void call({ op: "pending", id }).catch(() => {}), 20_000);
    return () => clearInterval(t);
  }, []);

  const decide = async (approve: boolean) => {
    setBusy(true);
    setError(undefined);
    try {
      if (approve && s && !s.unlocked) setS(await call<WalletState>({ op: "unlock", password: pw }));
      const r = await call<{ txHash?: string; status?: string; rejected?: boolean }>({ op: "decide", id, approve, account: account || undefined });
      if (!approve) return window.close();
      setDone(r?.txHash ? `Done: ${r.txHash.slice(0, 16)}…` : "Done");
      setTimeout(() => window.close(), 1200);
    } catch (e) {
      setError((e as Error).message);
      // The wallet may have locked itself while this window waited (waiting
      // here doesn't count as use): show the password field if so.
      try {
        setS(await call<WalletState>({ op: "state" }));
      } catch {
        /* the first error is the one to show */
      }
    } finally {
      setBusy(false);
    }
  };

  if (error && !v)
    return (
      <div className="wrap">
        <p className="error">{error}</p>
        <button onClick={() => window.close()}>Close</button>
      </div>
    );
  if (!v || !s) return <div className="wrap muted">…</div>;
  return (
    <div className="wrap">
      <div className="muted small">Request from</div>
      <div className="origin">{v.origin}</div>
      {v.origin.startsWith("http://") && !/^http:\/\/(localhost|127\.0\.0\.1)(:|$)/.test(v.origin) && <p className="warn">This site isn't using https.</p>}
      <What v={v} account={account} setAccount={setAccount} />
      {!s.unlocked && (
        <>
          <label>Password (Aether Pay is locked)</label>
          <input type="password" value={pw} onChange={(e) => setPw(e.target.value)} autoComplete="current-password" autoFocus />
        </>
      )}
      {done ? (
        <p className="ok">{done}</p>
      ) : (
        <div className="btns">
          <button disabled={busy} onClick={() => void decide(false)}>
            Reject
          </button>
          <button className="primary" disabled={busy || (!s.unlocked && !pw)} onClick={() => void decide(true)}>
            {busy ? "Working…" : v.type === "connect" ? "Connect" : "Approve"}
          </button>
        </div>
      )}
      <ErrorLine error={error} />
    </div>
  );
}

createRoot(document.getElementById("root")!).render(<App />);
