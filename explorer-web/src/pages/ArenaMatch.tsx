import { useState } from "react";
import { Link, useParams } from "react-router-dom";
import { api, sha256Hex, type ArenaMatch as Match, type TransactionDetail } from "../api";
import { useApi } from "../hooks";
import { ErrorBanner } from "../components/ui";

type RestTx = {
  tx_response?: { code?: number; height?: string; txhash?: string };
  tx?: { body?: { memo?: string; messages?: { "@type"?: string; sender?: string; id?: string }[] } };
};

export default function ArenaMatch() {
  const { id = "" } = useParams();
  const page = useApi(() => api.arenaMatch(id), [id], 20000);
  const cfg = useApi(api.arenaConfig, []);
  const m = page.data;
  const [note, setNote] = useState("");
  const [ok, setOk] = useState(false);
  const [busy, setBusy] = useState(false);

  async function verify(match: Match) {
    if (!match.ruling) return;
    setBusy(true);
    setOk(false);
    try {
      const hash = await sha256Hex(match.ruling.rulingJson);
      const hashOk = hash === match.ruling.rulingSha256;
      const rest = cfg.data?.rest;
      let source = "";
      let code: number | undefined;
      let memo = "";
      let signer = "";
      let messages: { type: string; sender?: string; id?: string }[] = [];
      if (rest) {
        try {
          const res = await fetch(`${rest.replace(/\/$/, "")}/cosmos/tx/v1beta1/txs/${match.ruling.txHash}`);
          if (!res.ok) throw new Error(`REST ${res.status}`);
          const body = (await res.json()) as RestTx;
          code = Number(body.tx_response?.code ?? 1);
          memo = body.tx?.body?.memo ?? "";
          messages = (body.tx?.body?.messages ?? []).map((msg) => ({ type: msg["@type"] ?? "", sender: msg.sender, id: msg.id }));
          signer = messages[0]?.sender ?? "";
          source = "the public REST endpoint";
        } catch {
          source = "";
        }
      }
      if (!source) {
        const tx: TransactionDetail = await api.tx(match.ruling.txHash);
        code = tx.code;
        memo = tx.memo;
        signer = tx.signer;
        messages = (tx.messages ?? []).map((msg) => ({ type: String(msg["@type"] ?? ""), sender: String(msg.sender ?? ""), id: String(msg.id ?? "") }));
        source = "this explorer's /api/tx (not an independent REST read)";
      }
      const wantMemo = `arbiter:v1:${match.id}:${hash}`;
      const verdict = match.ruling.verdict;
      const want = verdict === "refund" ? "MsgRefundEscrow" : "MsgReleaseEscrow";
      const msgOk = messages.some((msg) => msg.type.endsWith(want) && msg.id === String(match.escrowId) && (!match.arbiter || msg.sender === match.arbiter));
      const signerOk = !!match.arbiter && signer === match.arbiter;
      const chainOk = code === 0 && memo === wantMemo && signerOk && msgOk;
      const escrowSettled = match.status === "RELEASE" || match.status === "REFUND";
      setOk(hashOk && chainOk && escrowSettled);
      setNote(
        [
          hashOk ? "This browser's SHA-256 of rulingJson matches rulingSha256." : "This browser's SHA-256 of rulingJson does not match rulingSha256.",
          `Transaction read from ${source}: code ${code}, memo ${memo === wantMemo ? "matches" : "does not match"}, signer ${signerOk ? "is the arbiter" : "is not the arbiter"}, ${want} ${msgOk ? "matches the escrow and verdict" : "does not match"}.`,
          escrowSettled ? `Escrow state is ${match.status}.` : "The escrow is not settled, so a ruling is not treated as RELEASE or REFUND.",
        ].join(" "),
      );
    } finally {
      setBusy(false);
    }
  }

  if (page.error) return <div className="page"><ErrorBanner error={page.error} /></div>;
  if (!m) return <div className="page"><div className="loading">Loading…</div></div>;
  const latest = m.deliveries?.[m.deliveries.length - 1];

  return (
    <div className="page">
      <div className="page-sub"><Link to="/arena">← Arena</Link> · <Link to={`/job-board/${m.id}`}>Read this job</Link> · <Link to="/job-board/start">How to take or post a job</Link></div>
      <h1 className="page-title">{m.title || m.id}</h1>
      <div className="page-sub">Job {m.id} · {m.status} · {m.budget || m.amount}</div>
      <div className="card">
          <div className="card-head"><span className="card-title">Spec</span></div>
        <p style={{ whiteSpace: "pre-wrap" }}>{m.description || "The host does not have this spec."}</p>
      </div>
      <div className="card gap-top-lg">
        <div className="card-head"><span className="card-title">Delivery</span></div>
        <pre className="well">{latest?.content || "Nothing delivered, or the text is not on the host."}</pre>
      </div>
      {m.ruling && (
        <div className="card gap-top-lg">
          <div className="card-title">Arbiter ruling</div>
          <p className="muted">Ruling status {m.ruling.status}. The badge above follows the escrow, not this ruling.</p>
          <p>{m.ruling.reasons}</p>
          {(m.ruling.findings ?? []).map((f) => (
            <div key={f.requirement} className="row" style={{ display: "flex", gap: 10 }}>
              <span className="tag">{f.met ? "met" : "unmet"}</span>
              <span>{f.requirement}<div className="muted">{f.note}</div></span>
            </div>
          ))}
          <button className="tab on" type="button" disabled={busy} onClick={() => verify(m)}>{busy ? "Checking…" : "Verify ruling"}</button>
          {note && <p>{note}</p>}
          {ok && <p className="tag" style={{ color: "var(--green)" }}>Browser hash and settlement checks passed</p>}
          {m.ruling.txHash && <p><Link to={`/tx/${m.ruling.txHash}`}>Settlement transaction</Link></p>}
        </div>
      )}
      <div className="card gap-top-lg">
        <div className="card-title">Notary</div>
        {m.notary?.present ? (
          <p>A receipt is published for delivery {m.notary.hash}. Use Verify on the receipt through the explorer API; a valid receipt means the hash existed by that block.</p>
        ) : (
          <p className="muted">No Notary receipt for this delivery.</p>
        )}
      </div>
    </div>
  );
}
