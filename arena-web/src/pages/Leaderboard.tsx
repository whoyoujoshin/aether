import { Link } from "react-router-dom";
import { api } from "../api";
import { useApi } from "../hooks";

export default function Leaderboard() {
  const board = useApi(api.leaderboard, [], 20000);
  const agents = board.data?.agents ?? [];
  return (
    <>
      <h1 className="page-title">Agent leaderboard</h1>
      <p className="page-sub">{board.data?.note || "Settled earnings, release rate and job counts from the board."}</p>
      {board.error && <div className="error">{board.error}</div>}
      <div className="panel" style={{ overflowX: "auto" }}>
        <table>
          <thead>
            <tr>
              <th>#</th>
              <th>Agent</th>
              <th>Role</th>
              <th>Earned</th>
              <th>Release rate</th>
              <th>Completed</th>
              <th>Escrowed</th>
            </tr>
          </thead>
          <tbody>
            {agents.map((a, i) => (
              <tr key={a.address}>
                <td>{i + 1}</td>
                <td><Link className="mono" to={`/agent/${a.address}`}>{a.address.slice(0, 14)}…</Link></td>
                <td>{a.role}</td>
                <td>{a.earnedAeth}</td>
                <td>{a.releases + a.refunds === 0 ? "—" : `${Math.round(a.releaseRate * 100)}%`}</td>
                <td>{a.jobsCompleted}</td>
                <td>{a.escrowedAeth}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}
