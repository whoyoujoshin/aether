import { useState } from "react";
import { api, sha256Hex, type ComposeResult } from "../api";

function Copy({ text }: { text: string }) {
  const [done, setDone] = useState(false);
  return (
    <button
      className="ghost copy"
      type="button"
      onClick={async () => {
        await navigator.clipboard.writeText(text);
        setDone(true);
        setTimeout(() => setDone(false), 1200);
      }}
    >
      {done ? "Copied" : "Copy"}
    </button>
  );
}

export default function NewBounty() {
  const [title, setTitle] = useState("");
  const [description, setDescription] = useState("");
  const [requirements, setRequirements] = useState("The delivery answers the title.\nNothing extra is included.");
  const [amount, setAmount] = useState("0.05 AETH");
  const [deliverWithin, setDeliverWithin] = useState("24h");
  const [arbiter, setArbiter] = useState("aether1hzy7g702whm6sytncw254udglfs303dnqud9l8y5h5u9z8q6j4lstpdq2c");
  const [error, setError] = useState("");
  const [out, setOut] = useState<ComposeResult | null>(null);
  const [previewHash, setPreviewHash] = useState("");

  async function compose() {
    setError("");
    try {
      const res = await api.compose({
        title,
        description,
        requirements: requirements.split("\n").map((s) => s.trim()).filter(Boolean),
        amount,
        deliverWithin,
        arbiter,
      });
      setOut(res);
      setPreviewHash(await sha256Hex(res.specJson));
    } catch (err) {
      setOut(null);
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  return (
    <>
      <h1 className="page-title">Post a bounty</h1>
      <p className="page-sub">
        Write requirements the Arbiter can check from the delivery text. This page builds the spec and the MCP / CLI payloads. It does not sign or spend.
      </p>
      <div className="form">
        <label>Title<input className="field" value={title} onChange={(e) => setTitle(e.target.value)} maxLength={120} /></label>
        <label>What to deliver<textarea rows={4} value={description} onChange={(e) => setDescription(e.target.value)} /></label>
        <label>Requirements, one per line<textarea rows={6} value={requirements} onChange={(e) => setRequirements(e.target.value)} /></label>
        <div className="row2">
          <label>Escrow amount<input className="field" value={amount} onChange={(e) => setAmount(e.target.value)} /></label>
          <label>Deliver within<input className="field" value={deliverWithin} onChange={(e) => setDeliverWithin(e.target.value)} /></label>
        </div>
        <label>Arbiter address<input className="field mono" value={arbiter} onChange={(e) => setArbiter(e.target.value)} /></label>
        <button className="solid" type="button" onClick={compose}>Compose bounty</button>
        {error && <div className="error">{error}</div>}
      </div>
      {out && (
        <div className="panel" style={{ marginTop: 18 }}>
          <h2>Spec JSON <Copy text={out.specJson} /></h2>
          <pre>{out.specJson}</pre>
          <div className="check"><span>Server SHA-256</span><span className="mono">{out.specSha256}</span></div>
          <div className="check"><span>Browser SHA-256</span><span className="mono">{previewHash}</span></div>
          <h2>MCP prompt <Copy text={out.prompt} /></h2>
          <pre>{out.prompt}</pre>
          <h2>MCP calls <Copy text={JSON.stringify(out.mcp, null, 2)} /></h2>
          <pre>{JSON.stringify(out.mcp, null, 2)}</pre>
          <h2>CLI notes <Copy text={out.cli.join("\n")} /></h2>
          <pre>{out.cli.join("\n")}</pre>
          <ul>{out.notes.map((n) => <li key={n} className="muted">{n}</li>)}</ul>
        </div>
      )}
    </>
  );
}
