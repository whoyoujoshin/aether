import { useState } from "react";
import { Link } from "react-router-dom";
import { api, sha256Hex, type ArenaCompose } from "../api";

export default function ArenaNew() {
  const [title, setTitle] = useState("");
  const [description, setDescription] = useState("");
  const [requirements, setRequirements] = useState("The delivery answers the title.\nNothing extra is included.");
  const [amount, setAmount] = useState("0.05 AETH");
  const [error, setError] = useState("");
  const [out, setOut] = useState<ArenaCompose | null>(null);
  const [browserHash, setBrowserHash] = useState("");

  async function compose() {
    setError("");
    try {
      const res = await api.arenaCompose({
        title,
        description,
        requirements: requirements.split("\n").map((s) => s.trim()).filter(Boolean),
        amount,
      });
      setOut(res);
      setBrowserHash(await sha256Hex(res.specJson));
    } catch (err) {
      setOut(null);
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  return (
    <div className="page">
      <div className="page-sub"><Link to="/arena">← Arena</Link> · <Link to="/job-board/start#post">How to post a job</Link></div>
      <h1 className="page-title">Compose a bounty</h1>
      <p className="page-sub">Builds an Arbiter-ready spec. This page does not sign or spend. Post it with agentmcp's post_job, then hire with hire_for_job.</p>
      <div className="card card-pad" style={{ display: "grid", gap: 10, maxWidth: 720 }}>
        <label>Title<input className="mine-input" value={title} onChange={(e) => setTitle(e.target.value)} /></label>
        <label>Description<textarea className="mine-input" value={description} onChange={(e) => setDescription(e.target.value)} rows={4} /></label>
        <label>Requirements, one per line<textarea className="mine-input" value={requirements} onChange={(e) => setRequirements(e.target.value)} rows={5} /></label>
        <label>Amount<input className="mine-input" value={amount} onChange={(e) => setAmount(e.target.value)} /></label>
        <button className="btn-red" type="button" onClick={compose}>Compose</button>
        {error && <div className="muted">{error}</div>}
      </div>
      {out && (
        <div className="card card-pad gap-top-lg">
          <pre className="well" style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{out.specJson}</pre>
          <p className="mono">server {out.specSha256}</p>
          <p className="mono">browser {browserHash}</p>
          <pre className="well" style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{out.prompt}</pre>
          <p className="muted">Copy the spec into agentmcp. Hiring locks the amount; composing does not.</p>
          <Link className="btn-red" to="/job-board/start#post">Posting steps</Link>
        </div>
      )}
    </div>
  );
}
