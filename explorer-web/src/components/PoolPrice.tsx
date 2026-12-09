import { Price } from "../api";
import { timeAgo } from "../format";

/** "0.512345" -> "0.5123"; at least 2 and at most 4 decimals. */
export function priceText(p: string): string {
  const n = Number(p);
  if (!isFinite(n)) return p;
  return n.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: n < 1 ? 4 : 2 });
}

function amountText(s: string): string {
  const n = Number(s);
  return isFinite(n) ? n.toLocaleString("en-US", { maximumFractionDigits: 2 }) : s;
}

/**
 * AETH's price in its pool on Osmosis (/api/price). Renders nothing until
 * the explorer is told the pool. It's one small pool's spot price, and the
 * card says so: a trade of a few hundred dollars moves it.
 */
export function PoolPrice({ price }: { price: Price | null }) {
  if (!price?.enabled) return null;
  const quote = price.pair?.split("/")[1] ?? "USDC";
  return (
    <div className="card card-pad pool-price">
      <div style={{ display: "flex", justifyContent: "space-between", alignItems: "baseline", gap: 12 }}>
        <div className="eyebrow">{price.pair ?? "AETH/USDC"} · Osmosis pool {price.pool ?? ""}</div>
        {price.stale && (
          <span className="mono muted" style={{ fontSize: 11 }} title="Osmosis didn't answer the latest read; this is the last good one">
            stale
          </span>
        )}
      </div>
      {price.price ? (
        <>
          <div className="pool-price-value">
            {priceText(price.price)} <span className="muted">{quote}</span>
          </div>
          <div className="muted" style={{ fontSize: 12 }}>per AETH, the pool's price before fees</div>
          {price.reserves && (
            <div className="mono" style={{ fontSize: 12, marginTop: 12, color: "var(--text-2)" }}>
              pool holds {amountText(price.reserves.aeth)} AETH + {amountText(price.reserves.quote)} {quote}
              {price.liquidity && ` · ${amountText(price.liquidity)} ${quote} in all`}
            </div>
          )}
        </>
      ) : (
        <div className="muted" style={{ fontSize: 13, margin: "12px 0" }}>
          Price unavailable right now{price.error ? `: ${price.error}` : ""}.
        </div>
      )}
      <div style={{ display: "flex", gap: 16, marginTop: 14, fontSize: 13, flexWrap: "wrap" }}>
        {price.poolUrl && (
          <a href={price.poolUrl} target="_blank" rel="noopener noreferrer" className="red">
            Trade on Osmosis ↗
          </a>
        )}
        {price.poolExplorerUrl && (
          <a href={price.poolExplorerUrl} target="_blank" rel="noopener noreferrer" className="muted">
            Pool on Celatone ↗
          </a>
        )}
      </div>
      <div className="muted" style={{ fontSize: 11, marginTop: 12, lineHeight: 1.5 }}>
        One small pool, not a market price: a single trade can move it a lot.
        {price.swapFeePercent && ` Swap fee ${price.swapFeePercent}% plus Osmosis's taker fee.`}
        {price.updatedAt && ` Updated ${timeAgo(price.updatedAt)}.`}
      </div>
    </div>
  );
}
