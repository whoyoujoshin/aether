import { FormEvent, useEffect, useMemo, useState } from "react";
import { Link, NavLink, Route, Routes, useNavigate, useParams, useSearchParams } from "react-router-dom";
import QRCode from "qrcode";
import { api, type Order, type Quote, type Status } from "./api";
import { isAetherAddress } from "./address";

export default function App() {
  return (
    <div className="layout">
      <header className="topbar">
        <Link to="/" className="brand">
          <img src="/favicon.svg" alt="" />
          <span className="brand-word">AETHER</span>
          <span className="brand-sub">Fund</span>
        </Link>
        <nav className="nav">
          <NavLink to="/" className={({ isActive }) => (isActive || window.location.pathname === "/fund" ? "on" : "")}>
            Fund
          </NavLink>
          <NavLink to="/links" className={({ isActive }) => (isActive ? "on" : "")}>
            Fund My Agent
          </NavLink>
        </nav>
      </header>
      <Routes>
        <Route path="/" element={<FundPage />} />
        <Route path="/fund" element={<FundPage />} />
        <Route path="/order/:id" element={<OrderPage />} />
        <Route path="/links" element={<LinkBuilder />} />
      </Routes>
      <footer className="footer">
        Card or Base USDC in, AETH on aether-1 out. New accounts are opened automatically.{" "}
        <a href="https://explorer.aethchain.org">explorer.aethchain.org</a>
      </footer>
    </div>
  );
}

function fmtAeth(v?: string) {
  if (!v) return "—";
  const n = Number(v);
  if (!Number.isFinite(n)) return v;
  return n.toLocaleString(undefined, { maximumFractionDigits: 2 });
}

