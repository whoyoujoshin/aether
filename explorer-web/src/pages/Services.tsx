import { useState } from "react";
import { api, EscrowedCalls, SellerBonds, ServiceListing } from "../api";
import { fetchPaid, useAetherPay, type AetherProvider, type PaidResult } from "../aetherPay";
import { useApi } from "../hooks";
import { AddressLink, BlockLink, CopyButton, TxHash } from "../components/Hash";
import { ErrorBanner } from "../components/ui";
import { amountIn, assetOf, int, shortDenom } from "../format";
import { useNetwork } from "../network";

const X402_LISTING = "https://x402-list.com/services/aether-aethchain-org-aether-1-paid-services";
const MCP_TC_LISTING = "https://mcp.tc/i/whoyoujoshin-aether";
const X402BLOCKCHAINS_LISTING = "https://x402blockchains.com/ai-agents-apps/?project=aether-chain-client";

/** What a service was paid, in its own asset (the backend sends a decimal for a known asset, base units otherwise). */
function volumeText(s: ServiceListing): string {
  const a = s.activity;
  if (!a) return "";
  if (a.volumeAeth) return `${a.volumeAeth} AETH`;
  const denom = s.asset || "uaeth";
  const known = assetOf(denom);
  return known ? `${a.volume ?? "0"} ${known.symbol}` : `${int(a.volume ?? "0")} ${shortDenom(denom)}`;
}

const schemeLabel: Record<string, string> = {
  "aether-memo": "Pay per request",
  "aether-prepaid": "Prepaid (agents)",
  "aether-pull": "Capped allowance",
};

// Service URLs come from on-chain announcements: only ever link http(s).
function safeHref(url: string): string | undefined {
  return /^https?:\/\//i.test(url) ? url : undefined;
}

function initials(name: string): string {
  const words = name.replace(/[^A-Za-z0-9 ]/g, " ").trim().split(/\s+/).filter(Boolean);
  if (words.length === 0) return "API";
  return (words.length === 1 ? words[0].slice(0, 3) : words.slice(0, 3).map((w) => w[0]).join("")).toUpperCase();
}

