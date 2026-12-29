import { Spread, SpreadMiner } from "../api";
import { int } from "../format";
import { AddressLink } from "./Hash";

// The spread lock (x/governance/spread_lock.go): on aether-1, treasury
// spends and parameter changes wait until enough validators are seated
// and none holds too much of the voting power. This shows both
// conditions against the live set, and the miners whose work could
// close the gap.

const GUIDE = "https://github.com/whoyoujoshin/aether/blob/main/docs/OPERATOR.md#joining-aether-1";

/** part/total for decimal-string integers that may pass 2^53. */
function ratio(part: string, total: string): number {
  try {
    const t = BigInt(total);
    if (t <= 0n) return 0;
    return Number((BigInt(part) * 1_000_000n) / t) / 1_000_000;
  } catch {
    return 0;
  }
}

function percent(r: number): string {
  if (r <= 0) return "0%";
  if (r < 0.001) return "<0.1%";
  return `${(r * 100).toFixed(1)}%`;
}

function standing(m: SpreadMiner): { label: string; color: string; title: string } {
  if (m.seated) return { label: "Seated", color: "var(--green)", title: "In the validator set now" };
  if (m.meetsBar) return { label: "Takes a seat next", color: "var(--green)", title: "Registered, and clears the 1% bar: seated at the next boundary" };
  if (m.eligible) return { label: "Under 1%", color: "var(--muted)", title: "Registered, but under 1% of the registered miners' work" };
  return { label: "No key registered", color: "var(--faint)", title: "Earns mining rewards, but holds no seat until it registers a consensus key" };
}

/** Seat cap from live chain data: /api/spread topK, else SeatWork.topK. */
function seatCap(spread: Spread): number {
  if (spread.topK && spread.topK > 0) return spread.topK;
  if (spread.seatWork && spread.seatWork.topK > 0) return spread.seatWork.topK;
  return 0;
}

function seatsTakenLabel(seated: number, cap: number): string {
  if (cap <= 0) return seated === 1 ? "1 seated" : `${seated} seated`;
  const noun = cap === 1 ? "seat" : "seats";
  return `${seated} of ${cap} ${noun} taken`;
}

export function SpreadLock({ spread }: { spread: Spread }) {
  if (!spread.applies) return null;
  const sw = spread.seatWork;
  const maxShare = 1 / spread.maxShareDenom;
  const topShare = spread.totalPower > 0 ? spread.topPower / spread.totalPower : spread.activeValidators > 0 ? 1 : 0;
  const enoughSeats = spread.activeValidators >= spread.minValidators;
  const shareOK = spread.activeValidators > 0 && topShare <= maxShare;
  const unregistered = sw ? ratio(sw.unregisteredWork, sw.windowTotal) : 0;
  const blocksLeft = sw ? sw.selectionHeight - spread.height : 0;
  const cap = seatCap(spread);
  const seatsLabel = seatsTakenLabel(spread.activeValidators, cap);
  const seatSlots = Math.max(cap, spread.activeValidators, 1);

  return (
    <div className="card card-pad spread" style={{ marginTop: 22 }}>
      <div className="spread-head">
        <span className="eyebrow">Spread lock</span>
        <span className={`spread-pill ${spread.locked ? "locked" : "lifted"}`}>{spread.locked ? "Locked" : "Lifted"}</span>
        <span className="mono faint spread-at">block {int(spread.height)}</span>
      </div>
      <p className="spread-lede">
        {spread.locked
          ? `Treasury spends and parameter changes wait until at least ${spread.minValidators} validators are seated and none holds more than a third of the voting power. Each miner who runs a validator brings that closer.`
          : "The validator set is spread out: governance can spend the treasury and change parameters."}
      </p>

      <div className="spread-conds">
        <div>
          <div className="spread-cond-label">
            <span>Validators seated</span>
            <span className={`mono ${enoughSeats ? "green" : "warn"}`}>
              {seatsLabel}
            </span>
          </div>
          <div className="spread-seats" aria-label={seatsLabel}>
            {Array.from({ length: seatSlots }, (_, i) => (
              <span key={i} className={i < spread.activeValidators ? "on" : ""} />
            ))}
          </div>
        </div>
        <div>
          <div className="spread-cond-label">
            <span>Largest validator's share</span>
            <span className={`mono ${shareOK ? "green" : "warn"}`}>
              {percent(topShare)} <span className="faint">/ {percent(maxShare)} max</span>
            </span>
          </div>
          <div className="spread-share" aria-label={`largest share ${percent(topShare)}, limit ${percent(maxShare)}`}>
            <div className={shareOK ? "ok" : ""} style={{ width: `${Math.min(100, topShare * 100)}%` }} />
            <span className="spread-limit" style={{ left: `${maxShare * 100}%` }} title="one third" />
          </div>
        </div>
      </div>

      {sw && sw.miners.length > 0 && (
        <div className="spread-miners">
          <div className="spread-cond-label">
            <span>Mining work · epochs {int(sw.firstEpoch)}–{int(sw.epoch)}</span>
            <span className="faint mono">{sw.miners.length + sw.moreMiners} miners</span>
          </div>
          <div className="rows">
            {sw.miners.map((m) => {
              const s = standing(m);
              return (
                <div key={m.address} className="spread-miner">
                  <span className="spread-addr">
                    <AddressLink address={m.address} copy={false} />
                  </span>
                  <span className="mono spread-pct">{percent(ratio(m.windowWork, sw.windowTotal))}</span>
                  <span className="spread-standing" style={{ color: s.color }} title={s.title}>
                    {s.label}
                  </span>
                </div>
              );
            })}
            {sw.moreMiners > 0 && <div className="faint" style={{ fontSize: 12, padding: "8px 0" }}>and {sw.moreMiners} more</div>}
          </div>
          {unregistered > 0 && (
            <p className="spread-note">
              {percent(unregistered)} of this window's mining work comes from miners with no consensus key registered. It earns
              rewards but holds no seat, so it doesn't yet count toward the lock.{" "}
              <a href={GUIDE} target="_blank" rel="noopener noreferrer">
                How to take a seat →
              </a>
            </p>
          )}
        </div>
      )}

      {sw && blocksLeft > 0 && (
        <div className="faint mono spread-next">
          Seats update after block {int(sw.selectionHeight)}, in {int(blocksLeft)} blocks
        </div>
      )}
    </div>
  );
}