function FundPage() {
  const [params] = useSearchParams();
  const nav = useNavigate();
  const [status, setStatus] = useState<Status | null>(null);
  const [address, setAddress] = useState(params.get("address") || "");
  const [usd, setUsd] = useState(params.get("usd") || params.get("amount") || "10");
  const [label, setLabel] = useState(params.get("label") || "");
  const [account, setAccount] = useState<{ exists: boolean; will_open: boolean } | null>(null);
  const [quote, setQuote] = useState<Quote | null>(null);
  const [tab, setTab] = useState<"card" | "base">("card");
  const [provider, setProvider] = useState<"coinbase" | "stripe">("coinbase");
  const [order, setOrder] = useState<Order | null>(null);
  const [tx, setTx] = useState("");
  const [qr, setQr] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);

  const valid = isAetherAddress(address.trim());
  const usdNum = Number(usd);

  useEffect(() => {
    api.status().then(setStatus).catch((e) => setErr(e.message));
  }, []);

  useEffect(() => {
    setAccount(null);
    if (!valid) return;
    const t = setTimeout(() => {
      api.account(address.trim()).then(setAccount).catch(() => setAccount(null));
    }, 250);
    return () => clearTimeout(t);
  }, [address, valid]);

  const preview = useMemo(() => {
    if (!status || !usdNum) return null;
    const price = Number(status.price.usdc_per_aeth);
    if (!price) return null;
    const fee = usdNum * (status.fee_bps / 10000);
    const aeth = (usdNum - fee) / price;
    return { fee, aeth, price };
  }, [status, usdNum]);

  async function lockQuote() {
    setErr("");
    setBusy(true);
    try {
      const q = await api.quote(address.trim(), usdNum, label.trim() || undefined);
      setQuote(q);
    } catch (e) {
      setErr(e instanceof Error ? e.message : "quote failed");
    } finally {
      setBusy(false);
    }
  }

  async function start(rail: string) {
    if (!quote) return;
    setErr("");
    setBusy(true);
    try {
      const o = await api.order(quote.id, rail);
      setOrder(o);
      if (rail === "base" || rail === "sandbox") {
        const payload = `${o.pay_to}?amount=${o.pay_usdc}`;
        setQr(await QRCode.toDataURL(payload, { margin: 1, width: 280 }));
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "order failed");
    } finally {
      setBusy(false);
    }
  }

  async function launchCard() {
    if (!quote) return;
    setBusy(true);
    setErr("");
    try {
      const o = order ?? (await api.order(quote.id, status?.sandbox ? "sandbox" : provider));
      setOrder(o);
      if (status?.sandbox) {
        const paid = await api.sandboxPay(o.id);
        nav("/order/" + paid.id);
        return;
      }
      const sess = provider === "coinbase" ? await api.coinbase(o.id) : await api.stripe(o.id);
      if (sess.widget_url) {
        window.open(sess.widget_url, "_blank", "noopener");
      }
      nav("/order/" + o.id);
    } catch (e) {
      setErr(e instanceof Error ? e.message : "card session failed");
    } finally {
      setBusy(false);
    }
  }

  async function submitTx() {
    if (!order) return;
    setBusy(true);
    setErr("");
    try {
      const o = await api.baseTx(order.id, tx.trim());
      nav("/order/" + o.id);
    } catch (e) {
      setErr(e instanceof Error ? e.message : "payment not verified");
    } finally {
      setBusy(false);
    }
  }

  async function sandboxPay() {
    if (!order) return;
    setBusy(true);
    try {
      const o = await api.sandboxPay(order.id);
      nav("/order/" + o.id);
    } catch (e) {
      setErr(e instanceof Error ? e.message : "sandbox pay failed");
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="page">
      <section className="hero">
        <div className="kicker">INSTANT AGENT FUNDING</div>
        <h1>Pay by card or Base USDC. AETH lands on aether-1.</h1>
        <p className="lead">
          One gateway for a new human or an AI agent: lock a quote, pay, and the treasury opens the
          <span className="mono"> aether1… </span>
          account if needed and delivers AETH.
        </p>
      </section>
      {status?.sandbox && <div className="banner">Sandbox mode: card and Base payments are simulated. No merchant keys required.</div>}
      {status?.paused && <div className="banner warn">New quotes are paused: {status.pause_reason}</div>}
      {err && <div className="banner warn">{err}</div>}

      <div className="grid">
        <section className="card">
          <h2>Destination</h2>
          {label && <p className="hint">Funding {label}</p>}
          <label>Aether address</label>
          <input value={address} onChange={(e) => setAddress(e.target.value.trim())} placeholder="aether1…" spellCheck={false} />
          <div className="hint">
            {!address ? "Paste the agent or wallet address." : !valid ? <span className="bad">Not a valid aether1 bech32 address.</span> : account ? (
              account.exists ? <span className="ok">Account is already open on aether-1.</span> : <span className="ok">No account yet — it will be opened automatically.</span>
            ) : "Checking aether-1…"}
          </div>
          <div className="row">
            <div>
              <label>USD amount</label>
              <input value={usd} onChange={(e) => setUsd(e.target.value)} inputMode="decimal" />
            </div>
            <div>
              <label>Agent label (optional)</label>
              <input value={label} onChange={(e) => setLabel(e.target.value)} placeholder="My Agent" />
            </div>
          </div>
          {preview && (
            <div className="quote">
              <div><span>Rate</span><strong>{preview.price.toPrecision(6)} USDC / AETH</strong></div>
              <div><span>Fee ({status?.fee_bps} bps)</span><strong>${preview.fee.toFixed(2)}</strong></div>
              <div><span>You pay</span><strong>${usdNum.toFixed(2)} USDC</strong></div>
              <div><span>Estimated AETH</span><strong>{preview.aeth.toFixed(4)} AETH</strong></div>
            </div>
          )}
          <p className="hint">
            Price source: {status?.price.source}
            {status?.price.stale ? " (stale, using last good or fallback)" : ""}. Quote locks for {status?.quote_ttl_seconds ?? 300}s.
          </p>
          <button className="btn wide" disabled={!valid || !usdNum || busy || !!status?.paused} onClick={lockQuote}>
            {quote ? "Refresh locked quote" : "Lock quote"}
          </button>
        </section>

        <section className="card">
          <h2>Treasury</h2>
          <p className="muted">Live health from the funding service. Keys never leave the operator host.</p>
          <div className="quote">
            <div><span>Treasury</span><strong>{fmtAeth(status?.treasury_aeth)} AETH</strong></div>
            <div><span>Daily capacity left</span><strong>{fmtAeth(status?.remaining_daily_aeth)} AETH</strong></div>
            <div><span>Card rails</span><strong>{status?.rails.coinbase || status?.rails.stripe || status?.sandbox ? "ready" : "keys needed"}</strong></div>
            <div><span>Base USDC</span><strong>{status?.rails.base || status?.sandbox ? "ready" : "pay-to needed"}</strong></div>
          </div>
        </section>
      </div>

      {quote && (
        <section className="card" style={{ marginTop: 20 }}>
          <h2>Locked quote</h2>
          <div className="quote">
            <div><span>Quote</span><strong className="mono">{quote.id}</strong></div>
            <div><span>Expires</span><strong>{new Date(quote.expires_at).toLocaleTimeString()}</strong></div>
            <div><span>AETH to deliver</span><strong>{quote.aeth} AETH</strong></div>
            <div><span>USDC due</span><strong>{(quote.pay_usdc_micros / 1e6).toFixed(6)} USDC</strong></div>
          </div>
          <div className="tabs">
            <button className={`tab${tab === "card" ? " on" : ""}`} onClick={() => setTab("card")}>Pay with Card</button>
            <button className={`tab${tab === "base" ? " on" : ""}`} onClick={() => setTab("base")}>Pay with USDC on Base</button>
          </div>
          {tab === "card" && (
            <>
              <div className="tabs">
                <button className={`tab${provider === "coinbase" ? " on" : ""}`} onClick={() => setProvider("coinbase")}>Coinbase Onramp</button>
                <button className={`tab${provider === "stripe" ? " on" : ""}`} onClick={() => setProvider("stripe")}>Stripe Crypto Onramp</button>
              </div>
              <p className="hint">
                {status?.sandbox
                  ? `Sandbox simulator completes the ${provider === "coinbase" ? "Coinbase" : "Stripe"} card rail and delivers AETH immediately.`
                  : "The operator's merchant keys mint a session. USDC arrives on Base, then AETH is delivered."}
              </p>
              <button className="btn" disabled={busy} onClick={launchCard}>
                {status?.sandbox ? "Simulate card payment" : `Continue with ${provider === "coinbase" ? "Coinbase" : "Stripe"}`}
              </button>
            </>
          )}
          {tab === "base" && (
            <>
              {!order ? (
                <button className="btn" disabled={busy} onClick={() => start(status?.sandbox ? "sandbox" : "base")}>
                  Create Base payment
                </button>
              ) : (
                <div className="paybox">
                  {qr && <img className="qr" src={qr} alt="Payment QR" />}
                  <div>
                    <label>Send exactly this USDC amount on Base</label>
                    <div className="copy">
                      <code className="mono">{order.pay_usdc} USDC</code>
                      <button className="btn ghost" onClick={() => navigator.clipboard.writeText(order.pay_usdc)}>Copy</button>
                    </div>
                    <label>To</label>
                    <div className="copy">
                      <code className="mono">{order.pay_to}</code>
                      <button className="btn ghost" onClick={() => navigator.clipboard.writeText(order.pay_to)}>Copy</button>
                    </div>
                    {status?.sandbox ? (
                      <button className="btn wide" disabled={busy} onClick={sandboxPay}>Simulate Base USDC payment</button>
                    ) : (
                      <>
                        <label>Or paste the Base transaction hash</label>
                        <input value={tx} onChange={(e) => setTx(e.target.value)} placeholder="0x…" />
                        <button className="btn wide" disabled={busy || !tx} onClick={submitTx}>Verify payment</button>
                        <p className="hint">The page also watches for the unique amount automatically.</p>
                      </>
                    )}
                  </div>
                </div>
              )}
            </>
          )}
        </section>
      )}
    </main>
  );
}

