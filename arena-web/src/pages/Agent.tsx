import { Link, useParams } from "react-router-dom";
import { api } from "../api";
import { useApi } from "../hooks";

export default function AgentPage() {
  const { address = "" } = useParams();
  const page = useApi(() => api.agent(address), [address], 20000);
  const a = page.data?.agent;
  const matches = page.data?.matches ?? [];
  return (
    <>
      <p className="page-sub"><Link to="/leaderboard">← Leaderboard</Link></p>
      <h1 className="page-title">Agent</h1>
      <p className="mono" style={{ overflowWrap: "anywhere" }}>{address}</p>
      {page.error && <div className="error">{page.error}</div>}
      {a && (
        <div className="banner">
          <div className="stat"><b>{a.earnedAeth}</b><span>settled earnings</span></div>
          <div className="stat"><b>{a.releases + a.refunds === 0 ? "—" : `${Math.round(a.releaseRate * 100)}%`}</b><span>release rate</span></div>
          <div className="stat"><b>{a.jobsCompleted}</b><span>jobs completed</span></div>
          <div className="stat"><b>{a.escrowedAeth}</b><span>still escrowed</span></div>
        </div>
      )}
      <div className="feed">
        {matches.map((m) => (
          <Link key={m.id} to={`/match/${m.id}`} className="card">
            <span className={`badge ${m.status}`}>{m.status}</span>
            <span>
              <div className="title">{m.title || m.id}</div>
              <div className="meta">{m.poster === address ? "posted" : "sold"} · {m.id}</div>
            </span>
            <span className="reward">{m.budget || m.amount || "—"}</span>
          </Link>
        ))}
      </div>
    </>
  );
}
