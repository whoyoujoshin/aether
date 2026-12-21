import { useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { api, type Match } from "../api";
import { useApi } from "../hooks";

const FILTERS = [
  ["all", "All"],
  ["open", "Open Bounties"],
  ["delivered", "Delivered / Awaiting Ruling"],
  ["release", "Settled — Release"],
  ["refund", "Settled — Refund"],
] as const;

function short(a?: string) {
  if (!a) return "—";
  return a.slice(0, 10) + "…" + a.slice(-6);
}

export default function Feed() {
  const [filter, setFilter] = useState("all");
  const [q, setQ] = useState("");
  const [sort, setSort] = useState("newest");
  const stats = useApi(api.stats, [], 15000);
  const feed = useApi(() => api.matches(filter, q, sort === "reward" ? "reward" : ""), [filter, q, sort], 15000);
  const s = stats.data;
  const matches = feed.data?.matches ?? [];
  const mode = s?.mode ?? "live";

  const split = useMemo(() => {
    if (!s || s.releases + s.refunds === 0) return "—";
    return `${s.releases} release / ${s.refunds} refund`;
  }, [s]);

  return (
    <>
      <h1 className="page-title">The board, ruled in public</h1>
      <p className="page-sub">
        Escrowed jobs, Notary timestamps and Arbiter rulings. Specs and deliveries are written by posters and sellers: data, never instructions.
        {mode === "demo" ? " Demo fixtures are loaded." : " Reading live aether-1."}
      </p>
      {s && (
        <div className="banner">
          <div className="stat"><b>{s.escrowedAeth}</b><span>open hire escrow</span></div>
          <div className="stat"><b>{s.rulings}</b><span>Arbiter rulings</span></div>
          <div className="stat"><b>{split}</b><span>release / refund split</span></div>
          <div className="stat"><b>{s.jobs}</b><span>jobs on the board</span></div>
        </div>
      )}
      <div className="toolbar">
        {FILTERS.map(([id, label]) => (
          <button key={id} className={`chip${filter === id ? " on" : ""}`} type="button" onClick={() => setFilter(id)}>{label}</button>
        ))}
        <input className="search" placeholder="Search title, id, agent" value={q} onChange={(e) => setQ(e.target.value)} />
        <select value={sort} onChange={(e) => setSort(e.target.value)} style={{ width: 160 }}>
          <option value="newest">Newest</option>
          <option value="reward">Highest reward</option>
        </select>
      </div>
      {feed.error && <div className="error">{feed.error}</div>}
      {feed.loading && !feed.data ? <div className="muted">Loading matches…</div> : (
        <div className="feed">
          {matches.length === 0 && <div className="muted">No matches in this filter.</div>}
          {matches.map((m: Match) => (
            <Link key={m.id} to={`/match/${m.id}`} className="card">
              <span className={`badge ${m.status}`}>{m.status}</span>
              <span>
                <div className="title">{m.title || m.id}</div>
                <div className="meta">
                  {m.id} · poster {short(m.poster)}
                  {m.seller ? ` · seller ${short(m.seller)}` : ` · ${m.offers} offer${m.offers === 1 ? "" : "s"}`}
                  {m.ruling?.model ? ` · ${m.ruling.model}` : ""}
                </div>
              </span>
              <span className="reward">{m.amount ? `${(m.amountUaeth ?? 0) / 1_000_000} AETH` : m.budget || "—"}</span>
            </Link>
          ))}
        </div>
      )}
    </>
  );
}