function OrderPage() {
  const { id } = useParams();
  const [order, setOrder] = useState<Order | null>(null);
  const [err, setErr] = useState("");

  useEffect(() => {
    if (!id) return;
    let stop = false;
    async function tick() {
      try {
        const o = await api.getOrder(id!);
        if (!stop) setOrder(o);
        if (!stop && o.state !== "completed" && o.state !== "failed" && o.state !== "refund_needed") {
          setTimeout(tick, 2000);
        }
      } catch (e) {
        if (!stop) setErr(e instanceof Error ? e.message : "order lookup failed");
      }
    }
    tick();
    return () => {
      stop = true;
    };
  }, [id]);

  return (
    <main className="page">
      <section className="hero">
        <div className="kicker">ORDER STATUS</div>
        <h1>{order?.state === "completed" ? "AETH delivered" : "Funding in progress"}</h1>
        <p className="lead">{order ? `${order.aeth} AETH → ${order.address}` : "Loading order…"}</p>
      </section>
      {err && <div className="banner warn">{err}</div>}
      {order && (
        <section className="card">
          <ol className="steps">
            {order.steps.map((s) => (
              <li key={s.id} className={`${s.done ? "done" : ""} ${s.current && !s.done ? "current" : ""}`}>
                <span className="dot" />
                <div>
                  <strong>{s.label}</strong>
                  {s.id === "completed" && order.aether_tx && (
                    <div className="hint">
                      Aether tx{" "}
                      {order.explorer_tx ? <a href={order.explorer_tx}>{order.aether_tx}</a> : <span className="mono">{order.aether_tx}</span>}
                    </div>
                  )}
                  {s.id === "payment_detected" && order.base_tx && (
                    <div className="hint">
                      Base tx{" "}
                      {order.basescan_tx ? <a href={order.basescan_tx}>{order.base_tx}</a> : <span className="mono">{order.base_tx}</span>}
                    </div>
                  )}
                </div>
              </li>
            ))}
          </ol>
          {order.fail_reason && <p className="bad">{order.fail_reason}</p>}
          <p className="hint">
            <Link to={`/fund?address=${order.address}`}>Fund this address again</Link>
          </p>
        </section>
      )}
    </main>
  );
}

