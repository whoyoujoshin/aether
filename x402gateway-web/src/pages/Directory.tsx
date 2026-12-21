import { useEffect, useMemo, useState } from "react";
import { api, type PublicService } from "../api";

function snippet(s: PublicService): string {
  const url = s.gatewayUrl.startsWith("http") ? s.gatewayUrl : `${location.origin}${s.gatewayUrl}`;
  return `curl -i ${url}`;
}

export default function Directory() {
  const [services, setServices] = useState<PublicService[]>([]);
  const [dryRun, setDryRun] = useState(false);
  const [rail, setRail] = useState<"all" | "aeth" | "base">("all");
  const [error, setError] = useState("");
  const [copied, setCopied] = useState("");

  useEffect(() => {
    api
      .catalog()
      .then((c) => {
        setServices(c.services ?? []);
        setDryRun(c.dryRun);
      })
      .catch((e: Error) => setError(e.message));
  }, []);

  const shown = useMemo(
    () => services.filter((s) => rail === "all" || (s.rails ?? []).includes(rail)),
    [services, rail],
  );

  async function copy(text: string, id: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(id);
      setTimeout(() => setCopied(""), 1200);
    } catch {
      /* clipboard can be unavailable */
    }
  }

  return (
    <div className="page">
      <div className="gw-hero" style={{ paddingLeft: 0, paddingRight: 0 }}>
        <div className="gw-kicker">Stripe for agent APIs</div>
        <h1 className="page-title">Paid endpoints, ready to call</h1>
        <div className="page-sub">
          Any HTTP or MCP upstream, metered in AETH and/or USDC on Base. Unpaid requests get a real x402 challenge.
          {dryRun ? " This gateway is in dry-run mode." : ""}
        </div>
        <div className="filters">
          {(["all", "aeth", "base"] as const).map((r) => (
            <button key={r} className={`chip${rail === r ? " on" : ""}`} onClick={() => setRail(r)}>
              {r === "all" ? "All rails" : r === "aeth" ? "AETH" : "Base USDC"}
            </button>
          ))}
          <a className="chip" href="/openapi.json">
            OpenAPI 3.1
          </a>
          <a className="chip" href="/mcp/catalog.json">
            MCP catalog
          </a>
        </div>
      </div>

      {error && <div className="card card-pad" style={{ color: "var(--danger)" }}>{error}</div>}

      {shown.length === 0 ? (
        <div className="card card-pad gap-top">
          <div className="empty">No live services yet. Open the console to register one.</div>
        </div>
      ) : (
        <div className="svc-grid">
          {shown.map((s) => (
            <div className="svc-card" key={s.slug}>
              <div style={{ display: "flex", gap: 12, alignItems: "flex-start" }}>
                <div className="abbr-tile">{(s.title || s.slug).replace(/[^A-Za-z0-9]/g, "").slice(0, 3).toUpperCase() || "API"}</div>
                <div style={{ minWidth: 0, flex: 1 }}>
                  <div style={{ fontSize: 17, fontWeight: 600 }}>{s.title}</div>
                  <div className="muted" style={{ fontSize: 13, marginTop: 2 }}>
                    {s.description}
                  </div>
                </div>
                <div className="mono nowrap" style={{ textAlign: "right" }}>
                  {s.priceAeth && <div>{s.priceAeth} AETH</div>}
                  {s.priceUsdc && <div>{s.priceUsdc} USDC</div>}
                  <div className="muted" style={{ fontSize: 11 }}>
                    per request
                  </div>
                </div>
              </div>
              <div className="url-box">
                <span className="mono">{s.gatewayUrl}</span>
                <button className="copy-btn" onClick={() => void copy(s.gatewayUrl, s.slug)} title="Copy URL" />
              </div>
              <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                {(s.rails ?? []).map((r) => (
                  <span key={r} className="tag" style={{ color: "var(--red)", background: "var(--red-14)" }}>
                    {r === "aeth" ? "AETH" : "Base USDC"}
                  </span>
                ))}
                <span className="tag" style={{ color: "var(--muted)", background: "var(--cell)" }}>
                  {s.kind} · {s.health} · {s.calls24h} {s.calls24h === 1 ? "call" : "calls"} / 24h
                </span>
              </div>
              <pre className="snippet">{snippet(s)}</pre>
              <div style={{ display: "flex", gap: 8 }}>
                <button className="btn-outline" onClick={() => void copy(snippet(s), s.slug + "-curl")}>
                  {copied === s.slug + "-curl" ? "Copied" : "Copy curl"}
                </button>
                <button
                  className="btn-outline"
                  onClick={() =>
                    void copy(
                      `npx aether-mcp fetch_paid ${s.gatewayUrl.startsWith("http") ? s.gatewayUrl : location.origin + s.gatewayUrl}`,
                      s.slug + "-agent",
                    )
                  }
                >
                  {copied === s.slug + "-agent" ? "Copied" : "Copy agent snippet"}
                </button>
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
