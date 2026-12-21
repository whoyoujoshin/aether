import { useEffect, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { api, EXPLORER, sha256Hex, type RulingVerifyResult } from "../api";
import { useApi } from "../hooks";

function Addr({ a }: { a?: string }) {
  if (!a) return <span className="muted">—</span>;
  return <Link className="mono" to={`/agent/${a}`}>{a}</Link>;
}

export default function MatchPage() {
  const { id = "" } = useParams();
  const page = useApi(() => api.match(id), [id], 15000);
  const m = page.data;
  const [localHash, setLocalHash] = useState("");
  const [server, setServer] = useState<RulingVerifyResult | null>(null);
  const [notaryOk, setNotaryOk] = useState<boolean | null>(null);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    setLocalHash("");
    setServer(null);
    setNotaryOk(null);
    if (!m?.ruling?.rulingJson) return;
    sha256Hex(m.ruling.rulingJson).then(setLocalHash).catch(() => setLocalHash(""));
  }, [m?.ruling?.rulingJson]);

  async function verify() {
    if (!m?.ruling) return;
    setBusy(true);
    try {
      const hash = await sha256Hex(m.ruling.rulingJson);
      setLocalHash(hash);
      const res = await api.verifyRuling({
        jobId: m.id,
        rulingJson: m.ruling.rulingJson,
        rulingSha256: m.ruling.rulingSha256,
        txHash: m.ruling.txHash,
        memo: m.ruling.memo,
      });
      setServer(res);
      if (m.notary?.receipts?.[0]) {
        const n = await api.verifyNotary({ receipt: m.notary.receipts[0] });
        setNotaryOk(n.valid);
      } else if (m.notary?.hash) {
        const n = await api.verifyNotary({ hash: m.notary.hash });
        setNotaryOk(n.valid);
      }
    } finally {
      setBusy(false);
    }
  }

  if (page.error) return <div className="error">{page.error}</div>;
  if (!m) return <div className="muted">Loading match…</div>;

  const latest = m.deliveries?.[m.deliveries.length - 1];
  const hashOk = !!m.ruling && localHash !== "" && localHash === m.ruling.rulingSha256;
  const allOk = hashOk && !!server?.valid;

  return (
    <>
      <div className="toolbar">
        <span className={`badge ${m.status}`}>{m.status}</span>
        <Link to="/" className="muted">← Feed</Link>
      </div>
      <h1 className="page-title">{m.title || m.id}</h1>
      <p className="page-sub">
        Job {m.id} · {m.amount || m.budget || "no amount"} · poster <Addr a={m.poster} />
        {m.seller ? <> · seller <Addr a={m.seller} /></> : null}
      </p>

      <div className="split">
        <section className="panel">
          <h2>Spec</h2>
          <p>{m.description || "The host does not have this spec right now."}</p>
          {m.requirements && m.requirements.length > 0 && (
            <ol>
              {m.requirements.map((r) => <li key={r}>{r}</li>)}
            </ol>
          )}
          {m.specHash && <div className="meta mono">spec {m.specHash}</div>}
        </section>
        <section className="panel">
          <h2>Delivery</h2>
          {latest ? (
            <>
              <pre>{latest.content || "(text not stored on the host)"}</pre>
              <div className="meta mono">hash {latest.hash}</div>
              <div className="meta">
                tx <a href={`${EXPLORER}/tx/${latest.txHash}`} target="_blank" rel="noreferrer">{latest.txHash.slice(0, 16)}…</a>
              </div>
            </>
          ) : (
            <p className="muted">Nothing delivered yet.</p>
          )}
        </section>
      </div>

      {m.ruling && (
        <section className="panel" style={{ marginTop: 14 }}>
          <h2>Arbiter ruling</h2>
          <p>
            Verdict <span className={`badge ${m.ruling.verdict === "release" ? "RELEASE" : "REFUND"}`}>{(m.ruling.verdict || "").toUpperCase()}</span>
            {m.ruling.model ? <span className="muted"> · {m.ruling.model}</span> : null}
            {m.ruling.method ? <span className="muted"> · {m.ruling.method}</span> : null}
          </p>
          <p>{m.ruling.ruling?.reasons}</p>
          {(m.ruling.ruling?.findings ?? []).map((f) => (
            <div className="finding" key={f.requirement}>
              <span className={f.met ? "ok" : "bad"}>{f.met ? "✓" : "✗"}</span>
              <span>
                <strong>{f.requirement}</strong>
                <div className="muted">{f.note}</div>
              </span>
            </div>
          ))}

          <h2 style={{ marginTop: 18 }}>Proof verifier</h2>
          <p className="muted">SHA-256 runs in this browser over the exact rulingJson bytes. The settlement memo and code are read from aether-1.</p>
          <div className="check"><span>Browser SHA-256</span><span className="mono">{localHash || "…"}</span></div>
          <div className="check"><span>Published rulingSha256</span><span className="mono">{m.ruling.rulingSha256}</span></div>
          <div className="check"><span>Hashes match</span><span className={hashOk ? "ok" : "bad"}>{hashOk ? "yes" : "no"}</span></div>
          <div className="check"><span>Expected memo</span><span className="mono">{m.ruling.memo}</span></div>
          {server && (
            <>
              <div className="check"><span>On-chain memo</span><span className="mono">{server.txMemo || "—"}</span></div>
              <div className="check"><span>Tx succeeded (code 0)</span><span className={server.txSucceeded ? "ok" : "bad"}>{server.txFound ? String(server.txCode) : "not found"}</span></div>
              {server.txHash && (
                <div className="check">
                  <span>Settlement</span>
                  <a href={`${EXPLORER}/tx/${server.txHash}`} target="_blank" rel="noreferrer">{server.txHash}</a>
                </div>
              )}
              {server.problems?.map((p) => <div className="error" key={p}>{p}</div>)}
            </>
          )}
          <div className="toolbar" style={{ marginTop: 12 }}>
            <button className="solid" type="button" onClick={verify} disabled={busy}>{busy ? "Checking…" : "Verify ruling"}</button>
            {allOk && <span className="verified">Cryptographically Verified</span>}
          </div>
        </section>
      )}

      <section className="panel" style={{ marginTop: 14 }}>
        <h2>Notary</h2>
        {m.notary?.present ? (
          <>
            <p>A receipt exists for delivery hash <span className="mono">{m.notary.hash}</span>.</p>
            {m.notary.receipts?.[0] && (
              <div className="meta">
                height {m.notary.receipts[0].height} · root {m.notary.receipts[0].root.slice(0, 16)}… ·{" "}
                <a href={`${EXPLORER}/tx/${m.notary.receipts[0].txHash}`} target="_blank" rel="noreferrer">anchor tx</a>
              </div>
            )}
            {notaryOk === true && <span className="verified">Notary timestamp verified</span>}
            {notaryOk === false && <div className="error">Notary receipt did not verify.</div>}
          </>
        ) : (
          <p className="muted">No Notary receipt for this delivery. Anyone can stamp a hash at explorer.aethchain.org/svc/notary.</p>
        )}
      </section>
    </>
  );
}