/** Calls a service on this site and pays it from Aether Pay, with the person's approval in its window. */
function TryIt({ p, url }: { p: AetherProvider; url: string }) {
  const [target, setTarget] = useState(url);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [result, setResult] = useState<PaidResult>();
  const run = async () => {
    setBusy(true);
    setError(undefined);
    setResult(undefined);
    try {
      if (new URL(target, location.href).origin !== location.origin) throw new Error("only this site's own services can be called from here");
      setResult(await fetchPaid(p, target));
    } catch (e) {
      const err = e as Error & { code?: number };
      setError(err.code === 4001 ? "You didn't approve it: nothing was paid." : err.message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <div style={{ borderTop: "1px solid var(--rule)", paddingTop: 12, display: "grid", gap: 8 }}>
      <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
        <input
          className="mono"
          value={target}
          onChange={(e) => setTarget(e.target.value)}
          spellCheck={false}
          style={{ flex: "1 1 220px", minWidth: 0, fontSize: 12, padding: "8px 10px", borderRadius: 8, border: "1px solid var(--border)", background: "var(--well)", color: "var(--bone)" }}
          aria-label="Request"
        />
        <button className="btn-red" onClick={() => void run()} disabled={busy} style={{ whiteSpace: "nowrap" }}>
          {busy ? "Waiting for Aether Pay…" : "Try it with Aether Pay"}
        </button>
      </div>
      {error && <div style={{ color: "var(--danger)", fontSize: 12 }}>{error}</div>}
      {result && (
        <div style={{ fontSize: 12 }}>
          <div className="muted">
            HTTP {result.status}
            {result.paid ? " · paid" : ""}
            {result.txHash && (
              <>
                {" · "}
                <TxHash hash={result.txHash} copy={false} />
              </>
            )}
          </div>
          <pre className="well mono" style={{ maxHeight: 220, overflow: "auto", margin: "6px 0 0", padding: 10, fontSize: 11, whiteSpace: "pre-wrap", wordBreak: "break-word" }}>
            {result.body.slice(0, 4000)}
          </pre>
          <div className="muted" style={{ fontSize: 11 }}>
            The answer is the service's own text.
          </div>
        </div>
      )}
    </div>
  );
}

function sameSite(url: string): boolean {
  try {
    return new URL(url).origin === location.origin;
  } catch {
    return false;
  }
}

/** Escrowed calls: that the service sells them, and how its calls that went to an arbiter ended. */
function EscrowTag({ e }: { e?: EscrowedCalls }) {
  if (!e) return null;
  const r = e.record;
  const mins = Math.round(e.disputeWindowSeconds / 60);
  const who = `${e.arbiters.length === 1 ? "Arbiter" : "Arbiters"}: ${e.arbiters.join(", ")}.`;
  const how = `Escrowed calls: the price waits in an escrow for ${mins} minutes after the call, and an arbiter the seller accepts can refund it. ${who}`;
  if (r.status === "unknown") {
    return (
      <span className="tag" style={{ color: "var(--bone)", background: "var(--cell)" }} title={`${how} This explorer didn't read how its calls ended.`}>
        ⚖ escrowed calls
      </span>
    );
  }
  const record =
    `${r.calls} escrowed call${r.calls === 1 ? "" : "s"} so far (a seller can pad this), ${r.open} open. ` +
    `An arbiter was asked ${r.asked} time${r.asked === 1 ? "" : "s"}: ${r.refunded} refunded to the buyer, ${r.released} released to the seller.` +
    (r.sellerRefunds ? ` The seller refunded ${r.sellerRefunds} itself.` : "") +
    (r.status === "partial" ? ` ${r.unread ?? 0} settled calls weren't read this time.` : "");
  return (
    <span className="tag" style={{ color: r.refunded ? "var(--danger)" : "var(--bone)", background: "var(--cell)" }} title={`${how} ${record}`}>
      ⚖ escrowed calls{r.asked ? ` · ${r.refunded} refunded of ${r.asked} disputed` : ""}
    </span>
  );
}

/** The payee's bond, said either way: bonded (⚖ when it names arbiters), no bond, or not read. */
function BondTag({ b }: { b?: SellerBonds }) {
  if (!b || b.status === "unknown") {
    return (
      <span className="tag" style={{ color: "var(--muted)", background: "var(--cell)" }} title={b?.note ?? "This explorer didn't read the payee's bonds."}>
        bond not read
      </span>
    );
  }
  const takes = b.takes > 0 && (
    <span className="tag" style={{ color: "var(--danger)", background: "var(--cell)" }} title={`Arbiters took ${b.taken ?? ""} from this seller's bonds to repay buyers, ${b.takes} time${b.takes === 1 ? "" : "s"}: each is a hire an arbiter its bond named ruled against it.`}>
      bond taken ×{b.takes}
    </span>
  );
  if (b.status !== "bonded") {
    return (
      <>
        <span className="tag" style={{ color: "var(--muted)", background: "var(--cell)" }} title={b.note}>
          no bond
        </span>
        {takes}
      </>
    );
  }
  const until = b.lockedThrough ? new Date(b.lockedThrough * 1000).toISOString().slice(0, 10) : "its deadline";
  const arbiters = b.arbiters ?? [];
  const who = arbiters.length ? ` ${b.covered ?? b.bonded} of it names ${arbiters.length === 1 ? "an arbiter" : "arbiters"} (${arbiters.join(", ")}).` : " It names no arbiter, so nothing can take it.";
  return (
    <>
      <span className="tag" style={{ color: "var(--bone)", background: "var(--cell)" }} title={`${b.bonded} locked, none back before ${until}.${who} ${b.note}`}>
        bonded {b.bonded}
        {arbiters.length > 0 && " ⚖"}
      </span>
      {takes}
    </>
  );
}

type BaseCounts = NonNullable<NonNullable<ServiceListing["activity"]>["base"]>;

// Only ever link a well-formed transaction hash to BaseScan.
function baseTxHref(hash: string): string | undefined {
  return /^0x[0-9a-f]{64}$/i.test(hash) ? `https://basescan.org/tx/${hash}` : undefined;
}

/** USDC payments on Base, on their own line: never added to the Aether counts. */
function BaseActivity({ b }: { b: BaseCounts }) {
  const caveat =
    "USDC transfers on Base of exactly this service's Base price to the address it names, over the last week. " +
    "The address is the service's own claim, and a seller can pay itself, so treat these as hints." +
    (b.sharedPrice ? " Another listed service names the same address and price: a transfer doesn't say which one it bought, so each shows all of them." : "");
  if (b.status === "unavailable") {
    return (
      <div className="mono muted" style={{ fontSize: 12 }} title={caveat}>
        Base payments unavailable right now{b.problem ? ` (${b.problem})` : ""}: not counted, which doesn't mean none
      </div>
    );
  }
  const latest = b.recent?.[0];
  const href = latest ? baseTxHref(latest.txHash) : undefined;
  return (
    <div className="mono muted" style={{ display: "flex", justifyContent: "space-between", gap: "6px 16px", fontSize: 12, flexWrap: "wrap" }} title={caveat}>
      <span>
        payers <span style={{ color: "var(--bone)" }}>{b.payers ?? 0}</span> on Base
      </span>
      <span>
        paid <span style={{ color: "var(--bone)" }}>{b.payments ?? 0}×</span> · <span style={{ color: "var(--bone)" }}>{b.volume ?? "0"} USDC</span>
        {b.sharedPrice ? " (shared with a same-priced service)" : ""}
      </span>
      <span>
        {b.status === "partial" ? `last ${int(String(b.windowBlocks ?? 0))} Base blocks so far` : ""}
        {href && (
          <>
            {b.status === "partial" ? " · " : ""}
            <a href={href} target="_blank" rel="noopener noreferrer nofollow" style={{ color: "var(--text-2)" }}>
              latest on BaseScan
            </a>
          </>
        )}
      </span>
    </div>
  );
}

function ServiceCard({ s, pay }: { s: ServiceListing; pay?: AetherProvider }) {
  const href = safeHref(s.url);
  const a = s.activity;
  return (
    <div className="svc-card">
      <div style={{ display: "flex", alignItems: "center", gap: 12, minWidth: 0 }}>
        <div className="abbr-tile">{initials(s.name)}</div>
        <div style={{ minWidth: 0 }}>
          <div style={{ fontSize: 17, fontWeight: 600 }} className="ellipsis">
            {s.name || "(unnamed)"}
          </div>
          {s.description && (
            <div className="muted" style={{ fontSize: 13, marginTop: 2 }}>
              {s.description}
            </div>
          )}
        </div>
        <div className="mono nowrap" style={{ marginLeft: "auto", textAlign: "right" }}>
          <div style={{ fontSize: 15, fontWeight: 600 }} title={assetOf(s.asset || "uaeth") ? undefined : `${s.asset}: a token this explorer doesn't name, whatever the service calls it`}>
            {amountIn(s.price, s.asset || "uaeth")}
          </div>
          <div className="muted" style={{ fontSize: 11 }}>
            per request
          </div>
        </div>
      </div>

      <div className="url-box">
        {href ? (
          <a href={href} target="_blank" rel="noopener noreferrer nofollow" style={{ color: "var(--text-2)" }}>
            {s.url}
          </a>
        ) : (
          <span>{s.url}</span>
        )}
        <CopyButton value={s.url} />
      </div>

      <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
        {s.schemes.map((x) => (
          <span key={x} className="tag" style={{ color: "var(--red)", background: "var(--red-14)" }} title={x}>
            {schemeLabel[x] ?? x}
          </span>
        ))}
        {(s.offers ?? []).flatMap((o) => {
          const net = baseUSDC[`${o.network} ${o.asset.toLowerCase()}`];
          if (!net || o.scheme !== "exact" || !/^[0-9]+$/.test(o.price)) return [];
          return [
            <span key={o.network} className="tag" style={{ color: "var(--text-2)", background: "var(--cell)" }} title={`x402 exact on ${o.network}, paid to ${o.payTo} (as the service states it)`}>
              or {usdc(o.price)} USDC on {net}
            </span>,
          ];
        })}
        {s.minDeposit && (
          <span className="tag" style={{ color: "var(--muted)", background: "var(--cell)" }}>
            min deposit {amountIn(s.minDeposit, s.asset || "uaeth")}
          </span>
        )}
        <BondTag b={s.bond} />
        <EscrowTag e={s.escrowedCalls} />
      </div>

      <div
        className="mono muted"
        style={{ display: "flex", justifyContent: "space-between", gap: "6px 16px", fontSize: 12, flexWrap: "wrap" }}
        title="Payments to the payee and ratings from paying accounts, over the last week or so. A seller can pay itself from other accounts, so treat these as hints."
      >
        {a ? (
          <>
            <span>
              payers <span style={{ color: "var(--bone)" }}>{a.payers}</span>
              {a.base ? " on Aether" : ""}
            </span>
            <span>
              paid <span style={{ color: "var(--bone)" }}>{a.payments}×</span> · <span style={{ color: "var(--bone)" }}>{volumeText(s)}</span>
            </span>
            <span>{a.ratings > 0 ? <>★ <span style={{ color: "var(--bone)" }}>{a.averageScore?.toFixed(1)}</span> from {a.ratings}</> : "no ratings yet"}</span>
          </>
        ) : (
          <span>no recent use</span>
        )}
      </div>

      {a?.base && <BaseActivity b={a.base} />}

      {pay && href && sameSite(href) && <TryIt p={pay} url={href} />}

      <div style={{ display: "flex", gap: "6px 16px", fontSize: 12, flexWrap: "wrap", borderTop: "1px solid var(--rule)", paddingTop: 12 }} className="muted">
        <span style={{ display: "flex", gap: 6, alignItems: "center", minWidth: 0 }}>
          payee <AddressLink address={s.payTo} copy={false} />
        </span>
        <span style={{ marginLeft: "auto", display: "flex", gap: 6, alignItems: "center" }}>
          listed at <BlockLink height={s.listedAtHeight} /> · <TxHash hash={s.txHash} copy={false} />
        </span>
      </div>
    </div>
  );
}

// USDC on the Base networks a service may also take: shown only for these
// contracts, since a manifest's own symbol is untrusted.
const baseUSDC: Record<string, string> = {
  "eip155:8453 0x833589fcd6edb6e08f4c7c32d4f71b54bda02913": "Base",
  "eip155:84532 0x036cbd53842c5426634e7929541ec2318f3dcf7e": "Base Sepolia",
};

function usdc(units: string): string {
  const v = units.padStart(7, "0");
  const frac = v.slice(-6).replace(/0+$/, "");
  return v.slice(0, -6) + (frac ? "." + frac : "");
}

export default function Services() {
  const dir = useApi(api.services, [], 60000);
  const pay = useAetherPay();
  const net = useNetwork();
  const services = dir.data?.services ?? [];

  return (
    <div className="page">
      <div className="page-head" style={{ alignItems: "center" }}>
        <div>
          <h1 className="page-title">Services</h1>
          <div className="page-sub">Paid APIs listed on chain. Each one is checked: its manifest names the account that listed it as payee.</div>
          {net.loaded && net.mainnet && (
            <div className="listed-on-row">
              <a className="listed-on" href={X402_LISTING} target="_blank" rel="noopener noreferrer">
                <img src="/x402-list-logo.svg" alt="x402 List" width={36} height={36} />
                Listed on x402 List
              </a>
              <a className="listed-on" href={MCP_TC_LISTING} target="_blank" rel="noopener noreferrer">
                <img src="/mcp-tc-logo.png" alt="mcp.tc" width={36} height={36} />
                Listed on mcp.tc
              </a>
              <a className="listed-on" href={X402BLOCKCHAINS_LISTING} target="_blank" rel="noopener noreferrer">
                <img src="/x402blockchains-logo.svg" alt="X402blockchains" width={36} height={36} />
                Client listed on X402blockchains
              </a>
            </div>
          )}
        </div>
        {dir.data && (
          <div
            className="pill"
            style={{ marginLeft: "auto", padding: "10px 16px", borderRadius: 12, fontSize: 13, letterSpacing: 0, textTransform: "none", background: "var(--red-12)", border: "1px solid var(--red-35)", color: "var(--red)" }}
          >
            <span className="dot glow pulse" />
            {services.length} listed
          </div>
        )}
      </div>

      <ErrorBanner error={dir.error} />

      {dir.loading && !dir.data ? (
        <div className="loading">Loading…</div>
      ) : services.length > 0 ? (
        <div className="svc-grid">
          {services.map((s) => (
            <ServiceCard key={`${s.payTo}|${s.url}`} s={s} pay={pay} />
          ))}
        </div>
      ) : (
        <div className="card gap-top-lg">
          <div className="empty">No services listed yet.</div>
        </div>
      )}

      {dir.data && (
        <div className="card card-pad gap-top">
          <div style={{ display: "flex", alignItems: "center", gap: 12, flexWrap: "wrap" }}>
            <span className="card-title">List a service</span>
            <span className="muted" style={{ fontSize: 13 }}>
              run your API behind <span className="mono">cmd/paywall</span> or the Node/Python seller kits (they serve the manifest)
            </span>
          </div>
          <div className="prose" style={{ marginTop: 12 }}>
            <p>
              Send 1 uaeth from the payee account to the directory with memo <span className="mono">x402-service:&lt;your URL&gt;</span>. Memo{" "}
              <span className="mono">x402-delist:&lt;your URL&gt;</span> removes it. Names and descriptions are set by each service, not verified.
            </p>
            <p className="muted" style={{ fontSize: 13 }}>
              Buyers rate a service with 1 uaeth to the same address, memo <span className="mono">x402-rate:&lt;1-5&gt;:&lt;URL&gt;</span>; a rating counts only from
              an account that paid the service first. Fees are zero, so a seller could pay itself from accounts it controls: agents give weight to ratings
              from accounts they trust, and to their own experience.
            </p>
          </div>
        </div>
      )}

      {dir.data && (
        <div className="info-bar">
          <span style={{ fontWeight: 600 }}>Directory</span>
          <span className="mono dim break" style={{ fontSize: 13 }}>
            {dir.data.directoryAddress}
          </span>
          <CopyButton value={dir.data.directoryAddress} />
          <span className="sep" />
          <span style={{ fontWeight: 600 }}>List</span>
          <span className="mono dim">x402-service:&lt;URL&gt;</span>
          <span className="sep" />
          <span style={{ fontWeight: 600 }}>Rate</span>
          <span className="mono dim">x402-rate:&lt;1-5&gt;:&lt;URL&gt;</span>
        </div>
      )}
    </div>
  );
}