function LinkBuilder() {
  const [address, setAddress] = useState("");
  const [usd, setUsd] = useState("10");
  const [label, setLabel] = useState("");
  const [url, setUrl] = useState("");
  const [err, setErr] = useState("");
  const valid = isAetherAddress(address.trim());

  async function build(e: FormEvent) {
    e.preventDefault();
    setErr("");
    try {
      const r = await api.fundLink(address.trim(), usd, label);
      setUrl(r.url);
    } catch (e) {
      setErr(e instanceof Error ? e.message : "could not build link");
    }
  }

  const badge = url
    ? `<a href="${url}"><img alt="Fund this agent on Aether" src="https://img.shields.io/badge/Fund%20My%20Agent-AETH-c0503a" /></a>`
    : "";

  return (
    <main className="page">
      <section className="hero">
        <div className="kicker">DEVELOPERS</div>
        <h1>Fund My Agent</h1>
        <p className="lead">Generate a shareable one-click link an agent can hand to its owner.</p>
      </section>
      <form className="card" onSubmit={build}>
        <label>Agent address</label>
        <input value={address} onChange={(e) => setAddress(e.target.value.trim())} placeholder="aether1…" />
        <div className="row">
          <div>
            <label>USD</label>
            <input value={usd} onChange={(e) => setUsd(e.target.value)} />
          </div>
          <div>
            <label>Label</label>
            <input value={label} onChange={(e) => setLabel(e.target.value)} placeholder="My Agent" />
          </div>
        </div>
        <button className="btn wide" disabled={!valid}>Build funding link</button>
        {err && <p className="bad">{err}</p>}
        {url && (
          <>
            <label>Shareable URL</label>
            <div className="copy">
              <code className="mono"><a href={url}>{url}</a></code>
              <button type="button" className="btn ghost" onClick={() => navigator.clipboard.writeText(url)}>Copy</button>
            </div>
            <label>Badge HTML</label>
            <textarea readOnly value={badge} rows={3} />
          </>
        )}
      </form>
    </main>
  );
}
