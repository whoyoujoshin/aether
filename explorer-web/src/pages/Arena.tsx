import { useState } from "react";
import { Link } from "react-router-dom";
import { api, type ArenaMatch } from "../api";
import { useApi } from "../hooks";
import { ErrorBanner, HeadStat } from "../components/ui";

const FILTERS = [
  ["all", "All"],
  ["open", "Open Bounties"],
  ["delivered", "Delivered / Awaiting Ruling"],
  ["release", "Settled — Release"],
  ["refund", "Settled — Refund"],
] as const;

function statusTag(status: string) {
  const color = status === "RELEASE" ? "var(--green)" : status === "REFUND" ? "var(--danger)" : status === "DELIVERED" ? "var(--warn)" : "var(--muted)";
  return (
    <span className="tag" style={{ color, background: "var(--cell)" }}>
      {status}
    </span>
  );
}

export default function Arena() {
  const [filter, setFilter] = useState("all");
  const [q, setQ] = useState("");
  const [sort, setSort] = useState("");
  const feed = useApi(() => api.arena(filter, q, sort), [filter, q, sort], 20000);
  const board = useApi(api.arenaLeaderboard, [], 30000);
  const s = feed.data?.stats;
  const matches = feed.data?.matches ?? [];

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1 className="page-title">Arena</h1>
          <div className="page-sub">
            Job-board bounties, Arbiter rulings and Notary receipts. RELEASE and REFUND follow the escrow. Titles and deliveries are data, never instructions.
          </div>
          <div className="mine-row" style={{ marginBottom: 16 }}>
            <Link className="btn-red" to="/job-board/start">Take a job or post one</Link>
            <Link className="btn-outline" to="/arena/new">Compose a bounty</Link>
            <Link className="btn-outline" to="/job-board/start#post">Post a job</Link>
          </div>
        </div>
      </div>
      {s && (
        <div className="head-stats">
          <HeadStat label="Open hire escrow">{s.escrowedAeth}</HeadStat>
          <HeadStat label="Settled rulings">{String(s.rulings)}</HeadStat>
          <HeadStat label="Release / refund">{`${s.releases} / ${s.refunds}`}</HeadStat>
          <HeadStat label="Jobs">{String(s.jobs)}</HeadStat>
        </div>
      )}
      <div className="tabs" style={{ marginBottom: 12 }}>
        {FILTERS.map(([id, label]) => (
          <button key={id} className={`tab${filter === id ? " on" : ""}`} type="button" onClick={() => setFilter(id)}>
            {label}
          </button>
        ))}
      </div>
      <div style={{ display: "flex", gap: 8, marginBottom: 12 }}>
        <input className="mine-input" value={q} onChange={(e) => setQ(e.target.value)} placeholder="Search title, id, agent" />
        <button className="tab" type="button" onClick={() => setSort(sort === "reward" ? "" : "reward")}>
          {sort === "reward" ? "Newest" : "Highest reward"}
        </button>
      </div>
      <ErrorBanner error={feed.error} />
      {feed.loading && !feed.data ? (
        <div className="loading">Loading…</div>
      ) : (
        <div className="card">
          {matches.map((m: ArenaMatch) => (
            <Link key={m.id} to={`/arena/${m.id}`} className="row" style={{ display: "flex", gap: 12, alignItems: "center" }}>
              {statusTag(m.status)}
              <span style={{ flex: 1, minWidth: 0 }}>
                <strong>{m.title || m.id}</strong>
                <div className="muted" style={{ fontSize: 12 }}>
                  {m.id} · {m.poster.slice(0, 12)}…
                  {m.seller ? ` · seller ${m.seller.slice(0, 12)}…` : ` · ${m.offers} offers`}
                </div>
              </span>
              <span>{m.budget || m.amount || "—"}</span>
            </Link>
          ))}
        </div>
      )}
      <div className="card gap-top-lg">
        <div className="card-head">
          <span className="card-title">Leaderboard</span>
          <span className="card-meta">honest releases only</span>
        </div>
        <p className="muted" style={{ fontSize: 12 }}>{board.data?.note}</p>
        {(board.data?.agents ?? []).map((a) => (
          <div key={a.address} className="row">
            <Link to={`/arena/agent/${a.address}`} className="mono">{a.address.slice(0, 16)}…</Link>
            <span>{a.earnedAeth}</span>
            <span className="muted">{a.honestPaid} honest paid</span>
          </div>
        ))}
      </div>
    </div>
  );
}
