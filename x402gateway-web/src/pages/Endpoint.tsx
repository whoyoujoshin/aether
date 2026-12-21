import { useEffect, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { api, gatewayURL, loadConfig, type Call, type Endpoint, type Stats } from "../api";

const windows = ["24h", "7d", "30d", "all"] as const;

export default function EndpointPage() {
  const { slug = "" } = useParams();
  const [ep, setEp] = useState<Endpoint>();
  const [stats, setStats] = useState<Stats>();
  const [calls, setCalls] = useState<Call[]>([]);
  const [window, setWindow] = useState<(typeof windows)[number]>("24h");
  const [challenge, setChallenge] = useState("");
  const [error, setError] = useState("");

  async function load() {
    const list = await api.endpoints();
    const found = (list.endpoints ?? []).find((e) => e.slug === slug);
    setEp(found);
    setStats(await api.stats(slug, window));
    setCalls((await api.calls(slug)).calls ?? []);
  }

  useEffect(() => {
    loadConfig().catch(() => undefined).then(() => load()).catch((e: Error) => setError(e.message));
  }, [slug, window]);

  async function test402() {
    setChallenge("");
    const res = await fetch(gatewayURL(`/g/${slug}/`));
    const body = await res.text();
    setChallenge(`HTTP ${res.status}\n${res.headers.get("PAYMENT-REQUIRED") ?? ""}\n\n${body}`);
    await load();
  }

  if (!ep) {
    return (
      <div className="page">
        <Link to="/console">Back to console</Link>
        {error && <div style={{ color: "var(--danger)" }}>{error}</div>}
      </div>
    );
  }

  const max = Math.max(1, ...(stats?.series ?? []).map((b) => b.calls));

  return (
    <div className="page">
      <div className="crumbs">
        <Link to="/console">Console</Link>
        <span>/</span>
        <span>{ep.slug}</span>
      </div>
      <div className="page-head">
        <div>
          <h1 className="page-title">{ep.title}</h1>
          <div className="page-sub mono">/g/{ep.slug}/ · {ep.status}</div>
        </div>
        <div style={{ marginLeft: "auto", display: "flex", gap: 8 }}>
          {ep.status === "active" ? (
            <button className="btn-outline" onClick={() => void api.pause(ep.slug).then(load)}>
              Pause
            </button>
          ) : (
            <button className="btn-red" onClick={() => void api.resume(ep.slug).then(load)}>
              Resume
            </button>
          )}
          <button className="btn-outline" onClick={() => void test402()}>
            Test 402 challenge
          </button>
        </div>
      </div>

      {error && <div style={{ color: "var(--danger)" }}>{error}</div>}

      <div className="filters">
        {windows.map((w) => (
          <button key={w} className={`chip${window === w ? " on" : ""}`} onClick={() => setWindow(w)}>
            {w}
          </button>
        ))}
      </div>

      {stats && (
        <div className="card card-pad gap-top">
          <div className="head-stats" style={{ marginLeft: 0 }}>
            <div>
              <div className="head-stat-label">Calls</div>
              <div className="head-stat-value">{stats.calls}</div>
            </div>
            <div>
              <div className="head-stat-label">402 challenges</div>
              <div className="head-stat-value">{stats.challenges}</div>
            </div>
            <div>
              <div className="head-stat-label">Paid</div>
              <div className="head-stat-value">{stats.paid}</div>
            </div>
            <div>
              <div className="head-stat-label">AETH revenue</div>
              <div className="head-stat-value">{stats.revenue?.aeth ?? 0}</div>
            </div>
            <div>
              <div className="head-stat-label">USDC revenue</div>
              <div className="head-stat-value">{stats.revenue?.base ?? 0}</div>
            </div>
          </div>
          {(stats.series ?? []).some((b) => b.calls > 0) ? (
            <div className="chart" aria-label="calls over time">
              {(stats.series ?? []).map((b) => (
                <span key={b.at} style={{ height: `${(b.calls / max) * 100}%` }} title={`${b.at}: ${b.calls}`} />
              ))}
            </div>
          ) : (
            <div className="muted" style={{ marginTop: 12 }}>
              No calls in this window yet.
            </div>
          )}
        </div>
      )}

      {challenge && (
        <div className="card card-pad gap-top">
          <div className="card-title">Live 402 challenge</div>
          <pre className="snippet" style={{ marginTop: 12 }}>
            {challenge}
          </pre>
        </div>
      )}

      <div className="card gap-top">
        <div className="card-head">
          <div className="card-title">Recent receipts</div>
        </div>
        <div className="card-pad" style={{ overflowX: "auto" }}>
          <table className="receipts">
            <thead>
              <tr>
                <th>When</th>
                <th>Status</th>
                <th>Rail</th>
                <th>Payer</th>
                <th>Tx</th>
                <th>Latency</th>
              </tr>
            </thead>
            <tbody>
              {calls.length === 0 && (
                <tr>
                  <td colSpan={6} className="muted">
                    No receipts yet.
                  </td>
                </tr>
              )}
              {calls.map((c) => (
                <tr key={c.id}>
                  <td className="mono">{new Date(c.at).toISOString()}</td>
                  <td>{c.status}</td>
                  <td>{c.rail || "—"}</td>
                  <td className="mono">{c.payer || "—"}</td>
                  <td className="mono">
                    {c.txHash ? (
                      c.rail === "base" ? (
                        c.txHash
                      ) : (
                        <a href={`https://explorer.aethchain.org/tx/${c.txHash}`} target="_blank" rel="noreferrer">
                          {c.txHash.slice(0, 10)}…
                        </a>
                      )
                    ) : (
                      "—"
                    )}
                  </td>
                  <td>{c.latencyMs} ms</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </div>
  );
}
