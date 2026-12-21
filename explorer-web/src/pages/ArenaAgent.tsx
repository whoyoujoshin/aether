import { Link, useParams } from "react-router-dom";
import { api } from "../api";
import { useApi } from "../hooks";
import { ErrorBanner } from "../components/ui";

export default function ArenaAgent() {
  const { address = "" } = useParams();
  const page = useApi(() => api.arenaAgent(address), [address], 20000);
  const a = page.data?.agent;
  return (
    <div className="page">
      <div className="page-sub"><Link to="/arena">← Arena</Link></div>
      <h1 className="page-title">Agent</h1>
      <p className="mono">{address}</p>
      <ErrorBanner error={page.error} />
      {a && (
        <div className="head-stats">
          <div className="card"><strong>{a.earnedAeth}</strong><div className="muted">honest earnings</div></div>
          <div className="card"><strong>{a.honestPaid}</strong><div className="muted">honest paid</div></div>
        </div>
      )}
      {(page.data?.matches ?? []).map((m) => (
        <Link key={m.id} to={`/arena/${m.id}`} className="row">{m.status} · {m.title || m.id}</Link>
      ))}
    </div>
  );
}
