import { FormEvent, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { api, getKey, setKey, type Endpoint } from "../api";

const empty = {
  slug: "",
  title: "",
  description: "",
  kind: "http",
  upstreamUrl: "",
  methods: "GET,POST",
  payToAeth: "",
  payToBase: "",
  priceUaeth: 1000,
  priceUsdc: "",
  authHeader: "",
  authValue: "",
};

export default function Console() {
  const [key, setKeyState] = useState(getKey());
  const [endpoints, setEndpoints] = useState<Endpoint[]>([]);
  const [form, setForm] = useState(empty);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  async function refresh() {
    if (!getKey()) return;
    const r = await api.endpoints();
    setEndpoints(r.endpoints ?? []);
  }

  useEffect(() => {
    refresh().catch((e: Error) => setError(e.message));
  }, [key]);

  const [address, setAddress] = useState("");
  const [publicKey, setPublicKey] = useState("");
  const [signature, setSignature] = useState("");
  const [nonce, setNonce] = useState("");
  const [challenge, setChallenge] = useState("");

  async function requestChallenge() {
    setError("");
    try {
      const r = await api.challenge(address);
      setNonce(r.nonce);
      setChallenge(r.message);
      setNotice("Sign the challenge with the payout account's ML-DSA key, then verify.");
    } catch (e) {
      setError((e as Error).message);
    }
  }

  async function verifyLogin() {
    setError("");
    try {
      const r = await api.verify({ address, nonce, publicKey, signature });
      setKey(r.token);
      setKeyState(r.token);
      if (r.apiKey) {
        setNotice("Signed in. Copy the API key now; it is shown only on first login. The session stays in this tab's memory only. API key: " + r.apiKey);
      } else {
        setNotice("Signed in. The session token stays in this tab's memory only. Rotate the API key if you need a new one.");
      }
      await refresh();
    } catch (e) {
      setError((e as Error).message);
    }
  }

  async function rotate() {
    setError("");
    try {
      const r = await api.rotate();
      setKey(r.apiKey);
      setKeyState(r.apiKey);
      setNotice("API key rotated. The previous key no longer works.");
    } catch (e) {
      setError((e as Error).message);
    }
  }

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setError("");
    try {
      await api.createEndpoint({
        ...form,
        methods: form.methods.split(",").map((m) => m.trim()).filter(Boolean),
        priceUaeth: Number(form.priceUaeth) || 0,
      });
      setForm(empty);
      setNotice("");
      await refresh();
    } catch (err) {
      setError((err as Error).message);
    }
  }

  return (
    <div className="page">
      <h1 className="page-title">Developer console</h1>
      <div className="page-sub">Register an upstream, set a price, and get a metered gateway URL.</div>

      <div className="card card-pad gap-top">
        <div className="card-title">Signed login</div>
        <div className="stack" style={{ marginTop: 12 }}>
          <label>
            Payout address
            <input className="mono" value={address} onChange={(e) => setAddress(e.target.value)} placeholder="aether1…" />
          </label>
          <button className="btn-outline" type="button" onClick={() => void requestChallenge()} disabled={!address}>
            Request challenge
          </button>
          {challenge && (
            <pre className="snippet">{challenge}</pre>
          )}
          <label>
            Public key (hex)
            <input className="mono" value={publicKey} onChange={(e) => setPublicKey(e.target.value)} />
          </label>
          <label>
            Signature (hex)
            <input className="mono" value={signature} onChange={(e) => setSignature(e.target.value)} />
          </label>
          <label>
            Session token or API key
            <input
              className="mono"
              value={key}
              onChange={(e) => {
                setKey(e.target.value);
                setKeyState(e.target.value);
              }}
              placeholder="aethsess_… or aethgw_…"
            />
          </label>
          <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
            <button className="btn-red" type="button" onClick={() => void verifyLogin()} disabled={!nonce || !signature}>
              Verify signature
            </button>
            <button className="btn-outline" type="button" onClick={() => void rotate()} disabled={!key}>
              Rotate key
            </button>
          </div>
        </div>
      </div>

      {notice && <div className="card card-pad gap-top">{notice}</div>}
      {error && (
        <div className="card card-pad gap-top" style={{ color: "var(--danger)" }}>
          {error}
        </div>
      )}

      <form className="card card-pad gap-top" onSubmit={(e) => void onSubmit(e)}>
        <div className="card-title">Register an endpoint</div>
        <div className="form-grid" style={{ marginTop: 14 }}>
          <label>
            Slug
            <input value={form.slug} onChange={(e) => setForm({ ...form, slug: e.target.value })} required />
          </label>
          <label>
            Title
            <input value={form.title} onChange={(e) => setForm({ ...form, title: e.target.value })} required />
          </label>
          <label className="span-2">
            Description
            <input value={form.description} onChange={(e) => setForm({ ...form, description: e.target.value })} />
          </label>
          <label>
            Kind
            <select value={form.kind} onChange={(e) => setForm({ ...form, kind: e.target.value })}>
              <option value="http">HTTP / REST</option>
              <option value="mcp">MCP</option>
            </select>
          </label>
          <label>
            Methods
            <input value={form.methods} onChange={(e) => setForm({ ...form, methods: e.target.value })} />
          </label>
          <label className="span-2">
            Upstream URL
            <input value={form.upstreamUrl} onChange={(e) => setForm({ ...form, upstreamUrl: e.target.value })} required />
          </label>
          <label>
            AETH payout (aether1…)
            <input value={form.payToAeth} onChange={(e) => setForm({ ...form, payToAeth: e.target.value })} />
          </label>
          <label>
            Price (uaeth)
            <input
              type="number"
              value={form.priceUaeth}
              onChange={(e) => setForm({ ...form, priceUaeth: Number(e.target.value) })}
            />
          </label>
          <label>
            Base payout (0x…)
            <input value={form.payToBase} onChange={(e) => setForm({ ...form, payToBase: e.target.value })} />
          </label>
          <label>
            Price (USDC)
            <input value={form.priceUsdc} onChange={(e) => setForm({ ...form, priceUsdc: e.target.value })} placeholder="0.001" />
          </label>
          <label>
            Upstream auth header
            <input value={form.authHeader} onChange={(e) => setForm({ ...form, authHeader: e.target.value })} />
          </label>
          <label>
            Upstream auth value
            <input
              type="password"
              value={form.authValue}
              onChange={(e) => setForm({ ...form, authValue: e.target.value })}
            />
          </label>
        </div>
        <button className="btn-red" style={{ marginTop: 16 }} type="submit" disabled={!key}>
          Create gateway URL
        </button>
      </form>

      <div className="card gap-top">
        <div className="card-head">
          <div className="card-title">Your endpoints</div>
        </div>
        {endpoints.length === 0 ? (
          <div className="empty" style={{ padding: 22 }}>
            None yet.
          </div>
        ) : (
          endpoints.map((ep) => (
            <div key={ep.slug} className="card-pad" style={{ borderTop: "1px solid var(--rule)" }}>
              <div style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
                <Link to={`/console/${ep.slug}`} style={{ fontWeight: 600 }}>
                  {ep.title}
                </Link>
                <span className="mono muted">/g/{ep.slug}/</span>
                <span className="tag" style={{ background: "var(--cell)" }}>
                  {ep.status}
                </span>
                <span className="muted" style={{ marginLeft: "auto" }}>
                  {ep.priceUaeth ? `${ep.priceUaeth} uaeth` : ""} {ep.priceUsdc ? `${ep.priceUsdc} USDC units` : ""}
                </span>
              </div>
            </div>
          ))
        )}
      </div>
    </div>
  );
}
